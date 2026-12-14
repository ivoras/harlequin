package docling

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Fast mode (no OCR) finds no text in a scanned PDF; Convert must retry once
// with OCR on, and not need a retry when fast is already off.
func TestConvertRetriesWithOCRWhenFastFindsNoText(t *testing.T) {
	for _, fast := range []bool{true, false} {
		var calls int
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodPost:
				calls++
				r.ParseMultipartForm(1 << 20)
				ocrOff := r.FormValue("do_ocr") == "false"
				id := "ocr"
				if ocrOff {
					id = "plain"
				}
				w.Write([]byte(`{"task_id":"` + id + `","task_status":"success"}`))
			case r.URL.Path == "/v1/result/ocr":
				w.Write([]byte(`{"status":"success","document":{"md_content":"scanned text"}}`))
			case r.URL.Path == "/v1/result/plain":
				w.Write([]byte(`{"status":"success","document":{"md_content":""}}`))
			default:
				http.NotFound(w, r)
			}
		}))
		c := New(srv.URL, 5*time.Second, fast)
		md, err := c.Convert(context.Background(), "scan.pdf", []byte("x"))
		srv.Close()
		if fast && (err != nil || md != "scanned text" || calls != 2) {
			t.Errorf("fast: md=%q err=%v calls=%d, want OCR retry", md, err, calls)
		}
		if !fast && (err != nil || md != "scanned text" || calls != 1) {
			t.Errorf("non-fast: md=%q err=%v calls=%d, want a single OCR call", md, err, calls)
		}
	}
}

// The page OCR (vision) reads every fast-mode page with (almost) no text —
// also when another page has some, e.g. a typed note on a scan — and its
// failure falls through to docling's own OCR retry.
func TestPageOCRReadsPagesWithoutText(t *testing.T) {
	const long = "A digital page with plenty of extractable text on it."
	text3 := func(p1, p3 string) string { // a 3-page document with text on pages 1 and 3
		var ts []string
		if p1 != "" {
			ts = append(ts, `{"text":"`+p1+`","prov":[{"page_no":1}]}`)
		}
		ts = append(ts, `{"text":"`+p3+`","prov":[{"page_no":3}]}`)
		var refs []string
		for i := range ts {
			refs = append(refs, `{"$ref":"#/texts/`+strconv.Itoa(i)+`"}`)
		}
		return `{"body":{"children":[` + strings.Join(refs, ",") + `]},"texts":[` + strings.Join(ts, ",") +
			`],"pages":{"1":{},"2":{},"3":{}}}`
	}
	cases := []struct {
		name       string
		fast       string // fast-mode json_content
		ocr        []string
		ocrErr     error
		wantAsked  []int
		wantText   string
		wantStarts []int
		wantCalls  int // docling requests
	}{
		{"scan with a typed note", text3("", "obustava 21,51"), []string{"Page one", "", "Page three obustava 21,51"}, nil,
			[]int{0, 1, 2}, "Page one\n\nPage three obustava 21,51", []int{0, 8, 10}, 1},
		{"text with a blank page", text3(long, long), []string{""}, nil, []int{1}, long + "\n\n" + long, []int{0, 53, 55}, 1},
		{"all text", `{"body":{"children":[{"$ref":"#/texts/0"}]},"texts":[{"text":"` + long + `","prov":[{"page_no":1}]}],"pages":{"1":{}}}`,
			nil, nil, nil, long, []int{0}, 1},
		{"empty, vision fails", `{"pages":{"1":{}}}`, nil, errors.New("down"), []int{0}, "docling ocr", []int{0}, 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var calls int
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodPost:
					calls++
					r.ParseMultipartForm(1 << 20)
					id := "ocr"
					if r.FormValue("do_ocr") == "false" {
						id = "plain"
					}
					w.Write([]byte(`{"task_id":"` + id + `","task_status":"success"}`))
				case r.URL.Path == "/v1/result/ocr":
					w.Write([]byte(`{"status":"success","document":{"json_content":{"body":{"children":[{"$ref":"#/texts/0"}]},"texts":[{"text":"docling ocr","prov":[{"page_no":1}]}],"pages":{"1":{}}}}}`))
				default:
					w.Write([]byte(`{"status":"success","document":{"json_content":` + tc.fast + `}}`))
				}
			}))
			defer srv.Close()
			c := New(srv.URL, 5*time.Second, true)
			var asked []int
			c.SetPageOCR(func(_ context.Context, _ string, _ []byte, pages []int) ([]string, error) {
				asked = pages
				return tc.ocr, tc.ocrErr
			})
			text, starts, err := c.ConvertPaged(context.Background(), "s.pdf", []byte("x"))
			if err != nil || fmt.Sprint(asked) != fmt.Sprint(tc.wantAsked) || calls != tc.wantCalls {
				t.Fatalf("err=%v asked=%v calls=%d, want asked=%v calls=%d", err, asked, calls, tc.wantAsked, tc.wantCalls)
			}
			if tc.wantText != "" && (text != tc.wantText || fmt.Sprint(starts) != fmt.Sprint(tc.wantStarts)) {
				t.Fatalf("text=%q starts=%v, want %q %v", text, starts, tc.wantText, tc.wantStarts)
			}
		})
	}
}
