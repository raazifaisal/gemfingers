package gitpush

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"gemfingers/internal/toolerr"
)

var (
	mostPacks         = 200 // How much a repository can grow: each push adds one to three.
	mostBytes   int64 = 500 << 20
	importLimit int64 = 200 << 20

	turns  sync.Map // folder -> chan struct{} with one place
	fullID = regexp.MustCompile(`^[0-9a-f]{40}$`)
)

// Begin waits for the turn of this address: one push at a time. The caller calls end.
func (s *Store) Begin(ctx context.Context, a Address) (end func(), err error) {
	value, _ := turns.LoadOrStore(s.folder(a), make(chan struct{}, 1))
	turn := value.(chan struct{})
	select {
	case turn <- struct{}{}:
	case <-ctx.Done():
		return func() {}, ctx.Err()
	}
	end = sync.OnceFunc(func() { <-turn })
	if err := s.tidy(ctx, a); err != nil {
		end()
		return func() {}, err
	}
	return end, nil
}

// tidy makes the repository, removes what a killed Git left there, and starts again
// with an empty one when it has grown too much since its first fetch. What the address
// has by itself does not count: a new repository would be as large again, at each push.
// A lock that stays would stop every later push. The approval of the owner is beside the
// repository, and is not touched.
func (s *Store) tidy(ctx context.Context, a Address) error {
	if err := s.openAnyCase(ctx, a); err != nil {
		return err
	}
	repo := s.repo(a)
	objects := filepath.Join(repo, "objects") + string(filepath.Separator)
	err := filepath.WalkDir(repo, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && !entry.IsDir() && (strings.HasSuffix(path, ".lock") || strings.HasPrefix(path, objects) && strings.HasPrefix(entry.Name(), "tmp_")) {
			return os.Remove(path)
		}
		return err
	})
	now, sizeErr := sizeOf(repo)
	if first := s.firstSize(a); err == nil && sizeErr == nil && now.packs-first.packs <= mostPacks && now.bytes-first.bytes <= mostBytes {
		return nil
	}
	if err := os.Remove(filepath.Join(repo, "ready")); err != nil { // Then open deletes the rest.
		return err
	}
	return s.openAnyCase(ctx, a)
}

// repoSize is what a repository has on the disk.
type repoSize struct {
	bytes int64
	packs int
}

func sizeOf(repo string) (size repoSize, err error) {
	err = filepath.WalkDir(repo, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		size.bytes += info.Size()
		if strings.HasSuffix(path, ".pack") {
			size.packs++
		}
		return nil
	})
	return size, err
}

// firstSize is the size after the first fetch, from the file "ready". It is zero when
// that is not known.
func (s *Store) firstSize(a Address) (size repoSize) {
	text, _ := os.ReadFile(filepath.Join(s.repo(a), "ready"))
	if n, _ := fmt.Sscan(string(text), &size.bytes, &size.packs); n != 2 {
		return repoSize{}
	}
	return size
}

// noteFirstSize writes it, once for each repository. Without it, a large one is only
// made again too early.
func (s *Store) noteFirstSize(a Address) {
	if s.firstSize(a) != (repoSize{}) {
		return
	}
	size, err := sizeOf(s.repo(a))
	if err != nil {
		return
	}
	// Never make the file: when it is gone, "push remove" deletes the repository now.
	if ready, err := os.OpenFile(filepath.Join(s.repo(a), "ready"), os.O_WRONLY|os.O_TRUNC, 0); err == nil {
		_, _ = fmt.Fprintln(ready, size.bytes, size.packs)
		_ = ready.Close()
	}
}

// openAnyCase opens the repository and keeps the names of the branches in a table. As
// files, the branches Foo and foo of an address are one on the disk of a Mac, and a
// fetch fails or mixes them up. A Git before 2.46 cannot do this and keeps the files.
func (s *Store) openAnyCase(ctx context.Context, a Address) error {
	if err := s.open(ctx, a); err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(s.repo(a), "reftable")); err != nil {
		_, _ = s.offline(ctx, a, "refs", "migrate", "--ref-format=reftable")
	}
	return ctx.Err()
}

// Fetch asks the address what it has now, with the login of the owner. It returns the
// id of each branch. The caller has the approval for this address, and calls Begin first.
func (s *Store) Fetch(ctx context.Context, a Address) (heads map[string]string, err error) {
	said, code, err := s.online(ctx, a, false, "fetch", "--quiet", "--prune", "--no-tags", "--no-write-fetch-head", "--no-auto-maintenance",
		"--filter=blob:none", string(a), "+refs/heads/*:refs/remote/*")
	if errors.Is(err, errOnlineLate) {
		return nil, toolerr.Newf("%s did not answer within %d seconds. Nothing was pushed. Try again later.", a.Name(), int(onlineLimit.Seconds()))
	}
	if err != nil {
		return nil, err
	}
	if code != 0 {
		return nil, noAnswer(a, said)
	}
	s.noteFirstSize(a)
	out, err := s.offline(ctx, a, "for-each-ref", "--format=%(objectname) %(refname)", "refs/remote/")
	if err != nil {
		return nil, err
	}
	heads = map[string]string{}
	for line := range strings.Lines(out) {
		id, ref, _ := strings.Cut(strings.TrimSpace(line), " ")
		heads[strings.TrimPrefix(ref, "refs/remote/")] = id
	}
	return heads, nil
}

// offline returns the output of a call in our repository.
func (s *Store) offline(ctx context.Context, a Address, args ...string) (string, error) {
	cmd, err := s.git(ctx, a, args...)
	if err != nil {
		return "", err
	}
	out, err := cmd.Output()
	return string(out), err
}

// Known returns the newest commits that the address has, also those behind its
// branches. Call Fetch first.
func (s *Store) Known(ctx context.Context, a Address) ([]string, error) {
	out, err := s.offline(ctx, a, "rev-list", "--max-count=5000", "--glob=refs/remote/*")
	return strings.Fields(out), err
}

// Has reports whether the commit id is here with everything that is new in it, so that
// a second try after a question does not write it again.
func (s *Store) Has(ctx context.Context, a Address, id string) bool {
	if !fullID.MatchString(id) {
		return false
	}
	if kind, err := s.offline(ctx, a, "cat-file", "-t", id); err != nil || kind != "commit\n" {
		return false
	}
	// Git ends with an error at the first part that is not here. What the address has
	// already does not count: of that, the contents of files are never here.
	_, err := s.offline(ctx, a, "rev-list", "--objects", "--quiet", id, "--not", "--glob=refs/remote/*")
	return err == nil
}

// Import takes the new commits up to id from a stream of "git pack-objects --stdout".
// The stream comes from the sandbox and can be anything: Git checks all of it, there
// is a size limit, and an import without all parts of id is an error.
func (s *Store) Import(ctx context.Context, a Address, id string, pack io.Reader) (err error) {
	if !fullID.MatchString(id) {
		return errors.New("gitpush: an import without an exact commit")
	}
	folder := filepath.Join(s.repo(a), "objects", "pack")
	before, err := os.ReadDir(folder)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			removeNew(folder, before)
		}
	}()
	cmd, err := s.git(ctx, a, "index-pack", "--stdin", "--fsck-objects", "--max-input-size="+strconv.FormatInt(importLimit, 10))
	if err != nil {
		return err
	}
	words := &lastWords{}
	cmd.Stdin, cmd.Stderr = pack, words
	err = cmd.Run()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	said := string(words.text)
	switch {
	case err == nil && s.Has(ctx, a, id):
		_, err = s.offline(ctx, a, "update-ref", "refs/new/"+id, id)
		return err
	case strings.Contains(said, "maximum allowed size"):
		return toolerr.New("The new commits are too large for one push: more than 200 MB. Push fewer commits at a time, or take the large files out.")
	case err == nil, strings.Contains(said, "early EOF"), strings.Contains(said, "unresolved delta"), strings.Contains(said, "signature mismatch"):
		return toolerr.New("The new commits did not come out of the project complete, so nothing was pushed. Look with git fsck, then push again.")
	default:
		return toolerr.New("Git refuses the new commits: " + sayShort(said, 600))
	}
}

// removeNew deletes the files that were not in folder before. A pack that was there
// stays, also when a refused import brought the same one again.
func removeNew(folder string, before []fs.DirEntry) {
	now, _ := os.ReadDir(folder)
	for _, entry := range now {
		if !slices.ContainsFunc(before, func(old fs.DirEntry) bool { return old.Name() == entry.Name() }) {
			_ = os.Remove(filepath.Join(folder, entry.Name()))
		}
	}
}

// Send does the push with the login of the owner. A push that Git rejects is a Result
// and no error. ctx ends it at any time: the caller takes care that a client that goes
// away does not end a push that has begun.
func (s *Store) Send(ctx context.Context, a Address, o Order) (Result, error) {
	if (o.ID != "" && !fullID.MatchString(o.ID)) || (o.Was != "" && !fullID.MatchString(o.Was)) || (o.ID == "" && o.Was == "") {
		return Result{}, errors.New("gitpush: an order without an exact commit")
	}
	ref := "refs/heads/" + o.Branch
	if _, err := s.offline(ctx, a, "check-ref-format", ref); err != nil {
		return Result{}, toolerr.New("Git does not accept this name of a branch.")
	}
	args := []string{"push", "--no-progress", "--no-verify", "--no-signed", "--recurse-submodules=no"}
	if o.Was != "" {
		args = append(args, "--force-with-lease="+ref+":"+o.Was)
	}
	if o.Dry {
		args = append(args, "--dry-run")
	}
	said, code, err := s.online(ctx, a, true, append(args, string(a), o.ID+":"+ref)...)
	if errors.Is(err, errOnlineLate) {
		return Result{}, toolerr.Newf("The push did not end within %d seconds. It is not known whether it arrived: push again to see it.", int(onlineLimit.Seconds()))
	}
	if err != nil {
		return Result{}, err
	}
	if code > 1 { // 1 is a rejected push. More: Git did not get that far.
		return Result{}, noAnswer(a, said)
	}
	if o.ID != "" {
		said = strings.ReplaceAll(said, o.ID, o.ID[:7])
	}
	if code == 0 && !o.Dry {
		s.forgetNew(context.WithoutCancel(ctx), a)
	}
	return Result{Code: code, Text: sayShort(said, 2048)}, nil
}

// forgetNew deletes the names of the imported commits. The push has arrived, so an
// error here is not one of the push.
func (s *Store) forgetNew(ctx context.Context, a Address) {
	orders, err := s.offline(ctx, a, "for-each-ref", "--format=delete %(refname)", "refs/new/")
	if err != nil || orders == "" {
		return
	}
	if cmd, err := s.git(ctx, a, "update-ref", "--stdin"); err == nil {
		cmd.Stdin = bytes.NewReader([]byte(orders))
		_ = cmd.Run()
	}
}
