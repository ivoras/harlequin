import { marked } from "marked";
import DOMPurify from "dompurify";

marked.setOptions({ gfm: true, breaks: true });

// Document-chunk citation ids the agent emits after search_docs results.
// The scope token is u/s/p for the session's own corpora, or p<id> for a
// specific project (qualified citations from all-projects searches and
// pinned save_doc reports).
const CITE_RE = /\bd\.(?:[us]|p\d*)\.\d+\b/g;

// wrapCitations walks text nodes and wraps chunk ids (d.u.939 …) in
// <span class="cite" data-cite="…"> so the chat view can attach a tooltip and
// an open-the-document action. Code/links are left alone.
function wrapCitations(html: string): string {
  const tpl = document.createElement("template");
  tpl.innerHTML = html;
  const walker = document.createTreeWalker(tpl.content, NodeFilter.SHOW_TEXT);
  const targets: Text[] = [];
  for (let n = walker.nextNode(); n; n = walker.nextNode()) {
    const t = n as Text;
    if (t.parentElement?.closest("code, pre, a, .docref, .tmpref")) continue;
    if (CITE_RE.test(t.data)) targets.push(t);
    CITE_RE.lastIndex = 0;
  }
  for (const t of targets) {
    const frag = document.createDocumentFragment();
    let last = 0;
    for (const m of t.data.matchAll(CITE_RE)) {
      frag.append(t.data.slice(last, m.index));
      const span = document.createElement("span");
      span.className = "cite";
      span.dataset.cite = m[0];
      span.textContent = m[0];
      frag.append(span);
      last = (m.index ?? 0) + m[0].length;
    }
    frag.append(t.data.slice(last));
    t.replaceWith(frag);
  }
  return tpl.innerHTML;
}

// Bare scoped document ids the agent emits when referencing a whole document
// rather than one chunk (e.g. "saved as document p.18", "(p.18)"), distinct
// from the d.<scope>.<n> chunk citations above. Runs after wrapCitations, so
// a chunk citation's "u.939" is already inside a .cite span (skipped below)
// by the time this pass walks text nodes — it only catches genuinely bare refs.
const DOCREF_RE = /\b([us]|p\d*)\.(\d+)\b/g;

// wrapDocRefs mirrors wrapCitations for whole-document references: wraps each
// in <span class="docref" data-docref="…"> so the chat view can open it.
function wrapDocRefs(html: string): string {
  const tpl = document.createElement("template");
  tpl.innerHTML = html;
  const walker = document.createTreeWalker(tpl.content, NodeFilter.SHOW_TEXT);
  const targets: Text[] = [];
  for (let n = walker.nextNode(); n; n = walker.nextNode()) {
    const t = n as Text;
    if (t.parentElement?.closest("code, pre, a, .cite, .docref, .tmpref")) continue;
    if (DOCREF_RE.test(t.data)) targets.push(t);
    DOCREF_RE.lastIndex = 0;
  }
  for (const t of targets) {
    const frag = document.createDocumentFragment();
    let last = 0;
    for (const m of t.data.matchAll(DOCREF_RE)) {
      frag.append(t.data.slice(last, m.index));
      const span = document.createElement("span");
      span.className = "docref";
      span.dataset.docref = m[0];
      span.textContent = m[0];
      frag.append(span);
      last = (m.index ?? 0) + m[0].length;
    }
    frag.append(t.data.slice(last));
    t.replaceWith(frag);
  }
  return tpl.innerHTML;
}

// Sandbox files the agent hands to the user ("tmp://marked.pdf"): a click
// downloads them (see onTmpRefClick). Only tmp:// is served; a markdown link
// [label](tmp://x.pdf) would lose its href in the sanitizer, so it is rewritten
// to the same span first.
const TMPREF_RE = /tmp:\/\/[^\s<>"'`()[\]]*[^\s<>"'`()[\].,;:!?]/g;
const TMPLINK_RE = /\[([^\]]*)\]\((tmp:\/\/[^)\s]+)\)/g;

function esc(s: string): string {
  return s.replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;").replace(/"/g, "&quot;");
}

function wrapTmpRefs(html: string): string {
  const tpl = document.createElement("template");
  tpl.innerHTML = html;
  const walker = document.createTreeWalker(tpl.content, NodeFilter.SHOW_TEXT);
  const targets: Text[] = [];
  for (let n = walker.nextNode(); n; n = walker.nextNode()) {
    const t = n as Text;
    if (t.parentElement?.closest("code, pre, a, .cite, .docref, .tmpref")) continue;
    if (t.data.includes("tmp://")) targets.push(t);
  }
  for (const t of targets) {
    const frag = document.createDocumentFragment();
    let last = 0;
    for (const m of t.data.matchAll(TMPREF_RE)) {
      frag.append(t.data.slice(last, m.index));
      const span = document.createElement("span");
      span.className = "tmpref";
      span.dataset.tmpref = m[0];
      span.title = "Download";
      span.textContent = "⬇ " + m[0];
      frag.append(span);
      last = (m.index ?? 0) + m[0].length;
    }
    frag.append(t.data.slice(last));
    t.replaceWith(frag);
  }
  return tpl.innerHTML;
}

// A whole inline code span that is nothing but a reference (`u.16`, `p3.17`,
// `d.p.12`, `tmp://x.pdf`) is the model formatting a reference, not code:
// unwrapRefCode turns it back into text so the passes above link it. Code
// blocks and spans with anything else in them stay code.
const REF_ONLY_RE = new RegExp(`^(?:${CITE_RE.source}|${DOCREF_RE.source}|${TMPREF_RE.source})$`);

function unwrapRefCode(html: string): string {
  const tpl = document.createElement("template");
  tpl.innerHTML = html;
  for (const code of Array.from(tpl.content.querySelectorAll("code"))) {
    const ref = code.textContent?.trim() ?? "";
    if (!code.closest("pre, a") && REF_ONLY_RE.test(ref)) code.replaceWith(ref);
  }
  return tpl.innerHTML;
}

// Markdown links to a reference: [Report.pdf](u.16) opens the document,
// [result](tmp://x.csv) downloads the file. Their targets are not URLs (the
// sanitizer would drop or misroute them), so they become the same spans the
// bare references get, labelled with the link text.
const DOCLINK_RE = /\[([^\]\n]*)\]\(<?((?:[us]|p\d*)\.\d+)>?\)/g;

export function linkRefs(src: string): string {
  return src
    .replace(TMPLINK_RE, (_m, label: string, ref: string) =>
      `<span class="tmpref" data-tmpref="${esc(ref)}" title="Download">⬇ ${esc(label || ref)}</span>`)
    .replace(DOCLINK_RE, (_m, label: string, ref: string) =>
      `<span class="docref" data-docref="${esc(ref)}" title="Open ${esc(ref)}">${esc(label || ref)}</span>`);
}

// wrapCodeBlocks wraps each <pre> in a positioned container with a copy
// button so the chat view can offer copy-to-clipboard via its existing
// delegated click handler (closest(".codecopy")). Runs after sanitization —
// the injected markup is ours, not the model's.
function wrapCodeBlocks(html: string): string {
  const tpl = document.createElement("template");
  tpl.innerHTML = html;
  for (const pre of Array.from(tpl.content.querySelectorAll("pre"))) {
    const wrap = document.createElement("div");
    wrap.className = "codewrap";
    const btn = document.createElement("button");
    btn.type = "button";
    btn.className = "codecopy";
    btn.title = "Copy code";
    btn.textContent = "⧉";
    pre.replaceWith(wrap);
    wrap.append(btn, pre);
  }
  return tpl.innerHTML;
}

// Render assistant markdown to sanitized HTML. Links open in a new tab.
export function renderMarkdown(src: string): string {
  const html = marked.parse(linkRefs(src ?? ""), { async: false }) as string;
  const clean = DOMPurify.sanitize(html, { ADD_ATTR: ["target", "rel", "data-tmpref", "data-docref"] });
  return wrapCodeBlocks(wrapTmpRefs(wrapDocRefs(wrapCitations(unwrapRefCode(clean)))));
}
