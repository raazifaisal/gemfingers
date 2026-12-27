package gitpush

import (
	"bufio"
	"context"
	"errors"
	"io"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"gemfingers/internal/secretfile"
	"gemfingers/internal/toolerr"
)

const (
	lookFile   = 1 << 20 // A larger file is not looked at. For a text, the owner learns this.
	lookBinary = 8 << 10 // A zero byte in this first part makes a file binary.
	lfsPointer = "version https://git-lfs.github.com/spec/v1"
	workflows  = ".github/workflows"
)

// These are variables for the tests.
var (
	lookBytes int64 = 100 << 20 // All texts together.
	lookTime        = 20 * time.Second
)

var (
	commitID = regexp.MustCompile(`^[0-9a-f]{40}$`)

	errLook    = toolerr.New("The server could not look at the new commits, so nothing was pushed.")
	errLFS     = toolerr.New("This push has Git LFS files, and the server cannot send them. The owner must push it himself in a terminal.")
	errTooMuch = errors.New("too much to look at")
)

// Look compares the commit id with what Fetch brought, and looks at every new commit,
// not only at the last state: at the names and contents of the files that it adds or
// changes, at its names and its message, and at the name of the branch. An error is a toolerr for
// Gemini: the push is not possible, such as with files of Git LFS.
func (s *Store) Look(ctx context.Context, a Address, branch, id string) (News, error) {
	news, err := s.look(ctx, a, branch, id)
	switch {
	case err == nil:
		return news, nil
	case ctx.Err() != nil:
		return News{}, ctx.Err()
	case errors.Is(err, errLFS):
		return News{}, errLFS
	}
	return News{}, errLook // The text of Git can hold anything that is in the project.
}

func (s *Store) look(ctx context.Context, a Address, branch, id string) (news News, err error) {
	if !commitID.MatchString(id) {
		return news, errLook
	}
	// A tag has a text of its own, and nobody looks at it.
	if kind, err := s.lookOutput(ctx, a, "cat-file", "-t", id); err != nil || kind != "commit\n" {
		return news, errors.Join(errLook, err)
	}
	list, err := s.lookOutput(ctx, a, "rev-list", "--topo-order", "--reverse", id, "--not", "--glob=refs/remote/*")
	if err != nil {
		return news, err
	}
	l := looker{commits: strings.Fields(list), id: id, values: secretfile.For(s.workspace), seen: map[string]bool{}, run: map[string]string{}, workflows: map[string]int{}}
	news.Commits = len(l.commits)

	refs, err := s.lookOutput(ctx, a, "for-each-ref", "--format=%(objectname) %(refname)", "refs/remote/")
	if err != nil {
		return news, err
	}
	there := ""
	var heads []string
	for line := range strings.Lines(refs) {
		old, name, _ := strings.Cut(strings.TrimSpace(line), " ")
		if heads = append(heads, old); name == "refs/remote/"+branch {
			there = old
		}
	}
	if there != "" {
		count, err := s.lookOutput(ctx, a, "rev-list", "--count", there, "--not", id)
		if err != nil {
			return news, err
		}
		if news.Behind, err = strconv.Atoi(strings.TrimSpace(count)); err != nil {
			return news, err
		}
	}

	l.values.Refresh()
	limited, cancel := context.WithTimeout(ctx, lookTime)
	defer cancel()
	// First all names, which is quick, so that no limit hides what they tell.
	err = s.lookAtWorkflows(limited, a, &l, heads)
	if err == nil {
		err = s.lookAtNames(limited, a, &l, list)
	}
	if err == nil {
		err = s.lookAtTexts(limited, a, &l)
	}
	if err != nil && !errors.Is(err, errTooMuch) && !errors.Is(err, errLFS) && limited.Err() != nil && ctx.Err() == nil {
		err = errTooMuch
	}
	if err != nil && !errors.Is(err, errTooMuch) {
		return news, err
	}
	if there == "" && l.values.View("", branch).Hides() { // The name is new there.
		l.found = append(l.found, lookFound{len(l.commits), Finding{SecretValue, id[:7], ""}})
	}
	slices.SortStableFunc(l.found, func(a, b lookFound) int { return a.commit - b.commit })
	for _, f := range l.found {
		news.Found = append(news.Found, f.Finding)
	}
	if err != nil || l.large {
		news.Found = append(news.Found, Finding{What: TooMuch})
	}
	return news, nil
}

// looker is what one Look knows by now.
type looker struct {
	commits []string // The oldest first.
	id      string   // What the branch gets. When it is new, it is the last of commits.
	values  *secretfile.Values
	found   []lookFound
	seen    map[string]bool
	texts   []lookText // To read, in the order of the commits.
	large   bool       // A text was too large.

	run       map[string]string // The workflows that no branch at the address has like this: path -> content.
	workflows map[string]int    // Their places in found, and those of all others that change.
}

type lookFound struct {
	commit int // Its place in commits.
	Finding
}

// lookText is a content to read: a file, or without a path the names and the message of
// a commit.
type lookText struct {
	commit   int
	id, path string
}

func (l *looker) first(key string) bool {
	if l.seen[key] {
		return false
	}
	l.seen[key] = true
	return true
}

// add notes a finding, once for each file. The name of a file comes from Gemini, and
// a person reads it in a question.
func (l *looker) add(what What, commit int, path string) {
	if path != "" && !l.first(string(what)+"\x00"+path) {
		return
	}
	name := strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) {
			return r
		}
		return '?'
	}, strings.ToValidUTF8(l.values.Hide(path), "?"))
	l.found = append(l.found, lookFound{commit, Finding{what, l.short(commit), name}})
}

func (l *looker) short(commit int) string {
	if commit < 0 { // Nothing is new.
		return l.id[:7]
	}
	return l.commits[commit][:7]
}

// workflow notes a workflow once. Of all commits that change it, the owner must look at
// the one with the content that will run: the others can be harmless. When a branch at
// the address has that content already, it is the last one that changes the file.
func (l *looker) workflow(commit int, content, path string) {
	at, known := l.workflows[path]
	if !known {
		l.workflows[path] = len(l.found)
		l.add(Workflow, commit, path)
	} else if run := l.run[path]; run == "" || run == content {
		l.found[at].commit, l.found[at].Commit = commit, l.short(commit)
	}
}

// diffTree compares commits with their parents. For a merge it names only the files that
// differ from all parents, so known work does not count again.
var diffTree = []string{"diff-tree", "--stdin", "-r", "-c", "--root", "--raw", "-z", "--no-abbrev", "--no-renames"}

// lookDiff reads what diffTree prints: each commit, and then each file that it changes.
func lookDiff(out *bufio.Reader, commit func(id string) error, change func(mode, id, path string)) error {
	for begun := false; ; {
		line, err := lookToken(out)
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if !strings.HasPrefix(line, ":") {
			if err := commit(line); err != nil {
				return err
			}
			begun = true
			continue
		}
		path, err := lookToken(out)
		if err != nil || !begun {
			return errLook
		}
		// ":oldmode newmode oldid newid status", with a colon, a mode, and an id for each parent.
		fields := strings.Fields(strings.TrimLeft(line, ":"))
		parents := len(line) - len(strings.TrimLeft(line, ":"))
		if len(fields) != 2*parents+3 {
			return errLook
		}
		change(fields[parents], fields[2*parents+1], path)
	}
}

// lookAtWorkflows finds the workflows that no branch at the address has now with the same
// content. This can also be an old one that the address knows, such as one with a hole
// that is repaired since then. heads are its branches, and Git takes them as parents.
func (s *Store) lookAtWorkflows(ctx context.Context, a Address, l *looker, heads []string) error {
	if len(heads) == 0 { // Then each commit is new.
		return nil
	}
	return s.lookStream(ctx, a, l.id+" "+strings.Join(heads, " ")+"\n", func(out *bufio.Reader) error {
		return lookDiff(out, func(string) error { return nil }, func(mode, id, path string) {
			if mode != "000000" && strings.HasPrefix(path, workflows+"/") {
				l.run[path] = id
				l.workflow(len(l.commits)-1, id, path)
			}
		})
	}, append(slices.Clone(diffTree), "--", workflows)...)
}

// lookAtNames reads which files each commit adds or changes.
func (s *Store) lookAtNames(ctx context.Context, a Address, l *looker, list string) error {
	at := -1
	next := func() {
		at++
		l.texts = append(l.texts, lookText{commit: at, id: l.commits[at]})
	}
	err := s.lookStream(ctx, a, list, func(out *bufio.Reader) error {
		return lookDiff(out, func(id string) error { // Those without a change are not here.
			for at < 0 || l.commits[at] != id {
				if at+1 == len(l.commits) {
					return errLook
				}
				next()
			}
			return nil
		}, func(mode, id, path string) { l.change(at, mode, id, path) })
	}, diffTree...)
	for err == nil && at+1 < len(l.commits) {
		next()
	}
	return err
}

// change looks at the name of one changed file.
func (l *looker) change(commit int, mode, id, path string) {
	if strings.HasPrefix(path, workflows+"/") {
		l.workflow(commit, id, path)
	}
	if mode == "000000" { // Deleted.
		return
	}
	if l.first("name\x00"+path) && l.values.View("", path).Hides() {
		l.add(SecretValue, commit, path)
	}
	if mode == "160000" { // Another repository in this one.
		return
	}
	format := secretfile.FormatOf(path)
	if format != secretfile.None && format != secretfile.Loose || moreSecret(path) {
		l.add(SecretFile, commit, path)
		return
	}
	// The format decides what a value is, so a content can count twice.
	if l.first(strconv.Itoa(int(format)) + "\x00" + id) {
		l.texts = append(l.texts, lookText{commit, id, path})
	}
}

// moreSecret knows names that count only for a push: files with a login or a key that no
// look at the content finds.
func moreSecret(name string) bool {
	base := strings.ToLower(path.Base(name))
	return base == "credentials.json" || base == "credentials.csv" || slices.Contains([]string{".p12", ".pfx", ".jks", ".keystore"}, path.Ext(base))
}

// lookAtTexts reads each message and each content once.
func (s *Store) lookAtTexts(ctx context.Context, a Address, l *looker) error {
	var ids strings.Builder
	for _, text := range l.texts {
		ids.WriteString(text.id + "\n")
	}
	var total int64
	return s.lookStream(ctx, a, ids.String(), func(out *bufio.Reader) error {
		for _, text := range l.texts {
			if err := ctx.Err(); err != nil {
				return err
			}
			head, err := out.ReadString('\n')
			if err != nil {
				return errLook
			}
			if head == text.id+" missing\n" && text.path != "" {
				continue // The address has it: Import takes no commit without its new parts.
			}
			fields := strings.Fields(head) // id, kind, size
			if len(fields) != 3 || fields[0] != text.id {
				return errLook
			}
			size, err := strconv.ParseInt(fields[2], 10, 64)
			if err != nil || size < 0 {
				return errLook
			}
			raw := make([]byte, min(size, lookFile))
			if _, err := io.ReadFull(out, raw); err != nil {
				return errLook
			}
			if _, err := io.CopyN(io.Discard, out, size+1-int64(len(raw))); err != nil { // Also the line end after it.
				return errLook
			}
			content := string(raw)
			if strings.HasPrefix(content, "\xff\xfe") || strings.HasPrefix(content, "\xfe\xff") { // UTF-16
				content = strings.ReplaceAll(content, "\x00", "")
			}
			if size > lookFile {
				l.large = l.large || text.path == "" || !strings.Contains(content[:min(len(content), lookBinary)], "\x00")
				continue
			}
			if total += size; total > lookBytes {
				return errTooMuch
			}
			if text.path == "" { // Above the author are only ids.
				content = content[max(0, strings.Index(content, "\nauthor ")):]
			} else if strings.HasPrefix(content, lfsPointer) {
				return errLFS
			}
			if l.values.View(text.path, content).Hides() {
				l.add(SecretValue, text.commit, text.path)
			}
		}
		return nil
	}, "cat-file", "--batch")
}

// lookToken reads up to the next zero byte.
func lookToken(out *bufio.Reader) (string, error) {
	token, err := out.ReadString(0)
	if err == io.EOF && token != "" {
		return "", io.ErrUnexpectedEOF
	}
	return strings.TrimSuffix(token, "\x00"), err
}

// lookOutput is what a call in our repository prints.
func (s *Store) lookOutput(ctx context.Context, a Address, args ...string) (string, error) {
	cmd, err := s.git(ctx, a, args...)
	if err != nil {
		return "", err
	}
	out, err := cmd.Output()
	return string(out), err
}

// lookStream gives input to a call in our repository, and read gets what it prints.
func (s *Store) lookStream(ctx context.Context, a Address, input string, read func(out *bufio.Reader) error, args ...string) error {
	if input == "" {
		return nil
	}
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	cmd, err := s.git(ctx, a, args...)
	if err != nil {
		return err
	}
	cmd.Stdin = strings.NewReader(input)
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	if err := read(bufio.NewReaderSize(out, 64<<10)); err != nil {
		stop()
		_ = cmd.Wait()
		return err
	}
	return cmd.Wait()
}
