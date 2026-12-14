// Package docling is a minimal client for a docling-serve instance
// (https://github.com/docling-project/docling-serve): it converts uploaded
// documents (PDF, DOCX, PPTX, …) to structured Markdown via the synchronous
// POST /v1/convert/file endpoint. Docling is optional — when it is not
// configured or not reachable, uploads fall back to the built-in pure-Go
// extractors (PDFium-wasm for PDF, docxextract for DOCX), which extract plain
// text without Docling's layout analysis, table structure or OCR.
package docling

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime/multipart"
	"net/http"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// DefaultTimeout bounds one conversion. Docling runs layout models per page,
// so large PDFs take a while; the fallback extractors remain available when a
// conversion times out.
const DefaultTimeout = 5 * time.Minute

// Client calls one docling-serve instance.
type Client struct {
	baseURL string
	fast    bool
	hc      *http.Client
	// pageOCR, when set, reads the pages fast mode left (nearly) empty (see
	// SetPageOCR).
	pageOCR func(ctx context.Context, filename string, data []byte, pages []int) ([]string, error)
}

// SetPageOCR registers a per-page OCR (e.g. a vision model) for PDF pages with
// under minPageRunes of text in fast mode — scans, including those carrying a
// typed note or stamp. It gets 0-based pages and returns one text per page
// read (possibly fewer than asked, "" for a blank page). If it fails, the
// docling OCR retry runs.
func (c *Client) SetPageOCR(f func(ctx context.Context, filename string, data []byte, pages []int) ([]string, error)) {
	c.pageOCR = f
}

// minPageRunes is the non-space text below which a fast-mode page counts as an
// image to OCR. A real text page has far more; a stamp or page number less.
const minPageRunes = 30

// New builds a client for the docling-serve at baseURL (e.g.
// "http://127.0.0.1:5001"). timeout <= 0 uses DefaultTimeout. fast trades
// conversion quality for speed: it disables OCR and selects the dlparse_v2
// PDF backend (the docling CLI's --no-ocr --pdf-backend=dlparse_v2), which is
// much faster on digital-native PDFs but extracts nothing from scanned pages.
func New(baseURL string, timeout time.Duration, fast bool) *Client {
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	return &Client{
		baseURL: strings.TrimRight(baseURL, "/"),
		fast:    fast,
		hc:      &http.Client{Timeout: timeout},
	}
}

// Name identifies this converter in logs.
func (c *Client) Name() string { return "docling" }

// Healthy reports whether the instance answers its health check.
func (c *Client) Healthy(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/health", nil)
	if err != nil {
		return false
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

// convertResponse is the subset of docling-serve's response we use.
type convertResponse struct {
	Document struct {
		MDContent   string          `json:"md_content"`
		JSONContent json.RawMessage `json:"json_content"`
	} `json:"document"`
	Status string `json:"status"`
	Errors []any  `json:"errors"`
}

// describeErrors renders docling-serve's error list ({component_type,
// module_name, error_message} objects) as a single line for logs and API errors.
func describeErrors(errs []any) string {
	var parts []string
	for _, e := range errs {
		if m, ok := e.(map[string]any); ok {
			if msg, _ := m["error_message"].(string); strings.TrimSpace(msg) != "" {
				parts = append(parts, strings.Join(strings.Fields(msg), " "))
				continue
			}
		}
		b, _ := json.Marshal(e)
		parts = append(parts, string(b))
	}
	if len(parts) == 0 {
		return "no error details"
	}
	out := strings.Join(parts, "; ")
	if len(out) > 400 {
		out = out[:400] + "…"
	}
	return out
}

// taskStatus is docling-serve's async task envelope.
type taskStatus struct {
	TaskID     string `json:"task_id"`
	TaskStatus string `json:"task_status"` // pending | started | success | failure
	ErrorMsg   string `json:"error_message"`
}

// pollInterval paces async conversion status checks.
const pollInterval = 3 * time.Second

// convert runs one file through docling-serve's async API (the synchronous
// endpoint enforces its own internal time limit and 504s on long documents):
// submit, poll until terminal, fetch the result. The client timeout bounds the
// whole exchange via ctx.
func (c *Client) convert(ctx context.Context, filename string, data []byte, format string) (*convertResponse, error) {
	return c.convertFast(ctx, filename, data, format, c.fast)
}

// convertFast is convert with the fast (no-OCR) mode chosen per call.
func (c *Client) convertFast(ctx context.Context, filename string, data []byte, format string, fast bool) (*convertResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, c.hc.Timeout)
	defer cancel()

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, err := mw.CreateFormFile("files", filename)
	if err != nil {
		return nil, err
	}
	if _, err := fw.Write(data); err != nil {
		return nil, err
	}
	if err := mw.WriteField("to_formats", format); err != nil {
		return nil, err
	}
	// Unpadded Markdown tables: docling's default pads every cell to its column
	// width, which on wide spreadsheets makes most of the text whitespace
	// (3x the chunks, embeddings and tokens for the same content).
	if err := mw.WriteField("md_compact_tables", "true"); err != nil {
		return nil, err
	}
	if fast {
		// docling CLI equivalents: --no-ocr --pdf-backend=dlparse_v2.
		if err := mw.WriteField("do_ocr", "false"); err != nil {
			return nil, err
		}
		if err := mw.WriteField("pdf_backend", "dlparse_v2"); err != nil {
			return nil, err
		}
	}
	if err := mw.Close(); err != nil {
		return nil, err
	}
	var task taskStatus
	if err := c.doJSON(ctx, http.MethodPost, "/v1/convert/file/async", &body, mw.FormDataContentType(), &task); err != nil {
		return nil, err
	}
	if task.TaskID == "" {
		return nil, fmt.Errorf("docling: async submit returned no task id")
	}
	for task.TaskStatus != "success" {
		if task.TaskStatus == "failure" {
			return nil, fmt.Errorf("docling: conversion failed: %s", task.ErrorMsg)
		}
		select {
		case <-time.After(pollInterval):
		case <-ctx.Done():
			return nil, fmt.Errorf("docling: conversion did not finish in time: %w", ctx.Err())
		}
		if err := c.doJSON(ctx, http.MethodGet, "/v1/status/poll/"+task.TaskID, nil, "", &task); err != nil {
			return nil, err
		}
	}
	var cr convertResponse
	if err := c.doJSON(ctx, http.MethodGet, "/v1/result/"+task.TaskID, nil, "", &cr); err != nil {
		return nil, err
	}
	if cr.Status != "success" {
		return nil, fmt.Errorf("docling: conversion status %q: %s", cr.Status, describeErrors(cr.Errors))
	}
	return &cr, nil
}

// doJSON performs one HTTP exchange with a JSON response.
func (c *Client) doJSON(ctx context.Context, method, path string, body io.Reader, contentType string, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, body)
	if err != nil {
		return err
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return fmt.Errorf("docling: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return fmt.Errorf("docling: %s %s: status %d: %s", method, path, resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// Convert sends one file and returns its Markdown rendering (no page mapping —
// use ConvertPaged for paged sources like PDF).
func (c *Client) Convert(ctx context.Context, filename string, data []byte) (string, error) {
	if isSpreadsheet(filename) {
		return c.convertSpreadsheet(ctx, filename, data)
	}
	md, err := c.convertMD(ctx, filename, data, c.fast)
	if errors.Is(err, errNoText) && c.fast {
		log.Printf("docling: %q has no text in fast mode; retrying with OCR", filename)
		return c.convertMD(ctx, filename, data, false)
	}
	return md, err
}

// errNoText marks a conversion that succeeded but produced nothing — typically
// a scanned document, which fast mode (no OCR) cannot read.
var errNoText = errors.New("docling: conversion produced no text")

func (c *Client) convertMD(ctx context.Context, filename string, data []byte, fast bool) (string, error) {
	cr, err := c.convertFast(ctx, filename, data, "md", fast)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(cr.Document.MDContent) == "" {
		return "", errNoText
	}
	return cr.Document.MDContent, nil
}

// ConvertPaged converts a paged document via Docling's lossless JSON format and
// rebuilds Markdown-ish text in reading order, returning the rune offset at
// which each page begins (parallel to pdfextract's page mapping) so document
// chunks keep their page citations.
func (c *Client) ConvertPaged(ctx context.Context, filename string, data []byte) (string, []int, error) {
	text, starts, err := c.convertPaged(ctx, filename, data, c.fast)
	noText := errors.Is(err, errNoText)
	if !c.fast || (err != nil && !noText) {
		return text, starts, err
	}
	if c.pageOCR != nil {
		pages := splitPages(text, starts)
		var sparse []int
		for i, p := range pages {
			if nonSpaceRunes(p) < minPageRunes {
				sparse = append(sparse, i)
			}
		}
		if len(sparse) == 0 && !noText {
			return text, starts, nil
		}
		log.Printf("docling: %q has %d of %d pages without text in fast mode; trying the vision model", filename, len(sparse), len(pages))
		ocr, ferr := c.pageOCR(ctx, filename, data, sparse)
		if ferr == nil {
			for k, t := range ocr {
				if t = strings.TrimSpace(t); t != "" {
					pages[sparse[k]] = t
				}
			}
			if t, st := joinPages(pages); strings.TrimSpace(t) != "" {
				return t, st, nil
			}
			ferr = errNoText
		}
		log.Printf("docling: vision OCR of %q failed (%v); retrying with docling OCR", filename, ferr)
	} else if noText {
		log.Printf("docling: %q has no text in fast mode; retrying with OCR", filename)
	} else {
		return text, starts, nil
	}
	t, st, oerr := c.convertPaged(ctx, filename, data, false)
	if oerr != nil && !noText {
		return text, starts, nil // keep the fast-mode text rather than fail
	}
	return t, st, oerr
}

// splitPages cuts text at the page starts (rune offsets) into trimmed pages.
func splitPages(text string, starts []int) []string {
	r := []rune(text)
	out := make([]string, len(starts))
	for i, s := range starts {
		e := len(r)
		if i+1 < len(starts) {
			e = starts[i+1]
		}
		out[i] = strings.TrimSpace(string(r[min(s, e):e]))
	}
	return out
}

// joinPages is splitPages' inverse: pages joined by blank lines (none around
// an empty page), with each page's starting rune offset.
func joinPages(pages []string) (string, []int) {
	var sb strings.Builder
	starts := make([]int, len(pages))
	off := 0
	for i, p := range pages {
		if p != "" && sb.Len() > 0 {
			sb.WriteString("\n\n")
			off += 2
		}
		starts[i] = off
		sb.WriteString(p)
		off += utf8.RuneCountInString(p)
	}
	return sb.String(), starts
}

func nonSpaceRunes(s string) int {
	n := 0
	for _, r := range s {
		if !unicode.IsSpace(r) {
			n++
		}
	}
	return n
}

func (c *Client) convertPaged(ctx context.Context, filename string, data []byte, fast bool) (string, []int, error) {
	cr, err := c.convertFast(ctx, filename, data, "json", fast)
	if err != nil {
		return "", nil, err
	}
	if len(cr.Document.JSONContent) == 0 {
		return "", nil, fmt.Errorf("docling: conversion returned no json_content")
	}
	text, pageStarts, err := flattenDoclingJSON(cr.Document.JSONContent)
	if err != nil {
		return "", nil, err
	}
	if strings.TrimSpace(text) == "" {
		return "", pageStarts, errNoText // the page count still serves page OCR
	}
	return text, pageStarts, nil
}
