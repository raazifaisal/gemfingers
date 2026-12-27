// Package gitpush is the part of "git push" that runs outside of the sandbox, with
// the Git login of the owner. It never opens the project: the new commits come to it
// as a stream, from a Git in the sandbox. It keeps a small repository of its own for
// each address, and learns only from the address itself what is new there.
package gitpush

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"os/exec"
	"path/filepath"

	"gemfingers/internal/config"
	"gemfingers/internal/gitcmd"
)

// Store does this for one workspace. Everything is in the data folder, which is
// closed to commands and file tools: push/<workspace>/<address>/ with allowed.json
// (see Allow) and repo.git.
type Store struct{ workspace string }

// Open returns the store of a workspace. It does nothing yet.
func Open(workspace string) *Store { return &Store{workspace} }

// Order is one push.
type Order struct {
	Branch string // The name at the address, without refs/heads/.
	ID     string // The full id of the commit. Empty: delete the branch.
	// Was is for a force and a delete: the id that the branch has at the address, as
	// the owner read it. When it is another one by then, Git refuses. Empty for a
	// plain push, which can only add commits.
	Was string
	// Dry sends nothing and gets only the text of Git: for a push that Git will
	// reject, and for one without anything new.
	Dry bool
}

// Result is what Git said, short and without a login.
type Result struct {
	Code int
	Text string
}

// News is what a push would bring to the address.
type News struct {
	Commits int // That no branch at the address has.
	Behind  int // Commits of this branch at the address that the new one does not have. Then only a force works.
	Found   []Finding
}

// Finding is something that the owner must know before the push.
type Finding struct {
	What   What
	Commit string // The short id.
	File   string // Empty: the message or a name in the commit, or for TooMuch the push itself.
}

// What is the kind of a Finding.
type What string

const (
	SecretFile  What = "secret_file"  // By its name.
	SecretValue What = "secret_value" // A value of a secret file, or a text with the form of a key. It is never in the Finding.
	Workflow    What = "workflow"     // In .github/workflows: it runs with the secrets of the repository.
	TooMuch     What = "too_much"     // Larger than what the server looks at.
)

// folder is where the data about one address is.
func (s *Store) folder(a Address) string {
	sum := sha256.Sum256([]byte(a))
	return filepath.Join(config.WorkspaceData("push", s.workspace), hex.EncodeToString(sum[:12]))
}

func (s *Store) repo(a Address) string { return filepath.Join(s.folder(a), "repo.git") }

// repoConfig is all that Git reads in our repository. It has the commits and the
// lists of files of the address, but not the contents of files ("promisor"), so a
// large project costs little time and disk. http.followRedirects keeps the login
// from another host.
const repoConfig = `[core]
	repositoryformatversion = 1
	bare = true
	hooksPath = /dev/null
	fsmonitor = false
[gc]
	auto = 0
[pack]
	useSparse = false
[http]
	followRedirects = false
[extensions]
	partialClone = gf
[remote "gf"]
	promisor = true
	partialCloneFilter = blob:none
`

// open makes the repository for an address when it is not there. The branches of the
// address are in refs/remote/, and refs/new/<id> are the commits that Import took. The
// file "ready" says that it is complete, and then how large it was after its first fetch.
func (s *Store) open(ctx context.Context, a Address) error {
	repo := s.repo(a)
	if _, err := os.Stat(filepath.Join(repo, "ready")); err == nil {
		return nil
	}
	if err := errors.Join(os.RemoveAll(repo), os.MkdirAll(repo, 0o700)); err != nil {
		return err
	}
	cmd, err := s.git(ctx, a, "init", "--quiet", "--bare", "--template=", repo)
	if err != nil {
		return err
	}
	if err := cmd.Run(); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(repo, "config"), []byte(repoConfig), 0o600); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(repo, "ready"), nil, 0o600)
}

// git prepares a call in our repository for an address, without network, without a
// login, and without any setting of the project or the owner.
func (s *Store) git(ctx context.Context, a Address, args ...string) (*exec.Cmd, error) {
	program, err := gitcmd.Find(s.workspace, s.repo(a))
	if err != nil {
		return nil, err
	}
	cmd := program.Command(ctx, args...)
	cmd.Env = append(cmd.Env, "GIT_NO_LAZY_FETCH=1", "GIT_NO_REPLACE_OBJECTS=1", "GIT_ALLOW_PROTOCOL=")
	return cmd, nil
}
