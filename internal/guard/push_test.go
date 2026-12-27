package guard

import (
	"os"
	"path/filepath"
	"testing"

	"gemfingers/internal/pathid"
)

func pushProject(t *testing.T) (ws string) {
	t.Helper()
	root := t.TempDir()
	ws = filepath.Join(root, "ws")
	for _, dir := range []string{"ws/sub/deep", "ws/a b", "ws/Büro", "outside", "ws/-x"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(ws, "file"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for name, target := range map[string]string{"out": "../outside", "in": "sub", "whole": "."} {
		if err := os.Symlink(target, filepath.Join(ws, name)); err != nil {
			t.Fatal(err)
		}
	}
	return ws
}

func TestReadPush(t *testing.T) {
	ws := pushProject(t)
	top := pathid.Canonical(ws)
	sub := filepath.Join(top, "sub")
	for command, want := range map[string]Push{
		"git push":                               {Dir: top},
		" git  push\t\n":                         {Dir: top},
		"git push 2>&1":                          {Dir: top},
		"git push origin":                        {Dir: top, Remote: "origin"},
		"git push origin main":                   {Dir: top, Remote: "origin", Branch: "main"},
		`git push "origin" 'main'`:               {Dir: top, Remote: "origin", Branch: "main"},
		"git push origin HEAD":                   {Dir: top, Remote: "origin"},
		"git push -u origin feat/x-1.2_b":        {Dir: top, Remote: "origin", Branch: "feat/x-1.2_b", Upstream: true},
		"git push origin main --set-upstream":    {Dir: top, Remote: "origin", Branch: "main", Upstream: true},
		"git push --force":                       {Dir: top, Force: true},
		"git push -f origin main":                {Dir: top, Remote: "origin", Branch: "main", Force: true},
		"git push origin main --force":           {Dir: top, Remote: "origin", Branch: "main", Force: true},
		"git push -u --force-with-lease my.fork": {Dir: top, Remote: "my.fork", Upstream: true, Force: true},
		"git push --delete origin old":           {Dir: top, Remote: "origin", Branch: "old", Delete: true},
		"git push origin -d old 2>&1":            {Dir: top, Remote: "origin", Branch: "old", Delete: true},
		"git push origin main2":                  {Dir: top, Remote: "origin", Branch: "main2"},
		"git push origin 2 2>&1":                 {Dir: top, Remote: "origin", Branch: "2"},
		"cd sub && git push -u origin main 2>&1": {Dir: sub, Remote: "origin", Branch: "main", Upstream: true},
		"cd sub&&git push":                       {Dir: sub},
		"git -C sub push":                        {Dir: sub},
		"git -C ./sub/ push origin main":         {Dir: sub, Remote: "origin", Branch: "main"},
		"cd sub && git -C deep push":             {Dir: filepath.Join(sub, "deep")},
		"cd in && git push":                      {Dir: sub},
		"cd . && git push":                       {Dir: top},
		"cd whole && git push":                   {Dir: top},
		"cd 'a b' && git push":                   {Dir: filepath.Join(top, "a b")},
		"cd Büro && git push":                    {Dir: pathid.Canonical(filepath.Join(ws, "Büro"))},
		"cd '" + ws + "' && git push":            {Dir: top},
		"git -C '" + sub + "' push origin":       {Dir: sub, Remote: "origin"},
	} {
		if got, ok := ReadPush(command, ws); !ok || got != want {
			t.Errorf("%q:\n got %+v %v\nwant %+v", command, got, ok, want)
		}
	}
}

// Nobody runs the line, so everything that is not exactly understood must be refused.
func TestReadPushRefusesEverythingElse(t *testing.T) {
	ws := pushProject(t)
	for _, command := range []string{
		"", "git", "ls", "git pull", "git status push", "gitpush", "'git push'", "echo git push", "git Push",
		// Another ref, or more than one.
		"git push origin a:b", "git push origin +main", "git push origin :main", "git push origin main dev", "git push origin main:",
		"git push origin refs/heads/main", "git push origin 'a b'", "git push origin a..b", "git push origin a//b", "git push origin a/",
		"git push origin /a", "git push origin a.lock", "git push origin a.lock/b", "git push origin a/.b", "git push origin a.", "git push origin .a", "git push origin @", "git push origin HEAD~1",
		"git push origin main^", "git push origin Büro", "git push origin ''", "git push ''",
		// Another option.
		"git push --tags", "git push --all", "git push --mirror", "git push --dry-run", "git push -n", "git push --follow-tags", "git push -uf origin main",
		"git push --force-with-lease=main:abc", "git push --force-with-lease=main", "git push --no-verify", "git push -o ci.skip", "git push --receive-pack=x",
		"git push --exec=x origin", "git push --repo=origin", "git push -- origin", "git push origin -- main", "git push -", "git push --forc",
		"git push --recurse-submodules=no",
		// Delete needs both names and nothing else.
		"git push --delete", "git push -d origin", "git push -d origin HEAD", "git push -d origin a b", "git push -d -f origin a", "git push -d -u origin a",
		// A setting, an alias, or another program.
		"git -c x=y push", "git -c alias.push=x push", "git --no-pager push", "git --git-dir=x push", "git -Csub push", "git -C sub -C deep push",
		"X=1 git push", "GIT_DIR=x git push", "env git push", "sudo git push", "command git push", "/usr/bin/git push", "./git push", "time git push", "! git push",
		"bash -c 'git push'", "sh -c \"git push\"", "eval git push",
		// More than one command.
		"git push; ls", "git push;", "git push && ls", "git push || ls", "ls && git push", "git add . && git push", "git push | cat", "git push |& cat", "yes | git push",
		"git push &", "git push & ls", "(git push)", "{ git push; }", "git push\nls", "git push\n\nls", "git push\\\n; ls", "git push \\\n origin", "cd sub &&\ngit push",
		"cd sub; git push", "cd sub || git push", "cd sub | git push", "cd sub\ngit push", "cd sub & git push", "cd sub && cd deep && git push", "cd sub && git push && ls",
		"cd sub && (git push)", "git push\r\nls", "git push\r", "git push\x00", "git push\x00ls", "git push \x1b[8m",
		// A redirect. 2>&1 is good only once, at the end, and as a word of its own.
		"git push > f", "git push >f", "git push 2>f", "git push >> f", "git push < f", "git push &> f", "git push > /dev/null", "git push 2>/dev/null", "git push >&2",
		"git push 1>&2", "git push 2>&1 origin", "git push 2>&1 2>&1", "git push 2>&1 > f", "git push > f 2>&1", "git push origin main2>&1", "git push origin 2>&1x", "git push 2>&1 &",
		"git push 2 >&1", "git push 2>& 1", "git push '2>&1'", "cd sub 2>&1 && git push", "cd sub > f && git push", "2>&1", "2>&1 git push", "cd sub && 2>&1",
		"git push <<E\nx\nE", "git push <<< x", "git push <(ls)",
		// Something that the shell works out.
		"git push $(ls)", "git push `ls`", "git push origin $B", "git push origin ${B}", "git push origin \"$B\"", "git push origin '$B'", "git push origin {a,b}", "git push origin ma*",
		"git push origin [m]ain", "git push origin mai?", "git push # origin", "git push origin main # x", "git push origin main #", "git push origin ma\\in", "git push $'origin'",
		"cd $HOME && git push", "cd ~ && git push", "cd su* && git push", "cd {sub,in} && git push", "cd \"$(pwd)\" && git push", "cd `pwd` && git push", "cd ~/x && git push",
		// An address or a path is not the name of a remote.
		"git push https://github.com/a/b.git", "git push git@github.com:a/b.git main", "git push ../other", "git push /tmp/x", "git push ./sub", "git push sub/deep", "git push .", "git push -x",
		"git push file:///tmp/x", "git push ext::sh", "git push .git",
		// A folder that is not there, or not in the project.
		"cd && git push", "cd - && git push", "cd -x && git push", "cd -- sub && git push", "cd -P sub && git push", "cd '' && git push", "git -C '' push", "git -C push",
		"cd .. && git push", "cd ../outside && git push", "git -C ../outside push", "cd out && git push", "git -C out push", "cd / && git push", "cd /tmp && git push",
		"cd sub/.. && git push", "cd in/.. && git push", "cd sub && git -C .. push", "cd missing && git push", "git -C missing push", "cd file && git push", "cd sub in && git push",
		"cd " + filepath.Dir(ws) + " && git push", "cd " + ws + "x && git push", "git -C '" + filepath.Join(filepath.Dir(ws), "outside") + "' push",
		"git push 'origin", "git push \"origin",
	} {
		if got, ok := ReadPush(command, ws); ok || got != (Push{}) {
			t.Errorf("%q gives %+v %v", command, got, ok)
		}
	}
}
