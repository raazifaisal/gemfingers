# MCP tools

[README](../README.md)

Arguments are PascalCase. Paths must be absolute. There is no separate “open workspace” step. The server exposes 16 tools.

On initialize, the server adds a short index to `instructions` (refreshed dynamically for new sessions): the workspace root, and, after you have accepted them with `gemfingers trust`, `AGENTS.md`, `CLAUDE.md`, and each skill in `.agents/skills/*/SKILL.md` as `name — description — path`. Because MCP clients like Gemini cache `initialize` instructions and tool descriptions across edits, call `workspace_context` first when connecting in a session to get the live `AGENTS.md` / `CLAUDE.md` contents, the current skills index, and the plan and note of an earlier chat. `SKILL.md` bodies are left for `read_file`.

| Tool | What it does |
|---|---|
| `read_file` | Read text (with 1-based line numbers, max 800 lines / 46080 bytes) or inline PNG/JPEG/GIF/WebP images up to 5 MB. A truncated reply ends at a full line and names the next `StartLine`. Only a line that is longer than a reply is cut inside; the reply then names a `StartLine` and a `ByteOffset` to use together. In `.env` and key files each value shows as `[HIDDEN:NAME]`. See [Security](./security.md#secret-files). `Paths` reads up to 20 files in one call, see [Fewer steps](#fewer-steps) |
| `write_file` | Create or overwrite a regular file inside `workspace`. Existing files need `Overwrite` or `Append`. The file is replaced in one step and keeps its mode, tags, and access list. An append that fails is undone. The result names a syntax error, see [After an edit](#after-an-edit) |
| `edit_file` | Replace exact `Target` with `Replacement` (requires unique match unless `ReplaceAll: true`). A placeholder `[HIDDEN:NAME]` keeps the value behind it. An edit that changes nothing does not touch the file. Line ends outside the match stay as they are. When all line ends of a file are CRLF, new text gets CRLF too, also with `Append`; to change the line ends of a file, use `run_command`. The result shows the changed lines and names a syntax error, see [After an edit](#after-an-edit) |
| `list_dir` | List a directory |
| `grep_search` | Search file contents; regex and case-insensitive flags. Files over 10 MB, binary files, and files or folders that cannot be read are not searched; the reply counts them, and it is an error when `Path` is one of them. `.git`, `node_modules`, `.venv`, `__pycache__`, and `dist` are always left out |
| `find_by_name` | Glob filenames, e.g. `*.go` |
| `code_outline` | Deterministic structural outline (Go AST + Python, TS/JS, Rust, C/C++/Java/Kotlin/C#/Swift, Ruby, PHP, Shell, and Markdown headings with line ranges) for a file or directory without reading whole files (`MaxDepth`, `MaxFiles`, `IncludePrivate`) |
| `git_history` | Look into the Git history, read only: `find_text`, `lines`, `blame`, and `search`. Only on macOS with the sandbox. See [Git history](#git-history) |
| `run_command` | Run zsh (falls back to `/bin/sh`) in the workspace, inside the OS sandbox when it is active. On Windows, uses `cmd.exe /C` with no sandbox. Non-daemons wait; timeout returns a task id. See [Waiting](#waiting) and [Output caps](#output-caps) |
| `check` | Run the project's own tests for the files that changed since their tests last passed (`All`: all tests), and show only the failures. Not on Windows. See [Tests](#tests) |
| `manage_task` | `list` / `status` / `output` / `send_input` / `kill` background commands and `execute` scripts, see [Scripts that go on](#scripts-that-go-on). `output` reads (`StartLine`, `EndLine`) or searches (`Query`) the full output of a command, also after it ended. For a command with `NeedsInput`, `send_input` also returns what the command prints next |
| `execute` | Code Mode snippet calling `await tools.*`, `await gather([...])` (up to 8 parallel tool calls per script), and `mem.set` / `mem.get` / `mem.has` / `mem.delete` / `mem.keys` / `mem.clear` (session scratchpad) in an isolated pure-Go worker |
| `manage_plan` | `set` / `get` / `clear` the plan of the work (`Goal`, `Steps` with `pending`/`in_progress`/`done`/`skipped`/`failed`, and `Findings`, up to 25 each) and a `Note` of up to 2 KB for the next chat. Both stay on the disk. See [Plan and note](#plan-and-note) |
| `role` | `list` / `show` / `draft` / `use` / `leave` a role: a text that the owner has accepted and that limits level, tools, and folders. See [Roles](#roles) |
| `checkpoints` | `list` / `diff` / `restore` the states of the workspace that the server saved before each change (`Id`, `Paths`, `DeleteNew`). A restore can be undone. See [Security](./security.md#checkpoints) |
| `workspace_context` | With `Project`, switch to another [project](./reference.md#choose-a-project) of the owner's list. Without it, return as JSON within 56 KB the workspace root, inlined `AGENTS.md` / `CLAUDE.md` contents (up to 16 KB each, with `truncated`), and the up-to-date `.agents/skills/*/SKILL.md` index (without skill bodies). `now` has the `sandbox` (`seatbelt`, `bwrap`, or `none`), the `level`, the `role`, and the plan and the note of an earlier chat. `level` is what holds now: the lower one of your level and the level of the role. With an active role, `roleText` has its whole text. Call first on session connect instead of relying on cached instructions |

**Levels.** In the level `look`, `write_file`, `edit_file`, `check`, and the action `restore` of `checkpoints` are refused, and commands cannot change the project. Only the owner changes the level. See [Security](./security.md#levels-look-build-wide).

Common `run_command` fields: `CommandLine`, `toolSummary`, `WaitMsBeforeAsync`, `IsDaemon`, `NeedsInput`, `Confirm`.

Web search, a browser, cron, and a sub-agent swarm are out of scope.

## Fewer steps

Gemini needs seconds for each step, and the server needs 1 to 10 ms for a call. So the number of steps decides how long a task takes. In a test with 10 small files, one read after another took 100 s, ten calls in one step 17 s, and one `execute` script with `gather` 3 s. The instructions and the descriptions of `read_file`, `grep_search`, and `execute` tell Gemini to put independent reads and searches into one step.

- **Several files in one call.** `read_file` takes `Paths` with 2 to 20 absolute paths in the place of `Path`. One path works too. The answer shows each file under a line `--- <path>`, as `Path` alone would show it, with the same limits, checks, and hidden values. A path that cannot be read shows `Error:` and the reason there, and the other files still come. `StartLine`, `EndLine`, and `ByteOffset` work only with `Path`. An image is only named; read it alone to see it. The audit log has a row for each file that was shown.
- **The limit for all files is 64 KB**, the limit of every tool reply. A file that does not fit whole is not cut: the answer ends with the list of the files that are left, ready for the next call.
- **A hint.** When three single reads or searches of one client come one after another, each more than a second after the answer before it, the third answer ends with one line that names the faster way. `read_file`, `grep_search`, `find_by_name`, `list_dir`, and `code_outline` count. Calls that overlap, calls with `Paths`, scripts, and any other tool start the count again. The line comes once, and again only after two hours without a call. With the login of a remote connection, all sessions of a client count together, because Gemini spreads one chat over several of them. Without it, each session counts alone.

## Initialize index

Nothing from the project is sent before the owner has accepted its instruction files with `gemfingers trust`; until then the text only says that they wait. See [Security](./security.md#project-instruction-files).

MCP `initialize` sends `instructions` that start with the tool guide, then `Workspace root:`, then `AGENTS.md` and `CLAUDE.md` when those files sit at the workspace root. Each convention line includes the absolute path and says to read the file before acting. Skills are indexed only from `<workspace>/.agents/skills/*/SKILL.md`. `.claude/skills`, `.opencode/skills`, and a top-level `skills/` directory are ignored. Each skill is one line, `name — description — path`, from YAML frontmatter. That frontmatter is untrusted: `name` and `description` are sanitized and length-limited, and file bodies are not copied into the instructions. Read a file later with `read_file`. The index is built from the present files for each new session. The instruction text stays within 8 KB. The workspace root and convention files come first. If every skill does not fit, the text keeps the earliest names and ends with `… and M more skills, call workspace_context`. `workspace_context` returns live `AGENTS.md` / `CLAUDE.md` contents (up to 16 KB per file) plus the current skills index, at most 200 skills, so clients with cached `initialize` metadata can load fresh project rules in one call. That JSON stays within 56 KB: skills that do not fit are counted in `omitted`, and long rules are cut with `truncated`.

## Waiting

Non-daemon commands wait on the server up to `holdMs` (45s default). In a remote mode, 43 seconds is the most, because Gemini on the web was never seen to wait longer than 44. After that you get a task id; poll with `manage_task` + `Action=status` + `TaskId`.

A command or file change that needs the owner is first answered at once, so that Gemini can write in the chat what waits and what for. The same call again waits about 35 seconds for his decision and then runs, when a phone of his can approve. Without a phone it is refused at once. When the same command or `check` comes again within 3 seconds, the first one still runs, and no file was changed in between, it runs only once, and both calls get the result. The same file change, `send_input`, or script happens only once while the first one still runs, and within 1 second after the first one came. See [The call waits for your answer](./security.md#the-call-waits-for-your-answer).

A command with `NeedsInput` asks questions, so its replies come earlier: as soon as there is new output and then one second without output. This is the same for `run_command` and for `status`. `send_input` waits for the next question in the same way, but at most 3 seconds, because many answers cause no output. The same `send_input` during this time is not sent again, so a double one does not answer the next question. If the command ends, its result comes with that reply. A program that prints nothing gives no sign that it waits, so `run_command` and `status` then wait for the full `holdMs`. `status` also does that when an earlier reply already showed the question, so answer it with `send_input`. `Input` is written as it is: end it with a line break. A program that does not read its input can take only a part of a long text; `send_input` then returns after 5 seconds with an error that says how many bytes arrived.

## Tests

`check` finds the test command, runs it, and reads the report of the test runner. The first line of the result is `Check result:` and one of five:

| Result | Meaning |
|---|---|
| `no failures` | At least one test passed, none failed, and the report is complete |
| `failures` | A test failed, a part of the tests did not load or build, or the time was over. The first failures follow, with their messages. Also when a command such as `make test` ends with an error code and prints no number that the server knows; the result then says that nobody knows whether a test ran |
| `tests did not start` | The command failed before a test ran, for example because the code does not build or the test runner is not installed |
| `not known` | No test failed, but this proves nothing: a file was written while the tests ran, the runner did not run some of the test files, a test started and never ended, or the report is missing. The result names the reason. This is no pass, and the next check runs the tests again |
| `no tests found` | No test ran, or the output has no number of tests that the server knows. This is no pass |

Without `All`, it runs the tests of what changed since they last passed, whoever changed it. The server compares the content of the files with its [checkpoints](./security.md#checkpoints), so a file that was put back is no change, and neither is a text file such as `README.md`. When nothing changed, no test runs; the last result comes again with `Nothing changed since this result.` The server knows this only until it stops, and it counts changes from the first one after its start. For what changed earlier, use `All`. After you set another `check-command`, the old results do not count any more.

`All` runs all tests of all projects, one project for each call. A pass of one project stays valid only as long as nothing changed in the whole workspace, because projects can use the code of each other.

| Project | Found by | What runs for a change |
|---|---|---|
| Go | `go.mod` | The packages with changed files, always anew and never from Go's cache of results. The packages that use them are not tested; the result says so, and `All` tests them too |
| vitest, jest | The `test` script in `package.json` | The tests related to the changed files |
| `node --test` | The `test` script in `package.json` | All tests |
| Another `test` script | `package.json` | All tests, with npm, pnpm, or yarn. The server looks for the numbers in the output |
| pytest, unittest | `pyproject.toml`, `setup.py`, `requirements.txt`, and similar, or test files in Python | All tests, with the `.venv` or `venv` of the project, or else with your newest Python 3. pytest when it is in the `.venv`, has settings in one of these files, or when there is a `conftest.py`; else unittest |
| make | A `test` target in the top `Makefile`, when nothing above fits | All tests |

After a change of a setting such as `go.mod`, `package.json`, or `vitest.config.ts`, and when more than 50 files changed, all tests of the project run. The nearest project above a file is the one that counts. When files of several projects changed, one call tests one project, and the result names the others. A project that failed and did not change is named with its last result.

A changed file that no test of the run sees is named in the result, and the `Checks:` line counts it as `without a test`: a Go, JavaScript, TypeScript, or Python file in a project of another language, a Go package without tests, or a Go file for another system or behind a build tag. Every other file, such as `.json`, `.yaml`, `.c`, `.rs`, or `.sh`, counts as tested with the project around it, because the server knows only these languages. Outside of all projects it counts as changed until `All` has run the tests of every project.

If this does not find your tests, set the command yourself: `gemfingers config set check-command="make test"`. Then only this command runs, in the workspace, for every change. When its output has no number of tests that the server knows, the exit code alone decides, and the result says so.

The tests run as a command does: with the same guard, checkpoint, sandbox, and hosts, and as a background task when they take longer than `holdMs`. They stop after 10 minutes. Only one check runs at a time. Programs that the tests leave running are stopped, and the result names them.

`check` was tested on macOS only, with the real Go, `node --test`, and unittest. For vitest, jest, and pytest it was tested with saved reports of these programs. It should also work on Linux, but nobody has tried it there. On Windows it does not run; use `run_command`.

Under the results of other tools, one line tells Gemini where the tests stand, such as `Checks: not run since the last change (2 files)` or `Checks: passed (all tests), 0 changes since`. With several projects it names the one that it is about. `run_command` and `execute` show it each time, the tools that change files only when it is new, and the tools that read never. A call from the web whose time is over comes without the line.

What a pass is worth is explained in [Security](./security.md#tests).

## After an edit

`edit_file` shows the lines that it changed, with their numbers; of more than 9 lines, the first 6 and the last 3. For a [secret file](./security.md#secret-files) such as `.env`, or a file that a link with such a name leads to, it shows none, and a syntax error there is named only by its place.

After `edit_file` and `write_file`, the server looks for syntax errors. It says `Syntax: OK`, or it names the line and the message. The edit stays in both cases, because a larger change often needs several edits.

| Files | Checked by |
|---|---|
| `.go`, `.json` | The server |
| `.py`, `.pyi` | Your newest Python 3, on macOS with the sandbox |
| `.js`, `.cjs`, `.mjs` | Your Node, on macOS with the sandbox |

When the result says nothing about the syntax, the file was not checked. This is so for all other files, also TypeScript, JSX, YAML, and shell scripts; for files over 1 MB; for JavaScript with JSX, decorators, or `@flow`; for `tsconfig*.json`, `jsconfig*.json`, and files in `.vscode` or `.devcontainer`, which may hold comments; for JSON with a comment or with a comma after the last value, which many tools allow (in `package.json`, `package-lock.json`, and `composer.json` such a comma is named as an error); for Python and JavaScript on Linux, on Windows, and without the sandbox; and when the check takes more than 2 seconds. The check is only about syntax. It finds no wrong names, types, or imports, and a newer Python accepts what the Python of your project may refuse. Changes by a command are not checked.

## Background commands

Commands belong to the Gemini connection (the OAuth client), not to one MCP session, because Gemini opens a new session for each batch of calls. Every session of the same connection can list, read, write to, and stop them, and is told when one ends. The same goes for `execute` scripts and for the `mem.*` of scripts. Without OAuth (`local`, `stdio`, a static Bearer token), each session has its own. `kill` and `send_input` need the full task id, because short numbers start again with the server.

A program that a command leaves running (`npm run dev &`, `nohup`, a daemon) gets its own task id on macOS and Linux, so it can be stopped with `manage_task` or on `/web`. Programs that run as root are not found.

All commands stop with the server: on `gemfingers stop`, Ctrl-C, or a closed terminal window. On macOS and Linux this includes the programs they left running. If the server is killed (`kill -9`), a small helper process stops them, but it can miss a program that detached itself in the last two seconds. Start the server with `nohup` if it should survive the terminal window, and start a program yourself if it should survive the server.

## Code outline

`code_outline` maps out files or directory trees deterministically with zero external LLM calls so Gemini can locate symbols and line spans before reading whole files. Go files are parsed with `go/parser` AST (package name, types/structs/interfaces, and function/method signatures with `Lstart-Lend` ranges, falling back to a line scanner on syntax errors); Python, TypeScript/JavaScript, Rust, C/C++/Java/Kotlin/C#/Swift, Ruby, PHP, Shell, and Markdown headings (skipping fenced code blocks) are extracted deterministically, line by line. So for these languages the outline can miss definitions, such as the methods of a TypeScript or JavaScript class, and it can show one that is only text in a string (not in Python, where text in triple quotes is skipped). Single-file calls include unexported/private symbols by default (`IncludePrivate: true`), while directory walks default to exported/public symbols (`IncludePrivate: false`, `MaxDepth` default 4 / max 10, `MaxFiles` default 80 / max 300, skipping `.git`, `node_modules`, `vendor`, `dist`, `build`, `target`, `.next`, `.venv`, and `__pycache__`, up to 2 MiB per file) and respect workspace and sensitive-path boundaries.

## Plan and note

`manage_plan` keeps one plan for each workspace, not for each chat or connection: a `Goal`, up to 25 `Steps`, and up to 25 `Findings`. Its `Note` is for the next chat: the purpose, what is done, and the next step, at most 2 KB. `set` replaces `Goal`, `Steps`, and `Findings` together. The `Note` is separate: each of the two stays when a call sends only the other one. `clear` deletes both. Together they may take 12 KB.

Both are in one file in `~/.gemfingers/plan/`, so they stay after a restart, and the server writes it only when something changed. `/web` shows them. `workspace_context` gives them to a new chat, each with its age and with `filesChangedSince`, the number of files that changed after it. This number comes from the times on the disk. A file that was written again with the same content counts too. Deleted files, ignored files, and what else a [checkpoint](./security.md#checkpoints) leaves out do not count. Without checkpoints the number is missing. What a note is worth is explained in [Security](./security.md#plan-and-note).

## Roles

A role is a text for one kind of task:

```
name: bug-repair
use when: a test fails or a user reports an error
level: build
tools: read_file, grep_search, git_history, edit_file, check
folders: src, tests
do not change: tests/fixtures, package.json
checks: npm test -- --related
complete when: the failed test passes, and no other test fails
rules:
- Show the failure before you change the code.
- Do not change a test to make it pass.
```

Only `name`, `use when`, and `level` are required. Without `tools` the role has all tools, and without `folders` files can change in the whole project. Paths are relative to the project, and a comma separates them. `role` and `workspace_context` always work, and `manage_task` works with `run_command`, `check`, or `execute`; input for a running command needs `run_command`.

| Action | What it does |
|---|---|
| `list` | The accepted roles, the active one, and the drafts that wait |
| `show` | The text of an accepted role |
| `draft` | Sends the owner the text of a new role, or a new text for an accepted one |
| `use` | Starts a role. The answer has its text and what the server enforces |
| `leave` | Ends the role |

More access than the active role, and `leave`, need one click of the owner, on `/web` or on the [page on his phone](./security.md#approve-from-your-phone). Then the same call works for 5 minutes. A role holds for every chat on the server. What it protects and what not is in [Security](./security.md#roles).

## Git history

`git_history` answers four questions about a repository in the workspace. It changes nothing, and it does not run hooks or programs that the repository names.

| Action | What it shows |
|---|---|
| `find_text` | The commits that added or removed `Text`, newest first, at most 30, with the names of their files. With `Full` and a `Commit`, the change of this commit |
| `lines` | The commits that changed the lines `StartLine` to `EndLine` of the file `Path`. With `Full`, each change |
| `blame` | Who changed each line of a file last, and when. Without `EndLine`, 200 lines |
| `search` | The lines with `Text` in the files of one version, at most 100 |

`Path` limits `find_text` and `search` to a file or folder. `Commit` is a commit, branch, or tag; the default is `HEAD`. An answer has at most 10 KB, and Git gets 20 seconds. When there is more, the answer says so.

**Not covered.** It works only on macOS and only with the sandbox on; elsewhere it refuses, and Git with `run_command` is the way. It does not follow a `.git` that is a file, as in a submodule or a linked worktree. Secret files are left out without a word about it. See [Security](./security.md#git-history).

## Git push

Gemini sends `git push` with `run_command`, as a command of its own. In remote mode on macOS the server then pushes with the Git login of the owner. The owner approves each address once; see [Security](./security.md#git-push-by-the-server).

```text
git push
git push -u origin main
git push --force origin main      (also -f and --force-with-lease)
git push --delete origin old
```

`cd FOLDER && git push` and `git -C FOLDER push` work for a repository in a folder of the workspace. Everything else in the line, such as `git commit … && git push`, a tag, or `main:other`, is refused, and the answer says to send `git push` alone. When Git rejects the push or has nothing to send, its own text comes back, so Gemini can pull and push again.

## Tools that were removed

`list_skills`, `server_info`, `poll_execution`, `cancel_execution`, and `session_memory` are gone. Gemini keeps an old list of tools until you press **Sync** in its settings, so it can still call them. Then nothing runs, and the answer is one sentence that names the new way:

| Before | Now |
|---|---|
| `list_skills`, `server_info` | `workspace_context`. The addresses of the server are not in it; `gemfingers url` shows them |
| `poll_execution`, `cancel_execution` | `manage_task` with `status` or `kill` |
| `session_memory` | `manage_plan` with a `Note` for the next chat, and `mem.*` inside a script |

## Output caps

A result of `run_command` with more than 10 KB of output shows about the first 4,000 and the last 4,000 bytes. The cut is at line ends, and a note between the two parts says how many lines and bytes are missing. Only a very long line is cut inside, with `...` at the cut. The server keeps the missing part in memory, not on the disk. `manage_task` with `Action=output` reads it (`StartLine`, `EndLine`) or searches it (`Query`), up to 400 lines or 20,000 bytes in one reply, and at most 1,000 bytes of one line. Of one command, it keeps the first 1 MB and the newest text, 8 MB together; of all commands, 32 MB. The output of the oldest command that ended goes first, and a reply says when text is gone. After the newest 20 commands that ended, and when the server stops, the output is gone too. While a command runs, each reply shows the last 1,000 characters. When more than a tenth of the first 8 KB are zero bytes and bytes that are no text, the output counts as binary, and a reply gives only its size; a `check` keeps its output in any case.

A single tool reply is cut at 64 KB, with a note to narrow the query. `workspace_context` JSON is cut earlier, at 56 KB, and it inlines each convention file up to 16 KB. `code_outline` caps output at 48 KB and reports how many matched files were omitted. Code Mode keeps logs within 8 KB, a completed `result` within 24 KB, and an `error` within 4 KB. A cut result sets `truncated` and `truncation_note`; cut logs set `logs_truncated`.

## Code Mode

Use `execute` to inspect or touch many files from one isolated worker calling `tools.*` (`read_file`, `write_file`, `edit_file`, `run_command`, `check`, `manage_task`, `list_dir`, `grep_search`, `find_by_name`, `code_outline`, `git_history`, `manage_plan`, `role`). Each `await tools.*` returns `{"text": str, "isError": bool}`. For a text file, `read_file` with `Path` adds `"plain"`: the same lines as `text`, but as they are in the file, with their line ends and without the header and the line numbers. Secret values are hidden there too. A long file comes in parts, as in `text`; its header says so and names the next `StartLine`, and the `plain` of all parts together is the whole file. An error, a binary file, an image, and `Paths` have no `plain`. A call with an unknown, missing, or wrongly typed argument does not run; the error lists the right names. Up to 6 `execute` workers can run concurrently server-wide; each execution allows at most 64 tool calls, up to 8 concurrent in-flight tool calls via `await gather(...)`, up to 256 `mem.*` scratchpad operations, and a 120s timeout; `import`, private attributes, and `Confirm: true` are blocked. `await gather([c1, c2, ...])` (or `await gather(c1, c2, return_exceptions=True, max_concurrency=4)`) fans out `tools.*` and `sleep` calls in parallel over a multiplexed IPC pipe, while user-defined `async def` coroutines run sequentially on the interpreter to stay race-free. The built-in `mem` module (`mem.set(key, val)`, `mem.get(key, default=None)`, `mem.has(key)`, `mem.delete(key)`, `mem.keys()`, `mem.clear()`) reads and writes the session's server-side scratchpad without consuming the 64 tool-call budget. The worker is an embedded pure-Go interpreter (keeping release builds at `CGO_ENABLED=0` with no CPython dependency). The scratchpad holds up to 64 keys, 256 KB for each value, and 2 MB together, in memory only. So large results of a scan can stay on the server while a short summary goes into the chat. A background task that finishes between calls is returned as its own text block, separate from the tool's JSON or file text, so the payload stays valid.

### Scripts that go on

`execute` waits for the result up to `yield_time_ms`, and at most `holdMs`. After that, the answer has an `execution_id` and says what to do next. `manage_task` takes it as `TaskId`: `status` waits for the result, `output` shows what there is now without waiting, and `kill` stops the script. A script takes no `send_input`, and `StartLine`, `EndLine`, and `Query` have no effect for it. `list` names the scripts of this connection that did not end within their first call. The newest 32 scripts that ended stay in memory until the server stops.

A script can call `manage_task` for commands, but not for scripts, because it would then wait for itself.

The interpreter follows Python 3.9. What it does not have ends in an error that says so. Known difference: the last digit of a float power (`x ** y`) can differ:

| Part | What works |
|------|------------|
| Language | `if`, `for`, `while`, `try`, `def`, `async def`, `lambda`, comprehensions, generator expressions, slices, unpacking, `global`, `nonlocal`, `assert`, `raise ... from` |
| Numbers | Integers are exact up to 2**1048576; larger ones raise `OverflowError`. Large integers stay exact in results, tool arguments, and `mem` |
| Text | f-strings with `=`, `!r`, `!s`, `!a`, and nested fields; `format()`, `str.format()`, and `%`, all with the complete format mini-language |
| Modules | `json` (`dumps`, `loads`) and `re` with Python's rules, including look-around, backreferences, and named groups. A slow pattern runs until the script times out, as in Python |
| Not available | `import`, `class`, `with`, `match`, `yield`, `del`, walrus assignments, decorators, `*args` and `**kwargs`, starred arguments, `bytes`, `complex`, slices of a `range`, `\N{...}`, `re.X`, `re.A` |

A script may hold about 128 MB of memory, and the 6 workers together about 768 MB. A single step that does not fit raises `MemoryError`; a script that passes the limit in small steps is stopped with the same message. The worker checks its memory every few milliseconds, so it can hold more for a moment (up to about 210 MB in tests). Calls and data can nest 1000 levels deep, then `RecursionError` follows. Errors name the type, the reason, and the line. A `tools.*` call without `await` does not run, as in Python, and the logs say so.

See also: [Connect](./connect.md) · [Security](./security.md) · [CLI reference](./reference.md)
