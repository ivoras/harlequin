package memory

import (
	"strconv"
	"strings"
)

// Composite-id scopes. A memory's public id encodes which database file holds
// it: "mu.<localid>" for a per-user database, "ms.<localid>" for the shared
// database, "mp.<localid>" for a project's. The "m" keeps memory ids apart from
// document ids (u.N/s.N/p.N), which clients turn into document links; the old
// unprefixed form is still accepted on input. Conflict-row ids reuse the same
// scheme to encode which database holds the conflict record.
const (
	scopeUser    = "user"
	scopeShared  = "shared"
	scopeProject = "project"
)

// Public scope labels surfaced in search results (the user-facing names).
const (
	PublicPersonal = "personal"
	PublicShared   = "shared"
	PublicProject  = "project"
)

// PublicScope maps an internal scope (user/shared/project) to its user-facing
// label (personal/shared/project). Unknown scopes map to "".
func PublicScope(scope string) string {
	switch scope {
	case scopeUser:
		return PublicPersonal
	case scopeShared:
		return PublicShared
	case scopeProject:
		return PublicProject
	}
	return ""
}

// encodeID builds a composite id from a scope and a local rowid. A qualified
// project scope ("project:<id>", from an all-projects search) yields p<id>.N
// so hits from different projects stay distinguishable; the session's own
// project keeps plain mp.N.
func encodeID(scope string, local int64) string {
	prefix := "mu"
	if id, ok := strings.CutPrefix(scope, scopeProject+":"); ok {
		prefix = "mp" + id
	} else {
		switch scope {
		case scopeShared:
			prefix = "ms"
		case scopeProject:
			prefix = "mp"
		}
	}
	return prefix + "." + strconv.FormatInt(local, 10)
}

// publicScopeOf returns the user-facing scope label for a composite id,
// including qualified project ids (mp<id>.N). decodeID stays strict — u/s/p
// only — so mutation paths (memory_change/memory_delete) cannot silently
// resolve a foreign-project id against the wrong database.
func publicScopeOf(id string) string {
	if sc, _, ok := decodeID(id); ok {
		return PublicScope(sc)
	}
	if prefix, _, found := strings.Cut(strings.TrimPrefix(id, "m"), "."); found && len(prefix) > 1 && prefix[0] == 'p' {
		if _, err := strconv.ParseInt(prefix[1:], 10, 64); err == nil {
			return PublicProject
		}
	}
	return ""
}

// decodeID splits a composite id (mu.N, or the older u.N) back into its scope
// and local rowid.
func decodeID(id string) (scope string, local int64, ok bool) {
	prefix, num, found := strings.Cut(strings.TrimPrefix(id, "m"), ".")
	if !found {
		return "", 0, false
	}
	n, err := strconv.ParseInt(num, 10, 64)
	if err != nil {
		return "", 0, false
	}
	switch prefix {
	case "u":
		return scopeUser, n, true
	case "s":
		return scopeShared, n, true
	case "p":
		return scopeProject, n, true
	default:
		return "", 0, false
	}
}

// CanonicalID rewrites an id in the older unprefixed form (u.N) to the current
// one (mu.N), so ids stored as text (memory_conflicts) compare equal.
func CanonicalID(id string) string {
	if scope, local, ok := decodeID(id); ok {
		return encodeID(scope, local)
	}
	return id
}

// IsProjectID reports whether id names a memory in the session's project
// (mp.N, or the older p.N).
func IsProjectID(id string) bool {
	scope, _, ok := decodeID(id)
	return ok && scope == scopeProject
}
