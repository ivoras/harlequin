// Package xlsxstyle applies cell formatting (font, colours, number format,
// alignment, column width) to a workbook open in excelize. Formats are merged
// into each cell's existing style, so whatever the format leaves unset (borders,
// another number format, the font of a cell that only gets a fill) stays.
package xlsxstyle

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/xuri/excelize/v2"
)

// Format is one set of formatting to apply. Zero fields leave the cell as is.
type Format struct {
	Font         string  `json:"font,omitempty"`
	FontSize     float64 `json:"font_size,omitempty"`
	Bold         *bool   `json:"bold,omitempty"`
	Italic       *bool   `json:"italic,omitempty"`
	Color        string  `json:"color,omitempty"` // text colour #RRGGBB
	Fill         string  `json:"fill,omitempty"`  // background #RRGGBB
	NumberFormat string  `json:"number_format,omitempty"`
	Align        string  `json:"align,omitempty"` // left | center | right
	Width        any     `json:"width,omitempty"` // characters, or "auto"
}

// Style is a generated workbook's formatting, kept with its Markdown source so
// it survives every rebuild. Rows and columns are named by content, not
// address, so inserting rows does not move a highlight.
//
// Lists of objects rather than maps keyed by range or header: some models'
// function calling mangles object keys that contain a colon ("A1:H1").
type Style struct {
	Format                // every table cell
	Header    *Format     `json:"header,omitempty"` // each table's header row
	Columns   []Column    `json:"columns,omitempty"`
	Highlight []Highlight `json:"highlight,omitempty"`
}

// Column formats the data cells of a column named by its header text, or of
// column letter(s) "C" / "C:E" on every sheet.
type Column struct {
	Column string `json:"column"`
	Format
}

// Highlight formats every data row with a cell containing Contains.
type Highlight struct {
	Contains string `json:"contains"`
	Format
}

// Range formats a range of an existing workbook ("A1:H1", "C:C", "5:5").
type Range struct {
	Range string `json:"range"`
	Format
}

var hexRe = regexp.MustCompile(`^#?[0-9A-Fa-f]{6}$`)

// FormatKeys and StyleKeys name the accepted keys, for error messages.
const (
	FormatKeys = "font, font_size, bold, italic, color, fill, number_format, align, width"
	RangeKeys  = "range, " + FormatKeys
	StyleKeys  = FormatKeys + `, header, columns (a list of {"column", …format}), highlight (a list of {"contains", …format})`
)

// Decode reads v (decoded tool JSON) into out, refusing unknown keys so a
// misspelt option is reported instead of silently ignored; keys lists the
// accepted ones for the message.
func Decode(v any, out any, keys string) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if err := d.Decode(out); err != nil {
		return fmt.Errorf("%v (accepted keys: %s)", strings.TrimPrefix(err.Error(), "json: "), keys)
	}
	return nil
}

// Validate checks a format's values; an empty format is an error, as it is
// always a mistake (often a call whose values were lost on the way).
func (fm *Format) Validate() error {
	if *fm == (Format{}) {
		return fmt.Errorf("the format is empty: give at least one of %s", FormatKeys)
	}
	for _, c := range []*string{&fm.Color, &fm.Fill} {
		if *c == "" {
			continue
		}
		if !hexRe.MatchString(*c) {
			return fmt.Errorf("colour %q must be a hex colour #RRGGBB, e.g. #FFFF00 for yellow", *c)
		}
		*c = "#" + strings.ToUpper(strings.TrimPrefix(*c, "#"))
	}
	if fm.FontSize != 0 && (fm.FontSize < 1 || fm.FontSize > 409) {
		return fmt.Errorf("font_size %v is out of range (1–409)", fm.FontSize)
	}
	switch fm.Align {
	case "", "left", "center", "right":
	default:
		return fmt.Errorf(`align must be "left", "center" or "right", not %q`, fm.Align)
	}
	switch w := fm.Width.(type) {
	case nil:
	case float64:
		if w <= 0 || w > 255 {
			return fmt.Errorf("width %v is out of range (1–255 characters)", w)
		}
	case string:
		if n, err := strconv.ParseFloat(w, 64); err == nil && n > 0 && n <= 255 {
			fm.Width = n
		} else if w != "auto" {
			return fmt.Errorf(`width must be a number of characters or "auto", not %q`, w)
		}
	default:
		return fmt.Errorf(`width must be a number of characters or "auto"`)
	}
	return nil
}

// Validate checks every format in the style.
func (s *Style) Validate() error {
	if s.Format != (Format{}) {
		if err := s.Format.Validate(); err != nil {
			return err
		}
	}
	if s.Header != nil {
		if err := s.Header.Validate(); err != nil {
			return fmt.Errorf("header: %w", err)
		}
	}
	for i := range s.Columns {
		c := &s.Columns[i]
		if strings.TrimSpace(c.Column) == "" {
			return fmt.Errorf(`columns %d: column (a header's text, or letters such as "C") is required`, i+1)
		}
		if err := c.Validate(); err != nil {
			return fmt.Errorf("columns %q: %w", c.Column, err)
		}
	}
	for i := range s.Highlight {
		if strings.TrimSpace(s.Highlight[i].Contains) == "" {
			return fmt.Errorf("highlight %d: contains (the text that picks the rows) is required", i+1)
		}
		if err := s.Highlight[i].Validate(); err != nil {
			return fmt.Errorf("highlight %q: %w", s.Highlight[i].Contains, err)
		}
	}
	return nil
}

// listKeys names the field that identifies an entry of each list in a Style.
var listKeys = map[string]string{"columns": "column", "highlight": "contains"}

// Merge overlays patch (decoded tool JSON) on the style: objects merge key by
// key, null removes the key, and list entries merge by their column/contains
// (a new one is added; one holding only that key is removed). The model cannot
// see the current style, so a patch must never need to repeat it.
func (s *Style) Merge(patch map[string]any) (*Style, error) {
	var base map[string]any
	if s != nil {
		b, _ := json.Marshal(s)
		_ = json.Unmarshal(b, &base)
	}
	merged := mergeMaps(base, patch)
	for list, key := range listKeys {
		if p, ok := patch[list].([]any); ok {
			old, _ := base[list].([]any)
			if l := mergeList(old, p, key); len(l) > 0 {
				merged[list] = l
			} else {
				delete(merged, list)
			}
		}
	}
	if len(merged) == 0 {
		return nil, nil
	}
	var out Style
	if err := Decode(merged, &out, StyleKeys); err != nil {
		return nil, err
	}
	return &out, out.Validate()
}

func mergeList(base, patch []any, key string) []any {
	out := slices.Clone(base)
	for _, pe := range patch {
		pm, ok := pe.(map[string]any)
		k, _ := pm[key].(string)
		if !ok || k == "" {
			out = append(out, pe) // Validate reports it
			continue
		}
		i := slices.IndexFunc(out, func(e any) bool {
			bk, _ := e.(map[string]any)[key].(string)
			return strings.EqualFold(strings.TrimSpace(bk), strings.TrimSpace(k))
		})
		switch {
		case i < 0 && len(pm) > 1:
			out = append(out, pm)
		case i >= 0 && len(pm) == 1:
			out = slices.Delete(out, i, i+1)
		case i >= 0:
			pm = maps.Clone(pm)
			delete(pm, key) // keep the stored spelling
			out[i] = mergeMaps(out[i].(map[string]any), pm)
		}
	}
	return out
}

func mergeMaps(base, patch map[string]any) map[string]any {
	out := maps.Clone(base)
	if out == nil {
		out = map[string]any{}
	}
	for k, v := range patch {
		pm, pIsMap := v.(map[string]any)
		bm, bIsMap := out[k].(map[string]any)
		switch {
		case v == nil:
			delete(out, k)
		case pIsMap && bIsMap:
			out[k] = mergeMaps(bm, pm)
		default:
			out[k] = v
		}
	}
	return out
}

// Over returns base with the fields fm sets replaced.
func (fm Format) Over(base Format) Format {
	if fm.Font != "" {
		base.Font = fm.Font
	}
	if fm.FontSize != 0 {
		base.FontSize = fm.FontSize
	}
	if fm.Bold != nil {
		base.Bold = fm.Bold
	}
	if fm.Italic != nil {
		base.Italic = fm.Italic
	}
	if fm.Color != "" {
		base.Color = fm.Color
	}
	if fm.Fill != "" {
		base.Fill = fm.Fill
	}
	if fm.NumberFormat != "" {
		base.NumberFormat = fm.NumberFormat
	}
	if fm.Align != "" {
		base.Align = fm.Align
	}
	if fm.Width != nil {
		base.Width = fm.Width
	}
	return base
}

// Applier applies formats to one open workbook, reusing the style it made for
// each (old style, format) pair.
type Applier struct {
	f     *excelize.File
	cache map[[2]string]int
}

func New(f *excelize.File) *Applier { return &Applier{f: f, cache: map[[2]string]int{}} }

// Range formats the cells c1..c2 × r1..r2 (1-based) of sheet, and sets the
// width of columns c1..c2 when fm has one.
func (a *Applier) Range(sheet string, c1, r1, c2, r2 int, fm Format) error {
	key, _ := json.Marshal(fm)
	cellFmt := fm
	cellFmt.Width = nil
	if cellFmt != (Format{}) {
		for r := r1; r <= r2; r++ {
			for c := c1; c <= c2; c++ {
				addr, _ := excelize.CoordinatesToCellName(c, r)
				old, err := a.f.GetCellStyle(sheet, addr)
				if err != nil {
					return err
				}
				id, err := a.styleFor(old, string(key), cellFmt)
				if err != nil {
					return err
				}
				if id != old {
					if err := a.f.SetCellStyle(sheet, addr, addr, id); err != nil {
						return err
					}
				}
			}
		}
	}
	return a.widths(sheet, c1, c2, fm)
}

func (a *Applier) styleFor(old int, key string, fm Format) (int, error) {
	k := [2]string{fmt.Sprint(old), key}
	if id, ok := a.cache[k]; ok {
		return id, nil
	}
	st, err := a.f.GetStyle(old)
	if err != nil {
		return 0, err
	}
	// Without a theme part excelize reads every fill and border colour back as
	// "", so merging would quietly drop them.
	if a.f.Theme == nil && (len(st.Border) > 0 || fm.Fill == "" && st.Fill.Pattern > 0 && slices.Contains(append(st.Fill.Color, ""), "")) {
		return 0, fmt.Errorf("this workbook has no colour theme (it was not saved by Excel), so formatting cells that already have borders or a fill would lose their colours; open and save it in Excel, or format other cells")
	}
	if st.Font == nil {
		st.Font = &excelize.Font{}
		if def, err := a.f.GetStyle(0); err == nil && def.Font != nil {
			*st.Font = *def.Font
		}
	}
	if fm.Font != "" {
		st.Font.Family = fm.Font
	}
	if fm.FontSize != 0 {
		st.Font.Size = fm.FontSize
	}
	if fm.Bold != nil {
		st.Font.Bold = *fm.Bold
	}
	if fm.Italic != nil {
		st.Font.Italic = *fm.Italic
	}
	if fm.Color != "" {
		st.Font.Color, st.Font.ColorTheme, st.Font.ColorIndexed, st.Font.ColorTint = fm.Color, nil, 0, 0
	}
	if fm.Fill != "" {
		st.Fill = excelize.Fill{Type: "pattern", Pattern: 1, Color: []string{fm.Fill}}
	}
	if fm.NumberFormat != "" {
		nf := fm.NumberFormat
		st.CustomNumFmt, st.NumFmt = &nf, 0
	}
	if fm.Align != "" {
		if st.Alignment == nil {
			st.Alignment = &excelize.Alignment{}
		}
		st.Alignment.Horizontal = fm.Align
	}
	id, err := a.f.NewStyle(st)
	if err != nil {
		return 0, fmt.Errorf("cannot make the style: %w", err)
	}
	a.cache[k] = id
	return id, nil
}

// widths sets columns c1..c2 to fm.Width, or fits them to their displayed
// values ("auto"; the same rule as a generated workbook's columns).
func (a *Applier) widths(sheet string, c1, c2 int, fm Format) error {
	switch w := fm.Width.(type) {
	case float64:
		n1, _ := excelize.ColumnNumberToName(c1)
		n2, _ := excelize.ColumnNumberToName(c2)
		return a.f.SetColWidth(sheet, n1, n2, w)
	case string:
		cols, err := a.f.GetCols(sheet)
		if err != nil {
			return err
		}
		scale := 1.0
		if fm.FontSize > 0 {
			scale = fm.FontSize / 11
		}
		for c := c1; c <= c2; c++ {
			n := 0
			if c-1 < len(cols) {
				for _, v := range cols[c-1] {
					n = max(n, utf8.RuneCountInString(v))
				}
			}
			name, _ := excelize.ColumnNumberToName(c)
			if err := a.f.SetColWidth(sheet, name, name, float64(min(max(n+2, 8), 60))*scale); err != nil {
				return err
			}
		}
	}
	return nil
}
