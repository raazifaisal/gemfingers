package checkpoint

import (
	"io/fs"
	"maps"
	"path"
	"slices"
)

const maxNamedRights = 1000

// rights says who may read and write the files of a checkpoint. Most projects
// use one value for files and one for folders, so only the others are named.
type rights struct {
	File   fs.FileMode            `json:"file"`
	Folder fs.FileMode            `json:"folder"`
	Other  map[string]fs.FileMode `json:"other,omitempty"` // The name of a folder ends with "/".
}

// rightsOf also returns the folders that hold no saved file. Without rights
// there are too many exceptions to list.
func rightsOf(files map[string]entry, dirs map[string]fs.FileMode) (*rights, []string) {
	fileCount, dirCount := map[fs.FileMode]int{}, map[fs.FileMode]int{}
	for _, e := range files {
		if e.mode != modeLink {
			fileCount[e.rights&^0o111]++
		}
	}
	for _, perm := range dirs {
		dirCount[perm]++
	}
	r := &rights{File: mostCommon(fileCount, 0o644), Folder: mostCommon(dirCount, 0o755), Other: map[string]fs.FileMode{}}
	for name, e := range files {
		if e.mode != modeLink && e.rights != r.usual(e.mode) {
			r.Other[name] = e.rights
		}
	}
	var empty []string
	parents := folders(files)
	for name, perm := range dirs {
		if perm != r.Folder {
			r.Other[name+"/"] = perm
		}
		if !parents[name] {
			empty = append(empty, name)
		}
	}
	if len(r.Other)+len(empty) > maxNamedRights {
		return nil, nil
	}
	slices.Sort(empty)
	return r, empty
}

func mostCommon(count map[fs.FileMode]int, best fs.FileMode) fs.FileMode {
	for _, perm := range slices.Sorted(maps.Keys(count)) {
		if count[perm] > count[best] {
			best = perm
		}
	}
	return best
}

// usual is the value of a file that Other does not name.
func (r *rights) usual(mode string) fs.FileMode {
	if mode == modeRun {
		return r.File | r.File&0o444>>2
	}
	return r.File
}

// apply sets the rights of the files and returns those of all folders. It
// returns nil when the checkpoint does not know them.
func (a about) apply(files map[string]entry) map[string]fs.FileMode {
	if a.Rights == nil {
		return nil
	}
	for name, e := range files {
		if e.mode == modeLink {
			continue
		}
		if perm, ok := a.Rights.Other[name]; ok {
			e.rights = perm
		} else {
			e.rights = a.Rights.usual(e.mode)
		}
		files[name] = e
	}
	dirs := map[string]fs.FileMode{}
	add := func(name string) {
		if perm, ok := a.Rights.Other[name+"/"]; ok {
			dirs[name] = perm
		} else {
			dirs[name] = a.Rights.Folder
		}
	}
	for name := range folders(files) {
		add(name)
	}
	for _, name := range a.Empty {
		add(name)
	}
	return dirs
}

// folders returns every folder that holds a saved file.
func folders(files map[string]entry) map[string]bool {
	all := map[string]bool{}
	for name := range files {
		for dir := path.Dir(name); dir != "." && !all[dir]; dir = path.Dir(dir) {
			all[dir] = true
		}
	}
	return all
}
