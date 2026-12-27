//go:build !darwin

package pathid

import "path/filepath"

func trueSpelling(dir string) string     { return filepath.Clean(dir) }
func stripDataVolume(path string) string { return path }
