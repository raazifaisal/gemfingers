package config

import (
	"path/filepath"
	"slices"
	"strings"

	"gemfingers/internal/pathid"
)

// withProject is the list with this folder. It compares only the text, because every
// program reads the settings often, and a disk can be slow. See KnownProject.
func withProject(list []string, folder string) []string {
	if folder == "" || slices.Contains(list, folder) {
		return slices.Clone(list)
	}
	return append(slices.Clone(list), folder)
}

// KnownProject is the entry of the list for this folder. It also finds a folder that
// is there under another spelling, or through a link.
func KnownProject(list []string, folder string) (entry string, ok bool) {
	if slices.Contains(list, folder) {
		return folder, true
	}
	real := pathid.Canonical(folder)
	i := slices.IndexFunc(list, func(one string) bool { return pathid.Same(pathid.Canonical(one), real) })
	if i < 0 {
		return "", false
	}
	return list[i], true
}

// ProjectNames gives each folder a short name: its own, with as many of the folders
// above it as it needs to be the only one.
func ProjectNames(folders []string) []string {
	names := make([]string, len(folders))
	parts := make([][]string, len(folders))
	for i, folder := range folders {
		parts[i] = strings.FieldsFunc(filepath.ToSlash(folder), func(r rune) bool { return r == '/' })
	}
	last := func(i, n int) string { return strings.Join(parts[i][max(0, len(parts[i])-n):], "/") }
	for i := range folders {
		n := 1
		for ; n < len(parts[i]); n++ {
			same := func(j int) bool { return j != i && strings.EqualFold(last(j, n), last(i, n)) }
			if !slices.ContainsFunc(indexes(folders), same) {
				break
			}
		}
		names[i] = last(i, n)
	}
	return names
}

func indexes(list []string) []int {
	out := make([]int, len(list))
	for i := range list {
		out[i] = i
	}
	return out
}

// ProjectNamed is the folder with this name from ProjectNames.
func ProjectNamed(folders []string, name string) (folder string, ok bool) {
	name = strings.TrimSpace(name)
	names := ProjectNames(folders)
	i := slices.Index(names, name)
	if i < 0 {
		i = slices.IndexFunc(names, func(one string) bool { return strings.EqualFold(one, name) })
	}
	if i < 0 || name == "" {
		return "", false
	}
	return folders[i], true
}
