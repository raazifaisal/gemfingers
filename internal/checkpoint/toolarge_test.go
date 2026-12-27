package checkpoint

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func setLimits(t *testing.T, entries int, bytes int64) {
	t.Helper()
	oldEntries, oldBytes := maxEntries, maxAllBytes
	maxEntries, maxAllBytes = entries, bytes
	t.Cleanup(func() { maxEntries, maxAllBytes = oldEntries, oldBytes })
}

func refused(t *testing.T, s *Store) *TooLarge {
	t.Helper()
	err := s.Save("x")
	var limit *TooLarge
	if !errors.As(err, &limit) {
		t.Fatalf("err %v", err)
	}
	return limit
}

// addLines does what the message asks for.
func addLines(t *testing.T, s *Store, ws string, limit *TooLarge) {
	t.Helper()
	more := strings.Join(limit.Lines, "\n") + "\n"
	old := ""
	if raw, err := os.ReadFile(filepath.Join(ws, ".gitignore")); err == nil {
		old = string(raw)
	}
	note, err := s.SaveRules("write_file: .gitignore", limit, func(old string) string { return old + more })
	if err != nil || !strings.Contains(note, limit.Lines[0]) || !strings.Contains(note, "Tell the owner") {
		t.Fatalf("note %q, err %v", note, err)
	}
	put(t, ws, ".gitignore", old+more)
}

func TestTheMessageNamesLinesThatSolveIt(t *testing.T) {
	big := strings.Repeat("x", 600)
	for name, c := range map[string]struct {
		before, after []string // Files; a name with "big" gets 600 bytes. Those of before are saved first.
		script        string
		want          []string
	}{
		"a data folder":                {after: []string{"data/big1", "data/big2", "src/a.go"}, want: []string{"/data/"}},
		"the parts of a data folder":   {after: []string{"data/a/big1", "data/b/big2", "a.go"}, want: []string{"/data/"}},
		"many small parts":             {after: []string{"d/1/big", "d/2/big", "d/3/big", "d/4/big", "d/5/big", "d/6/big", "d/a"}, want: []string{"/d/"}},
		"code next to it stays":        {after: []string{"src/a.go", "src/b/c.go", "src/assets/big1", "src/assets/big2"}, want: []string{"/src/assets/"}},
		"code next to two of them":     {after: []string{"src/a.go", "src/video/big1", "src/sound/big2"}, want: []string{"/src/sound/"}},
		"two folders":                  {after: []string{"m/big1", "m/big2", "n/big1", "n/big2"}, want: []string{"/m/", "/n/"}},
		"no more than needed":          {after: []string{"m/big1", "m/big2", "n/a"}, want: []string{"/m/"}},
		"signs of a pattern":           {after: []string{"a [1]*?/big1", "a [1]*?/big2"}, want: []string{`/a \[1]\*\?/`}},
		"a name with a line break":     {after: []string{"a\n*/big1", "a\n*/big2"}},
		"files of a checkpoint":        {before: []string{"out/a"}, after: []string{"out/big1", "out/big2"}},
		"new below files of one":       {before: []string{"out/a"}, after: []string{"out/new/big1", "out/new/big2"}, want: []string{"/out/new/"}},
		"files of Git":                 {after: []string{"src/a.go", "src/big1", "src/big2"}, script: "git init -q . && git add src/a.go"},
		"next to files of Git":         {after: []string{"src/a.go", "data/big1", "data/big2"}, script: "git init -q . && git add src/a.go", want: []string{"/data/"}},
		"a repository of its own":      {after: []string{"other/src/a.go", "other/src/big1", "other/src/big2"}, script: "git init -q other && git -C other add src/a.go"},
		"next to such a repository":    {after: []string{"other/src/a.go", "data/big1", "data/big2"}, script: "git init -q other", want: []string{"/data/"}},
		"a submodule":                  {after: []string{"lib/src/big1", "lib/src/big2"}, script: "git init -q . && git update-index --add --cacheinfo 160000,1111111111111111111111111111111111111111,lib"},
		"the index is somewhere else":  {after: []string{"data/big1", "data/big2"}, script: "echo 'gitdir: /x' > .git"},
		"the index cannot be read":     {after: []string{"data/big1", "data/big2"}, script: "git init -q . && echo x > .git/index"},
		"large files without a folder": {after: []string{"big1", "big2"}},
	} {
		t.Run(name, func(t *testing.T) {
			s, ws := newStore(t)
			fill := func(names []string) {
				for _, name := range names {
					content := "small"
					if strings.Contains(name, "big") {
						content = big + name
					}
					put(t, ws, name, content)
				}
			}
			fill(c.before)
			if c.before != nil {
				save(t, s, "before")
			}
			fill(c.after)
			if c.script != "" {
				shell(t, ws, c.script)
			}
			setLimits(t, 1000, 1000)
			limit := refused(t, s)
			if !slices.Equal(limit.Lines, c.want) {
				t.Fatalf("lines %q, want %q\n%s", limit.Lines, c.want, limit)
			}
			if len(c.want) == 0 {
				if !strings.Contains(limit.Error(), "Only the owner can help") {
					t.Fatal(limit)
				}
				return
			}
			for range 5 { // More lines can follow when the first ones are not enough.
				addLines(t, s, ws, limit)
				err := s.Save("after")
				if err == nil {
					return
				}
				if !errors.As(err, &limit) || len(limit.Lines) == 0 {
					t.Fatal(err)
				}
			}
			t.Fatal("still too large")
		})
	}
}

func TestTooManyFilesNameTheirFolder(t *testing.T) {
	s, ws := newStore(t)
	setLimits(t, 40, 1000)
	for i := range 50 {
		put(t, ws, "src/out/"+strconv.Itoa(i), "")
	}
	put(t, ws, "src/a.go", "code")
	limit := refused(t, s)
	if !slices.Equal(limit.Lines, []string{"/src/out/"}) || !strings.Contains(limit.Error(), "more than 40 files") {
		t.Fatalf("%q %v", limit.Lines, limit)
	}
	addLines(t, s, ws, limit)
	save(t, s, "after")
	if _, ok := s.state.files["src/a.go"]; !ok {
		t.Fatal("the code is not saved")
	}
}

// When the files are next to saved ones, no line is offered, and the message
// sends the owner to .gitignore. So the line of the owner must work there too.
func TestTheLineOfTheOwnerSolvesTooManyFiles(t *testing.T) {
	for _, dir := range []string{"out/", ""} {
		s, ws := newStore(t)
		put(t, ws, dir+"a.go", "code")
		save(t, s, "before")
		setLimits(t, 40, 1<<20)
		for i := range 60 {
			put(t, ws, dir+strconv.Itoa(i)+".png", "")
		}
		if limit := refused(t, s); len(limit.Lines) != 0 || !strings.Contains(limit.Error(), "Only the owner can help: with a line in .gitignore") {
			t.Fatalf("%q %v", limit.Lines, limit)
		}
		put(t, ws, ".gitignore", "*.png\n")
		put(t, ws, dir+"a.go", "more")
		save(t, s, "after")
		if _, png := s.state.files[dir+"1.png"]; png || s.state.files[dir+"a.go"].id != blobID([]byte("more")) {
			t.Fatalf("%q: %d files are saved", dir, len(s.state.files))
		}
		for i := range 60 * listFactor {
			put(t, ws, dir+strconv.Itoa(i)+".png", "")
		}
		refused(t, s) // There is still an end.
	}
}

func TestOnlyTheNamedLinesCanBeAdded(t *testing.T) {
	allowed := []string{"/data/", "/out/"}
	for _, c := range []struct {
		old, next string
		want      []string
	}{
		{"", "/data/", []string{"/data/"}},
		{"", "/data/\n", []string{"/data/"}},
		{"a\n", "a\n/data/\n/out/\n", []string{"/data/", "/out/"}},
		{"a\n", "a\n\n/out/", []string{"/out/"}},
		{"a", "a\n/data/\n", []string{"/data/"}},
		{"a\r\n", "a\r\n/data/\r\n", []string{"/data/"}},
		{"a", "a\r\n/data/", []string{"/data/"}},
		{"", "*\n", nil},
		{"", "/data/\n*\n", nil},
		{"", "/data/*\n", nil},
		{"", "data/\n", nil},
		{"", "/src/\n", nil},
		{"", " /data/\n", nil},
		{"a", "a/data/\n", nil},
		{"/x", "/x/data/", nil},
		{"a\n", "/data/\n", nil},          // A line is gone.
		{"a\nb\n", "a\n/data/\nb\n", nil}, // Not at the end.
		{"a\n", "a\n", nil},
		{"a\n", "a\n\n", nil},
	} {
		if got := newLines(c.old, c.next, allowed); !slices.Equal(got, c.want) {
			t.Errorf("%q to %q: %q, want %q", c.old, c.next, got, c.want)
		}
	}
}

// The step can be undone alone, and that touches no other file.
func TestTheRulesOfATooLargeWorkspaceComeBack(t *testing.T) {
	for _, old := range []string{"", "*.log\n"} {
		s, ws := newStore(t)
		put(t, ws, "a.go", "one")
		if old != "" {
			put(t, ws, ".gitignore", old)
		}
		save(t, s, "before")
		put(t, ws, "a.go", "two")
		put(t, ws, "data/big", strings.Repeat("x", 600))
		setLimits(t, 1000, 500)
		addLines(t, s, ws, refused(t, s))
		step := s.state.id

		check := func(when string) {
			t.Helper()
			result := restore(t, s, Options{ID: step, DeleteNew: true})
			want := old
			if old == "" {
				want = "<missing>"
			}
			if got := text(t, ws, ".gitignore"); got != want || len(result.Restored)+len(result.Deleted) != 1 {
				t.Fatalf("%s: .gitignore holds %q, want %q: %+v", when, got, want, result)
			}
			if text(t, ws, "a.go") != "two" || !strings.HasPrefix(text(t, ws, "data/big"), "xxx") {
				t.Fatalf("%s: another file changed", when)
			}
		}
		saved := save(t, s, "possible again")
		check("solved")
		// The workspace is too large again, and the step back can be undone too.
		refused(t, s)
		restore(t, s, Options{ID: saved, Paths: []string{".gitignore"}})
		if got := text(t, ws, ".gitignore"); got != old+"/data/\n" {
			t.Fatalf("the undo of the undo gave %q", got)
		}
		put(t, ws, ".gitignore", old+"# nothing\n")
		refused(t, s)
		check("still too large")

		if _, err := s.Restore(Options{ID: step, Paths: []string{"a.go"}}); err == nil || !strings.Contains(err.Error(), "holds only .gitignore") {
			t.Fatalf("err %v", err)
		}
		if diff, err := s.Diff(step, nil); err != nil || !strings.Contains(diff, "No difference in the files") || strings.Contains(diff, "Nothing is known") {
			t.Fatalf("diff %q, err %v", diff, err)
		}
		list, _, err := s.List()
		if err != nil || !strings.Contains(Overview(ws, list, nil, 20), "only .gitignore, because the workspace was too large") {
			t.Fatalf("err %v\n%s", err, Overview(ws, list, nil, 20))
		}
	}
}

// Files of the last full checkpoint stay known, also for the next program.
func TestARulesCheckpointHidesNoSavedFile(t *testing.T) {
	s, ws := newStore(t)
	put(t, ws, "notes/a", "one")
	save(t, s, "before")
	put(t, ws, "data/big", strings.Repeat("x", 600))
	setLimits(t, 1000, 500)
	addLines(t, s, ws, refused(t, s))
	put(t, ws, ".gitignore", "/data/\nnotes/\n")
	put(t, ws, "notes/a", "two")
	s = reopen(ws)
	id := save(t, s, "next program")
	put(t, ws, "notes/a", "three")
	restore(t, s, Options{ID: id})
	if got := text(t, ws, "notes/a"); got != "two" {
		t.Fatalf("notes/a holds %q", got)
	}
}

func TestALinkIsNotTheRulesFile(t *testing.T) {
	s, ws := newStore(t)
	put(t, ws, "a.go", "code\n")
	put(t, ws, "data/big", strings.Repeat("x", 600))
	if err := os.Symlink("a.go", filepath.Join(ws, ".gitignore")); err != nil {
		t.Skip(err)
	}
	setLimits(t, 1000, 500)
	limit := refused(t, s)
	if _, err := s.SaveRules("x", limit, func(old string) string { return old + "/data/\n" }); err == nil || !strings.Contains(err.Error(), "not a normal file") {
		t.Fatalf("err %v", err)
	}
}

// The workspace can be one folder of a larger repository.
func TestFilesOfARepositoryAboveAreKnown(t *testing.T) {
	s, ws := newStore(t)
	app := filepath.Join(ws, "app")
	put(t, app, "src/a.go", "code")
	shell(t, ws, "git init -q . && git add app")
	for _, name := range []string{"src/big1", "src/big2"} {
		put(t, app, name, strings.Repeat("x", 600))
	}
	s = reopen(app)
	setLimits(t, 1000, 1000)
	if limit := refused(t, s); len(limit.Lines) != 0 {
		t.Fatalf("lines %q", limit.Lines)
	}
	put(t, app, "data/big", strings.Repeat("x", 900))
	if limit := refused(t, s); !slices.Equal(limit.Lines, []string{"/data/"}) {
		t.Fatalf("lines %q", limit.Lines)
	}
}
