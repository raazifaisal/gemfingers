package gitpush

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestPushes(t *testing.T) {
	w := newPushWorld(t)
	if heads, end := w.begin(); len(heads) != 0 {
		t.Errorf("an empty address has %v", heads)
	} else {
		end()
	}
	expect := func(name string, got Result, code int, texts ...string) {
		t.Helper()
		if got.Code != code {
			t.Errorf("%s: %d %s", name, got.Code, got.Text)
		}
		for _, text := range texts {
			if !strings.Contains(got.Text, text) {
				t.Errorf("%s: not %q in:\n%s", name, text, got.Text)
			}
		}
	}

	one := w.sh("git rev-parse main")
	expect("first push", w.push(Order{Branch: "main", ID: "main"}), 0, "[new branch]", one[:7]+" -> main")
	if w.there("main") != one {
		t.Fatal("it is not there")
	}
	expect("again", w.push(Order{Branch: "main", ID: "main"}), 0, "Everything up-to-date")

	w.sh("echo two > b && git add . && git commit -qm two")
	two := w.sh("git rev-parse main")
	if got := w.push(Order{Branch: "main", ID: "main", Dry: true}); got.Code != 0 || w.there("main") != one {
		t.Errorf("a try sent something: %v", got)
	}
	heads, end := w.begin()
	if heads["main"] != one || !w.store.Has(t.Context(), w.a, two) {
		t.Errorf("after a try the import is lost: %v", heads)
	}
	end()
	got := w.push(Order{Branch: "main", ID: "main"})
	expect("push", got, 0, one[:7]+".."+two[:7], "-> main")
	if strings.Contains(got.Text, two) || w.there("main") != two {
		t.Errorf("the whole id is in the text, or it is not there: %s", got.Text)
	}
	if refs, err := w.inRepo("for-each-ref", "refs/new"); err != nil || refs != "" {
		t.Errorf("left after a push: %s %v", refs, err)
	}

	// The address has the commit already, but no branch ends there: nothing to import.
	heads, end = w.begin()
	if !w.store.Has(t.Context(), w.a, one) {
		t.Error("an old commit of the address is not here")
	}
	end()
	expect("new branch", w.push(Order{Branch: "feat/old", ID: one}), 0, "[new branch]")
	expect("new branch", w.push(Order{Branch: "feat/x", ID: "main"}), 0, "[new branch]")
	if w.there("feat/old") != one || w.there("feat/x") != two {
		t.Error("the branches are not there")
	}

	// Somebody else was faster: first before the fetch, then after it.
	w.other("echo o > o && git add . && git commit -qm other && git push -q origin main")
	other := w.there("main")
	w.sh("echo three > c && git add . && git commit -qm three")
	_, end = w.begin()
	if known, err := w.store.Known(t.Context(), w.a); err != nil || len(known) != 3 || !slices.Contains(known, other) || !slices.Contains(known, one) || !slices.Contains(known, two) {
		t.Errorf("the commits of the address: %q %v", known, err)
	}
	end()
	three := w.sh("git rev-parse main")
	expect("rejected", w.push(Order{Branch: "main", ID: "main"}), 1, "! [rejected]", "non-fast-forward", "git pull")
	expect("force with an old id", w.push(Order{Branch: "main", ID: "main", Was: two}), 1, "stale info")
	expect("delete with an old id", w.push(Order{Branch: "main", Was: two}), 1, "stale info")
	if w.there("main") != other {
		t.Error("it lost the commit of somebody else")
	}
	expect("force", w.push(Order{Branch: "main", ID: "main", Was: other}), 0, "forced update")
	if w.there("main") != three {
		t.Error("the force did nothing")
	}
	expect("delete", w.push(Order{Branch: "feat/x", Was: two}), 0, "[deleted]")
	if w.there("feat/x") != "none" {
		t.Error("the delete did nothing")
	}
	if heads, end = w.begin(); len(heads) != 2 || heads["main"] != three || heads["feat/old"] != one {
		t.Errorf("the branches of the address: %v", heads)
	}
	end()

	w.other("git push -q origin :main :feat/old 2>/dev/null || git -C " + w.root + "/demo.git update-ref -d refs/heads/main")
	w.sh("git -C " + w.root + "/demo.git update-ref -d refs/heads/feat/old")
	if heads, end = w.begin(); len(heads) != 0 {
		t.Errorf("all branches are gone there, but here are %v", heads)
	}
	if known, err := w.store.Known(t.Context(), w.a); err != nil || len(known) != 0 {
		t.Errorf("the commits of an empty address: %q %v", known, err)
	}
	end()
}

// Between the check and the push somebody else pushes: only Git at the address sees it.
func TestAPushThatIsTooLateChangesNothing(t *testing.T) {
	w := newPushWorld(t)
	w.push(Order{Branch: "main", ID: "main"})
	w.sh("echo two > b && git add . && git commit -qm two")
	old := w.there("main")
	other := ""
	w.mu.Lock()
	w.busy = func() {
		if other == "" {
			other = w.sh("cd ../server/demo.git && export GIT_AUTHOR_NAME=x GIT_AUTHOR_EMAIL=x && git update-ref refs/heads/main $(git commit-tree -p main -m other main^{tree}) && git rev-parse main")
		}
	}
	w.mu.Unlock()
	if got := w.push(Order{Branch: "main", ID: "main", Was: old}); got.Code != 1 || !strings.Contains(got.Text, "rejected") {
		t.Error(got)
	}
	if other == "" || w.there("main") != other {
		t.Error("the commit of somebody else is lost")
	}
}

// On the disk of a Mac, the files Foo and foo are one.
func TestBranchesWithTheSameLetters(t *testing.T) {
	w := newPushWorld(t)
	w.push(Order{Branch: "Foo", ID: "main"})
	big := w.there("Foo")
	w.sh("git -C ../server/demo.git pack-refs --all; echo 2 > x; git add .; git commit -qm two; git push -q ../server/demo.git HEAD:refs/heads/foo; git -C ../server/demo.git pack-refs --all")
	small := w.sh("git rev-parse main")
	for range 2 {
		heads, end := w.begin()
		end()
		if len(heads) != 2 || heads["Foo"] != big || heads["foo"] != small {
			t.Fatalf("%v, not Foo %s and foo %s", heads, big, small)
		}
	}
	w.sh("git commit -q --amend -m other")
	if got := w.push(Order{Branch: "Foo", ID: "main", Was: big}); got.Code != 0 {
		t.Error(got)
	}
	if refs := w.sh("git -C ../server/demo.git for-each-ref --format='%(refname) %(objectname)'"); refs != "refs/heads/Foo "+w.sh("git rev-parse main")+"\nrefs/heads/foo "+small {
		t.Error(refs)
	}
}

func TestOrdersThatAreNotExact(t *testing.T) {
	w := newPushWorld(t)
	w.push(Order{Branch: "main", ID: "main"})
	id := w.there("main")
	for _, o := range []Order{{Branch: "main"}, {Branch: "main", ID: "main"}, {Branch: "main", ID: id[:7]}, {Branch: "main", Was: "main"},
		{Branch: "main", ID: "+" + id}, {ID: id}, {Branch: "a:b", ID: id}, {Branch: "a*", ID: id}, {Branch: "--mirror x", ID: id}, {Branch: "../tags/x", ID: id}} {
		if got, err := w.store.Send(t.Context(), w.a, o); err == nil {
			t.Errorf("%v: %v", o, got)
		}
	}
	if refs := w.sh("git -C ../server/demo.git for-each-ref --format='%(refname)'"); refs != "refs/heads/main" {
		t.Error(refs)
	}
}

// Our repository has no contents of files. For a change of a file, Git still wants the
// old one during the push. Without load in Send this test fails.
func TestOldContentsAndMerges(t *testing.T) {
	w := newPushWorld(t)
	w.sh(`for i in 1 2 3; do head -c 30000 /dev/urandom | base64 > big; echo $i > f; printf '* text\n' > .gitattributes
printf '[submodule "x"]\n\tpath = x\n\turl = https://localhost/x\n' > .gitmodules; git add .; git commit -qm c$i; done`)
	w.sh("git push -q " + w.root + "/demo.git main") // So that nothing of it is here.
	w.sh("git checkout -q -b side HEAD~1 && echo s > side && git add . && git commit -qm side && git checkout -q main && git merge -q -m merge side")
	w.sh("echo x >> big && git commit -qam change && git show main~4:big > big && git commit -qam 'back to c1' && echo new > new && git add . && git commit -qm new")
	_, end := w.begin()
	if _, err := w.inRepo("cat-file", "-e", w.sh("git rev-parse main:.gitattributes")); err == nil {
		t.Fatal("the contents are here, so this test shows nothing")
	}
	end()
	if got := w.push(Order{Branch: "main", ID: "main"}); got.Code != 0 || strings.Contains(got.Text, "warning") {
		t.Fatal(got)
	}
	if w.there("main") != w.sh("git rev-parse main") {
		t.Error("it is not there")
	}
	w.sh("git -C ../server/demo.git fsck --full --strict")
	w.sh("git checkout -q -b back main~5 && echo 1 > f && echo b > back && git add . && git commit -qm back")
	if got := w.push(Order{Branch: "back", ID: "back"}); got.Code != 0 {
		t.Error(got)
	}
	w.sh("git -C ../server/demo.git fsck --full --strict")
}

func TestImportsThatAreRefused(t *testing.T) {
	w := newPushWorld(t)
	w.push(Order{Branch: "main", ID: "main"})
	w.sh("head -c 50000 /dev/urandom > b && git add . && git commit -qm two && echo 3 > c && git add . && git commit -qm three")
	one, two, three := w.there("main"), w.sh("git rev-parse main~1"), w.sh("git rev-parse main")
	_, end := w.begin()
	defer end()
	before := strings.Join(w.packs(), "\n")
	good := w.pack(three, one)
	part := func(names string) []byte { // Only these objects.
		file := w.sh("git rev-parse main main~1 " + names + " | git pack-objects -q ../part")
		data, err := os.ReadFile(w.project + "/../part-" + file + ".pack")
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	refused := func(name, id string, pack []byte, text string) {
		t.Helper()
		err := w.store.Import(t.Context(), w.a, id, bytes.NewReader(pack))
		if err == nil || !strings.Contains(err.Error(), text) {
			t.Errorf("%s: %v", name, err)
		}
		if w.store.Has(t.Context(), w.a, id) {
			t.Errorf("%s: it has it", name)
		}
		if after := strings.Join(w.packs(), "\n"); after != before {
			t.Errorf("%s: left over:\n%s", name, after)
		}
	}
	refused("no pack", three, []byte("something else, and long enough"), "complete")
	refused("nothing", three, nil, "complete")
	refused("cut", three, good[:len(good)/2], "complete")
	refused("without the parent commit", three, w.pack(three, two), "complete")
	refused("without the content of a file", three, part("main^{tree} main~1^{tree} main:c"), "complete")
	refused("without a list of files", three, part("main^{tree} main:b main:c"), "complete")
	refused("another commit", strings.Repeat("1", 40), good, "complete")
	refused("a file, not a commit", w.sh("git rev-parse main:c"), good, "complete")
	refused("no id", "--all", good, "")
	bad := w.sh(`printf 'tree %s\nauthor x <x> 1 +0000\ncommitter x\n\nbad\n' $(git rev-parse main^{tree}) | git hash-object -t commit -w --stdin --literally`)
	refused("a broken commit", bad, w.pack(bad), "Git")
	func() {
		defer func(limit int64) { importLimit = limit }(importLimit)
		importLimit = 20_000
		refused("too large", three, good, "200 MB")
	}()

	if err := w.store.Import(t.Context(), w.a, three, bytes.NewReader(good)); err != nil || !w.store.Has(t.Context(), w.a, three) {
		t.Fatalf("a good one after them: %v", err)
	}
	// The same pack again, with a wrong id: what is here stays.
	if w.store.Import(t.Context(), w.a, strings.Repeat("1", 40), bytes.NewReader(good)) == nil || !w.store.Has(t.Context(), w.a, three) {
		t.Error("a refused import took away the good one")
	}
}

func TestOnePushAtATime(t *testing.T) {
	w := newPushWorld(t)
	_, end := w.begin()
	other := make(chan error, 1)
	go func() {
		next, err := Open(w.project).Begin(t.Context(), w.a)
		if err == nil {
			next()
		}
		other <- err
	}()
	short, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	if _, err := w.store.Begin(short, w.a); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("a second push of the same address: %v", err)
	}
	if free, err := w.store.Begin(t.Context(), w.a+"x"); err != nil {
		t.Error(err)
	} else {
		free()
	}
	select {
	case err := <-other:
		t.Errorf("it did not wait: %v", err)
	default:
	}
	end()
	end() // A second call must not give the turn of somebody else away.
	if err := <-other; err != nil {
		t.Error(err)
	}
}

// A program that was killed leaves files. A lock would stop every later push.
func TestBeginCleansTheRepository(t *testing.T) {
	w := newPushWorld(t)
	w.push(Order{Branch: "tmp_x", ID: "main"})
	_, end := w.begin()
	end()
	repo := w.store.repo(w.a)
	left := []string{"objects/pack/tmp_pack_x", "objects/pack/tmp_idx_x", "reftable/tables.list.lock", "HEAD.lock", "config.lock"}
	for _, name := range left {
		w.write(filepath.Join(repo, name), "x")
	}
	w.write(filepath.Join(w.store.folder(w.a), "allowed.json"), "{}")
	w.other("git checkout -q -b tmp_x origin/tmp_x 2>/dev/null; echo o > o; git add .; git commit -qm o; git push -q origin HEAD:tmp_x")
	heads, end := w.begin()
	if len(heads) != 1 || heads["tmp_x"] != w.there("tmp_x") {
		t.Errorf("%v", heads)
	}
	end()
	for _, name := range left {
		if _, err := os.Lstat(filepath.Join(repo, name)); err == nil {
			t.Errorf("%s is still there", name)
		}
	}

	defer func(packs int, size int64) { mostPacks, mostBytes = packs, size }(mostPacks, mostBytes)
	for name, set := range map[string]func(){
		"packs": func() { mostPacks, mostBytes = 0, 1<<30; w.write(filepath.Join(repo, "objects/pack/x.pack"), "") },
		"size":  func() { mostPacks, mostBytes = 200, 1000 },
	} {
		w.write(filepath.Join(repo, "mark"), strings.Repeat("x", 2000))
		set()
		heads, end = w.begin()
		end()
		if _, err := os.Lstat(filepath.Join(repo, "mark")); err == nil || heads["tmp_x"] != w.there("tmp_x") {
			t.Errorf("%s: it was not made again: %v", name, heads)
		}
	}
	if _, err := os.Lstat(filepath.Join(w.store.folder(w.a), "allowed.json")); err != nil {
		t.Error("the approval is gone")
	}
}

// An address can have more than the limit from the start. A new repository would be as
// large again, so only what comes after the first fetch counts.
func TestALargeAddressIsNotFetchedAgainAtEachPush(t *testing.T) {
	w := newPushWorld(t)
	w.sh("head -c 300000 /dev/urandom | base64 > ../message && git commit -q --allow-empty -F ../message && git push -q " + w.root + "/demo.git main")
	defer func(packs int, size int64) { mostPacks, mostBytes = packs, size }(mostPacks, mostBytes)
	mostPacks, mostBytes = 100, 100_000
	mark := filepath.Join(w.store.repo(w.a), "mark")
	made := func() bool { // Since the last mark.
		t.Helper()
		_, err := os.Lstat(mark)
		w.write(mark, "")
		return err != nil
	}
	small := func() {
		t.Helper()
		w.sh("echo x >> a && git commit -qam small")
		if got := w.push(Order{Branch: "main", ID: "main"}); got.Code != 0 {
			t.Fatal(got)
		}
	}
	_, end := w.begin()
	end()
	made()
	for range 3 {
		if small(); made() {
			t.Fatal("it fetched everything again")
		}
	}
	w.write(filepath.Join(w.store.repo(w.a), "more"), strings.Repeat("x", 100_000)) // Now it has grown.
	if small(); !made() {
		t.Fatal("it grows for ever")
	}
	if small(); made() {
		t.Fatal("it fetched everything again after a new start")
	}
}

// "push remove" is another program. It deletes "ready" first, so that nobody uses the rest.
func TestTheSizeMakesNoRemovedRepositoryReady(t *testing.T) {
	w := newPushWorld(t)
	_, end := w.begin()
	end()
	ready := filepath.Join(w.store.repo(w.a), "ready")
	if err := os.Remove(ready); err != nil {
		t.Fatal(err)
	}
	w.store.noteFirstSize(w.a)
	if _, err := os.Lstat(ready); err == nil {
		t.Error("it is ready again")
	}
}

func TestACancelledPushStopsAtOnce(t *testing.T) {
	w := newPushWorld(t)
	_, end := w.begin()
	defer end()
	id := w.sh("git rev-parse main")
	if err := w.store.Import(t.Context(), w.a, id, bytes.NewReader(w.pack(id))); err != nil {
		t.Fatal(err)
	}
	w.write(w.home+"/hangs.sh", "#!/bin/sh\necho $$ >> $HOME/pids\nsleep 60 &\necho $! >> $HOME/pids\nwait\n")
	w.settings("[credential]\n\thelper = \"!" + w.home + "/hangs.sh\"\n")
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if got, err := w.store.Send(ctx, w.a, Order{Branch: "main", ID: id}); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("%v, %v", got, err)
	}
	defer func(limit time.Duration) { onlineLimit = limit }(onlineLimit)
	onlineLimit = time.Second
	if got, err := w.store.Send(t.Context(), w.a, Order{Branch: "main", ID: id}); err == nil || !strings.Contains(err.Error(), "not known whether it arrived") {
		t.Errorf("%v, %v", got, err)
	}
	for wait := 0; len(w.running(w.home+"/pids")) > 0; wait++ {
		if wait == 20 {
			t.Fatal("still running")
		}
		time.Sleep(100 * time.Millisecond)
	}
	if w.there("main") != "none" {
		t.Error("it is there")
	}
}

// For the report: what a push writes to the disk of the owner.
func TestHowMuchAPushWrites(t *testing.T) {
	w := newPushWorld(t)
	w.sh(`for i in $(seq 300); do mkdir -p d$((i%20)); head -c 1000 /dev/urandom | base64 > d$((i%20))/$i; done; git add .; git commit -qm many`)
	w.sh("git push -q " + w.root + "/demo.git main")
	type state struct {
		size int64
		time time.Time
	}
	files := func() map[string]state {
		all := map[string]state{}
		_ = filepath.WalkDir(w.store.folder(w.a), func(path string, entry fs.DirEntry, err error) error {
			if err == nil && !entry.IsDir() {
				if info, err := entry.Info(); err == nil {
					all[path] = state{info.Size(), info.ModTime()}
				}
			}
			return nil
		})
		return all
	}
	written := func(before map[string]state) (bytes, blocks int64, count int) {
		for path, now := range files() {
			if before[path] != now {
				bytes, blocks, count = bytes+now.size, blocks+(now.size+4095)/4096*4, count+1
			}
		}
		return
	}
	before := files()
	_, end := w.begin()
	end()
	size, blocks, count := written(before)
	t.Logf("first fetch of a project with 300 files: %d bytes, %d KB on disk, %d files", size, blocks, count)
	for range 3 {
		w.sh("date >> d1/1 && echo x >> d2/2 && git commit -qam small")
		before = files()
		if got := w.push(Order{Branch: "main", ID: "main"}); got.Code != 0 {
			t.Fatal(got)
		}
		size, blocks, count = written(before)
		t.Logf("a small push: %d bytes, %d KB on disk, %d files", size, blocks, count)
	}
	if blocks > 100 {
		t.Errorf("a small push writes %d KB", blocks)
	}
}
