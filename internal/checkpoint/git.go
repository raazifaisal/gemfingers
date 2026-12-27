package checkpoint

import (
	"bufio"
	"bytes"
	"compress/zlib"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"gemfingers/internal/gitcmd"
)

const gitTimeout = 2 * time.Minute

// askTimeout is for all questions about ignored files in one walk. It is
// shorter in a test.
var askTimeout = 10 * time.Second

// maxNamedRule is how many folders a path may have when git is asked for the
// file with the rule. Git 2.54 crashes on this question from 24 folders on.
const maxNamedRule = 20

// storeConfig is the whole configuration that git sees. The protect settings
// only stop git from writing odd file names to a work tree, which never
// happens here; without this, such a name in the project would block every save.
const storeConfig = `[core]
	repositoryformatversion = 0
	bare = true
	hooksPath = /dev/null
	fsmonitor = false
	protectNTFS = false
	protectHFS = false
[gc]
	auto = 0
`

// git runs the git program on the store. It is only a database here: file
// content goes in and out through pipes, so git never applies the attributes,
// filters, or settings of the project, and never opens the project's own .git.
type git struct {
	*gitcmd.Program
	store string
}

// create makes an empty store. The marker comes last, so an interrupted start
// is repeated.
func (g *git) create(workspace string) error {
	marker := filepath.Join(g.store, "workspace.txt")
	if _, err := os.Stat(marker); err == nil {
		return nil
	}
	if err := os.MkdirAll(filepath.Join(g.store, refDir), 0o700); err != nil {
		return err
	}
	if _, err := g.run(nil, "init", "--quiet", "--bare", "--template=", g.store); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(g.store, "config"), []byte(storeConfig), 0o600); err != nil {
		return err
	}
	return os.WriteFile(marker, []byte(workspace+"\n"), 0o600)
}

func (g *git) run(stdin io.Reader, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
	defer cancel()
	cmd := g.Command(ctx, args...)
	cmd.Stdin = stdin
	return output(ctx, cmd)
}

func output(ctx context.Context, cmd *exec.Cmd) ([]byte, error) {
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	return stdout.Bytes(), gitError(ctx, err, stderr.String())
}

func gitError(ctx context.Context, err error, stderr string) error {
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return errors.New("git took too long and was stopped.")
	}
	text := strings.TrimSpace(stderr)
	if len(text) > 400 {
		text = text[:400]
	}
	return fmt.Errorf("git failed: %s (%w)", text, err)
}

// ignored asks git which of the paths the project ignores, and returns the file
// with the rule for each of them. All paths are in equally deep folders. This
// is the only call that looks at the workspace, and it only reads the ignore
// files. The caller has checked that none of them is a named pipe. A command
// can still change one at this moment, and some patterns take git very long, so
// this call has a short time limit.
func (g *git) ignored(workspace, exclude string, paths []string, limit time.Duration) (map[string]string, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	args := []string{"-c", "core.excludesFile=" + exclude, "-c", "core.bare=false", "check-ignore", "--no-index", "-z", "--stdin"}
	named := strings.Count(paths[0], "/") <= maxNamedRule
	if named {
		args = append(args, "--verbose")
	}
	cmd := g.Command(ctx, args...)
	cmd.Dir = workspace
	// check-ignore does not accept literal path mode. The "./" does the same: no
	// name can then start with the ":" of a git pattern.
	cmd.Env = append(cmd.Env, "GIT_WORK_TREE="+workspace, "GIT_LITERAL_PATHSPECS=0")
	cmd.Stdin = strings.NewReader("./" + strings.Join(paths, "\x00./") + "\x00")
	out, err := output(ctx, cmd)
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 { // Nothing is ignored.
		err = nil
	}
	found := map[string]string{}
	if !named {
		for _, name := range strings.Split(string(out), "\x00") {
			found[strings.TrimPrefix(name, "./")] = "an ignore file"
		}
		return found, err
	}
	// For each path: the file with the rule, the line, the pattern, and the path.
	for fields := strings.Split(string(out), "\x00"); len(fields) >= 4; fields = fields[4:] {
		source, pattern, name := fields[0], fields[2], strings.TrimPrefix(fields[3], "./")
		if strings.HasPrefix(pattern, "!") { // This rule says: do not ignore.
			continue
		}
		if source == exclude {
			source = excludeFile
		}
		found[name] = source
	}
	return found, err
}

// index lists the names in an index file.
func (g *git) index(file string) ([]string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
	defer cancel()
	cmd := g.Command(ctx, "ls-files", "-z")
	cmd.Env = append(cmd.Env, "GIT_INDEX_FILE="+file)
	out, err := output(ctx, cmd)
	return strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00"), err
}

// blobID is the name that git gives to a file content.
func blobID(data []byte) string {
	sum := sha1.New()
	fmt.Fprintf(sum, "blob %d\x00", len(data))
	sum.Write(data)
	return hex.EncodeToString(sum.Sum(nil))
}

// importer writes one checkpoint through "git fast-import". The program starts
// with the first write, so a save without changes starts nothing.
type importer struct {
	git    *git
	cancel context.CancelFunc
	ctx    context.Context
	cmd    *exec.Cmd
	in     *bufio.Writer
	pipe   io.Closer
	out    bytes.Buffer
	errs   bytes.Buffer
}

func (w *importer) start() error {
	if w.cmd != nil {
		return nil
	}
	w.ctx, w.cancel = context.WithTimeout(context.Background(), gitTimeout)
	cmd := w.git.Command(w.ctx, "fast-import", "--quiet", "--done")
	cmd.Stdout, cmd.Stderr = &w.out, &w.errs
	pipe, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	w.cmd, w.pipe, w.in = cmd, pipe, bufio.NewWriterSize(pipe, 1<<16)
	return nil
}

// looseSize is the size from which a content gets a file of its own at once.
const looseSize = 64 << 10

func (w *importer) blob(id string, data []byte) error {
	if len(data) >= looseSize {
		return w.git.loose(id, data)
	}
	if err := w.start(); err != nil {
		return err
	}
	fmt.Fprintf(w.in, "blob\ndata %d\n", len(data))
	w.in.Write(data)
	_, err := w.in.WriteString("\n")
	return err
}

// loose writes a content in the format that Git has for single objects. Through
// "git fast-import" the disk would get it twice: Git makes a pack first, and then
// takes a pack with few objects apart again. "git prune" removes the temporary
// file of an interrupted write, because of its name.
func (g *git) loose(id string, data []byte) error {
	name := filepath.Join(g.store, "objects", id[:2], id[2:])
	if _, err := os.Stat(name); err == nil {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(name), "tmp_obj_*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	out, _ := zlib.NewWriterLevel(file, zlib.BestSpeed) // The level that Git uses here.
	fmt.Fprintf(out, "blob %d\x00", len(data))
	_, err = out.Write(data)
	if err = errors.Join(err, out.Close(), file.Chmod(0o400), file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), name)
}

// commit stores a checkpoint without a parent, so that each one can be deleted
// alone. It starts from the files of the tree base and returns the new tree.
func (w *importer) commit(ref, message, base string, now map[string]entry, changed, removed []string) (string, error) {
	if err := w.start(); err != nil {
		return "", err
	}
	fmt.Fprintf(w.in, "commit %s\nmark :1\ncommitter checkpoint <checkpoint@localhost> %d +0000\ndata %d\n%s\n",
		ref, time.Now().Unix(), len(message), message)
	if base != "" {
		fmt.Fprintf(w.in, "M 040000 %s \n", base)
	}
	for _, path := range removed {
		fmt.Fprintf(w.in, "D %s\n", quotePath(path))
	}
	for _, path := range changed {
		fmt.Fprintf(w.in, "M %s %s %s\n", now[path].mode, now[path].id, quotePath(path))
	}
	fmt.Fprint(w.in, "\nls :1 \"\"\ndone\n")
	flushErr := w.in.Flush()
	_ = w.pipe.Close()
	err := gitError(w.ctx, w.cmd.Wait(), w.errs.String())
	w.cancel()
	w.cmd = nil
	if err = errors.Join(err, flushErr); err != nil {
		w.git.cleanUp()
		return "", err
	}
	fields := strings.Fields(w.out.String()) // "040000 tree <id>"
	if len(fields) < 3 {
		return "", fmt.Errorf("git gave no tree: %q", w.out.String())
	}
	return fields[2], nil
}

// stop ends an import that was not committed.
func (w *importer) stop() {
	if w.cmd == nil {
		return
	}
	w.cancel()
	_ = w.cmd.Wait()
	w.cmd = nil
	w.git.cleanUp()
}

// cleanUp removes what an interrupted import leaves behind.
func (g *git) cleanUp() {
	for _, pattern := range []string{"objects/pack/tmp_*", "fast_import_crash_*"} {
		names, _ := filepath.Glob(filepath.Join(g.store, filepath.FromSlash(pattern)))
		for _, name := range names {
			_ = os.Remove(name)
		}
	}
}

func quotePath(path string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`).Replace(path) + `"`
}

// reader fetches file contents from the store.
type reader struct {
	cancel context.CancelFunc
	cmd    *exec.Cmd
	in     io.WriteCloser
	out    *bufio.Reader
}

func (g *git) reader() (*reader, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*gitTimeout)
	cmd := g.Command(ctx, "cat-file", "--batch")
	in, err := cmd.StdinPipe()
	if err == nil {
		var out io.ReadCloser
		if out, err = cmd.StdoutPipe(); err == nil {
			if err = cmd.Start(); err == nil {
				return &reader{cancel: cancel, cmd: cmd, in: in, out: bufio.NewReader(out)}, nil
			}
		}
	}
	cancel()
	return nil, err
}

func (r *reader) read(id string) ([]byte, error) {
	if _, err := io.WriteString(r.in, id+"\n"); err != nil {
		return nil, err
	}
	var gotID, kind string
	var size int
	if _, err := fmt.Fscanf(r.out, "%s %s %d\n", &gotID, &kind, &size); err != nil || kind != "blob" || size > maxFileBytes {
		return nil, fmt.Errorf("the saved content %s cannot be read", id)
	}
	data := make([]byte, size+1) // A line end follows the content.
	if _, err := io.ReadFull(r.out, data); err != nil {
		return nil, err
	}
	return data[:size], nil
}

func (r *reader) close() {
	_ = r.in.Close()
	_ = r.cmd.Wait()
	r.cancel()
}
