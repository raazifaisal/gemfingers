package config

import (
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"

	"gemfingers/internal/pathid"
)

// WorkspaceData is where the server keeps its own data about one workspace:
// <Dir>/<kind>/<id>. The id comes from the exact Canonical path, so two
// different folders never share data, also on a case-sensitive disk.
func WorkspaceData(kind, workspace string) string {
	sum := sha256.Sum256([]byte(pathid.Canonical(workspace)))
	return filepath.Join(Dir(), kind, hex.EncodeToString(sum[:12]))
}
