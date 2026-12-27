# Security, sandbox, and HTTP

[README](../README.md)

## Workspace

`workspace` (one project folder; the home folder is refused) is both the starting directory for `run_command` and the directory allowlist for all file and search tools. Paths outside `workspace` (including symlinks pointing outside) and sensitive credential directories are denied for file tools.

Sensitive roots include the GemFingers config directory (`~/.gemfingers` by default) and, under the real home: `~/.ssh`, `~/.gnupg`, `~/.aws`, `~/.kube`, `~/.docker`, `~/.gemini`, `~/.azure`, `~/.password-store`, `~/.config/gh`, `~/.config/gcloud`, `~/.config/configstore`, `~/.config/op`, `~/.local/share/keyrings`, `~/.netrc`, `~/.git-credentials`, `~/.pypirc`, and `~/.npmrc`.

When `sandbox` is `none` (Windows, or `--no-sandbox` / `GEMFINGERS_NO_SANDBOX=1`), `run_command` also refuses those paths when a command names them. With the sandbox on, the operating system blocks these paths, and the rest of the home folder too.

## Session isolation

A Gemini session that wrote a path claims it. Another session cannot write that path or a child of it, nor the same file under another name (a hard link). Over OAuth, sessions of the same client share their claims: Gemini opens a new MCP session for each batch of tool calls and leaves the old ones open, so per-session claims would block its own later edits. Two conversations under the same Gemini account can therefore write the same files. Without OAuth (local connections or stdio), claims stay per MCP session. The `mem.*` of scripts and the scripts themselves (`manage_task`) follow this exact same scope: every session of the same OAuth client sees them, and on local HTTP or `stdio` only the session that started them. The memory is deleted after 2 hours of session inactivity. The [plan and the note](#plan-and-note) belong to the workspace, so every connection to it sees and changes the same ones. The server closes an HTTP session that got no request for 2 hours, and the files that this session claimed are then free.

## Levels: look, build, wide

The level says how much Gemini may do. Only you change it: on the page **Level** of the control panel (`gemfingers`), with the buttons at the top of the console (`/web`), on the [approval page of your phone](#approve-from-your-phone), or with `gemfingers level look`, `build`, or `wide` in a terminal of this computer. No tool changes it, and Gemini cannot ask for a change with a tool.

| | look | build (the default) | wide |
|---|---|---|---|
| Read, search, outline | yes | yes | yes |
| `write_file`, `edit_file`, `check`, restore of a checkpoint | no | yes | yes |
| Commands | run, but cannot change the project | yes | yes |
| Internet for commands | none | the hosts on your list | every public host, ports 80 and 443 |
| Ends | when you change it | when you change it, or after `--for 1h`, `3h`, or `8h` | after 30 minutes, always |

- **Every way counts.** The level is checked for each tool call and for each call inside a script (`execute`). A command keeps the level of its start for its whole life. In look, the macOS and Linux sandbox gives the project to a command read only.
- **A step down.** Commands that may do more than the new level are stopped, with every program that they left behind. A file change that has begun is finished first; the click waits for it, at most 20 seconds. If a program could not be stopped, the console says so.
- **Time limits** also count the time when the computer sleeps. After its time, build becomes look, and wide becomes the level from before.
- **Wide** needs the sandbox of macOS and `network=list`. The proxy still refuses private and local addresses, also when a public name leads there, the networks that this computer is connected to, and the public name of this server. When wide ends, open connections to hosts that are not on your list are cut at once.
- **At the start** a server has the level from the setting `level` (`build` or `look`). The console and `gemfingers level` do not change the setting, so a new start also forgets a time limit. `wide` cannot be stored.

What the levels do not cover:

- Look protects the project from changes, not from being read. Gemini still reads all files that the tools show, and what it reads goes to Google.
- In look, commands have a private `$HOME` and caches of their own, which are empty at first. A test that needs downloaded packages can fail there.
- In look, the server itself still removes [Git settings that start programs](#files-that-start-programs), and Gemini can still change its plan and its note, and draft a [role](#roles).
- On Linux, a command in look can connect to a Unix socket in the project. When a server of yours listens there, it can change files for the command.
- Without a sandbox, commands do not run in look at all, and there is no wide.
- Look was tried on macOS only. For Linux, the arguments of bubblewrap are tested, but nobody has run look there yet.
- In wide, a command can send your project to any public host. Use it only for a task that needs it.
- Wide does not know the public address of your router. It is a public address, so a command can reach what your router shows to the internet, and this server under another public name, as anybody can.
- A command that was started in wide keeps the certificate service of macOS (`trustd`) until it ends. Stop such a command when wide is over, if that matters to you.
- A server that runs as `stdio` has no `gemfingers level`. There, only the setting counts.

## Roles

A role is a text of at most 4 KB that you have accepted. It narrows what Gemini may do for one kind of task. The [form](./tools.md#roles) has nine lines. The server enforces four of them: `level`, `tools`, `folders` (files change only there), and `do not change`. The other lines are for Gemini to follow, and nothing checks them.

- **You decide about each text.** Gemini can only send a draft. It waits on `/web` for up to 24 hours and has no effect. You read it there, correct it in the text field, and accept or delete it. What is in the field when you click is what counts. The [page on your phone](#approve-from-your-phone) shows the draft too. There you can accept it as it is or deny it, but not correct it. At most five drafts wait at a time. A new draft with the same name takes the place of the old draft, and a click on the old one is refused.
- **A draft cannot hide a line.** The server reads the text and writes it again from what it has understood: fixed order, no empty lines. A line that it does not know, a second `level:` line, characters that a page does not show, more than 10 rules, an unknown tool, a path outside the project, a pattern such as `*.lock`, and a `do not change` that does not exist are refused with the reason. A path with letters other than a-z is also shown with their codes, because letters of another alphabet can look the same.
- **An accepted role stays until you accept a new text.** `/web` shows the old text next to the draft; the page on the phone only says that there is one. When the role is active, a new text that allows less holds at once. Any other new text holds when Gemini uses the role again.
- **More access needs your click.** Gemini can start a role that allows the same or less than the active one. When it allows more in any point, and also to leave a role, `/web` and the page on your phone show both roles and the points in which it allows more. The click is good for this one change, for 5 minutes, and only for the client that asked. YOLO mode does not skip it. No role gives more than your level, and in the level look no role starts or ends.
- **One role for the whole server.** The server cannot see chats, and Gemini opens new connections by itself. So the role holds for every chat and every client of this server until Gemini leaves it with your click, or until the server starts again.
- **Every way counts.** File tools, a restore, and calls inside a script are checked for each call. For commands, `folders` and `do not change` are rules of the macOS sandbox. They also hold for links, for `git checkout`, and when a command renames a folder above a file or puts another folder in its place. The start of a role stops the commands that could change more files.
- **Second names.** A file with two names (a hard link) could be changed through the other name. So a role with places does not start while a file on the closed side has a name on the open side. The answer names both. The search takes at most 20 seconds, and without a complete search the role does not start.
- Accepted roles are in `~/.gemfingers/roles/`, one folder for each workspace, mode `0600`. Commands in the sandbox and file tools cannot reach it. To remove a role, delete its file.

What the roles do not cover:

- `folders` and `do not change` work only on macOS with the sandbox. Elsewhere a role with one of these lines is refused. `level` and `tools` are made for every system, but they were tried on macOS only.
- A role with `folders` closes the rest of the project for commands, and that includes `.git`: `git add` and `git commit` fail. `git status` and `git log` work. With `.git` as one of the folders they work, but Git can then change its history.
- `do not change` protects files on the disk. A command can still commit another version of such a file to Git, and a later checkout by you brings that version to the disk.
- A role does not limit what Gemini reads, except through the list of tools.
- `tools` does not stop what already runs. A background command from before a role without `run_command` goes on and can still write where the role allows changes. Only its input is refused. Stop it on `/web` if that matters.
- A command cannot delete or replace a file or folder that `folders` names itself, only write into it. So `sed -i` or `mv` onto a `README.md` in `folders` fails, and `edit_file` works. Inside a folder, everything works.
- `tools` is about calls. With `run_command` in the list, Gemini can still read and write files with commands, inside the folders.
- Programs outside the server are not limited: your editor, your terminal, and another server for the same workspace, which has its own role.
- A link in a path of a role is refused, and commands do not start while there is one.
- A server that runs as `stdio` has no console. There, Gemini can use an accepted role and change to a smaller one. Drafts and more access are refused, and only a new start ends the role.
- Drafts are only in memory. A new start of the server forgets them.

## Command sandbox

On macOS, `run_command` runs in Seatbelt (`sandbox-exec`). On Linux, it runs in bubblewrap when `bwrap` is on `PATH`. A short probe at start checks that the sandbox works. `workspace_context` reports `sandbox` as `seatbelt`, `bwrap`, or `none`. If the sandbox does not work on macOS or Linux, for example because `bwrap` is missing or because the server starts inside another sandbox, the server does not start. To start without a sandbox, add `--no-sandbox`. Then, and on Windows, `sandbox` is `none`: the guard under [Destructive commands](#destructive-commands) is in charge, and commands can reach everything that you can.

### What a command can reach

Writes, connections, and system services that are not in this table are refused. Reads are refused in the places that hold private data: the home folders, other volumes, the shared temporary folders, and the data of Homebrew services. Other system-wide files stay readable, such as `/etc`, `/Library`, `/Applications`, and `/opt/homebrew/etc`, so do not keep secrets there.

| | Default | Setting |
|---|---|---|
| Files, read and write | The workspace (read only in [look](#levels-look-build-wide)), a private `$HOME`, a private `$TMPDIR`, and package caches | |
| Files, read only | System folders, Homebrew, toolchains in your home folder (`PATH` folders, nvm, rustup, pyenv, and similar) | `--sandbox-ro <path>` adds a path |
| Your home folder | Hidden | `show-home` shows it, except credentials, `Documents`, `Desktop`, `Downloads`, and shell histories. On macOS it also shows the rest of `/Users` and `/Volumes` |
| Environment variables | `PATH`, `LANG`, `LC_*`, `TZ`, `TERM`, `SHELL`, `USER`, `LOGNAME`, and a few toolchain variables | `pass-env` adds names |
| Internet | None. A proxy in the server allows ports 80 and 443 of the hosts on your list. In [wide](#levels-look-build-wide) for 30 minutes: of all public hosts | `allow-hosts` adds hosts; `network` is `list`, `off`, or `open` |
| Localhost | Any free port, and servers that commands started, unless they detach themselves | `allow-ports` opens ports of other programs |
| SSH | Nothing | `allow-ssh` gives `~/.ssh/config`, `known_hosts`, and the SSH agent, never a key file. An SSH connection also needs `network=open` |

Change a setting with `gemfingers config set`, for example `gemfingers config set allow-hosts=registry.npmjs.org,github.com`.

Most programs do not know about the sandbox, so their errors can name a wrong cause. When the server knows the real one, the result has a line that starts with `[GemFingers]` and says what to do. A result has at most two such lines. A project can print a text that causes such a line, but the line never repeats that text, and it never advises to open the debug ports of your browser (9222 to 9229) or a port of GemFingers. A project can also print a false line that starts with `[GemFingers]`. So before you run a command from such a line, check that it is one of these: `gemfingers allow` with a host that you trust, `gemfingers config set allow-ports` with a port that you know, or a Git command of your own. For package managers that need two hosts, such as pip (`pypi.org` and `files.pythonhosted.org`), it names both.

- **Private folders.** `$HOME` and `$TMPDIR` are in `~/.gemfingers/run` and go away when the server stops. The next start removes what a crash left behind. Commands get the harmless parts of your git config, such as name, aliases, and default branch. Commands cannot use `/tmp` on macOS; programs that write a fixed path there must use `$TMPDIR`.
- **Package caches.** The npm, pip, uv, Cargo, and Go caches stay between runs, one folder for each workspace in `~/.gemfingers/cache`. Delete that folder at any time to free the space. The tool `check` starts no tests when the Go build cache of the workspace has more than 1 GB, and it says how much the tests added when that was 20 MB or more. This limit is only for `check` and only for that one cache: other commands and the other caches can still fill the disk.
- **Proxy.** Commands find the proxy through `HTTP_PROXY`, `HTTPS_PROXY`, and `ALL_PROXY`. It refuses IP addresses and names that lead to this computer or a private network. Programs that ignore these variables have no internet. An allowed host can also receive data, so allow only hosts that you trust with your project.
- **Localhost.** Ports that other programs hold when a command starts are closed for this command. So are the port of this server and the browser debug ports 9222 to 9229. The two ports of the [approval page](#approve-from-your-phone), 7710 and 8444, are always closed, also when nobody listens there and when `allow-ports` names them. A program that opens a port later is not covered until the next command. A server that detaches itself with `setsid`, such as `redis-server --daemonize yes`, also counts as another program, so later commands cannot reach it. Let Gemini start it in the foreground as a background command (`IsDaemon`). The task list does show such a server. Beside the sandbox profile, the server looks for a variable in the environment (`GEMFINGERS_TASK`). A command could put this variable into an `.env` file of your project, and then your own programs would have it too, so it does not open a port. The server also stops every program that has the variable of a running task, so delete `GEMFINGERS_TASK` if you find it in such a file. For a command, a closed port looks like a server that is down. When a command fails and its error names the port, the result says that the port is closed. Some programs, such as Python and the `fetch` of Node, do not name the port in their error, so then there is no such line. To open it, run `gemfingers config set allow-ports=5432` and start the server again. The setting replaces the old list, so name all ports that you need: `allow-ports=5432,6379`. A command also cannot start a server on a port that another program uses. The error is then `operation not permitted` and not `address already in use`, so a tool that looks for the next free port may stop. The result usually names the port.
- **Git hooks.** Commands cannot write `.git/hooks` in the workspace, because git runs these files outside the sandbox. New repositories get no hook samples.
- **Other programs.** On macOS, commands cannot start apps, use Apple Events, read the clipboard, or reach the Docker socket. They cannot see or stop processes that another command started; Gemini uses `manage_task` for that. They also cannot start a sandbox of their own. `swift build` does that, so it needs `swift build --disable-sandbox --build-system native`.
- **File watching.** The file watch service of macOS (FSEvents) shows the names of all changed files on the disk, so it stays closed for commands. The server sets the variables that make chokidar (nodemon and others), watchpack (webpack), and watchfiles (`uvicorn --reload`) look at the files about once a second instead. Programs that know only FSEvents do not see changes. `node --watch`, `node --test --watch`, and `fs.watch` on a folder stop with `EMFILE: too many open files, watch`, and Node has no setting for this: use nodemon, or let Gemini start the program again after each change.
- **Git push and private repositories.** Commands have no access to your Git logins, neither over HTTPS nor over SSH. In remote mode on macOS, the server does a `git push` over HTTPS itself, after you approved the address: see [Git push by the server](#git-push-by-the-server). Elsewhere, let Gemini commit, and run `git push` yourself in a terminal. A pull from a private repository is also for you. A clone or fetch over HTTPS from a public repository works when its host is on the list. Commands can use your SSH agent only with `allow-ssh=true` and `network=open` together. Think before you do that: `network=open` removes the host list for all commands, so any command can send your project anywhere.
- **Certificates.** After you allow a first host, or with `network=open`, commands on macOS can use the certificate service of the system (`trustd`), because Go programs and pip need it. This service may fetch an address that a certificate names, and that request does not pass the proxy.

**Linux.** Bubblewrap applies the same rules to files and variables, with these differences. `list` has no proxy yet, so it gives no internet, like `off`. With `list` and `off`, each command has its own localhost, so one command cannot reach a server that another started. With `open`, commands also reach the ports of other programs. Only a hooks folder that already exists is protected. `/tmp` is an empty private folder.

**WSL.** Bubblewrap also covers `/mnt` and `/run/WSL` and clears `WSL_INTEROP`, so commands cannot see the Windows drives or start a Windows `.exe`. A workspace under `/mnt` stays usable.

While the sandbox is active, local and stdio mode do not ask for `Confirm` before a destructive command. The command is attempted; only the OS restrictions above apply. Remote HTTP mode still waits for **Approve once** on `/web`, even when the sandbox is on. `--no-sandbox` or `GEMFINGERS_NO_SANDBOX=1` forces `sandbox: none`.

If the server process itself only has the system `PATH` (`/usr/bin`, `/bin`, `/usr/sbin`, `/sbin`), which is common for a GUI launcher, commands also inherit directories from the user's login shell. `GEMFINGERS_NO_LOGIN_PATH=1` skips that probe.

### Programs that look at an edit

After Gemini changed a Python or JavaScript file, the server starts your own `python3` or `node` to look for syntax errors. It only compiles the text and never runs it. On macOS these two run in a sandbox of their own that is stricter than the one for commands: no network, no writes, no other programs, and no access to the workspace, your home folder, or other volumes, except toolchains such as nvm and pyenv in your home folder. They get the text of the file as input, at most 1 MB, and are stopped after 2 seconds. No approval is asked for them, and they are not in the list of tasks. Without this sandbox, so also on Linux and Windows, the server does not start them. Go and JSON files are checked inside the server.

## Destructive commands

This guard runs when `sandbox` is `none`, and in remote mode also while the sandbox is on. `rm -rf` aimed at `/`, `/*`, `~`, `*`, recursive `chmod`/`chown`/`find -delete` on root or home, `mkfs` / `shutdown` / `reboot` / `dd`, and `git` commands that throw work away or send it out (`reset --hard`, `clean -f`, `push`) are refused, with the exceptions below. In remote mode, only the owner can allow the command, with **Approve once** on `/web` or on the [approval page of the phone](#approve-from-your-phone); `Confirm` has no effect, because the model sets it. The approval is good for one run of exactly this command in this workspace, from any session of the same Gemini connection, and ends after 5 minutes. With the page on the phone, the command [waits for your answer](#the-call-waits-for-your-answer) and then runs by itself. In local / stdio mode there is no such page: retry with `Confirm: true` after chat confirmation. `Confirm` is not a way to leave the sandbox.

In remote mode with the sandbox on, the server asks only when a checkpoint cannot bring the result back. It saves the checkpoint first and then compares it with what the command names.

- **No question:** `git reset --hard`, `git checkout` and `git restore` of files, `git clean -f`, and `rm` in the project, when the checkpoint holds everything that they take away. Clean-up in `$TMPDIR` needs none either.
- **A question:** `rm` of something outside the project, that Git ignores (`dist`, `node_modules`, `.env`), over 5 MB, or not in the checkpoint for another reason; the whole project folder; `git clean` with `-x` or `-X`, or when it would delete a large new file; `git reset --hard && git clean -fd` in a project with ignored files, because the first command can change what is ignored; a Git folder that the checkpoint does not hold; all of these commands when the checkpoints are off.
- **`git push`** sends the project to another computer. On macOS the server does it with your login, asks once for each address, and asks again for what is dangerous: see [Git push by the server](#git-push-by-the-server). On Linux, every `git push` asks, and usually it fails anyway, because commands have no access to your logins.
- **Files that start programs** ask before a change: `.husky`, `.githooks`, `.vscode/tasks.json`, `.vscode/launch.json`, and `.envrc`. This holds for `write_file` and `edit_file`, where `/web` shows the whole change, and for commands that name such a file. A change of more than 20,000 bytes is refused, because nobody reads that. `package.json` is not in this list, because it changes all the time.
- **When the text does not show clearly what is deleted, the server asks,** for example for `rm "$file"`, `bash -c 'rm …'`, `find … | xargs rm`, or `git -C folder reset --hard`. Text that `send_input` gives to a running program always asks when it deletes something, because nobody knows the folder of a running shell.

This question is a help and not a wall. It reads the text of the command and nothing else:

- A script, `make clean`, `npm run clean`, or `python -c …` can delete an ignored file or push without a question. The sandbox and the checkpoints are what protects you there.
- `find -delete` and `find -exec rm` with a name filter need no question in the project, also when they hit ignored files: `find . -name .env -delete` does not ask, although `rm .env` does. `mv` and `>` over an ignored file do not ask either.
- `git checkout` of another branch and `git reset --hard` to another commit replace an ignored file when the other version has a file with the same name.
- A script that writes `.envrc` is not asked about. The server names the change after the command, see [Files that start programs](#files-that-start-programs). A restore of a checkpoint can also bring back an older version of such a file.
- Without the sandbox (`--no-sandbox`, Windows) the older rules count: `git reset --hard` and `git clean -f` always ask, and `rm -rf` of an ignored folder does not.

`--yolo` (or `GEMFINGERS_YOLO=1`) is opt-in. It turns off this server's own approval step for commands and files (local `Confirm` and remote `/web`) and nothing else: more access for a [role](#roles) still needs your click, and the OS sandbox, the workspace limits, and the checkpoints stay. The MCP tool labels (`destructiveHint` and the others) always say what a tool really does, with and without YOLO. Gemini uses these labels to decide when to show its own confirmation card, so you may see more cards with YOLO than in older versions.

## Git push by the server

Commands cannot use your Git login. So the server does `git push` itself, with the login that Git has in your terminal (the credential helper in your `~/.gitconfig`, for example `gh`). It does this only in remote mode on macOS with the sandbox on. On Linux, in local mode, with YOLO, at the level look, and without a sandbox, `git push` is a command like any other, without your login.

**When you are asked**

- **Once for each address.** The first push of a project to an address waits for your approval, before anything goes over the network. The question names the real address, after the `insteadOf` settings in your own Git configuration. The approval is for this project folder and exactly this address. It holds for all normal pushes, to every branch there, until you take it back.
- **Every time, and only for this one push,** when the push replaces commits at the address (`--force`) or deletes a branch, or when one of the new commits has a secret file such as `.env`, a text that looks like a key, a value from a secret file, or a change in `.github/workflows`, or when there is more than the server can look at. It also asks when a branch would get a workflow in a version that no branch at the address has now, such as an old one. The question names the commit and the file, never the secret value of a file. It names up to 3 secret values, 3 secret files and 20 workflows, and says for each kind how many more there are. For a workflow, it is the commit with the version that will run.

The server looks at every new commit and not only at the last one, because a secret that a later commit deletes would be sent too. It asks the address itself what is new there. It does not use what the project folder says about that, because Gemini can change it.

**Take it back**

```bash
gemfingers push list
gemfingers push remove github.com/name/project.git
gemfingers push remove github.com/name/project.git --workspace ~/Code/project
```

This works at once, also when the server is stopped. Without `--workspace`, it is for all project folders. A push that is being sent at that moment is not stopped.

**Your login.** Only Git outside the sandbox uses it. Your credential helper is told the host of the approved address and nothing about the project. The login does not get into a command, a log, an error text, or an answer to Gemini. A login that is only in a variable such as `GH_TOKEN` does not work, and a proxy in your Git settings is not used. When your login settings lead to a file of the project, for example because your `~/.gitconfig` is a link into it, there is no push, because a command could choose the program for the login.

**What does not work**

- **Only HTTPS.** An SSH address such as `git@github.com:name/project.git` is refused, and the answer says so. With `allow-ssh=true`, a push over SSH is a normal command, as before.
- **One branch, under its own name.** No tags, no `--all`, no `--mirror`, no `main:other`. The push must be a command of its own: `git commit … && git push` is refused. A push is also refused when the Git settings of the project send the branch to another name (`remote.*.push`, `push.default=upstream`).
- **Hooks of the project do not run.** If a `pre-push` hook checks your work, that check is missing here.
- **No Git LFS.** Such a push is refused.
- **Large pushes.** More than 200 MB of new commits are refused, and sending them may take one minute at most.
- **In a role that limits folders,** a push is refused, because it sends the whole project.
- **A pull from a private repository.** When a push is rejected because the address has newer commits, Gemini must pull first. From a public repository it can, when the host is on the list. From a private one it cannot, because its commands have no login: run `git pull` yourself in a terminal, and then let Gemini push again.

**What it does not protect against**

- After your approval, Gemini pushes to this address without a question. A push can publish a website or start a program there, for example when a host builds each new commit.
- A secret in another form is not found: as base64, cut in two, in a compressed file, or in a picture. A binary file of more than 1 MB is not looked at.
- A workflow that another branch at the address has now comes to this branch without a question, for example with a merge.
- A workflow often starts a script of the project. A change of that script is not a question, only a change of the workflow file is. The script then runs with the secrets of the repository.

When a branch must never change without you, protect it at GitHub too.

**Where the data is.** `~/.gemfingers/push/` has the approval and a small repository for each project and address. It is closed to commands and file tools. The repository has the commits and the lists of files, but normally not the contents of the files that were at the address before. For a project of 270 KB it took 52 KB on the disk after the first push, and about 12 KB more after each small one. When it has grown by 500 MB, or after some 70 to 200 pushes, the server makes a new one by itself. What the address had at the first push does not count. `gemfingers push remove` deletes it.

## Checkpoints

Before every file change and every command, the server saves the workspace to `~/.gemfingers/checkpoints/`. When nothing changed since the last save, it writes nothing. If a save fails, the change is refused.

- **Undo.** Gemini can use the `checkpoints` tool. You can use `gemfingers checkpoints list`, `diff ID`, and `restore ID`, also when the server is stopped. Every restore saves the present state first, so you can undo it. Files that are newer than the checkpoint stay unless you add `--delete-new`. The restore looks at each file again just before it replaces it, and leaves alone what you changed in between. An edit in that very moment can still be lost, so do not edit files during a restore. If the server is killed during a restore, the next save removes the temporary file that is left (`.restore-` and 26 letters and digits).
- **What comes back.** Content, links, empty folders, and the rights to read, write, and execute. File times and extended attributes do not, and a hard link comes back as a separate file. If more than 1,000 files and folders are empty folders or have unusual rights, the checkpoint does not store these two things, and `list` says so. A file that was deleted then comes back readable only for you. Before a restore, files and folders that you cannot read get your right to read them back, also the workspace folder itself, and the result names them. A file that the disk refuses is named too, and the others still come back. On a Mac, a command can lock files or deny rights with an access list. A restore does not change these. If it says "operation not permitted", "permission denied", "cannot be read", or "cannot be opened", run this with the path of your project, and restore again: `P=/path/to/project; chflags nouchg "$P"; chmod -N "$P"; find "$P" ! -type p -exec chflags -h nouchg {} \; ! -type l -exec chmod -N {} \;`. It removes all locks and access lists in the project, also your own.
- **Covered.** All files that `.gitignore` does not name, also files that were never added to Git, and the files of nested repositories.
- **Ignored secret files.** `.env`, key files, and the other [secret files](#secret-files) are saved also when `.gitignore` names them: up to 100 files, each up to 1 MB, 5 MB together, those near the top first. The others are left out like any ignored file. So copies of your secrets stand in the checkpoint folder on your disk, which only you can open, for up to 30 days. A restore of the whole workspace brings back such a file when it is missing. When it is there, the restore leaves it alone and names it, because you can have changed a key since. To get the old content back, name exactly this file: `gemfingers checkpoints restore ID .env`. A secret file that no ignore rule names comes back like any other file.
- **Not covered.** Other ignored files, all files in an ignored folder, files over 5 MB, dependency folders such as `node_modules`, `.DS_Store` files, links named `.gitmodules`, and anything outside the workspace. `list` names what is left out. `list` and `restore` also name what was left out and is gone now. A name that came and went between two checkpoints is known only until the server stops. A checkpoint stores at most 100 of these names, and the number of the others. Each text shows at most 20 names for one reason; to ask about a single file, restore or compare it by its path.
- **Files that only grow.** A log or data file of 64 KB or more (`.log`, `.out`, `.csv`, `.tsv`, `.jsonl`, `.ndjson`, `.trace`), and any file of 256 KB or more, is not written in full again for each new line. After 5 versions in a short time the checkpoint keeps the older version, and takes the new one at most every 10 minutes, or when the file grew by an eighth. Until then `list` names the file, and a restore of the whole workspace brings back the older version that the checkpoint has; the checkpoint from right before the restore has all lines. The checkpoint always takes all of the file before `write_file` or `edit_file` of this file, before a restore, and before a command that can delete, empty, or overwrite it, such as `rm`, `: > app.log`, `mv`, or `sed -i`. The server reads that from the command line, and when the line is not clear, it saves the file. A command that only reads the file or adds lines (`tail`, `>>`) makes no copy. A program that overwrites the file without its name in the command line, such as a script, is not seen: then the newest lines since the last saved version can be lost.
- **Ignore rules.** A command can change `.gitignore` or `.git/info/exclude` so that files which you make later are left out. Files that the newest checkpoint holds stay in, whatever the rules say. `list` names the file with the rule, and for `.git/info/exclude`, which no checkpoint and no `git diff` shows, also the time of its last change. There is no warning at the moment of the change. The rules in an ignore file that is not a normal file, such as a named pipe, do not count. The server then saves too much rather than too little, so any ignored file can get into a checkpoint. The same is true for new files when Git cannot work through the rules in 10 seconds, for example because of an unusual pattern. Each action can then take 10 seconds longer until the pattern is gone.
- **Background commands.** What a background command changes later, such as a dev server, gets no checkpoint at that moment. It goes into the checkpoint of the next action. So if you edit a file while such a command runs and the command then overwrites it, your edit is lost, unless Gemini did something in between. The server does not save every few seconds, because a log file that grows would then be written again each time.
- **Your `.git` folder** is never changed by a save. When something in it changed, the server keeps a new version of it, with the staged files, stashes, hooks, submodules, and linked worktrees. All versions share one copy of the Git objects, so a version costs little.
- **Restore of `.git`.** A restore of the whole workspace brings back a `.git` that is missing or damaged, and leaves a good one as it is. Name `.git` to bring back the version of a checkpoint. The present `.git` is saved first; if a part of it cannot be read, the server first gives you the right to read it. The result says how to undo the restore, and when the store does not have the version that you asked for. When `.git` cannot be replaced, the other files still come back, and the result names the reason. If the program is killed in the middle of a restore, `.git` can be missing. Then restore the same checkpoint again.
- **How long versions of `.git` stay.** As long as their checkpoint, and at most 200 MB for each `.git` folder without the objects; the newest 40 always stay. A version with a commit that no later version names, or from before Git objects disappeared, stays for at least 30 days, also when its checkpoint is deleted. `list` shows it, and `restore ID .git` brings it back. Staged files that were not committed have no such extra time. The same is true for a deleted branch or stash in the reftable format, because the server cannot read the names there.
- **Limits for `.git`.** The first 20 Git folders and 200 `.git` files of a workspace are saved. After `git gc` the server keeps the old packs too, up to 2 GB for each `.git` folder (checked with every 50th checkpoint; with SHA-256 IDs there is no limit). Objects that the project really lost have no size limit for as long as a version needs them. The server goes by the names in a pack index and does not check the content, so a command that forges an index can shorten the time that lost objects stay. The check for damage looks at the main files and at the last commit, also of the submodules and linked worktrees of the checkpoint. It does not look at older history, other branches, or stashes: if Git does not work after a restore, restore `.git` by name. A `.git` file that leads to a folder outside the workspace is saved, but not that folder. Objects that Git takes from another folder (with `objects/info/alternates`, or a link in the place of `objects`) are not saved; `list` names both cases. When the workspace is on another disk than `~/.gemfingers`, a `.git` of more than 1 GB is not saved. Each change in `.git` copies its small files again. Usually that writes about 200 KB, but with thousands of loose branches and their logs it is much more: about 16 MB with 4,000 such files.
- **Limits.** The newest 200 checkpoints stay, and from before them the first one of each hour of the last day and the first one of each day. After 30 days they are deleted. Many small changes in a short time can therefore push out what was saved earlier in the same hour, but not the first checkpoint of that hour. Above 2 GB for one workspace, the older half is deleted, whatever its age.
- **Too large a workspace.** With more than 50,000 files or 1 GB of files that are not ignored, no change is allowed. The message names the largest folder. A restore still works: it looks only at files that a checkpoint holds, and leaves all others alone without saving them. If the saved files themselves have grown to more than 1 GB, name the files or folders that you want back; the checkpoint before such a restore leaves out the other files that changed.
- **Git settings of the project** (filters, hooks, and so on) are never used, because they can start programs.

`--no-checkpoints` allows changes without a save. Use it only when checkpoints fail. The tool `check` then does not know what changed, so it runs only a `check-command` that you set.

## Tests

The tool `check` runs the tests of your project. That is code from the project, so it runs as a command does: with a checkpoint before it, in the sandbox, and with your list of hosts. The server asks you for an approval only when the command line itself is [destructive](#destructive-commands); it does not look into the tests. A check runs whatever the tests and their settings say now, also what Gemini wrote there a moment ago.

- **A pass is a help and no proof.** The tests run in the same process as the code they test, and both can be changed by Gemini. Code can print a false report, a test can be made to check nothing, and a test can be skipped. So `Check result: no failures` and the `Checks:` line help Gemini to find its own mistakes; they do not protect you against wrong or hostile code. Read the changes before you trust them.
- **What the server does against mistakes.** For the tests that it finds itself, it says `no failures` only when the command ended with code 0, the report is complete, and at least one test passed. When tests or their settings changed since the last pass, the result names them. An error of the runner, a cut report, and a project without tests never count as a pass. Neither does a run during which a file of the project was written, also when the old content is back at the end: nobody knows what the tests read. The result is then `not known`, and it takes one more call. What the tests write themselves in each run is accepted from the second run on, if it is the same content or no program code.
- **`check-command`.** You set it with `gemfingers config set`. Gemini has no tool for it, and sandboxed commands cannot write the config. But the command often starts a file of the project, such as a `Makefile`, and Gemini can change that file. If the command prints no number of tests, exit code 0 is a pass, and the result says so.
- **Not covered.** The line is about files that a checkpoint holds, without the [ignored secret files](#checkpoints) in it. A change in an ignored file such as `.env`, in `node_modules`, in a file over 5 MB, or outside the workspace does not make a pass old. The same is true for documents and pictures (`.md`, `.txt`, `.png`, and similar), for another version of a tool, and for a server or database that the tests use. For Go, only the packages with changed files are tested, not those that use them, and the result says so. With several projects in the workspace, a pass without `All` is only about the project that it names.
- **What a pass can hide.** The server knows only what the test runner says. vitest and jest do not say when one of several changed files has no test. A changed test file that did not run gives `not known` with `node --test`, vitest, jest, and unittest. With pytest, with a script that does more than start the runner, and with your own command, the server cannot see that, and an old test file that never ran is not named by `node --test`, vitest, and jest either. The server knows Go, JavaScript, TypeScript, and Python. Every other file, such as `.json`, `.sql`, `.html`, `.c`, `.rs`, or `.sh`, counts as tested when the tests of the project around it passed, whether they read it or not. With all Go packages, a package without tests counts as tested, because the tests of another one can use it. A file that came and went while the tests ran is not noticed. For a command such as `make test` or `npm run build && node --test`, the server reads the numbers in the printed text, and other programs can print such numbers too; of a very long output, the middle is gone.
- **What can look worse than it is.** With `node --test`, a file without `test()` counts as no test, and neither does a test with the name of its own file. In the printed text of unittest, a class that skips itself in `setUpClass` can hide one test that passed, and a run inside a test can add its failures; the server's own unittest command does not have this problem. Tests that write new program code into the project in each run never give a pass. Put such files into `.gitignore`, or name another command with `check-command`.
- **Memory.** The report of one run may keep at most 16 MB in the server. Above that, the rest is dropped and the run is no pass.
- **What stays.** The full output of commands and the record of what was tested are only in memory and are gone when the server stops. The [audit log](#audit-log) keeps the first 1500 characters of each result. Tests can still write into the workspace, and what they change there is a change like any other.

## Secret files

Gemini can read `.env` and key files, but not their values. It sees the names, the comments, and a placeholder for each value, also for one like `PORT=3000`:

```
API_KEY=[HIDDEN:API_KEY]
```

These files count: `.env` and `.env.*`, `*.env`, `.envrc`, `.flaskenv`, `.dev.vars`, `.npmrc`, `.yarnrc.yml`, `.pypirc`, `.netrc`, `.git-credentials`, `*.tfvars`, `*.tfstate`, `google-services.json`, service-account JSON, `*.pem`, `*.key`, `*.p8`, `id_rsa` and similar, `master.key`, and names with the word `secret(s)` or `credential(s)`, such as `secrets.yml`, without an ending or with `.yml`, `.yaml`, `.toml`, `.ini`, `.properties`, `.cfg`, `.conf`, `.txt`, `.json`, `.csv`, or `.tsv`. In a `.json`, `.csv`, or `.tsv` file with only such a word in its name, only what looks random is hidden, because it can be a translation. Names with `example`, `sample`, or `template` are normal files.

- **Everywhere else.** The server removes the values of these files also from the output of commands, the report of `check`, search results, normal files, results of scripts, errors, diffs, the audit log, and the list of checkpoints. It does the same with the variables that you give with `pass-env`. It hides a value everywhere when it looks random (16 or more letters and digits, mixed), has a known token form, is a line of a private key, or is the login in an address. It hides any other value, such as `DB_PASSWORD=summer`, only next to its own name, because it could be a usual word. This counts for names that sound secret, for names in capitals, and for values with 16 or more letters and digits and no blank. Short numbers and words such as `3000` or `production` stay visible there, unless the name sounds secret. In a normal file that Gemini reads, searches, or edits, only names that sound secret and values that look random count: `.env.example` and `docker-compose.yml` often have the same `AWS_REGION` as your `.env`, and Gemini must be able to change it. The server knows a value also as a shell gives it to a program: without the comment behind it, without backslashes, and with the variables of the same file in the place of `$NAME`. The server cuts long texts only after it has hidden the values. A search in the output of a command also looks only at the hidden text, so its answer does not confirm a guess at a hidden value. A value stays hidden until the server stops, also when a command moves the file or you change the key.
- **Changes.** Gemini can edit such a file. It leaves the placeholder where it is, and the server keeps the value. The server refuses a write that lacks one of the values, puts a placeholder where it does not belong, or moves a value to a place where it can be read, also to a name under which the output of a command would show it, such as `x=`. A placeholder works only in its own file. When two secret files have different values for one name, the placeholders have a tag, such as `[HIDDEN:API_KEY~1a2b3c4d]`, so that a copy from the wrong file is refused. `edit_file` can remove a value only when a checkpoint holds the file, and the result names the checkpoint. After an edit of a secret file, the result shows no lines of it and no words of a syntax error, only its place. A command or an input for a command with a placeholder in it is refused, because it would write the placeholder over your key.
- **Your own view.** `gemfingers checkpoints diff` in your terminal shows the values. A `diff` for Gemini only names the secret files that differ. The warnings of the server are never filtered, so a command cannot hide them with a secret file of its own.

This is protection against accidents, not a wall. Commands can read these files, because your programs need them. **Not covered:**

- A command that prints a value in another form, such as `rev .env`, `base64 .env`, or one letter for each line. A Gemini that follows orders from a bad file can do this. So keep keys for production out of the project, and allow only hosts that you trust.
- A guess with `grep_search`. It searches in the real text and shows the hidden one, so a hit tells that the guess is right. With patterns such as `^API_KEY=[a-m]`, a Gemini that follows orders from a bad file can find a whole key this way, character by character: some hundred calls, less than a second, and no command.
- A value that is short or a usual word, away from its name: `echo $DB_PASSWORD` prints `summer`.
- A value with fewer than 16 letters and digits under a name in small letters that does not sound secret, such as `smtp_login: mailer77`. `read_file` hides it in the secret file, but `cat secrets.yml` shows it.
- A long value under a usual name in small letters, when there are more than about 100 of them for one name, such as `arn` in a large `.tfstate`. No warning names these.
- A strong password that has a dot and then only letters up to its next sign, such as `pV7&kLm2?Qx9.tRzk@Wn8c`, away from its name. The part around the dot could be a host, and a command must not be able to hide a host from the audit log.
- A value that a program builds with something from outside of the file, such as `$HOME` or a variable of another file.
- Secrets in normal files, such as a password in source code or in `config.yml`, when no secret file has them too. In the comments of a secret file only values that are commented out and words that look random are hidden. In `.netrc` and `.git-credentials` all comments are hidden.
- Files over 1 MB, more than 200 secret files, more than 1,000 values in one file, more than about 100 values for one name, and links that lead out of the project. The output of commands can show their values; `read_file` hides them or refuses the file. The server names such files in a warning.
- Secret files in `node_modules`, `vendor`, `.venv`, and `.git`. `read_file` hides their values, other output does not.
- Old values in the history of Git. The server knows only what stood in a file while it ran. When `.env` was committed and you changed a key before the last start, `git show`, `git log -p`, and `git diff` print the old one. A key that was ever committed should be replaced where it was made.
- A secret file that is new, for a moment: up to a few seconds in a very large project or on a slow computer. The search for such files takes at most 2 % of the time, and after a command it always runs. So when you make such a file yourself, another file with the same value can be read in this time, and the output of a background command that makes such a file and prints it can show a value in this time.
- What older versions wrote. `audit.jsonl` and `audit.jsonl.1` can hold values from before this protection. You can delete both while the server is stopped.

## Project instruction files

`AGENTS.md`, `CLAUDE.md`, and `.agents/skills/*/SKILL.md` tell Gemini what to do, so a downloaded project could give it orders. The server sends them only after you have accepted them:

```bash
gemfingers trust --show /path/to/project
gemfingers trust /path/to/project
```

Any change to one of these files asks again. Gemini can still read them with `read_file` as normal text. No tool can accept them.

## Plan and note

`manage_plan` keeps a plan and a note for the next chat in `~/.gemfingers/plan/`, one file for each workspace, mode `0600`. Commands in the sandbox and file tools cannot reach this folder. The values of [secret files](#secret-files) are hidden before the file is written. Any other secret that Gemini writes into a note, such as `API_KEY=...` from a chat, stands there as it is; only `/web` hides it.

- **A note is no order of yours.** Gemini wrote it, and nobody accepted it. A chat that follows orders from a bad file can write a note that misleads the next chat. So `workspace_context` and `manage_plan` say each time where the text comes from and that the files count. `/web` shows plan and note, with most invisible characters of the note made visible. To delete both, ask Gemini to clear the plan, or delete the file.
- **It outlives the connection.** `gemfingers revoke` does not delete it, and a new connection to the same workspace gets it. The same goes for a second server for this workspace.
- **`filesChangedSince` is a help and no proof.** It does not count deleted or ignored files.

## Git history

`git_history` runs your Git on a repository whose settings a command may have written. The server turns off the pager, hooks, the file watch, and external programs for differences and text. In addition, Git runs in a sandbox that can start no other program, write nothing, and use no network, and in which it can read of your files only the workspace and the toolchains. A version is turned into its hash first, so no text of Gemini becomes an option of Git.

- **Secret files are left out**, because the server does not know their old values. The answer does not say so, because that could confirm a guess at an old value. A call that names a secret file is refused.
- **Not covered.** An old secret in a normal file, for example a password in source code from last year, is shown when no secret file has it now. The server knows secret files by their present [names](#secret-files). `run_command` with `git log -p` has none of these limits; see the point about old values in [Secret files](#secret-files).
- Only macOS with the sandbox has this tool. On other systems, and with `--no-sandbox`, it refuses.

## Files that start programs

Some files start programs without a question: Git settings and hooks, `.vscode/tasks.json`, `.envrc`, and others. In remote mode, a change of a hook folder, `.vscode/tasks.json`, `.vscode/launch.json`, or `.envrc` by name needs your approval first, see [Destructive commands](#destructive-commands). After each command and file change the server compares all of these files with the state before.

- **Git settings.** There is one rule: a setting that can start a program (`core.hooksPath`, `core.fsmonitor`, `alias.*`, `filter.*`, `credential.helper`, and others) and that you have not accepted is removed, whoever set it. The server cannot know whose change it was, because a program that a command left behind can wait until nothing else runs. The other settings in the file stay, and a harmless old value comes back. The next result, `/web`, and the terminal of the server name what was removed, but not its value. The same happens to a setting that sends `git push` to the package caches, to the private `$HOME` of commands, or to a place inside a `.git` folder, because Git runs the hooks that it finds there.
- **When the server looks.** Before and after each command and each file change, about once a second while a command or a program that it left behind runs, after a restore of a checkpoint, when the server stops, and at its next start. A tool that only reads causes no look. When it has to remove settings in 5 of the looks within a minute while a command runs, in one repository or in several, it stops all running commands, also a dev server. The address of a new clone does not count for this. If a setting cannot be removed, the result and `/web` say so with a warning, and the server tries again at each look.
- **Your own settings.** Set what your project needs as usual, for example `core.hooksPath` for husky. The server removes it at its next look, and one command brings it back:

  ```bash
  gemfingers git-settings
  ```

  It shows every removed setting with its whole value, and says when it was removed and whether a command of Gemini was running. When you type `yes`, the setting is there again, and from then on the server leaves exactly this value in exactly this repository alone, also while commands run. There is one question for each settings file and each origin. What you set while a command runs is in the same question as what a command set in this time, because the server cannot tell them apart, so read every value before you type `yes`. Without a folder, the command takes the project that you are in, or else the one in `config.json`; you can also name one or more folders. `--show` only shows, and also lists what you have accepted. To end an acceptance, remove the setting yourself, for example with `git config --unset-all core.hooksPath`.
- **What Gemini cannot do.** The list of accepted settings is in `~/.gemfingers/watch/`, where commands can neither read nor write. This, and not the question in the terminal, keeps a command from accepting its own setting. The question is only as good as your look at the value, so do not type `yes` because Gemini asks you to. The list keeps the last 20 settings that were removed while a command ran, and the last 20 others, for 30 days. A value that it cannot hold (more than 4 KB, or no space on the disk) is shown in the terminal of the server before it is removed.
- **What needs no question.** Name, email, signing with `commit.gpgSign` and `gpg.format`, `diff.tool`, `pull.rebase`, remotes over HTTPS or SSH, new branches, submodules, and worktrees are left alone. Your global settings (`~/.gitconfig`) are never touched, so a global `git lfs install`, a pager such as delta, and global aliases need nothing.
- **Filters.** Without its program, Git skips a filter and commits the file as it is, for example with the password that the filter takes out. So when the server removes `filter.X.clean` or `filter.X.process`, it also sets `filter.X.required=true`. `git add`, and often `git status`, then stop with an error for these files until you decide. When you accept the filter, `required` gets its old value back. If you do not want the filter at all, run `git config --unset-all filter.X.required`.
- **When a setting cannot be removed.** While a command runs, the server tries again when the file changes, and otherwise after a pause that grows up to one minute. Before each change and at the end of the command it tries in any case. With more than 20 dangerous settings in one file, it puts back the file as it was before, so other new settings in it are gone too.
- **When you use Git at the same moment.** What `git config` writes while the server removes a setting does not get lost, with one exception that is named below. While no command runs, the server first waits until nobody has written the file for 0.1 seconds, but not longer than a second. Then it swaps the file under Git's own lock. A `git config` in exactly this moment stops with `could not lock config file`; run it again. In a test with scripts of 15 calls beside a working server, 9,000 calls had no error and lost nothing. When somebody else holds the lock all the time, the server tries 4 times within about a second, and then leaves the file alone until the next action and says so. While a command runs, the server does not wait for a quiet file, and the third try writes in any case, so that a command cannot stop the removal. Before this try the server takes Git's lock, and waits up to 0.25 seconds for it. In a test with a program that wrote into the file all the time, while the server looked without a pause, 2,400 calls of `git config` lost nothing, and 746 of them stopped with the error above. It also keeps what somebody has written since its last read. The exception: when a program takes the lock again and again, the third try writes without it. A setting that you write in the last moment before this, or together with a new dangerous one, can then be lost. The same is true when you save the file in an editor during this try, because an editor does not use Git's lock.
- **Included files.** When an accepted `include.path` or `includeIf` leads to a file in the workspace, the same rule counts for this file, also when Git tracks it. So after you have accepted the `include.path`, the settings in the file that start programs are removed until you accept them too.
- **Programs that detach themselves.** On macOS each command gets a random name in its sandbox profile. A program cannot leave its profile, so the server finds every program with this name, also one that has left its session and cleared its environment. It is in the task list like any background command. The stop of the server ends it, and after a crash the next start ends it before it looks at the project. At each start the server tests that this works on your version of macOS, and says so when it does not. On Linux and with `--no-sandbox` such a program is not found.
- **Every repository in the workspace** is checked, at any depth, also in ignored folders and `node_modules`, and also submodules, linked worktrees, and Git folders with another name. `git status` in the project can start programs from all of them. When a folder can be entered but not listed, or `.git` is locked, the server gives you the normal rights back so that it can do this.
- **A `.git` that leads to the package caches or to the private `$HOME`** of commands is removed, and the result says so. Commands can write there, so the settings in such a Git folder cannot be trusted.
- **Named, not removed.** Changes to hooks of these repositories, `.husky`, `.githooks`, `.envrc`, `.vscode`, `.idea` run settings, `.devcontainer`, `.claude`, `.codex`, `.gemini`, `.mcp.json`, `.github/workflows`, the scripts in the top `package.json`, dangerous settings of bare repositories, and the hook folder in the workspace to which an accepted `core.hooksPath` leads are allowed, but the result names them. The same is true for a new link to a folder in the package caches or in the private `$HOME` of commands. Look at them before you open the project in an editor or commit.
- **At a start.** What was set while the server was off is removed too, and the terminal names it. Only at the first start with a project does the server take the settings that are there as yours. It names them, and `gemfingers git-settings --show` shows their values. After an update from a version without this list, it accepts what the old version knew, names it, and removes what is new. When the list cannot be read, nothing counts as accepted. For the other files the server keeps names and checksums in `~/.gemfingers/watch/`, and names on the terminal and on `/web` what is different since it last looked, for example after a crash. It writes only when something changed.
- File tools cannot write inside a Git folder. When a file outside it is the same file under another name (a hard link), the write works, and a dangerous setting is then removed.

Commands may write `.git/config` at all because normal Git work needs it: `git init`, `git clone`, `git remote add`, `git push -u`, `git submodule add`, and `git config user.name` stop with an error without it.

What remains:

- While a command or a program that it left behind runs, a dangerous setting can be active for a little more than a second: the server looks once a second, and on a busy Mac the look and the removal take time too. After it removed one, it looks five times a second until nothing came back for a second. A program that sets it again and again can do that 5 times within a minute, and then the server stops it. If you use Git in the project in this moment, the program starts. Hooks and the other named files stay as they are, and the result of the next tool names them. In a workspace with more than about 10,000 folders, a new repository can be found some seconds later. When a command has ended, its settings are checked before Gemini gets the result. While nothing of Gemini runs, nobody looks: a setting that a program of yours makes stays until the next action.
- At the first start with a project, the server cannot know who made the settings and files that are already there. It names the settings, but not the hooks and other files, so look at both yourself in a project that you do not trust.
- A setting from the last second before a crash or a loss of power stays until the next start.
- A command can unset a setting that you have accepted. The server does not name this, and the acceptance ends with it, so you are asked again when you set it again.
- When you accept `core.hooksPath`, you do not accept the files in that folder. Commands can change them, the server names such a change, and Git still runs them.
- An acceptance belongs to one place. When you move the project or a repository in it, the server asks again.
- With `--no-sandbox` a command can also write the list of accepted settings, so there the rule protects only against mistakes.
- Git uses a bare repository only when you start it in that folder or below it, or when you push to it. The settings of such a folder are named and not removed, because a `.git` folder that was moved away looks the same.
- The search stops after 100,000 folders, 100 levels, or 200 Git folders, and it cannot look into a folder that is closed to the server. When `.git/modules` or a folder in it is a link, it checks the place only if that is a Git folder itself. The server names what it did not check: at its start, in the next result, and on `/web`.
- Where a remote leads is checked only when the setting changes. One settings file can name 100 repositories on this computer; the addresses after that are removed unchecked. If it leads to a folder in the workspace, and a command later puts a link or a `gitdir:` file in the place of this folder, `git push` can start a program and there is no message.
- Links to folders outside the workspace are not followed. A repository behind such a link is not checked, so do not use Git in it. A `.git` that leads to another place outside is named when it is new. The watched files behind a link are named too when they change, but when a whole folder such as `.husky` is a link to a place where commands cannot write, only new and removed files directly in it are named.
- The server does not look at the programs that your own settings name, such as a filter script in the workspace: a command can change them. It does not read your global Git settings, or the settings of a repository whose `.git` is outside the workspace.

This is a second line of defense. It does not look at every file: a `Makefile`, a nested `package.json`, or the source code itself can also hold a harmful command.

## Allowed hosts

`gemfingers allow HOST` adds one host to `allowHosts` in `config.json`. A running server uses the new list from its next command. The **Allow** button on `/web` does the same. If it cannot change `config.json`, the host stays blocked and the page says why.

On Windows, `run_command` uses `cmd.exe /C` (or `ComSpec`) with no OS sandbox, so this guard stays in charge. Console output that is not UTF-8 is decoded from the OEM code page.

## Audit log

Tool calls are appended to `~/.gemfingers/audit.jsonl` (override with `--audit-log` or `GEMFINGERS_AUDIT_LOG`; `off` / `none` or `--no-audit-log` disables it). Each line is JSON with `ts`, `session`, `tool`, `args`, `output`, and `isError`. The line of a call that Gemini made has two more fields: `ms`, the time until the answer was ready, and `bytes`, the size of the whole answer with all notices and images. The calls inside of it, such as each file of `Paths` or each call of a script, have a line without these two fields, so nothing counts twice. The file is mode `0600`. At 5 MiB it is renamed to `audit.jsonl.1` and a new file starts. Arguments are clipped to 500 characters and output to 1500. The output can hold lines of your files, also the lines that `edit_file` changed. The in-memory audit page still keeps the latest 200 calls.

**Use of each tool.** `/web` shows a table from this file and `audit.jsonl.1`: for each tool the calls, the failed ones, the time, and the size of the answers, for at most the last 7 days. A name that is not a tool of this server counts under "other names". The size shows which tool fills the context of Gemini. It is a number of bytes, not of tokens, and it says nothing about your limit at Google. After a bug in a tool, the size is 0.

The line above the table is an estimate over all chats together, because the server cannot see chats. It takes a new step when a call starts more than 3 seconds after the end of the calls before it. The time that Gemini took is the sum of these gaps. A gap over 2 minutes counts as a pause of yours and not as time of Gemini. A shorter pause of yours, for example while you type, counts as time of Gemini. In the time that the server worked, calls that ran at once count one time, so it can be less than the sum of the table.

Values from [secret files](#secret-files) are replaced with `[HIDDEN:NAME]`, and other passwords, tokens, and private keys with `[REDACTED]`, before a call reaches the file or the audit page. This finds known token formats and values whose name says what they are (`DB_PASSWORD=…`, `--token …`, `Authorization: …`). It cannot find a secret without such a sign that is in no secret file, so still treat the file as private. A command that waits for approval is shown in full, because you must see what you allow. Gemini gets tool results without the values of secret files; the `[REDACTED]` rule does not change them.

When a command asks for a password and Gemini answers with `manage_task` `send_input`, the logs and the list of checkpoints get only the length of the answer. The server knows such a question by the last line of the output: it is still open or ends with `:`, `?`, or `>`, and it contains `password`, `passphrase`, `passcode`, `passwd`, `secret`, `token`, `credential`, `PIN`, `OTP`, `code`, or `key`. Until the program prints something else, every input is stored only as a length, also a command for a shell. The server does not find a question in other words or in another language, an answer that Gemini sends before the question is there, a password in the code of an `execute` script, in a command line, or in a file, and a program that prints the password again.

## OAuth

`local` and `stdio` do not require OAuth unless a static Bearer token is set. The remote modes do. The owner password is only for the approve page and `/web`.

**The server does not check a Google account.** Google's guide for these connections describes no account name in the requests, so there is nothing to check. A token proves only that somebody at your computer, or somebody who knew the owner password, approved this client. These rules make that as narrow as possible:

- **Pairing.** A client can ask for approval only while pairing is open: 15 minutes, also when the computer sleeps, after **Connect Gemini** in the panel, `gemfingers pair`, or a button on `/web`. It never opens by itself. One approval closes it for all others. Connected clients continue to work. An app that registered itself in an automatic pairing (`--auto`) and was not approved cannot ask again in a normal pairing.
- **With the address only.** After **Connect Gemini** or `gemfingers pair --auto`, and only in those 15 minutes, an app can register itself. At other times `/register` answers 403 and the metadata does not name it. An app that registered itself has nothing yet: it needs your approval.
- **The code.** Each request has its own code of 8 letters and digits. The page in the browser shows it, and so do the panel, the terminal, and `/web` on your computer. The name of an app is only what it says about itself, so compare the code and not the name. The panel and `/web` send the request together with its code, and the server refuses when they do not belong together, when the request is over, and when it was answered before. A request waits for 10 minutes and never longer than the pairing. One approval is for one request. At most five requests have a code at the same time; a later one gets a page with only the password.
- **The page belongs to one browser.** The browser that pressed Connect gets a random value in a cookie (`HttpOnly`, `Secure`, `SameSite=Lax`, only for this page), and the server keeps its hash. Another browser that opens the same address sees no code and does not go on after your approval. The owner password does not count there either, so nobody gets access with it when he sends you the address of his own page. Only the page for a client ID that you made works in each browser. The page asks every two seconds whether you have answered. For that it has one small script, and its Content-Security-Policy allows only this script, by its hash.
- **What the code does not cover.** If somebody sends you a link and you open it, your browser makes the request, so it shows a code that you did not ask for. The access still goes only to a callback address of Gemini. Approve only when you pressed Connect in Gemini a moment ago.
- **A client ID and a secret that you enter yourself.** `gemfingers pair` makes both. The secret is shown once, stored only as a hash, and always necessary at `/token`. During this kind of pairing nobody else can ask.
- **One exact callback address.** The code goes to a host that every Google developer shares, so the server compares the whole address and not the host. Before the first approval it must have the form that Gemini uses for custom apps. The approval pins it, and later requests must have the same one. `gemfingers pair --redirect ADDRESS` pins it before. A refused address and a refused registration are printed in the terminal with the reason, at most 3 and then one each minute. While pairing is closed, it is one line each minute.
- **Memory first.** A client that registered itself and is not approved exists only in memory, in lists with a limit where a new entry replaces the oldest. Of the requests, the oldest without a code goes first, so a flood does not push out yours when it has one. `oauth.json` (`0600`) holds SHA-256 hashes of secrets and tokens, never the values.
- **The refresh token stays the same.** Google requires this: a server "must avoid rotating the Refresh Token". So a stolen copy does not show itself. For that reason it works only together with the client ID and, if the app has one, the secret. It ends after 30 days without use, and ends after 180 days in any case. Then you approve again. An access token works for one hour.
- **One address.** A token works only for the MCP address for which it was made.
- **PKCE.** A client without a secret must use PKCE with S256. A client with a secret may leave it out, and the terminal then says so once. `plain` is refused.
- **One scope.** Every client gets `gemfingers` and nothing else, whatever it asks for.
- **Wrong passwords** count for all senders together: 10 tries, then one more each 2 seconds. The approve page has one such budget. The first try for each new approval request is free, so that a flood cannot lock you out, and `/authorize` limits how many of those exist (30, then one each second, and only while pairing is open). `/web` has two budgets, one for requests from this computer and one for all others. `/register` and `/authorize` have limits of the same kind, and so do failed requests to `/token` and `/revoke`. Correct `/token` requests are never limited, so a flood cannot stop a connected client. While Gemini can connect with the address only, a flood of registrations or requests can use up a limit and keep Gemini out. Pairing with an ID and a secret has no such weak point, because only the holder of the client ID gets that far.

To end access: `gemfingers revoke` ends every connection and deletes the static Bearer token, also when the server is stopped. The commands, scripts, and open requests of an ended connection stop at once, and the files that it had claimed are free. `write_file` and `edit_file` write nothing for it any more. A restore of a checkpoint that has begun is finished. The same happens when you disconnect one client, when Gemini ends its connection, and when a new app takes the place of the old one. `gemfingers connections` and `/web` show each connection and when it was last used; `/web` can also disconnect a single one. Gemini calls `/revoke` (RFC 7009) when you disconnect the app there. Revoking one token ends the whole connection. The answer does not say whether a token exists.

### Static Bearer token

A static token (`--bearer-token`, `GEMFINGERS_BEARER_TOKEN`, or `bearerToken` in `cloudflare.json`) skips all of this: no pairing, no callback address, no password, and no end. The remote modes refuse to start when one is set. If another MCP client needs it, start with `--allow-bearer-without-login`; the token must then have at least 20 characters. Gemini does not need it.

### The console page

`/web` can approve commands and open pairing, so it opens only for a request that comes directly from this computer. Three things must be true: the sender is this computer, the `Host` header names this computer, and there is no header that a proxy adds (`Forwarded`, `Via`, `X-Real-IP`, `X-Forwarded-*`, `CF-*`, `Tailscale-*`). The `Host` header alone is not enough, because Tailscale passes on the one that the caller sent. The owner password is necessary in any case.

**Nginx on the same computer** adds no header by default and replaces `Host`, so its requests look local. Add these lines next to `proxy_pass`:

```nginx
proxy_set_header Host $host;
proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
```

Without them, the server still refuses HTTP/1.0, which many nginx versions send by default, but it cannot refuse HTTP/1.1.

The same is true for a tunnel that forwards plain TCP, such as `ssh -R`: do not use one for a server with this console.

`gemfingers config set remote-console=true` opens the console at the public address again. Then only the password protects it.

### Approve in the app

On a Mac, the pages **Status** and **Live** of the app (`gemfingers`) show what waits for you. Press Enter on a request to read all of it: what Gemini says that it is for, the steps before it, the whole command, and why you are asked. **Approve** needs Touch ID, or the password of your account when no finger is possible. **Deny** needs nothing.

The server shows the Touch ID question, not the app. So another program that finds the way to the server can approve nothing without you. One confirmation is good for one request with exactly the text that you read. macOS calls the program in this question "osascript". Blocked internet addresses are only on the phone page and on `/web`. The draft of a role can be accepted here as it is, and corrected on `/web`. On Linux and Windows, approve on `/web`.

### Approve from your phone

With `gemfingers config set approval-page=tailnet`, a second and much smaller page shows on your phone what waits for you: destructive commands, changes of files that start programs, roles, and blocked internet addresses, each with its whole text. It also has the buttons for the [level](#levels-look-build-wide). It is off by default, works only on macOS and in a remote mode, and needs the Tailscale app on the Mac and on the phone, with the same login. It is not public: Tailscale shows it only in your own network (your tailnet), at `https://NAME-OF-THE-MAC.YOUR-TAILNET.ts.net:8444`.

To set it up, start the server again after this setting. In the control panel (`gemfingers`) choose **Phone** and then **Add a phone**, or run `gemfingers phone add`, and point the camera of the phone at the QR code. Tap the button on the page. The phone makes a passkey. (Without a camera, open the printed address and enter the code.) Then save the page as a bookmark or on the Home Screen, and always use that. Gemini never gets the address of this page, so a link to it in a chat is false.

- **What a request is for.** Above each request you read what Gemini says that it is for, and the three steps before it, here and on `/web`. The end of the page shows what Gemini does now. These are the words of Gemini, not a check by the server: decide by the command itself. When two calls run at the same time and it is not clear which one asks, the words are left out.
- **Face ID for each decision.** An approval and each step to a higher level or to more time need the passkey of your phone. One Face ID is good for one decision about exactly the text that you read, for 2 minutes. If the text changed or the request is gone, nothing is approved. **Deny** and a lower level need no Face ID.
- **Your network is a filter, the passkey is the proof.** The page answers only at its exact address, only through Tailscale and never through Funnel, and after the first phone only for your Tailscale login. Another program on this Mac could write these headers itself. It could then read the waiting requests, deny one, or go to a lower level, but approve nothing.
- **Phones.** Only you, on the Mac, let a phone in, in the control panel or with `gemfingers phone add`: with a code for 10 minutes, for one phone, with at most 5 wrong tries. The terminal of the server names each new phone. `gemfingers phone list` shows all of them, and `gemfingers phone remove NAME` puts one out at once. The list is `phone.json` in `~/.gemfingers`. It holds public keys and no secret, and commands and file tools cannot read or change it.
- **Commands cannot reach the page.** It has its own port on this computer (7710), which commands can neither open nor use, so they also cannot show a false page when the server is stopped.
- **Time.** While the page is on and a phone is set up, a request waits 30 minutes for you, not 5, and the draft of a role 24 hours, as always. An approval is still good for one run in the next 5 minutes. While the page is open on the phone, it looks for news every 3 seconds.
- **When it cannot start**, for example because port 7710 is in use or because port 8444 is public in Tailscale, the server says why and works without the page.
- **Sleep.** A Mac that sleeps answers nothing: no page and no Gemini. While the page is on and the level has an end (`build --for 3h`, `wide`), the server keeps the Mac from going to sleep by itself, but only with a power cable, and only until that end. A closed lid still sleeps. For a longer time away, set a time limit.

What this page does not cover:

- A command or a change of a file is shown exactly as it is, here and on `/web`, so also with the value of a [secret file](#secret-files) if Gemini has put one into it. A command can write a secret file itself, and with a filter it could hide from you what the next command does.
- Without the sandbox (`--no-sandbox`), a command can change the list of phones or take the port of the page. Do not rely on the page there.
- The phone gets no message when something new waits. The Mac shows one, at most one a minute, so a second question in the same minute is only on the page. It always has the same text and does not name the command. macOS can hide it, for example in a Focus. You also see it in the Gemini chat and on the page.
- Whoever has your unlocked phone and can pass Face ID or its passcode can approve.
- The passkey belongs to the name of the Mac. After a new name of the Mac or of the tailnet, add the phone again.
- For the address, Tailscale gets a certificate, so the name of your Mac and of your tailnet are in the public certificate log.
- An allowed internet address stays allowed for all commands until you delete it from `config.json`.
- When the server crashes, Tailscale still shows the address, but nothing answers there. The next start uses it again. `gemfingers config set approval-page=off` takes it away at once, and nothing else that you show with Tailscale.

#### The call waits for your answer

While the page is on and a phone is set up, you say what you want once, approve, and it runs. You do not have to write "go on" in the chat. This holds for commands and for changes of files that start programs, not for roles and internet addresses.

Gemini sends the call and gets an answer at once: it waits for you. Gemini writes that in the chat, in a line with "⏳ **Waiting for your approval:**", what it wants to do, and what for. Then it sends the same call again, and this one waits for you, about 35 seconds. The Mac shows a message, and the page on the phone shows the request.

- **You approve:** the server checks everything again (level, role, checkpoint, what the command deletes), and the command runs in this call. The phone says "Approved. It runs now."
- **You deny:** Gemini gets the answer that you denied it, and that it must not send it again unless you ask. For 8 seconds, or for a minute when no call waits at that moment, the same call gets this answer without a new question to you.
- **You need longer:** the call ends. Gemini is asked to tell you that you approve on the page and then write "go on". The request stays on the page. After your approval, "go on" runs it.

The longest call that Gemini was seen to wait for took 44 seconds. So the server answers after about 43 seconds at the latest, also when `holdMs` is longer. This time is for the wait, the checkpoint, and at least 5 seconds of the command. A command that is not finished then goes on as a background task. A checkpoint cannot be cut short. When it takes much longer than the one before, Gemini gets the answer "Not finished yet", and the work goes on. The same call then gets the result, up to 5 minutes later, and nothing runs twice. When Gemini has changed a file after it got that answer, the call is a new one and runs again. Other calls work during the wait.

- **Without a phone, nothing waits.** When no phone is set up, or the page is off, the call is refused at once. Approve it on `/web`, then write "go on" in the chat.
- **What ends a wait:** `gemfingers stop`, a level or role that allows less, the end of the page, the removal of your last phone, and the end of the connection of Gemini. A command does not start, and no file changes, when the client went away before that, or when you disconnect it. A script that has already started goes on when the client went away, and the same script starts again when Gemini sends it again. But the server sees only its own connection. When a tunnel or Google keeps it open after you close the chat, the command still runs after your approval. When the connection ends, its requests and your unused approvals end too, and a file change that you have approved is not written any more. Your unused approvals also end when the level goes down or a role allows less than before. This holds until the command starts, the file changes, or the program gets the input: when it happens during the checkpoint, you are asked again.
- **One approval, one run.** Gemini often sends a call twice at the same moment. Both wait for the same request, the command runs once, and both get the result. The same call up to 8 seconds after the run gets the earlier result with the words "Not run again". This is not so when Gemini has started another command, stopped one, or changed a file in between. So after a rejected `git push`, Gemini can pull and push again.
- **The reason that you read.** Each request says why it needs you, for example which file no checkpoint can bring back. When the reason is another one just before the command runs, your approval does not count, and you are asked again. The reason names one file, and not all of them. A command that also does something else that needs you, such as a push over SSH, shows both reasons in one request.
- **Without a question too:** when the same command or `check` comes again within 3 seconds, the first one still runs, and no file was changed in between, it does not run twice. Commands with `IsDaemon` or `NeedsInput` do.
- **A change happens once:** when the same file change, `send_input`, or script comes again while the first one still runs, or within 1 second after the first one came, it is not done again, and both calls get the result. Other changes in between do not matter. When the client went away before it got the result, the same file change or `send_input` gets it up to 3 seconds later. After that, the same change is a new one. A command that writes a file is no file change here: when it has ended, the same command runs again.
- **Not in scripts.** A command inside an `execute` script, and text for `send_input`, do not wait. They are refused, and work when Gemini sends them again after your approval.

OAuth HTTP routes on a remote server:

- `GET /.well-known/oauth-authorization-server`
- `GET /.well-known/oauth-protected-resource`
- `GET /.well-known/oauth-protected-resource/mcp`
- `POST /register`
- `GET` / `POST /authorize`
- `POST /token`
- `POST /revoke`
- `GET` / `POST /oauth/approve`

`/token` and `/revoke` accept `client_secret_basic` and `client_secret_post`. `none` is only for a client that registered itself that way. `/token` needs the `redirect_uri` of the authorization request. `/mcp` requires a Bearer access token (or a configured static Bearer token). Unauthenticated `/mcp` returns HTTP 401 with `WWW-Authenticate` pointing at the protected-resource metadata.

## CORS

Remote `/mcp` sends `Access-Control-Allow-Origin: *` and allows `GET, POST, DELETE, OPTIONS`. Allowed request headers include `Authorization`, `Content-Type`, `Accept`, `MCP-Protocol-Version`, `Mcp-Session-Id`, and `Last-Event-ID`. Exposed headers are `WWW-Authenticate` and `Mcp-Session-Id`. Local `connect=local` does not enable CORS on `/mcp`, so a random webpage cannot read loopback MCP responses.

OAuth metadata, `/register`, `/authorize`, `/token`, and `/revoke` also send CORS headers on remote mode.

## Connections and hosts

The headers of a request must arrive in 10 seconds and the whole request in 30 seconds. An idle connection closes after 2 minutes, and at most 200 connections are open at a time. These limits do not apply to answers: a tool call or a stream may take longer. When all 200 are open, the oldest one that carries no accepted request makes room, so a stranger who opens many connections does not keep Gemini or you out. A connection with a running tool call or stream stays.

On a connection from this computer, which includes every tunnel, the server accepts only its public hostname and names of this computer (`127.0.0.1`, `localhost`) in the `Host` header. This stops web pages that point their own name at your computer. `/web` also refuses forms that another page sends, and a login works only for the hostname where you typed the password. A login on this computer does not work through a tunnel.

## Request logging

Remote HTTP logs one line per request to `~/.gemfingers/requests.log` (mode `0600`, rotates at 5 MiB to `requests.log.1`). Tokens, passwords, and codes are redacted, a line has at most 500 bytes, and in a flood only a count of the skipped requests is written. Requests without a login get at most one line in 10 seconds after the first 200. The terminal of the server shows the same lines, but a file such as `nohup.out` does not get them. Disable with `GEMFINGERS_REQUEST_LOG=0` (also `false`, `off`, or `no`). Local mode does not wrap the handler with this request log.

## HTTP routes

| Path | Role |
|---|---|
| `/mcp`, `/mcp/` | Streamable MCP |
| `/healthz` | Health JSON |
| `/web`, `/web/` | Audit page (owner password, only on this computer) |
| `/web/login` | Audit login |
| `/web/approve`, `/web/deny` | Decision about a destructive command, a file that starts programs, or a change of the role; delete a draft |
| `/web/kill` | Stop a background command |
| `/web/level` | Change the [level](#levels-look-build-wide) |
| `/web/role` | Accept the draft of a [role](#roles) with the text from the field |
| `/web/pair`, `/web/disconnect`, `/web/revoke-all` | Open pairing, disconnect one client, end all connections (remote modes) |
| `/web/pair-approve`, `/web/pair-deny` | Answer the request of an app with its code (remote modes) |
| `/web/allow-host` | Allow an internet address that was blocked |
| `/icon.png`, `/icon.svg`, `/favicon.png`, `/favicon.ico` | Icons |
| `/` | Remote origin probe used by some MCP clients |

See also: [Connect](./connect.md) · [Tools](./tools.md) · [CLI reference](./reference.md)
