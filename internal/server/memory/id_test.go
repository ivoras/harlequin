package memory

import (
	"testing"

	_ "github.com/mattn/go-sqlite3" // links the sqlite symbols sqlite-vec needs
)

// Memory ids carry an "m" prefix so clients never take them for document ids;
// the older unprefixed form still resolves to the same memory.
func TestMemoryIDs(t *testing.T) {
	for _, tc := range []struct {
		id, canonical, public string
		project               bool
	}{
		{"mu.12", "mu.12", PublicPersonal, false},
		{"u.12", "mu.12", PublicPersonal, false},
		{"ms.4", "ms.4", PublicShared, false},
		{"s.4", "ms.4", PublicShared, false},
		{"mp.3", "mp.3", PublicProject, true},
		{"p.3", "mp.3", PublicProject, true},
		{"mp7.3", "mp7.3", PublicProject, false}, // another project: read-only, not "this project"
		{"d.u.3", "d.u.3", "", false},
		{"x.3", "x.3", "", false},
	} {
		if got := CanonicalID(tc.id); got != tc.canonical {
			t.Errorf("CanonicalID(%q) = %q, want %q", tc.id, got, tc.canonical)
		}
		if got := publicScopeOf(tc.id); got != tc.public {
			t.Errorf("publicScopeOf(%q) = %q, want %q", tc.id, got, tc.public)
		}
		if got := IsProjectID(tc.id); got != tc.project {
			t.Errorf("IsProjectID(%q) = %v, want %v", tc.id, got, tc.project)
		}
	}
	if got := encodeID(scopeProject+":7", 3); got != "mp7.3" {
		t.Errorf("qualified project id = %q, want mp7.3", got)
	}
	if got := docRefFor("mp7.3", 12); got != "p7.12" {
		t.Errorf("docRefFor = %q, want the document id p7.12", got)
	}
}
