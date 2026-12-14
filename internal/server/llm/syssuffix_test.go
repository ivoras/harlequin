package llm

import "testing"

func TestWithSystemSuffix(t *testing.T) {
	r := &RoutingProvider{}
	in := []Message{{Role: RoleSystem, Content: "base"}, {Role: RoleUser, Content: "hi"}}
	if got := r.withSystemSuffix(in); len(got) != 2 || got[0].Content != "base" {
		t.Fatalf("empty suffix must pass through, got %+v", got)
	}
	r.SetSystemSuffix("  org rules \n")
	got := r.withSystemSuffix(in)
	if got[0].Content != "base\n\norg rules" || in[0].Content != "base" {
		t.Fatalf("suffix not appended to system message (or input mutated): %+v / %+v", got, in)
	}
	got = r.withSystemSuffix([]Message{{Role: RoleUser, Content: "hi"}})
	if len(got) != 2 || got[0].Role != RoleSystem || got[0].Content != "org rules" {
		t.Fatalf("no system message: want one prepended, got %+v", got)
	}
}
