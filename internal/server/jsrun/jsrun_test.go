package jsrun

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/ivoras/harlequin/internal/server/sandboxfs"
)

type fakeFetcher struct {
	body      string
	raw       []byte // when set, returned as-is (shared, like the real fetcher's cache)
	truncated bool
}

func (f fakeFetcher) FetchRaw(_ context.Context, url string) (FetchResult, error) {
	if f.raw != nil {
		return FetchResult{Status: 200, Body: f.raw, Truncated: f.truncated, FinalURL: url, ContentType: "image/tiff"}, nil
	}
	return FetchResult{Status: 200, Body: []byte(f.body), FinalURL: url, ContentType: "text/html"}, nil
}

const pageHTML = `<html><body><ul class="calls">
<li class="call"><a href="/c/1">Solar subsidy</a></li>
<li class="call"><a href="/c/2">EV grant</a></li>
</ul></body></html>`

// The discovery→parser workflow in miniature: fetch a page and extract data with
// a CSS selector, no LLM involved.
func TestFetchAndDom(t *testing.T) {
	r := New(Options{Fetcher: fakeFetcher{body: pageHTML}})
	code := `
var resp = fetch("https://example.test/");
var h = dom.parse(resp.body);
var rows = dom.query(h, "li.call > a");
println(rows.length);
println(rows[0].text);
println(rows[1].attrs.href);
`
	res, err := r.Run(code, RunContext{})
	if err != nil {
		t.Fatalf("Run: %v\noutput: %s", err, res.Output)
	}
	want := "2\nSolar subsidy\n/c/2\n"
	if res.Output != want {
		t.Fatalf("output = %q, want %q", res.Output, want)
	}
}

// fetch().bytes carries the body unmangled (body is a string, which can't),
// writing into it must not reach the fetcher's (cached, shared) slice, and a
// truncated body is reported: truncated is set and .bytes throws.
func TestFetchBytesToFile(t *testing.T) {
	raw := []byte{'I', 'I', 42, 0, 0xff, 0x80}
	tmp := sandboxfs.New(t.TempDir(), sandboxfs.Options{})
	code := `
var r = fetch("https://example.test/x.tif");
println(r.truncated, JSON.stringify(r).indexOf("bytes") < 0);
var b = r.bytes;
tmp.write("x.tif", b);
b[0] = 0;
`
	res, err := New(Options{Fetcher: fakeFetcher{raw: raw}}).Run(code, RunContext{Tmp: tmp})
	if err != nil || res.Output != "false true\n" {
		t.Fatalf("Run: %v\noutput: %q", err, res.Output)
	}
	if got, err := tmp.Read("x.tif"); err != nil || string(got) != "II*\x00\xff\x80" {
		t.Fatalf("x.tif on disk = %q, %v", got, err)
	}
	if raw[0] != 'I' {
		t.Fatalf("script wrote through to the fetcher's slice: %q", raw)
	}

	res, err = New(Options{Fetcher: fakeFetcher{raw: raw, truncated: true}}).Run(code, RunContext{Tmp: tmp})
	if err == nil || !strings.Contains(err.Error(), "FetchError") || res.Output != "true true\n" {
		t.Fatalf("truncated: err %v, output %q; want a FetchError after \"true true\"", err, res.Output)
	}
}

func TestDomGrep(t *testing.T) {
	r := New(Options{})
	code := `
var h = dom.parse(html);
var hits = dom.grep(h, "EV grant");
println(hits.length);
println(hits[0].path);
`
	res, err := r.Run(code, RunContext{Globals: map[string]any{"html": pageHTML}})
	if err != nil {
		t.Fatalf("Run: %v\noutput: %s", err, res.Output)
	}
	lines := strings.Split(strings.TrimRight(res.Output, "\n"), "\n")
	if lines[0] != "1" {
		t.Fatalf("grep count = %q, want 1 (output %q)", lines[0], res.Output)
	}
	if !strings.Contains(lines[1], "nth-of-type") && !strings.Contains(lines[1], "#") {
		t.Fatalf("grep path looks wrong: %q", lines[1])
	}
}

func TestTmpStorageRoundTrip(t *testing.T) {
	store := sandboxfs.New(t.TempDir(), sandboxfs.Options{})
	tmp := sandboxfs.New(t.TempDir(), sandboxfs.Options{})
	code := `
storage.write("fzoeu/recipe.json", "{\"last\":\"abc\"}");
tmp.write("scratch.txt", "hi");
println(storage.read("fzoeu/recipe.json"));
println(storage.exists("fzoeu/recipe.json"));
println(tmp.read("scratch.txt"));
var raw = new Uint8Array([0, 255, 128, 10, 0xc3]);
tmp.write("raw.bin", raw);
tmp.writeBytes("view.bin", raw.subarray(1, 3));
tmp.write("buf.bin", raw.buffer);
var back = tmp.readBytes("raw.bin");
println(back instanceof Uint8Array, Array.prototype.join.call(back, ","));
`
	r := New(Options{})
	out, runErr := r.Run(code, RunContext{Storage: store, Tmp: tmp})
	if runErr != nil {
		t.Fatalf("Run: %v\noutput: %s", runErr, out.Output)
	}
	want := "{\"last\":\"abc\"}\ntrue\nhi\ntrue 0,255,128,10,195\n"
	if out.Output != want {
		t.Fatalf("output = %q, want %q", out.Output, want)
	}
	for name, want := range map[string]string{"raw.bin": "\x00\xff\x80\n\xc3", "view.bin": "\xff\x80", "buf.bin": "\x00\xff\x80\n\xc3"} {
		if b, err := tmp.Read(name); err != nil || string(b) != want {
			t.Errorf("%s on disk = %q, %v; want %q", name, b, err, want)
		}
	}
}

func TestStorageNotAvailableErrors(t *testing.T) {
	r := New(Options{})
	_, err := r.Run(`storage.write("x", "y");`, RunContext{})
	if err == nil {
		t.Fatal("expected error writing to unconfigured storage")
	}
}

func TestIncludeDefinesGlobals(t *testing.T) {
	r := New(Options{})
	lib := `function add(a, b){ return a + b; }`
	rc := RunContext{Resolve: func(uri string) (string, error) {
		if uri == "skill://web-monitor/lib/extract.js" {
			return lib, nil
		}
		return "", fmt.Errorf("unknown uri %q", uri)
	}}
	code := `
include("skill://web-monitor/lib/extract.js");
println(add(2, 3));
println(load("skill://web-monitor/lib/extract.js").length > 0);
`
	res, err := r.Run(code, rc)
	if err != nil {
		t.Fatalf("Run: %v\noutput: %s", err, res.Output)
	}
	if res.Output != "5\ntrue\n" {
		t.Fatalf("output = %q", res.Output)
	}
}

func TestConsoleLog(t *testing.T) {
	r := New(Options{})
	code := `
console.log("hello", 42);
console.error("oops");
console.warn("careful");
console.log({a: 1, b: [2, 3]});
console.log(null, undefined, true);
`
	res, err := r.Run(code, RunContext{})
	if err != nil {
		t.Fatalf("Run: %v\noutput: %s", err, res.Output)
	}
	want := "hello 42\noops\ncareful\n{\"a\":1,\"b\":[2,3]}\nnull undefined true\n"
	if res.Output != want {
		t.Fatalf("output = %q\nwant     = %q", res.Output, want)
	}
}
