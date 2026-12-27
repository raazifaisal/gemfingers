package guard

import (
	"os"
	"path/filepath"
	"testing"

	"gemfingers/internal/pathid"
)

// A checkpoint takes the whole log before a command that can change what is in it. A
// command that reads it or adds a line must not pay for that.
func TestOverwritesKnowsWhatCanChangeALog(t *testing.T) {
	ws := pathid.Canonical(t.TempDir())
	for _, name := range []string{"app.log", "logs/server.log", "test/app.log", "src/app/a.js"} {
		_ = os.MkdirAll(filepath.Dir(filepath.Join(ws, name)), 0o755)
		if err := os.WriteFile(filepath.Join(ws, name), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("server.log", filepath.Join(ws, "logs/current")); err != nil {
		t.Fatal(err)
	}
	for file, commands := range map[string]map[string]bool{
		"app.log": {
			": > app.log":                                   true,
			"> app.log":                                     true,
			"echo x >app.log":                               true,
			"echo x >| app.log":                             true,
			"echo x >! app.log":                             true,
			"npm test &> app.log":                           true,
			"npm test 2>&1 >& app.log":                      true,
			"cat a <> app.log":                              true,
			`: > "app".l\og`:                                true,
			": > App.log":                                   true,
			"cat app.log; : > ./app.log":                    true,
			"cd logs && : > ../app.log":                     true,
			"f=app.log; : > $f":                             true,
			"f=app; : > $f.log":                             true,
			`for f in *.log; do : > "$f"; done`:             true,
			"ls *.log | while read f; do : > $f; done":      true,
			": > *.log":                                     true,
			": > `ls`":                                      true,
			"echo $(: > app.log)":                           true,
			"cp other app.log":                              true,
			"cp backup/* .":                                 true,
			"mv other app.log":                              true,
			"rm app.log":                                    true,
			"rm -rf *":                                      true,
			"ln -sf other app.log":                          true,
			"sed -i '' 1d app.log":                          true,
			"sed -i '' 1d $F":                               true,
			"sed -n 'w app.log' other":                      true,
			"perl -pi -e s/a/b/ *.log":                      true,
			"awk '{print > \"app.log\"}' other":             true,
			"sort -o app.log app.log":                       true,
			"uniq other app.log":                            true,
			"npm test | tee app.log":                        true,
			"npm test | tee *.log":                          true,
			"truncate -s 0 {app,b}.log":                     true,
			"dd if=/dev/null of=app.log":                    true,
			"curl -o app.log localhost":                     true,
			"sh -c ': > app.log'":                           true,
			"nohup zsh -c ': > *.log'":                      true,
			"eval ': > *.log'":                              true,
			"echo ': > app.log' | sh":                       true,
			`python3 -c "open('app.log','w')"`:              true,
			"python3 - <<'X'\nopen('app.log','w')\nX":       true,
			"bash <<X\n: > *.log\nX":                        true,
			"cat <<X\n$(: > *.log)\nX":                      true,
			"find . -name '*.log' -exec truncate -s 0 {} +": true,
			"find . -name '*.log' -delete":                  true,
			"ls | xargs truncate -s 0":                      true,
			"tar xf backup.tar":                             true,
			"git checkout -- app.log":                       true,
			"git checkout -- .":                             true,
			"git reset --hard":                              true,
			"git diff --output=app.log":                     true,
			"git stash":                                     true,
			"git stash -u && git stash drop":                true,
			"git stash; git stash clear":                    true,
			"git stash push -m x":                           true,
			"git -C . stash":                                true,
			"git add app.log && git reset -q --merge":       true,
			"git add -A; git reset -q --me HEAD":            true,
			"git reset --keep HEAD~1":                       true,
			"git read-tree -u --reset HEAD":                 true,
			"git merge --abort":                             true,
			"git checkout-index -f -a":                      true,
			`python3 -c "import glob; [open(f,'w') for f in glob.glob('*.log')]"`:                              true,
			"python3 - <<'X'\nfor f in glob.glob('*.log'): open(f, 'w')\nX":                                    true,
			`python3 -c "import os; [open(f,'w') for f in os.listdir('.') if f.endswith('.log')]"`:             true,
			"python3 - <<'X'\nfor f in Path('.').iterdir():\n    if f.suffix == \".log\": f.write_text('')\nX": true,
			`node -e "for (const f of fs.readdirSync('.')) if (f.endsWith('.log')) fs.truncateSync(f)"`:        true,
			`node -e "console.log('a.logs', '')"`:                                                              false,
			"clean() { : > app.log; }; clean":                                                                  true, // Not followed.

			"":                                       false,
			"cat app.log":                            false,
			"tail -n 20 app.log | grep -i err":       false,
			"tail -f *.log":                          false,
			"sed -n 1,20p app.log":                   false,
			"awk '{print $1}' app.log":               false,
			"sort app.log | uniq -c | head":          false,
			"wc -l < app.log":                        false,
			"timeout 5 tail -f app.log":              false,
			"echo $(tail -1 app.log)":                false,
			"echo x >> app.log":                      false,
			"echo x &>> app.log":                     false,
			"cat >> app.log <<X\nan app.log line\nX": false,
			"cat > main.go <<'X'\nopen(\"app.log\") // it's *\nX":      false,
			"go test ./... >> app.log 2>&1":                            false,
			"npm test 2>&1 | tee -a app.log":                           false,
			"tail app.log > other.txt":                                 false,
			"go test ./...":                                            false,
			"npm run build -- --port=$PORT 2>/dev/null":                false,
			"npm test > $TMPDIR/out.txt 2>&1":                          false,
			"npx eslint . && npx prettier --write 'src/**/*.ts' src/*": false,
			"cd logs && ls; pwd # not app.log":                         false,
			"mv src/app/a.js src/b.js":                                 false,
			"rm -rf dist node_modules":                                 false,
			"find . -name '*.go' | xargs grep app.log":                 false,
			"find . -name '*.log' -exec tail -1 {} +":                  false,
			"git add . && git commit -m 'read app.log'":                false,
			"git --no-pager diff app.log":                              false,
			"git status; git push":                                     false,
			"git log --oneline -5":                                     false,
			"git push -u origin main":                                  false,
			"git fetch --all --prune":                                  false,
			"git branch -a; git branch -D x":                           false,
			"git commit -qam x":                                        false,
			"git -C . status":                                          false,
			"git -c user.name=a commit -m x":                           false,
			"git --version":                                            false,
			"git reset -q; git reset --soft HEAD~1":                    false,
			"git reset -- src/app/a.js":                                false,
			"git stash list; git stash drop":                           false,
			"git checkout -b x; git switch -c y":                       false,
			"[ -s app.log ] && echo $?":                                false,
		},
		"logs/server.log": {
			"rm -rf logs":              true,
			"mv old logs/":             true,
			"cp old/server.log logs":   true,
			"cd logs && : > current":   true,
			": > logs/current":         true,
			"rm -rf lo*":               true,
			"node clean.js logs":       true,
			"node clean.js --dir=logs": true,
			"echo x > logs/*":          true,
			"rm -rf .":                 true,
			"cd src/app && truncate -s 0 ../../logs/*.log":      true,
			"cd src/app && cp new/* ../../logs/":                true,
			`python3 -c "import shutil; shutil.rmtree('logs')"`: true,
			`node -e 'fs.rmSync("./logs/", {recursive: true})'`: true,
			"npx rimraf logs":                 true,
			"npm run clean logs/":             true,
			"python3 -c 'print(\"no logs\")'": false,
			"eslint . ./src ..":               false,
			"node src/app/a.js":               false,
			"echo x > logs/other.txt":         false,
			"echo x >> logs/current; ls logs": false,
		},
		"test/app.log": { // The commands of the tool check too.
			"npm test >> test/app.log 2>&1":          false,
			"npm test":                               false,
			"go test -json ./... 1>&3":               false,
			"cd './test' && go test ./a ./b 1>&3":    false,
			"CI=true npm_config_logs_max=0 npm test": false,
			"CI=true PATH=\"node_modules/.bin:$PATH\" jest --json --outputFile=/dev/fd/3 --findRelatedTests './src/app/a.js'": false,
			"PYTHONDONTWRITEBYTECODE=1 './.venv/bin/python' -m pytest -q --junitxml=/dev/fd/3":                                false,
			"make test":                false,
			"make test > test/app.log": true,
			"make app.log":             true,
			"npx rimraf test":          true,
		},
	} {
		for command, want := range commands {
			if got := Overwrites(command, ws)(filepath.Join(ws, file)); got != want {
				t.Errorf("%s: %q gives %v", file, command, got)
			}
		}
	}
}
