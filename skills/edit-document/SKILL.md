---
name: edit-document
description: Change an existing document in place — fix or replace words, add a paragraph, a table row or a list item, add text at the end, set or add cells in an Excel workbook, format Excel cells (colours, fonts, number formats, highlighted rows), or take the last change back. load_skill this whenever the user asks to change, fix, correct, extend, add to, or remove something from a document that already exists (a note, a report, an uploaded Word or Excel file, or a PDF/Word/Excel file you created earlier). It explains how to find the passage and which edit_doc operation to use.
---

# Edit an existing document

`edit_doc` changes a saved document **where it is** (the document keeps its id,
title and place), or, if you give `save_as`, leaves the original alone and puts
the edited result in a **new document**.

Do the steps in order. Do not skip step 0 or step 2.

## Step 0 — where should the result go?

There are three possible places:

1. **Replace the original** — the default: `edit_doc` without `save_as`. The
   user's document changes; one step back is kept (`undo`).
2. **A new document** — `save_as: "<title>"`. The original stays exactly as it
   was and the user gets a second document in their files.
3. **A temporary copy** — only for text/Markdown documents: `copy_doc` the
   document to `tmp://name.md` (`target`), change that file with `edit_doc`,
   then write its path `tmp://name.md` in your reply: the user gets a download
   link. It is removed after a while and never touches their files. For Word,
   Excel and PDF documents there is no temporary copy; offer a new document.

**If the user did not say which, ask before you edit**, with `ask_user`, in one
short question that names the options, e.g. "Should I change the document
itself, save the result as a new document, or give you a temporary copy to
download?" Say what each does in a few words (replacing can be taken back one
step). Do **not** ask when the request already says: "save as", "new version",
"keep the original", "make a copy" mean a new document; "replace", "overwrite",
"update the document itself", "in the file" mean in place; "just give me a
copy to download" means temporary. Also do not ask for a document you created
yourself earlier in this conversation (it is your own draft), or again once the
user has told you their preference in this conversation: use the same answer.

## Step 1 — find the document

- The user gave an id (`u.12`) or attached the file: use it.
- The user named it loosely ("the contract", "the October payroll"): call
  `list_documents` and pick the document whose title fits.
- Two documents fit: ask the user with `ask_user`. Do not guess.

## Step 2 — read the part you will change

- Normal document: `read_doc({"doc": "u.12"})`. A long document: find the place
  first with `search_docs` or `check_text`, then read around it.
- **Excel workbook: `read_doc({"doc": "u.12", "cells": true})`.** It shows every
  sheet with its name, the column letters and the row numbers. You need this to
  know the cell addresses. Never guess an address.

## Step 3 — choose ONE operation and call `edit_doc`

One operation per call. Several changes mean several calls.

| The user wants … | Use … |
|---|---|
| change or fix some words | replace: `old_string` + `new_string` |
| a new paragraph next to some text | insert: `insert` + `after` (or `before`) |
| something added at the end | append: `append` |
| another document's text added at the end | append_source: `append_source: ["u.18"]` |
| a new table row or list item | insert with ONE row `| a | b |` or ONE item `- text` |
| Excel: change cell values | `cells`: `{"October!B2": 1700}` |
| Excel: add rows at the bottom | append: `| Ana | 1500 |` with `sheet` |
| Excel: add rows in the middle | insert: `after` / `before` as `row 5` or a quoted row |
| Excel (uploaded): colours, fonts, number formats, widths, highlight a row | `format`: `[{"range": "A5:H5", "fill": "#FFFF00"}]` |
| Excel (made by create_excel): formatting | `style` (load_skill "create-excel") |

Examples (invented):

- Replace: `edit_doc({"doc": "u.12", "old_string": "30 days", "new_string": "60 days"})`
- Insert a paragraph: `edit_doc({"doc": "u.12", "insert": "Late payment accrues interest.", "after": "Payment is due in 30 days."})`
- Append: `edit_doc({"doc": "u.12", "append": "Signed in two copies."})`
- Add a table row: `edit_doc({"doc": "u.12", "insert": "| Deposit | 900 EUR |", "after": "| Rent | 500 EUR |"})`
- Excel cells: `edit_doc({"doc": "u.7", "cells": {"October!B2": 1700, "October!C2": "=B2*0.73"}})`
- Excel row: `edit_doc({"doc": "u.7", "sheet": "October", "append": "| Marta Babić | 1800 |"})`
- Excel replace: `edit_doc({"doc": "u.7", "old_string": "Travel", "new_string": "Travel costs"})`
- Excel format: `edit_doc({"doc": "u.7", "sheet": "October", "format": [{"range": "A1:H1", "bold": true, "fill": "#2F5597", "color": "#FFFFFF"}, {"range": "A7:H7", "fill": "#FFFF00"}, {"range": "C:C", "number_format": "#,##0.00", "width": "auto"}]})`

In Excel `cells`, a number is a number, text starting with `=` is a formula,
other text is text, and `null` clears the cell. Use the `sheet` argument when
the workbook has several sheets.

Excel `format` is a list; each entry has a `range` and the formatting to set.
A range is a cell (`B2`), a block (`A5:H5`), whole columns (`C:C`, `C:E`) or
whole rows (`5:5`), optionally with `Sheet!`. Give every range in ONE call. An
entry has any of `font`, `font_size`, `bold`, `italic`,
`color` (text), `fill` (background), `number_format` (an Excel code such as
`#,##0.00` or `0%`), `align` (`left`/`center`/`right`) and `width` (characters
such as `"14"`, or `"auto"`). Colours are `#RRGGBB` (yellow `#FFFF00`, light yellow `#FFF2CC`).
Only what you give changes; the cells keep their other formatting. To
**highlight rows by their content** (e.g. some asset tags), find their row
numbers in the `cells: true` grid first, then format those rows from the first
to the last used column.

**After adding Excel rows, check the formulas.** Two things go wrong easily:

- A formula you put in a new row must use that row's own number. A row that
  lands in row 4 needs `=B4*0.73`, not a copy of `=B3*0.73`.
- A total such as `=SUM(B2:B3)` does **not** grow when a row is added right
  below its last row. Read the sheet again with `cells: true`, and if the total
  leaves the new row out, fix it with `cells`, e.g. `{"B5": "=SUM(B2:B4)"}`.

## What happens, by kind of document

- **Text and Markdown documents:** the text is edited directly.
- **PDF, Word and Excel files you created** (`create_pdf`, `create_word`,
  `create_excel`): the text they were made from is edited and the file is
  rebuilt. Use replace, insert or append. Not `cells` or `format`; a workbook's
  formatting is changed with `style`.
- **Word and Excel files the user uploaded:** changed inside the original file.
  Fonts, styles, headers, formulas, other sheets and page setup stay. Use
  replace, insert or append (Word), or `cells`, `format`, append, insert,
  replace (Excel).
  A unified `diff` does not work on them.
- **PDF files the user uploaded:** their text cannot be edited. To highlight,
  underline or comment on passages use `edit_pdf` (load_skill "edit-pdf"); to
  change the wording say so and offer a new document made from the PDF's text
  (`create_pdf` or `create_word` with `source`), or cutting pages with
  `pdf_pages`.

## Rules

1. Quote a passage **exactly as `read_doc` shows it**. Copy it. Do not retype it
   from memory.
2. If the tool says the passage occurs several times, quote more of the text
   around it so it is unique.
3. A passage must be inside one paragraph. Do not quote across two.
4. Edit only what the user asked for. Do not "tidy" other text.
5. If an error says something is not supported (tracked changes, a text box, a
   macro workbook, a new table, a chart in the way), tell the user plainly what
   the message says. Do not try another way to force it.
6. Do not create a new document to avoid an error, unless the user agrees.

## Step 4 — tell the user

Say what you changed, in which document (id and title), in one or two sentences.
After an in-place edit, add that you can take the last change back if they ask
(you do it with `edit_doc` and `undo: true`), and that only one step back is
kept. After `save_as`, give the new document's id and title and say the original
is unchanged. For a temporary copy, give the `tmp://` path (it becomes a download
link) and say it is removed after a while.
