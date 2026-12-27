package checkpoint

import (
	"errors"
	"iter"
	"maps"
	"slices"
)

// ErrOff is the answer when the owner started the server without checkpoints.
var ErrOff = errors.New("checkpoints are off")

// Files is what the workspace held at one moment, without the content. It is a
// view of a map that nothing changes any more, so it costs nothing to keep.
type Files struct{ m map[string]entry }

// Known is false for the zero value: nobody has looked yet.
func (f Files) Known() bool { return f.m != nil }

// get finds a file of the project. The secret files that the project ignores are
// in a checkpoint only so that they can come back, and they are left out here: a
// new password in .env makes no test result old.
func (f Files) get(name string) (entry, bool) {
	e, ok := f.m[name]
	return e, ok && !e.extra
}

// Has reports whether the workspace held this file.
func (f Files) Has(name string) bool {
	_, ok := f.get(name)
	return ok
}

// Stamp names the content and the kind of a file. It is empty without the file.
func (f Files) Stamp(name string) string {
	e, ok := f.get(name)
	if !ok {
		return ""
	}
	return e.mode + " " + e.id
}

// Names lists the files in no order.
func (f Files) Names() iter.Seq[string] {
	return func(yield func(string) bool) {
		for name, e := range f.m {
			if !e.extra && !yield(name) {
				return
			}
		}
	}
}

// Changed names the files that are different from an older moment, new, or gone.
// A file that was written again with the same content is not in it.
func (f Files) Changed(old Files) []string {
	var out []string
	for name := range f.Names() {
		e := f.m[name]
		if before, ok := old.get(name); !ok || before.id != e.id || before.mode != e.mode {
			out = append(out, name)
		}
	}
	for name := range old.Names() {
		if _, ok := f.get(name); !ok {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// Touched names the files that were written, replaced, or removed since an older
// moment, also those that hold the same content again. New files are not in it.
func (f Files) Touched(old Files) []string {
	var out []string
	for name := range old.Names() {
		if e, ok := f.get(name); !ok || e.stat != old.m[name].stat {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// State is what the newest checkpoint of this process holds. Right after Save
// that is what the workspace holds, also the newest version of a file that grows all
// the time. It does not look at the disk.
func (s *Store) State() Files {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.off {
		return Files{}
	}
	if len(s.state.waiting) == 0 {
		return Files{s.state.files}
	}
	files := maps.Clone(s.state.files)
	maps.Copy(files, s.state.waiting)
	return Files{files}
}

// Now looks at the workspace and stores nothing. It reads only the files that
// changed since the newest checkpoint and since the last call.
func (s *Store) Now() (Files, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.off {
		return Files{}, ErrOff
	}
	var files map[string]entry
	err := s.locked(func() error {
		root, err := s.openRoot()
		if err != nil {
			return err
		}
		defer root.Close()
		now, err := s.look(root, view{})
		if err != nil {
			return err
		}
		for name, e := range now.files {
			old, known := s.state.files[name]
			if !known || old.stat != e.stat {
				old, known = s.seen[name]
			}
			if known && old.stat == e.stat {
				e.id = old.id
				now.files[name] = e
				continue
			}
			data, err := content(root, name, e)
			if err != nil { // Like Save, or the file would count as new for ever.
				delete(now.files, name)
				continue
			}
			e.id = blobID(data)
			now.files[name] = e
		}
		files = now.files
		return nil
	})
	if err != nil {
		return Files{}, err
	}
	s.seen = files
	return Files{files}, nil
}
