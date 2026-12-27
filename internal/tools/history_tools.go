package tools

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"gemfingers/internal/gitcmd"
	"gemfingers/internal/runtime"
	"gemfingers/internal/toolerr"
)

const (
	maxHistoryBytes = 10_240               // As much as run_command shows.
	maxHistoryRead  = 512 << 10            // Of the output of git, before secret files are left out.
	maxCommits      = 30                   // In a list.
	maxHits         = 100                  // Lines of a search.
	maxHitBytes     = 400                  // Of one line.
	blameLines      = 200                  // Without EndLine.
	namesInList     = 5                    // Files of one commit.
	commitFormat    = "%x00%h %ad %an: %s" // The NUL divides, because no name can hold one.
)

// HistoryIn is the input for git_history.
type HistoryIn struct {
	Action    string `json:"Action"`
	Path      string `json:"Path,omitempty"`
	Text      string `json:"Text,omitempty"`
	StartLine int    `json:"StartLine,omitempty"`
	EndLine   int    `json:"EndLine,omitempty"`
	Commit    string `json:"Commit,omitempty"`
	Full      bool   `json:"Full,omitempty"`
}

func mountHistoryTool(server *mcp.Server, rt *runtime.Runtime) {
	mcp.AddTool(server, &mcp.Tool{
		Name:        "git_history",
		Description: "Look into the Git history, read only. find_text lists the commits that added or removed a text. lines lists the commits that changed some lines of a file. blame shows who changed each line. search finds text in the files of one version. Secret files are left out.",
		Annotations: readOnlyHints("Git History"),
		InputSchema: schema([]string{"Action"},
			enumProp{"Action", "string", "What to look for.", []string{"find_text", "lines", "blame", "search"}},
			prop{"Path", "string", "Absolute path of a file. For find_text and search, a folder is possible too."},
			prop{"Text", "string", "Exact text for find_text and search."},
			prop{"StartLine", "integer", "For lines (required) and blame."},
			prop{"EndLine", "integer", "For lines and blame, inclusive."},
			prop{"Commit", "string", "The version to look at, or to start from. Default HEAD."},
			prop{"Full", "boolean", "Show whole changes: for find_text the change of Commit, for lines each change."},
		),
	}, func(ctx context.Context, req *mcp.CallToolRequest, in HistoryIn) (*mcp.CallToolResult, any, error) {
		sid := begin(ctx, rt, req, in)
		text, err := GitHistory(ctx, rt, in)
		if err != nil {
			return nil, nil, err
		}
		return textResult(ctx, rt, sid, "", "git_history", text), nil, nil
	})
}

// history is one look at a repository.
type history struct {
	ctx    context.Context
	rt     *runtime.Runtime
	git    *gitcmd.Program
	repo   string // The folder with .git in it.
	file   string // What the call is about, relative to repo. "." for all of it.
	commit string // A hash, so that no text of Gemini can be an option.
	notes  []string
}

// GitHistory answers one question about the history of the project.
func GitHistory(ctx context.Context, rt *runtime.Runtime, in HistoryIn) (string, error) {
	switch in.Action {
	case "find_text", "search":
		if in.Text == "" || strings.ContainsRune(in.Text, 0) {
			return "", toolerr.Newf("Text is required for Action %q", in.Action)
		}
	case "lines", "blame":
		if in.Path == "" {
			return "", toolerr.Newf("Path is required for Action %q", in.Action)
		}
		if in.StartLine < 0 || in.EndLine < 0 || in.EndLine > 0 && in.EndLine < in.StartLine {
			return "", toolerr.New("StartLine and EndLine must be a range such as 10 and 20")
		}
		if in.Action == "lines" && in.StartLine == 0 {
			return "", toolerr.New("StartLine is required for Action \"lines\". For all commits of a file, use run_command with git log --oneline -- and the file")
		}
	default:
		return "", toolerr.New("Action must be find_text, lines, blame, or search")
	}
	h, err := openHistory(ctx, rt, in)
	if err != nil {
		return "", err
	}
	secretValues(rt).Refresh()
	var text string
	switch in.Action {
	case "find_text":
		text, err = h.findText(in.Text, in.Full)
	case "search":
		text, err = h.search(in.Text)
	case "lines":
		text, err = h.lines(in.StartLine, max(in.EndLine, in.StartLine), in.Full)
	default:
		start := max(in.StartLine, 1)
		end := in.EndLine
		if end == 0 {
			end = start + blameLines - 1
		}
		text, err = h.blame(start, end)
	}
	if err != nil {
		return "", err
	}
	return strings.Join(append([]string{strings.TrimRight(text, "\n")}, h.notes...), "\n"), nil
}

// openHistory finds the repository around the path and the commit to start from.
func openHistory(ctx context.Context, rt *runtime.Runtime, in HistoryIn) (*history, error) {
	path := rt.Root()
	if in.Path != "" {
		var err error
		if path, err = allowed(rt, in.Path); err != nil {
			return nil, err
		}
	}
	h := &history{ctx: ctx, rt: rt, repo: path}
	for ; ; h.repo = filepath.Dir(h.repo) {
		info, err := os.Lstat(filepath.Join(h.repo, ".git"))
		if err == nil && info.IsDir() {
			break
		}
		if err == nil {
			return nil, toolerr.Newf("the .git in %s leads to another place, and git_history does not follow it. Use Git with run_command", h.repo)
		}
		if h.repo == rt.Root() {
			return nil, toolerr.Newf("there is no Git repository at %s", path)
		}
	}
	h.file, _ = filepath.Rel(h.repo, path)
	if (in.Action == "lines" || in.Action == "blame") && (h.file == "." || h.secret(h.file)) {
		return nil, toolerr.Newf("%s is a folder or a secret file. git_history shows no old lines of a secret file, because the server does not know the old values", path)
	}
	if h.file != "." && h.secret(h.file) {
		return nil, toolerr.Newf("%s is a secret file, and git_history leaves these out", path)
	}
	var err error
	if h.git, err = gitcmd.Find(rt.Root(), "/"); err != nil {
		return nil, toolerr.New(err.Error())
	}
	return h, h.resolve(in.Commit)
}

var commitName = regexp.MustCompile(`^[0-9A-Za-z_@][0-9A-Za-z_./@{}^~+-]{0,199}$`)

// resolve turns the name of a version into its hash. All later calls use the hash.
func (h *history) resolve(name string) error {
	if name == "" {
		name = "HEAD"
	}
	if !commitName.MatchString(name) {
		return toolerr.New("Commit must be one commit, branch, or tag, such as 1a2b3c4, main, or HEAD~3")
	}
	raw, _, _, err := h.run("rev-parse", "--verify", "--quiet", "--end-of-options", name+"^{commit}")
	hash := strings.TrimSpace(string(raw))
	if err != nil || len(hash) < 40 || strings.Trim(hash, "0123456789abcdef") != "" {
		return toolerr.Newf("%s is not a commit in the repository %s", name, h.repo)
	}
	h.commit = hash
	return nil
}

func (h *history) run(args ...string) (out []byte, cut, late bool, err error) {
	var cmd *exec.Cmd = h.git.Reading(h.ctx, h.repo, filepath.Join(h.repo, ".git"), args...)
	return h.rt.ReadOnly(h.ctx, cmd, maxHistoryRead)
}

// read is run for an output that goes to Gemini or into a list.
func (h *history) read(args ...string) ([]byte, error) {
	out, cut, late, err := h.run(args...)
	if cut || late {
		out = out[:bytes.LastIndexByte(out, '\n')+1] // Half a line can hold half of a secret value.
		why := "Git had more to say than the server reads"
		if late {
			why = "The time was over"
		}
		h.notes = append(h.notes, "<"+why+", so this is not everything. Name a Path or another Commit.>")
	}
	return out, err
}

// secret reports whether a file of the repository holds secrets. The server does
// not know old values, so no line of such a file may leave. That a guess at an old
// value has no hit must not show either, so nothing says that files were left out.
func (h *history) secret(name string) bool {
	return secretValues(h.rt).Secret(filepath.Join(h.repo, filepath.FromSlash(name)))
}

func literal(name string) string { return ":(top,literal)" + filepath.ToSlash(name) }

// paths limits a call to the file or folder that Gemini named.
func (h *history) paths() []string {
	if h.file == "." {
		return []string{"--"}
	}
	return []string{"--", literal(h.file)}
}

// commits runs git log -S and returns each commit with the files in which the
// number of these texts changed.
func (h *history) commits(text string, options ...string) (heads []string, files [][]string, err error) {
	args := append([]string{"log", "-S" + text, "--format=" + commitFormat, "--date=short", "--name-only", "-z", "--no-renames", "--no-ext-diff", "--no-textconv"}, options...)
	raw, cut, late, err := h.run(append(append(args, h.commit), h.paths()...)...)
	if err != nil {
		return nil, nil, err
	}
	if cut || late {
		h.notes = append(h.notes, "<The search stopped before the oldest commit. Name a Path or an older Commit.>")
	}
	// With -z a commit is: NUL, the format, NUL, then "\nname" and names, each with
	// a NUL after it. So an empty part stands before each commit.
	parts := strings.Split(string(raw), "\x00")
	for i := 0; i < len(parts); i++ {
		if parts[i] == "" && i+1 < len(parts) && parts[i+1] != "" {
			i++
			heads, files = append(heads, parts[i]), append(files, nil)
			continue
		}
		if name := strings.TrimPrefix(parts[i], "\n"); name != "" && len(heads) > 0 && !h.secret(name) {
			files[len(files)-1] = append(files[len(files)-1], name)
		}
	}
	return heads, files, nil
}

func (h *history) findText(text string, full bool) (string, error) {
	if full {
		_, files, err := h.commits(text, "--no-walk")
		if err != nil {
			return "", err
		}
		if len(files) == 0 || len(files[0]) == 0 {
			return "The commit " + h.commit[:10] + " did not add or remove this text. Without Full, find_text lists the commits that did.", nil
		}
		args := []string{"log", "--no-walk", "-p", "--format=%h %ad %an%n%n%B", "--date=short", "--no-renames", "--no-ext-diff", "--no-textconv", h.commit, "--"}
		for _, name := range files[0][:min(len(files[0]), maxHits)] {
			args = append(args, literal(name))
		}
		raw, err := h.read(args...)
		return h.show(raw), err
	}
	heads, files, err := h.commits(text)
	if err != nil {
		return "", err
	}
	var out []byte
	count := 0
	for i, head := range heads {
		if len(files[i]) == 0 {
			continue
		}
		if count++; count > maxCommits {
			h.notes = append(h.notes, fmt.Sprintf("<There are older commits. For them, give the last commit of this list with ~1 as Commit: %s~1>", first(heads[i-1])))
			break
		}
		names := files[i]
		more := ""
		if len(names) > namesInList {
			more = fmt.Sprintf(", and %d more", len(names)-namesInList)
			names = names[:namesInList]
		}
		out = append(out, head+"\n    "+strings.Join(names, ", ")+more+"\n"...)
	}
	if count == 0 {
		return "No commit up to " + h.commit[:10] + " added or removed this text.", nil
	}
	return h.show(out), nil
}

func first(line string) string {
	word, _, _ := strings.Cut(line, " ")
	return word
}

func (h *history) lines(start, end int, full bool) (string, error) {
	args := []string{"log", fmt.Sprintf("-L%d,%d:%s", start, end, filepath.ToSlash(h.file)), "--format=%h %ad %an: %s", "--date=short", "--no-renames", "--no-ext-diff", "--no-textconv"}
	if !full {
		args = append(args, "--no-patch", fmt.Sprintf("--max-count=%d", maxCommits))
	}
	raw, err := h.read(append(args, h.commit)...)
	if !full && bytes.Count(raw, []byte{'\n'}) >= maxCommits {
		h.notes = append(h.notes, "<There can be older commits. For them, give the last commit of this list with ~1 as Commit.>")
	}
	return h.show(raw), err
}

// blame looks at a commit and never at the file on the disk: for that, Git would
// start the filters that the settings of the project name.
func (h *history) blame(start, end int) (string, error) {
	raw, err := h.read([]string{"blame", "--date=short", "--no-textconv", fmt.Sprintf("-L%d,%d", start, end), h.commit, "--", filepath.ToSlash(h.file)}...)
	return h.show(raw), err
}

func (h *history) search(text string) (string, error) {
	if strings.ContainsRune(text, '\n') {
		return "", toolerr.New("search looks at single lines, so Text can have only one line")
	}
	raw, cut, late, err := h.run(append([]string{"grep", "-z", "-n", "-I", "-F", "--no-column", "--no-color", "--no-textconv", "--no-recurse-submodules", "-e", text, h.commit}, h.paths()...)...)
	if err != nil {
		return "", err
	}
	if late {
		h.notes = append(h.notes, "<The time was over before all files were looked at. Name a Path.>")
	}
	if cut {
		raw = raw[:bytes.LastIndexByte(raw, '\n')+1]
	}
	var out []byte
	count := 0
	for line := range bytes.Lines(raw) { // <hash>:<name> NUL <number> NUL or colon, and the text
		name, rest, ok := strings.Cut(string(line), "\x00")
		if name, ok = strings.CutPrefix(name, h.commit+":"); !ok || rest == "" || h.secret(name) {
			continue
		}
		if count++; count > maxHits {
			h.notes = append(h.notes, fmt.Sprintf("<Only the first %d lines are shown. Name a Path or a longer Text.>", maxHits))
			break
		}
		out = append(out, name+":"+strings.Replace(rest, "\x00", ":", 1)...)
	}
	if count == 0 {
		return "No line in the version " + h.commit[:10] + " has this text.", nil
	}
	return h.show(out), nil
}

// show returns a text without the known secret values: hide first, then cut.
func (h *history) show(raw []byte) string {
	end := len(raw)
	if end > maxHistoryBytes {
		if end = bytes.LastIndexByte(raw[:maxHistoryBytes], '\n') + 1; end == 0 {
			end = maxHistoryBytes
		}
		h.notes = append(h.notes, "<Cut at 10 KB. Name a Path, fewer lines, or another Commit.>")
	}
	var out strings.Builder
	for line := range strings.Lines(secretValues(h.rt).HideBytes(raw, 0, end)) {
		if len(line) > maxHitBytes {
			line = trimUTF8String(line, maxHitBytes) + "...\n"
		}
		out.WriteString(line)
	}
	return strings.ToValidUTF8(out.String(), "\uFFFD")
}
