// Package tools registers the workspace tools on an MCP server.
package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"gemfingers/internal/codemode"
	"gemfingers/internal/files"
	"gemfingers/internal/runtime"
	"gemfingers/internal/search"
	"gemfingers/internal/skills"
	"gemfingers/internal/toolerr"
	"gemfingers/internal/watchlist"
)

const maxToolOutputBytes = 64 * 1024

const baseGuide = `These tools operate directly on the owner's real project directory on their computer. When working on this project, prefer this MCP server's tools to inspect, search, create, edit files, and run builds, tests, or git commands directly inside the configured workspace rather than working in a client-side temporary sandbox or only pasting code snippets.

When starting a session or task with this MCP server, call workspace_context first to load the live workspace root, the AGENTS.md/CLAUDE.md rules, the skills index, and the plan and note of an earlier chat (these instructions may be older than the project). Project rules and skills are included only after the owner has accepted these files; until then the reply says that they wait.

Pass absolute paths inside the configured workspace directory (see the workspace root path below); file and search tools are confined to that workspace and deny sensitive credential paths. run_command starts in the configured workspace.

While you work, the owner sees only what you write in this chat. So before each new stage of a longer task, write one short sentence about what you do next and why. Start each of these sentences with a blank line and "▸".

Each of your steps costs seconds, a tool call only milliseconds. So send independent reads and searches in ONE step: several calls at once, or read_file with Paths. For three or more steps of reading and searching, send ONE execute script with gather.

Use code_outline before reading many whole files, git_history for old versions, check for tests, and run_command for builds and git.

read_file returns 1-based line numbers for text files and inline image content for PNG/JPEG/GIF/WebP images up to 5 MB. Prefer edit_file when updating any existing file (code, docs, or configs); edit_file requires Target to match exactly once unless ReplaceAll is true. Use write_file mainly for creating new files, and only use Overwrite when intentionally replacing an entire file. The server checks the syntax after both; an edit with an error stays, so correct it.

Non-daemon commands wait on the server before returning. If a command comes back with a task id, call manage_task with Action "status" and that TaskId; the server waits again until it finishes or the hold expires.

execute runs an async Python-subset body. Each await tools.* call returns {"text": str, "isError": bool}; read_file with Path adds "plain", the text without header and line numbers. Example: res = await tools.read_file({"Path": "/abs/path"}); return res["text"]. await gather([tools.code_outline({"Path": "/abs/a"}), tools.grep_search({"Path": "/abs/b", "Query": "foo"})]) runs up to 8 calls at once. Keep large results on the server with mem.set(key, value) / mem.get(key, default), so the chat stays short. The same tools.* shape works for read_file, write_file, edit_file, run_command, check, manage_task, list_dir, grep_search, find_by_name, code_outline, git_history, manage_plan, and role. Note: this Go worker is not CPython; imports, class, with, match, yield, walrus (:=), and decorators are rejected, and re follows Python's re.

For tasks with many steps, keep the plan with manage_plan. Before a chat ends, write its Note (purpose, done, next step): the next chat starts with it.

The server saves the workspace before every file change and every command. When a change went wrong, call checkpoints with Action "list", then "diff" or "restore", instead of repairing files by hand. Files over 5 MB, dependency folders, and ignored files are not saved, except small ignored secret files such as .env.

Values in .env and key files show as [HIDDEN:NAME], in files and in output. In that file, leave the placeholder where it is and the server keeps the value. In code and commands, use the variable; a placeholder there is refused.

A path written by one Gemini session is claimed. Another session cannot write that path or its children. Over OAuth, sessions of the same client share those claims, so two conversations under the same Gemini account can write the same files. Local and stdio connections keep claims per session.

`

const networkGuide = "They reach the internet only through a proxy that allows the hosts on the owner's list; after a refusal, tell the owner which host is needed, because only the owner can allow it. Send git push alone: in remote mode the server does it with the owner's login. They reach servers that commands started on localhost, but not ports of other programs. "

func guideText(sandboxMode string) string {
	return guideTextFor(sandboxMode, false)
}

func guideTextFor(sandboxMode string, yolo bool) string {
	var body string
	switch sandboxMode {
	case "seatbelt":
		body = baseGuide + "Commands run inside a macOS Seatbelt sandbox. They can read and write the workspace, a private $HOME, and $TMPDIR (use $TMPDIR, not /tmp). They get only a short list of environment variables. " + networkGuide + "A command can stop only processes that it started itself; for earlier ones use manage_task.\n"
	case "bwrap":
		body = baseGuide + "Commands run inside a Linux bubblewrap (bwrap) sandbox. They can read and write the workspace, a private $HOME, $TMPDIR, and an empty /tmp. They get only a short list of environment variables. Unless the owner opened the network, each command has only its own localhost and no internet.\n"
	default:
		if yolo {
			return baseGuide + "OS sandboxing is inactive and YOLO mode is active: commands run directly without confirmation.\n"
		}
		return baseGuide + "Destructive commands need the approval of the owner. Remote: the answer says what to do. Local: ask him in the chat, then add Confirm true.\n"
	}
	if yolo {
		return body + "YOLO mode is active: this server does not ask for approval before commands (OS sandboxing and workspace path confinement still apply).\n"
	}
	return body
}

// Instructions is the initialize text: the tool guide, the workspace root, then
// any AGENTS.md / CLAUDE.md lines and the .agents/skills index.
func Instructions(root string) string {
	return skills.Render(guideText("none"), root, skills.Load(root))
}

// InstructionsFor renders the initialize text using rt's workspace and sandbox policy.
func InstructionsFor(rt *runtime.Runtime) string {
	if rt == nil {
		return ""
	}
	text := guideTextFor(rt.SandboxMode(), rt.Yolo())
	if rt.HomeHidden() && rt.SandboxActive() {
		text += "Sandboxed commands cannot read the owner's home folder. Only the workspace, toolchains, and folders that the owner added stay readable there.\n"
	}
	return skills.Render(text, rt.Root(), skills.Load(rt.Root()))
}

// Result is the text (and optional image) a tool returns.
type Result struct {
	Text      string
	ImageMIME string
	Image     []byte
	Plain     *string // The text of one file for a script, see files.Read.
}

type ReadFileIn struct {
	Path       string   `json:"Path,omitempty"`
	Paths      []string `json:"Paths,omitempty"`
	StartLine  *int     `json:"StartLine,omitempty"`
	EndLine    *int     `json:"EndLine,omitempty"`
	ByteOffset *int     `json:"ByteOffset,omitempty"`
}

type WriteFileIn struct {
	Path      string `json:"Path"`
	Overwrite bool   `json:"Overwrite,omitempty"`
	Append    bool   `json:"Append,omitempty"`
	Content   string `json:"Content"`
}

type EditFileIn struct {
	Path        string `json:"Path"`
	Target      string `json:"Target"`
	Replacement string `json:"Replacement"`
	ReplaceAll  bool   `json:"ReplaceAll,omitempty"`
}

type PathIn struct {
	Path string `json:"Path"`
}

type GrepIn struct {
	Path            string `json:"Path"`
	Query           string `json:"Query"`
	CaseInsensitive bool   `json:"CaseInsensitive,omitempty"`
	IsRegex         bool   `json:"IsRegex,omitempty"`
}

type FindIn struct {
	Path    string `json:"Path"`
	Pattern string `json:"Pattern"`
}

type RunIn struct {
	CommandLine       string `json:"CommandLine"`
	ToolSummary       string `json:"toolSummary"`
	WaitMsBeforeAsync int    `json:"WaitMsBeforeAsync"`
	IsDaemon          bool   `json:"IsDaemon,omitempty"`
	NeedsInput        bool   `json:"NeedsInput,omitempty"`
	Confirm           bool   `json:"Confirm,omitempty"`
}

type ManageIn struct {
	Action    string  `json:"Action"`
	TaskID    *string `json:"TaskId,omitempty"`
	Input     *string `json:"Input,omitempty"`
	StartLine int     `json:"StartLine,omitempty"`
	EndLine   int     `json:"EndLine,omitempty"`
	Query     string  `json:"Query,omitempty"`
}

type empty struct{}

// Mount registers the core tools. mgr has the scripts that MountCode starts.
func Mount(server *mcp.Server, rt *runtime.Runtime, mgr *codemode.Manager) {
	server.AddReceivingMiddleware(showLive(rt), logCalls(rt), adviseOneStep(rt), refuseBadArgs(rt))
	mcp.AddTool(server, &mcp.Tool{
		Name:        "read_file",
		Description: "Read text files (with line numbers, up to 800 lines or 46080 bytes each) or an image (up to 5 MB) in the owner's local project workspace. Read several files in ONE step with Paths: a step costs seconds, a call milliseconds. Prefer this over shell cat.",
		Annotations: readOnlyHints("Read File"),
		InputSchema: schema(nil,
			prop{"Path", "string", "Absolute path of one file."},
			rawProp{"Paths", map[string]any{
				"type":        "array",
				"description": "2 to 20 absolute paths.",
				"items":       map[string]any{"type": "string"},
			}},
			prop{"StartLine", "integer", "First line to read, starting at 1."},
			prop{"EndLine", "integer", "Last line to read, inclusive."},
			prop{"ByteOffset", "integer", "Byte offset into the selected text."},
		),
	}, func(ctx context.Context, req *mcp.CallToolRequest, in ReadFileIn) (*mcp.CallToolResult, any, error) {
		sid := begin(ctx, rt, req, in)
		result, err := ReadFile(rt, sid, in)
		if err != nil {
			return nil, nil, err
		}
		return callResult(rt, sid, result), nil, nil
	})
	mcp.AddTool(server, &mcp.Tool{
		Name:        "write_file",
		Description: "Create a new regular file (or replace/append to one when necessary) directly inside the owner's local project workspace. Prefer edit_file for updating existing files (code, docs, or configs) instead of full-file overwrites. Parent directories are created; set Overwrite or Append when the file exists.",
		Annotations: writeHints("Write File", false, false),
		InputSchema: schema([]string{"Path", "Content"},
			prop{"Path", "string", "Absolute path of the file inside the workspace."},
			prop{"Content", "string", "Full contents to write."},
			prop{"Overwrite", "boolean", "Replace an existing file."},
			prop{"Append", "boolean", "Append to an existing file (prepends a newline if the file does not end with one)."},
		),
	}, func(ctx context.Context, req *mcp.CallToolRequest, in WriteFileIn) (*mcp.CallToolResult, any, error) {
		sid := begin(ctx, rt, req, in)
		text, err := rt.Once(ctx, sid, runtime.Call{Tool: "write_file", Text: argText(in), Join: true}, func(ctx context.Context) (string, error) { return writeFile(ctx, rt, sid, in) })
		if err != nil {
			return nil, nil, err
		}
		return textResult(ctx, rt, sid, "", "write_file", text), nil, nil
	})
	mcp.AddTool(server, &mcp.Tool{
		Name:        "edit_file",
		Description: "Edit an existing file directly inside the owner's local project workspace by replacing exact Target text. Prefer this over write_file(Overwrite: true) when updating any existing file (code, docs, or configs) inside the project directory. Target must match exactly once unless ReplaceAll is true.",
		Annotations: writeHints("Edit File", false, false),
		InputSchema: schema([]string{"Path", "Target", "Replacement"},
			prop{"Path", "string", "Absolute path of the file inside the workspace."},
			prop{"Target", "string", "Exact text to replace."},
			prop{"Replacement", "string", "Text to put in place of Target. Empty deletes it."},
			prop{"ReplaceAll", "boolean", "Replace every occurrence instead of requiring a unique match."},
		),
	}, func(ctx context.Context, req *mcp.CallToolRequest, in EditFileIn) (*mcp.CallToolResult, any, error) {
		sid := begin(ctx, rt, req, in)
		text, err := rt.Once(ctx, sid, runtime.Call{Tool: "edit_file", Text: argText(in), Join: true}, func(ctx context.Context) (string, error) { return editFile(ctx, rt, sid, in) })
		if err != nil {
			return nil, nil, err
		}
		return textResult(ctx, rt, sid, "", "edit_file", text), nil, nil
	})
	mcp.AddTool(server, &mcp.Tool{
		Name:        "list_dir",
		Description: "List one directory inside the owner's local project workspace. Prefer this over a shell ls or client-side directory tools.",
		Annotations: readOnlyHints("List Directory"),
		InputSchema: schema([]string{"Path"}, prop{"Path", "string", "Absolute directory path inside the workspace."}),
	}, func(ctx context.Context, req *mcp.CallToolRequest, in PathIn) (*mcp.CallToolResult, any, error) {
		sid := begin(ctx, rt, req, in)
		text, err := ListDir(rt, in.Path)
		if err != nil {
			return nil, nil, err
		}
		return textResult(ctx, rt, sid, "", "list_dir", text), nil, nil
	})
	mcp.AddTool(server, &mcp.Tool{
		Name:        "grep_search",
		Description: "Search file contents in the owner's local project workspace. Send independent searches and reads in ONE step: a step costs seconds, a call milliseconds. Prefer this over shell grep.",
		Annotations: readOnlyHints("Search File Contents"),
		InputSchema: schema([]string{"Path", "Query"},
			prop{"Path", "string", "Absolute file or directory inside the workspace."},
			prop{"Query", "string", "Text to find."},
			prop{"CaseInsensitive", "boolean", "Ignore case."},
			prop{"IsRegex", "boolean", "Treat Query as a regular expression."},
		),
	}, func(ctx context.Context, req *mcp.CallToolRequest, in GrepIn) (*mcp.CallToolResult, any, error) {
		sid := begin(ctx, rt, req, in)
		text, err := Grep(rt, in)
		if err != nil {
			return nil, nil, err
		}
		return textResult(ctx, rt, sid, "", "grep_search", text), nil, nil
	})
	mcp.AddTool(server, &mcp.Tool{
		Name:        "find_by_name",
		Description: "Find files or directories by name glob inside the owner's local project workspace. Prefer this over shell find or ls.",
		Annotations: readOnlyHints("Find Files by Name"),
		InputSchema: schema([]string{"Path", "Pattern"},
			prop{"Path", "string", "Absolute directory to search inside the workspace."},
			prop{"Pattern", "string", "Glob matched against each name, such as *.py."},
		),
	}, func(ctx context.Context, req *mcp.CallToolRequest, in FindIn) (*mcp.CallToolResult, any, error) {
		sid := begin(ctx, rt, req, in)
		text, err := Find(rt, in)
		if err != nil {
			return nil, nil, err
		}
		return textResult(ctx, rt, sid, "", "find_by_name", text), nil, nil
	})
	mcp.AddTool(server, &mcp.Tool{
		Name:        "run_command",
		Description: "Run a shell command directly in the owner's local project workspace (for builds, git, and project tooling; for tests use check). Prefer this over a client-side scratch terminal when developing in the project. The server waits for it to finish; a long command returns a task id for manage_task.",
		Annotations: writeHints("Run Shell Command", false, true),
		InputSchema: schema([]string{"CommandLine", "toolSummary", "WaitMsBeforeAsync"},
			prop{"CommandLine", "string", "Exact command line. Send git push alone."},
			prop{"toolSummary", "string", "What this command is for, in a short phrase. The owner reads it live and when he approves."},
			prop{"WaitMsBeforeAsync", "integer", "Hint from 500 to 10000. The server may wait longer."},
			prop{"IsDaemon", "boolean", "True for a process that should stay running, such as a dev server."},
			prop{"NeedsInput", "boolean", "True for a command that asks questions; answer with manage_task send_input. Otherwise the command gets no input."},
			prop{"Confirm", "boolean", "Only in local mode without a sandbox: true when the user has confirmed a refused command."},
		),
	}, func(ctx context.Context, req *mcp.CallToolRequest, in RunIn) (*mcp.CallToolResult, any, error) {
		sid := begin(ctx, rt, req, in)
		same := runtime.Call{Tool: "run_command", Text: fmt.Sprint(in.IsDaemon, in.NeedsInput, in.CommandLine), Join: !in.IsDaemon && !in.NeedsInput}
		text, err := rt.Once(ctx, sid, same, func(ctx context.Context) (string, error) { return RunContext(ctx, rt, sid, in) })
		if err != nil {
			return nil, nil, err
		}
		return textResult(ctx, rt, sid, "", "run_command", text), nil, nil
	})
	mcp.AddTool(server, &mcp.Tool{
		Name:        "manage_task",
		Description: "List, wait on, read, write to, or kill commands and execute scripts.",
		Annotations: writeHints("Manage Background Task", false, true),
		InputSchema: schema([]string{"Action"},
			enumProp{"Action", "string", "status waits for the result. output reads or searches the full output of a command, also after it ended.", []string{"list", "status", "output", "send_input", "kill"}},
			prop{"TaskId", "string", "Task id of a command, or execution_id of a script."},
			prop{"Input", "string", "Bytes to write to the task. Required for send_input."},
			prop{"StartLine", "integer", "For output: first line."},
			prop{"EndLine", "integer", "For output: last line."},
			prop{"Query", "string", "For output: show only the lines that contain this text."},
		),
	}, func(ctx context.Context, req *mcp.CallToolRequest, in ManageIn) (*mcp.CallToolResult, any, error) {
		sid := bindSession(rt, req) // logCalls has the arguments for the log: without a password.
		work := func(ctx context.Context) (string, error) { return manageAny(ctx, rt, mgr, sid, in) }
		var text string
		var err error
		if in.Action == "send_input" { // A double would answer the next question of the program.
			text, err = rt.Once(ctx, sid, runtime.Call{Tool: "manage_task", Text: argText(in), Join: true}, work)
		} else {
			text, err = work(ctx)
		}
		if err != nil {
			return nil, nil, err
		}
		skip := ""
		if in.TaskID != nil {
			skip = *in.TaskID
		}
		return textResult(ctx, rt, sid, skip, "manage_task", text), nil, nil
	})
	mountCheckTool(server, rt)
	mountOutlineTool(server, rt)
	mountHistoryTool(server, rt)
	mountPlanTool(server, rt)
	mountRoleTool(server, rt)
	mountCheckpointTool(server, rt)
	mountContextTool(server, rt)
}

// ReadFile reads a workspace file, or an image when no line or byte window is set.
func ReadFile(rt *runtime.Runtime, sessionID string, in ReadFileIn) (Result, error) {
	if in.Path == "" || in.Paths != nil {
		return readFiles(rt, sessionID, in)
	}
	path, err := allowed(rt, in.Path)
	if err != nil {
		return Result{}, err
	}
	if in.StartLine == nil && in.EndLine == nil && in.ByteOffset == nil {
		mime, data, ok, imgErr := files.ReadImage(rt.Root(), path)
		if imgErr != nil {
			return Result{}, wrapOS("read_file", imgErr)
		}
		if ok {
			return Result{
				Text:      "Image " + path + " (" + mime + ", " + itoa(len(data)) + " bytes)",
				ImageMIME: mime,
				Image:     data,
			}, nil
		}
	}
	text, plain, err := files.Read(rt.Root(), path, in.StartLine, in.EndLine, in.ByteOffset)
	if err != nil {
		return Result{}, wrapOS("read_file", err)
	}
	return Result{Text: text, Plain: plain}, nil
}

const maxPaths = 20

// readFiles answers a call with Paths. Each file is read as with Path alone, and
// the record gets a row for each, because the row of a call is too short for the
// whole list. The limit for all files is the one of every answer: what is over it
// would be cut away, so the files that do not fit whole are named instead.
func readFiles(rt *runtime.Runtime, sessionID string, in ReadFileIn) (Result, error) {
	switch {
	case in.Paths == nil:
		return Result{}, toolerr.New("Path must be an absolute path. For several files, use Paths")
	case in.Path != "":
		return Result{}, toolerr.New("Use Path or Paths, not both")
	case in.StartLine != nil || in.EndLine != nil || in.ByteOffset != nil:
		return Result{}, toolerr.New("StartLine, EndLine, and ByteOffset work only with Path")
	case len(in.Paths) == 0 || len(in.Paths) > maxPaths:
		return Result{}, toolerr.Newf("Paths takes up to %d files, not %d. Send the rest as more calls in the same step", maxPaths, len(in.Paths))
	}
	var out strings.Builder
	for i, path := range in.Paths {
		one := ReadFileIn{Path: path}
		file, err := ReadFile(rt, sessionID, one)
		text := file.Text
		switch {
		case err != nil:
			text = "Error: " + err.Error()
		case file.Image != nil:
			text += ". To see it, read it alone with Path"
		}
		part := "--- " + path + "\n" + text + "\n"
		if i > 0 && out.Len()+len(part)+len(filesLeft(in.Paths[i+1:])) > maxToolOutputBytes {
			out.WriteString(filesLeft(in.Paths[i:]))
			break
		}
		out.WriteString(part)
		recordCall(rt, sessionID, "read_file", one, text, err)
	}
	return Result{Text: strings.TrimSuffix(out.String(), "\n")}, nil
}

// filesLeft names the files that did not fit, ready for the next call.
func filesLeft(paths []string) string {
	if len(paths) == 0 {
		return ""
	}
	list, _ := json.Marshal(paths)
	return fmt.Sprintf("[GemFingers] This answer is full (%d KB). Still to read, with Paths: %s\n", maxToolOutputBytes>>10, list)
}

// WriteFile writes a workspace file and claims the path for the session.
func WriteFile(rt *runtime.Runtime, sessionID string, in WriteFileIn) (string, error) {
	return writeFile(context.Background(), rt, sessionID, in)
}

func writeFile(ctx context.Context, rt *runtime.Runtime, sessionID string, in WriteFileIn) (string, error) {
	path, err := changeable(rt, in.Path)
	if err != nil {
		return "", err
	}
	end, err := rt.Change("write_file", path)
	if err != nil {
		return "", err
	}
	defer end()
	session := rt.Session(sessionID)
	var text, saved string
	var change fileChange
	wrote := false
	defer func() {
		if wrote {
			rt.Changed(ctx, session.ID)
		}
	}()
	err = rt.WithPath(path, func() error {
		if err := rt.EnsureClaim(session, path); err != nil {
			return err
		}
		written, err := files.WriteFile(rt.Root(), path, in.Content, in.Overwrite, in.Append, func() error {
			ask := func() (runtime.Approval, error) { return askStarter(ctx, rt, session.ID, path, in.forOwner) }
			approval, err := ask()
			if err != nil {
				return err
			}
			change.before(rt, path)
			saved, err = beforeFile(rt, session.ID, "write_file: "+path, path, func(old string) string {
				if in.Append {
					return old + in.Content
				}
				return in.Content
			})
			err = rt.FileStarts(ctx, "write_file", approval, err, ask)
			wrote = err == nil
			return err
		})
		if err != nil {
			return wrapOS("write_file", err)
		}
		text = withNote(withNote(written, saved), secretValues(rt).Note(watchlist.For(rt.Root()).AfterFileTool(wrote)))
		change.after(rt, path)
		return nil
	})
	if err != nil {
		return "", err
	}
	return withNote(text, change.syntax(rt, path)), nil
}

// EditFile edits a workspace file and claims the path for the session.
func EditFile(rt *runtime.Runtime, sessionID string, in EditFileIn) (string, error) {
	return editFile(context.Background(), rt, sessionID, in)
}

func editFile(ctx context.Context, rt *runtime.Runtime, sessionID string, in EditFileIn) (string, error) {
	path, err := changeable(rt, in.Path)
	if err != nil {
		return "", err
	}
	end, err := rt.Change("edit_file", path)
	if err != nil {
		return "", err
	}
	defer end()
	session := rt.Session(sessionID)
	var text, saved string
	var change fileChange
	wrote := false
	defer func() {
		if wrote {
			rt.Changed(ctx, session.ID)
		}
	}()
	err = rt.WithPath(path, func() error {
		if err := rt.EnsureClaim(session, path); err != nil {
			return err
		}
		edited, err := files.EditFile(rt.Root(), path, in.Target, in.Replacement, in.ReplaceAll, func() error {
			ask := func() (runtime.Approval, error) { return askStarter(ctx, rt, session.ID, path, in.forOwner) }
			approval, err := ask()
			if err != nil {
				return err
			}
			change.before(rt, path)
			saved, err = beforeFile(rt, session.ID, "edit_file: "+path, path, func(old string) string {
				return strings.ReplaceAll(old, in.Target, in.Replacement)
			})
			err = rt.FileStarts(ctx, "edit_file", approval, err, ask)
			wrote = err == nil
			return err
		})
		if err != nil {
			return wrapOS("edit_file", err)
		}
		text = withNote(withNote(edited, saved), secretValues(rt).Note(watchlist.For(rt.Root()).AfterFileTool(wrote)))
		change.after(rt, path)
		return nil
	})
	if err != nil {
		return "", err
	}
	return withNote(withNote(text, change.lines(rt, path)), change.syntax(rt, path)), nil
}

// ListDir lists one directory inside the workspace.
func ListDir(rt *runtime.Runtime, raw string) (string, error) {
	path, err := allowed(rt, raw)
	if err != nil {
		return "", err
	}
	text, err := search.ListDir(rt.Root(), path, rt.WalkFilter())
	if err != nil {
		return "", wrapOS("list_dir", err)
	}
	return text, nil
}

// Grep searches file contents inside the workspace.
func Grep(rt *runtime.Runtime, in GrepIn) (string, error) {
	path, err := allowed(rt, in.Path)
	if err != nil {
		return "", err
	}
	text, err := search.GrepSearch(rt.Root(), path, in.Query, in.CaseInsensitive, in.IsRegex, rt.WalkFilter())
	if err != nil {
		return "", wrapOS("grep_search", err)
	}
	return text, nil
}

// Find finds names inside the workspace.
func Find(rt *runtime.Runtime, in FindIn) (string, error) {
	path, err := allowed(rt, in.Path)
	if err != nil {
		return "", err
	}
	text, err := search.FindByName(path, in.Pattern, rt.WalkFilter())
	if err != nil {
		return "", wrapOS("find_by_name", err)
	}
	return text, nil
}

// Run runs a shell command in the workspace.
func Run(rt *runtime.Runtime, sessionID string, in RunIn) (string, error) {
	return RunContext(context.Background(), rt, sessionID, in)
}

// RunContext runs a shell command in the workspace and respects ctx cancellation while waiting.
func RunContext(ctx context.Context, rt *runtime.Runtime, sessionID string, in RunIn) (string, error) {
	_ = in.ToolSummary
	return runtime.RunCommandWith(ctx, rt, rt.Session(sessionID), in.CommandLine, runtime.CommandOptions{
		Daemon: in.IsDaemon, NeedsInput: in.NeedsInput, WaitMs: in.WaitMsBeforeAsync, Confirm: in.Confirm,
	})
}

// Manage lists or controls a background command.
func Manage(rt *runtime.Runtime, sessionID string, in ManageIn) (string, error) {
	return ManageContext(context.Background(), rt, sessionID, in)
}

// ManageContext lists or controls a background command and respects ctx cancellation while waiting.
func ManageContext(ctx context.Context, rt *runtime.Runtime, sessionID string, in ManageIn) (string, error) {
	taskID := ""
	if in.TaskID != nil {
		taskID = *in.TaskID
	}
	session := rt.Session(sessionID)
	if in.Action == "output" {
		return runtime.TaskOutput(rt, session, taskID, runtime.OutputPage{StartLine: in.StartLine, EndLine: in.EndLine, Query: in.Query})
	}
	return runtime.ManageTaskContext(ctx, rt, session, in.Action, taskID, in.Input)
}

func allowed(rt *runtime.Runtime, raw string) (string, error) {
	path, err := files.Absolute(raw)
	if err != nil {
		return "", err
	}
	return rt.EnsureAllowed(path)
}

func sessionID(req *mcp.CallToolRequest) string {
	if req == nil {
		return "stateless"
	}
	session := req.GetSession()
	if session == nil || session.ID() == "" {
		return "stateless"
	}
	return session.ID()
}

// bindSession records the MCP session and, for an OAuth access token, the client
// that owns its write claims. Local and stdio requests pass an empty owner.
func bindSession(rt *runtime.Runtime, req *mcp.CallToolRequest) string {
	id := sessionID(req)
	if rt != nil {
		rt.Session(id, claimOwner(rt, req))
		if req != nil && req.Session != nil && req.Session.ID() != "" {
			rt.ReleaseOnClose(id, req.Session.Wait)
		}
	}
	return id
}

// claimOwner is the OAuth client for this request, or "" without OAuth.
func claimOwner(rt *runtime.Runtime, req *mcp.CallToolRequest) string {
	if rt == nil || req == nil || req.Extra == nil {
		return ""
	}
	header := req.Extra.Header.Get("Authorization")
	const prefix = "Bearer "
	if !strings.HasPrefix(header, prefix) {
		return ""
	}
	return rt.ClaimOwnerForToken(strings.TrimSpace(header[len(prefix):]))
}

func textResult(ctx context.Context, rt *runtime.Runtime, sessionID, skip, name, text string) *mcp.CallToolResult {
	content := []mcp.Content{&mcp.TextContent{Text: capToolOutput(text)}}
	notices := rt.TakeNotices(sessionID, skip)
	if text != runtime.LateText { // The line would wait for the checkpoint that this answer does not wait for.
		notices += checksLine(ctx, rt, sessionID, name)
	}
	notices = strings.TrimSpace(notices)
	if notices != "" {
		content = append(content, &mcp.TextContent{Text: capToolOutput(notices)})
	}
	return &mcp.CallToolResult{Content: content}
}

func callResult(rt *runtime.Runtime, sessionID string, result Result) *mcp.CallToolResult {
	content := []mcp.Content{&mcp.TextContent{Text: capToolOutput(result.Text)}}
	notices := strings.TrimSpace(rt.TakeNotices(sessionID, ""))
	if len(result.Image) > 0 {
		content = append(content, &mcp.ImageContent{Data: result.Image, MIMEType: result.ImageMIME})
	}
	if notices != "" {
		content = append(content, &mcp.TextContent{Text: capToolOutput(notices)})
	}
	return &mcp.CallToolResult{Content: content}
}

func capToolOutput(text string) string {
	if len(text) <= maxToolOutputBytes {
		return text
	}
	const suffix = "\n\n<output truncated at 64 KB to protect context; narrow your query or paginate>"
	limit := maxToolOutputBytes - len(suffix)
	if limit < 0 {
		limit = 0
	}
	return trimUTF8String(text, limit) + suffix
}

func trimUTF8String(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	if maxBytes <= 0 {
		return ""
	}
	end := maxBytes
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	return s[:end]
}

func argText(args any) string {
	if args == nil {
		return ""
	}
	raw, err := json.Marshal(args)
	if err != nil {
		return fmt.Sprint(args)
	}
	return string(raw)
}

func recordCall(rt *runtime.Runtime, sessionID, name string, args any, output string, err error) {
	if err != nil {
		rt.Record(sessionID, name, argText(args), err.Error(), true)
		return
	}
	rt.Record(sessionID, name, argText(args), output, false)
}

func boolPtr(v bool) *bool { return &v }

// The hints below tell the client what a tool really does. They never depend on
// YOLO mode, which only turns off this server's own approval step.

func readOnlyHints(title string) *mcp.ToolAnnotations {
	return &mcp.ToolAnnotations{
		Title:           title,
		ReadOnlyHint:    true,
		DestructiveHint: boolPtr(false),
		IdempotentHint:  true,
		OpenWorldHint:   boolPtr(false),
	}
}

// writeHints marks a tool that can replace or remove something. openWorld means
// that it can also reach other programs or the internet.
func writeHints(title string, idempotent, openWorld bool) *mcp.ToolAnnotations {
	return &mcp.ToolAnnotations{
		Title:           title,
		ReadOnlyHint:    false,
		DestructiveHint: boolPtr(true),
		IdempotentHint:  idempotent,
		OpenWorldHint:   boolPtr(openWorld),
	}
}

func wrapOS(name string, err error) error {
	if err == nil {
		return nil
	}
	var tool *toolerr.Error
	if errors.As(err, &tool) {
		return err
	}
	var pathErr *os.PathError
	if errors.As(err, &pathErr) {
		hint := ""
		if permissionDenied(err) {
			hint = ". The path is not writable by this process"
		}
		target := pathErr.Path
		suffix := ""
		if target != "" {
			suffix = " (" + target + ")"
		}
		return toolerr.Newf("%s failed: %s%s%s", name, pathErr.Err.Error(), suffix, hint)
	}
	return toolerr.Newf("%s failed: %s", name, err.Error())
}

func itoa(n int) string { return strconv.Itoa(n) }

type propItem interface {
	schemaEntry() (string, map[string]any)
}

type prop struct {
	name string
	typ  string
	desc string
}

func (p prop) schemaEntry() (string, map[string]any) {
	return p.name, map[string]any{
		"type":        p.typ,
		"description": p.desc,
	}
}

type enumProp struct {
	name string
	typ  string
	desc string
	enum []string
}

func (p enumProp) schemaEntry() (string, map[string]any) {
	return p.name, map[string]any{
		"type":        p.typ,
		"description": p.desc,
		"enum":        p.enum,
	}
}

type rawProp struct {
	name string
	def  map[string]any
}

func (p rawProp) schemaEntry() (string, map[string]any) {
	return p.name, p.def
}

func schema(required []string, props ...propItem) json.RawMessage {
	properties := map[string]any{}
	for _, item := range props {
		name, entry := item.schemaEntry()
		properties[name] = entry
	}
	obj := map[string]any{
		"type":       "object",
		"properties": properties,
	}
	if len(required) > 0 {
		obj["required"] = required
	}
	raw, err := json.Marshal(obj)
	if err != nil {
		panic(err)
	}
	return raw
}
