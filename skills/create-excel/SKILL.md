---
name: create-excel
description: Create an Excel spreadsheet (.xlsx) the user can download — from data you gathered, a table you built, or an edited version of an uploaded spreadsheet. load_skill this whenever the user asks for an Excel file, a spreadsheet, an .xlsx, a workbook, or "export this as a table/Excel", or wants a workbook's fonts, colours, number formats or highlighted rows changed. It explains the exact Markdown format the create_excel tool converts and its style argument.
---

# Create an Excel workbook

You write the workbook as Markdown — headings and pipe tables — and the
`create_excel` tool turns it into a real `.xlsx`, saved in the user's files
(the project's, in a project session). It is the same Markdown an uploaded
spreadsheet is read as, so an existing workbook can be edited by reading it,
changing the tables, and creating it again.

## The format

```markdown
# Sales 2026
| Region | Units | Unit price (EUR) | Revenue (EUR) |
|---|---|---|---|
| North | 120 | 9.50 | =B2*C2 |
| South | 80 | 10.00 | =B3*C3 |
| Total | =SUM(B2:B3) | | =SUM(D2:D3) |

| Note | Value |
|---|---|
| Source | Q1 report |

# Assumptions
| Item | Value |
|---|---|
| VAT rate | 0.25 |
```

Rules — follow them exactly:

1. **Sheets.** A heading line (`# Name`) starts a new sheet called `Name`. Use
   short names (max 31 characters, no `[ ] : * ? / \`). Tables before the first
   heading go on a first sheet called "Sheet1". Put nothing but tables under a
   heading: other text (paragraphs, bullet lists) is left out of the workbook.
2. **Tables.** Every row is one line starting and ending with `|`, with the same
   number of cells in every row. The **first row is the header** (it is made
   bold). The `|---|---|` line after it is optional. Every table needs at least one data row under the header; a header-only table is rejected. Separate tables with a blank
   line; tables on the same sheet are placed one under another with an empty row
   between them.
3. **Numbers.** Write a number plainly so it becomes a real numeric cell:
   `1500`, `-2.5`, `0.95`, `1e6`. No thousands separators (`1,500` and `1.500`
   become text), no currency signs or units in the cell (`€5`, `5 kg` are text) —
   put the unit in the column header instead: `Price (EUR)`. Use a decimal point,
   not a comma. Write percentages as fractions (`0.15`) if they will be calculated
   with, or as text (`15%`) if not.
4. **Formulas** start with `=` and use Excel syntax with English function names
   and `,` between arguments: `=SUM(B2:B9)`, `=B2*C2`, `=IF(B2>100,"high","low")`.
   Cell references follow the layout: the header row is row 1, the first data row
   row 2, columns A, B, C… from the left. A second table on the same sheet starts
   one empty row below the end of the first (its header is at last-row + 2), so
   prefer one table per sheet when you use formulas. Excel computes formulas when
   the file is opened.
5. **Text that looks like a number but isn't one** — codes with leading zeros
   (`007`), ids longer than 15 digits, phone numbers — is kept as text
   automatically. Dates are text: write them as `2026-03-31`.
6. **Special characters.** A `|` inside a cell must be written as `\|`. Line
   breaks inside a cell are not supported; keep each cell on one line.
7. **Formatting** (fonts, colours, number formats, column widths, highlighted
   rows) is not written in the Markdown: give it as `style` (see below).
8. **Not supported:** merged cells, borders, charts, images, comments. Say so if
   the user asks for them.

## Formatting: the `style` argument

```json
"style": {
  "font": "Aptos Narrow", "font_size": 10,
  "header": {"fill": "#2F5597", "color": "#FFFFFF"},
  "columns": [
    {"column": "Revenue (EUR)", "number_format": "#,##0.00"},
    {"column": "Region", "width": "20"}
  ],
  "highlight": [{"contains": "South", "fill": "#FFF2CC"}]
}
```

- **Top-level** `font`, `font_size`, `color`, `fill`, `align`: every table cell.
- **`header`**: the first row of every table (already bold).
- **`columns`**: a list; each entry formats the data cells under a column. Name
  the column (`column`) by its **header text** (`"Revenue (EUR)"`,
  case-insensitive), or by letter (`"C"`, `"C:E"`) to hit that column on every
  sheet.
- **`highlight`**: a list. Each entry formats every data row that has a cell
  containing `contains` (case-insensitive), e.g. one asset tag, a customer name.
- A format can have: `font` (a font name), `font_size`, `bold`, `italic`,
  `color` (text colour), `fill` (background), `number_format`, `align` (`left`,
  `center`, `right`), `width` (column width in characters, or `"auto"`).
- **Colours are `#RRGGBB`**: yellow `#FFFF00`, light yellow `#FFF2CC`, light
  green `#E2EFDA`, light red `#FFC7CE`, dark blue `#2F5597`, white `#FFFFFF`.
- **Number formats are Excel codes**: `#,##0.00` (thousands, 2 decimals),
  `0%` (0.15 shows as 15%), `0.0`, `dd.mm.yyyy` (only for real date numbers;
  dates written as text stay text). Write the numbers plainly in the Markdown
  (rule 3): the format only changes how they are shown.
- Columns are already sized to fit their content. Use `width` only to change that.
- The result names any `columns` entry or `highlight` text that matched nothing:
  fix it (check the header text) with `edit_doc` and `style`.

**Standing preferences.** Users often say once how their workbooks should look
("always Aptos Narrow 10", "dark-blue header"). Before **every** `create_excel`
call, run `memory_search` with the short query `Excel` (one or two words: a
long query finds nothing) and turn every formatting preference you find into
`style`, together with what the user asked for this time (this
request wins where they differ). Do not ask the user to repeat it. When the user
states such a preference for the first time, save it with `memory_write` and
use it from then on.

**Changing the formatting later.** `edit_doc` with `style` on a workbook made by
this tool. It is merged into the current style, so give only what changes:
`edit_doc({"doc": "u.42", "style": {"highlight": [{"contains": "INV-0042", "fill": "#FFFF00"}]}})`
adds that highlight and keeps the others. In `columns` and `highlight`, an entry
with the same `column` / `contains` as an existing one changes it, a new one is
added, and an entry with only its `column` / `contains` (no formatting) removes
it: `{"highlight": [{"contains": "INV-0042"}]}`. `null` removes a top-level key
(`{"header": null}`). The result shows the whole style now in force. The style
stays with the workbook, so later edits of its tables keep it.

## Workflow

1. Shape the data into tables first (from `search_docs`, `read_doc`, web pages,
   calculations). Check every row has as many cells as its header. Look up the
   user's formatting preferences with `memory_search` (see "Standing
   preferences" above).
2. Small workbook: call
   `create_excel({"title": "Sales 2026", "content": "<the Markdown>"})`.
   Large workbook (more than ~100 rows, or several sheets): build it in the
   sandbox with `edit_doc` — `append` one sheet or a few hundred rows per call
   to `tmp://sales.md` — then call
   `create_excel({"title": "Sales 2026", "source": "tmp://sales.md"})`.
   Add `style` when the user wants formatting or has a standing preference.
3. Tell the user the workbook was created (its id, e.g. `u.42`, and file name)
   and that they can open or download it from their files. Mention anything you
   left out (see rule 8).

**Editing an uploaded spreadsheet.** To change an uploaded workbook and keep
its formatting, formulas and other sheets, use `edit_doc` (load_skill
"edit-document") — it changes the file in place; its `format` argument formats
cell ranges (fills, fonts, number formats, widths, highlighted rows). A workbook
you created with this tool is changed with `edit_doc` replace, insert or append
(its tables) and `style` (its formatting).
To make a **new** workbook from an old one, `read_doc` the spreadsheet (e.g.
`u.6`) to get its tables in this same format (each sheet's tables follow one
another; sheet names are not included, so add `# Name` headings if you know
them), make the requested changes, and `create_excel` a new file — the original
is left unchanged. Keep values exactly as they were unless asked to change them.

If `create_excel` reports an error, fix the Markdown as the message says and
call it again.
