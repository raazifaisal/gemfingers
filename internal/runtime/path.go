package runtime

import "gemfingers/internal/pathid"

// Canonical resolves a path to the one spelling this server compares. See pathid.
func Canonical(path string) string { return pathid.Canonical(path) }

// SamePath reports whether two Canonical paths are equal.
func SamePath(a, b string) bool { return pathid.Same(a, b) }

// Within reports whether a Canonical path is strictly inside parent.
func Within(path, parent string) bool { return pathid.Within(path, parent) }

// pathKey is the name under which locks and claims store a path. Two spellings
// of one file share a key.
func pathKey(p string) string { return pathid.Key(p) }
