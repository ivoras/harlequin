import { test } from "node:test";
import assert from "node:assert/strict";
import { linkRefs } from "../src/lib/markdown";

const doc = (ref: string, label: string) => `<span class="docref" data-docref="${ref}" title="Open ${ref}">${label}</span>`;

test("linkRefs: Markdown links to documents in every store open the document", () => {
  for (const [src, want] of [
    ["[Report.pdf](u.16)", doc("u.16", "Report.pdf")], // personal
    ["[Policy](s.3)", doc("s.3", "Policy")], // shared
    ["[Contract](p.18)", doc("p.18", "Contract")], // the session's project
    ["[Offer](p3.17)", doc("p3.17", "Offer")], // a named project
    ["[](u.2)", doc("u.2", "u.2")], // no label: the ref
    ["[A <b>&](<u.4>)", doc("u.4", "A &lt;b&gt;&amp;")], // label escaped, <> target
  ]) {
    assert.equal(linkRefs(src), want, src);
  }
});

test("linkRefs: tmp:// links download; real URLs and non-refs are left alone", () => {
  assert.equal(linkRefs("[csv](tmp://r.csv)"), `<span class="tmpref" data-tmpref="tmp://r.csv" title="Download">⬇ csv</span>`);
  for (const src of ["[site](https://x.org/u.16)", "[x](u.16.pdf)", "[x](q.16)", "see u.16"]) {
    assert.equal(linkRefs(src), src, src);
  }
});
