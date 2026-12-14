package agent

import (
	"context"
	"database/sql"
	"strings"

	"github.com/ivoras/harlequin/internal/server/documents"
)

const xlsxMime = "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"

const createExcelPrompt = `Create an Excel workbook (.xlsx) from Markdown tables and save it as a document the user can download — the reverse of how an uploaded spreadsheet is read. load_skill "create-excel" first for the exact Markdown format. In short: "# Sheet name" headings start sheets; each pipe table's first row is a bold header; tables on one sheet are stacked with an empty row between; plain numbers (1500, 0.95 — no thousands separators or currency signs) become numeric cells and "=SUM(B2:B9)" becomes a formula; anything else is text. Pass the Markdown inline as content, or — for anything long — as source: a sandbox file such as "tmp://report.md" (build it with edit_doc append). Fonts, colours, number formats, column widths and highlighted rows go in style; before creating, memory_search for the user's standing formatting preferences (font, header colours, number formats) and pass them in style too.`

func (a *Agent) createExcelEntry() toolEntry {
	return toolEntry{
		def: fnTool("create_excel", createExcelPrompt+createDestHelp(excelSpec), createSchema(excelSpec,
			`File name for the workbook, e.g. "Q1 sales" (".xlsx" is added)`,
			"The Markdown (headings + pipe tables).")),
		handler: func(ctx context.Context, rc *runContext, args map[string]any) (string, error) {
			return a.createFile(ctx, rc, args, excelSpec)
		},
	}
}

// markdownArg returns a file-creating tool's text: the inline content, or what
// source names — a sandbox file (tmp://, storage://) or a saved document.
// errMsg is the tool result on bad input.
func (a *Agent) markdownArg(ctx context.Context, rc *runContext, args map[string]any) (md, errMsg string) {
	md = argString(args, "content")
	src := strings.TrimSpace(argString(args, "source"))
	if src == "" {
		return md, ""
	}
	if strings.TrimSpace(md) != "" {
		return "", "error: pass either content or source, not both"
	}
	md, _, errMsg = a.sourceText(ctx, rc, src)
	return md, errMsg
}

// saveScope resolves where a created document goes: the scope argument, else
// the project in a project session, else the user's personal files.
func (a *Agent) saveScope(rc *runContext, args map[string]any) (scope string, db *sql.DB, errMsg string) {
	scope, _ = args["scope"].(string)
	if scope == "" {
		scope = documents.ScopePersonal
		if rc.projectDB != nil {
			scope = documents.ScopeProject
		}
	}
	switch scope {
	case documents.ScopePersonal:
		return scope, rc.userDB, ""
	case documents.ScopeProject:
		if rc.projectDB == nil {
			return "", nil, `error: project scope is only available in a project session; use scope "personal"`
		}
		return scope, rc.projectDB, ""
	case documents.ScopeShared:
		if !rc.canShareMemory {
			return "", nil, `error: only owner or admin users can save shared documents; use scope "personal" instead`
		}
		return scope, a.Docs.SharedDB(), ""
	}
	return "", nil, "error: invalid scope (personal|project|shared)"
}

// formatProps is the JSON schema of an xlsxstyle.Format. The properties are
// declared (not a free-form object) so models fill them in reliably.
func formatProps() map[string]map[string]any {
	str := func(d string) map[string]any { return map[string]any{"type": "string", "description": d} }
	return map[string]map[string]any{
		"font":          str(`Font name, e.g. "Aptos Narrow".`),
		"font_size":     map[string]any{"type": "number", "description": "Font size in points, e.g. 10."},
		"bold":          map[string]any{"type": "boolean"},
		"italic":        map[string]any{"type": "boolean"},
		"color":         str("Text colour #RRGGBB, e.g. #FFFFFF."),
		"fill":          str("Background colour #RRGGBB, e.g. #FFFF00 (yellow), #FFF2CC (light yellow)."),
		"number_format": str(`Excel number format code, e.g. "#,##0.00", "0%", "dd.mm.yyyy".`),
		"align":         map[string]any{"type": "string", "enum": []string{"left", "center", "right"}},
		"width":         str(`Column width in characters ("14"), or "auto" to fit the content.`),
	}
}

// formatSchema is a format plus a required key field (range, column, contains).
func formatSchema(key, keyDesc string) map[string]any {
	p := formatProps()
	p[key] = map[string]any{"type": "string", "description": keyDesc}
	return map[string]any{"type": "object", "properties": p, "required": []string{key}}
}

// styleProps is the JSON schema of an xlsxstyle.Style (create_excel / edit_doc style).
func styleProps() map[string]map[string]any {
	p := formatProps()
	for _, v := range p {
		d, _ := v["description"].(string)
		v["description"] = strings.TrimSpace("Every table cell. " + d)
	}
	p["header"] = map[string]any{"type": "object", "properties": formatProps(), "description": "Each table's header row (already bold)."}
	p["columns"] = map[string]any{"type": "array", "items": formatSchema("column", `A header's text ("Amount (EUR)", case-insensitive), or column letters ("C", "C:E") for that column on every sheet.`),
		"description": "The data cells under columns."}
	p["highlight"] = map[string]any{"type": "array", "items": formatSchema("contains", "Text (case-insensitive) that picks the rows: every data row with a cell containing it."),
		"description": "Rows to format by their content."}
	return p
}
