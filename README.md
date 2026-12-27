<p align="center">
  <img src="docs/icon.svg" width="112" height="112" alt="GemFingers icon: a hand with a cut gem as its palm">
</p>

<h1 align="center">GemFingers</h1>

<p align="center">
  Local MCP hands for Gemini on the web: one Go binary that lets Gemini read, search, and edit files and run commands on this computer.
</p>

> A hobby project, not a product, and not connected to Google. It lets an AI change files and run commands on your computer. Commit your work first, and read [Known limits](#known-limits).

## What it does

- Read, write, edit, search, and outline files in a chosen workspace
- Run local commands and manage background tasks
- Run your project's own tests for the files that changed (Go, vitest, jest, `node --test`, pytest, unittest, or a command that you set), and name syntax errors right after an edit
- Keep file tools inside the workspace, wrap `run_command` in an OS sandbox when the machine supports it (macOS Seatbelt or Linux bubblewrap), and ask you first: in remote mode before a command deletes what a [checkpoint](docs/security.md#checkpoints) cannot bring back, and without a sandbox before every destructive command
- Three [levels](docs/security.md#levels-look-build-wide) that only you change: `look` reads, `build` changes files, `wide` adds the whole internet for 30 minutes
- [Roles](docs/security.md#roles): texts that you accept and that limit Gemini to some tools and folders for one kind of task (folders on macOS)
- Show `.env` and key files to Gemini without their values, and remove these values from the output of commands ([what this does not cover](docs/security.md#secret-files))
- Push with your own Git login, without giving the login to Gemini: you approve a repository once, and a force push always asks ([how](docs/security.md))
- Serve several projects, and let Gemini choose the one that fits your request
- See each step of Gemini live in the terminal, while its own page still waits
- Ship as a single cross-platform Go binary with no extra runtime

## Quick Start (3 Steps)

### 1. Build

You need Go 1.25 or later:

```bash
git clone https://github.com/raazifaisal/gemfingers.git
cd gemfingers
make build
cd bin
```

The commands below start with `gemfingers`, so move the file to a folder on your `PATH`:

```bash
sudo mkdir -p /usr/local/bin
sudo mv gemfingers /usr/local/bin/
gemfingers version
```

On Windows, rename the file to `gemfingers.exe` and put it in a folder on your `PATH`.

### 2. Start and configure

**You do not need to buy a domain.** Gemini on the web needs an HTTPS URL. Tailscale Funnel and Cloudflare can provide one.

| Mode | `connect` | Gemini on the web |
|---|---|---|
| Tailscale Funnel | `tailscale` | Fixed `https://machine.ts.net/mcp` |
| Cloudflare | `cloudflare` | Temporary `https://xxxx.trycloudflare.com/mcp` (hostname changes each start). A Named Tunnel can keep a stable URL |
| This machine only | `local` | Cannot connect. Use `http://127.0.0.1:7676/mcp` or stdio |
| Your HTTPS proxy | `public` | Your `https://domain/mcp` |

Cloudflare quick tunnels need no Cloudflare account. `serve` uses `cloudflared` from `PATH` when it is installed, and can download a SHA256-verified copy into `~/.gemfingers/bin` if it is missing. Installing `cloudflared` on `PATH` is still the simplest setup.

Go to your project and serve it. The first time, a form asks for the settings:

```bash
cd ~/code/my-shop
gemfingers serve
```

The app opens in the terminal and shows the state, the address for Gemini, and what Gemini does. The server runs until you stop it or close the app.

`gemfingers` alone opens the same app from any folder and serves nothing until you choose **Start**.

Without the form: `gemfingers init --connect cloudflare --workspace /path/to/project`. `gemfingers url` and `gemfingers password` print the address and the owner password.

### 3. Connect to Gemini on the web

1. In the app, start the server, choose **Gemini**, and then **Connect Gemini**. For 15 minutes, Gemini can connect with the address only.
2. Open [gemini.google.com/customize/connectors](https://gemini.google.com/customize/connectors) and choose **+ Custom**. Paste the address from the app (Enter copies it; it ends with `/mcp`). Leave everything else empty.
3. Press Connect. A page of your own server opens and shows a code, such as `ABCD EFGH`.
4. The same code appears in the app. Compare the two, and approve only the code that your browser shows. The browser goes on by itself.
5. Select this app in the Gemini chat so tools can run.

Without the app: `gemfingers pair --auto`, and then `gemfingers pair --approve ABCD EFGH` with your code.

**If Gemini asks for a client ID and a secret**, choose **Connect with ID and secret** in the panel, or run `gemfingers pair`. Enter the values in Gemini, press Connect, and type the owner password on the page that opens. The steps are in [docs/connect.md](docs/connect.md#with-a-client-id-and-a-secret).

`gemfingers serve --plain` prints one line for each step of the connection, so you see where it stopped. `gemfingers connections` shows who is connected, and `gemfingers revoke` ends every connection.

A trycloudflare hostname changes every start; update the connector. Tailscale Funnel and a Cloudflare Named Tunnel stay stable. Details: [docs/connect.md](docs/connect.md).

### Choose a project

Each folder that you serve is a project that Gemini can choose. Run `gemfingers serve` in each one, or open the app, go to **Projects**, and press Enter on it. **Add a folder** opens the folder window of macOS. Gemini sees only the folders that you serve now, and it chooses the one that fits your request.

Gemini works in one of them at a time. A switch takes a few seconds and stops the commands that still run in the old one. Gemini stays connected. The settings, such as the allowed hosts, are the same for all projects. More: [docs/reference.md](docs/reference.md#choose-a-project).

## Local MCP clients (stdio mode)

For Gemini Desktop, an editor, or any local MCP client. No port and no prior config:

```bash
gemfingers stdio --workspace /path/to/project
```

```json
{
  "mcpServers": {
    "gemfingers": {
      "command": "gemfingers",
      "args": ["stdio", "--workspace", "/path/to/project"]
    }
  }
}
```

Protocol traffic uses stdout; human logs use stderr.

## Common commands and flags

```text
gemfingers                 Open the app: state, live steps, projects, level, phone, Gemini, and all settings
gemfingers serve           Open the app and serve the folder where you are
gemfingers open            Switch Gemini to this folder; also: open /path/to/project
gemfingers projects        List your projects; also: projects remove NAME
gemfingers stop            Stop the running HTTP server
gemfingers setup           Edit config in the terminal UI
gemfingers init --connect cloudflare --workspace /path/to/project
gemfingers config set connect=tailscale
gemfingers config show     Show the settings and what commands may reach
gemfingers url             Print the HTTPS MCP URL
gemfingers pair --auto     Let Gemini connect with the address only; open for 15 minutes
gemfingers pair --approve CODE   Approve the code that your browser shows
gemfingers pair            The second way: make a client ID and secret for Gemini
gemfingers connections     Show who is connected and when it was last used
gemfingers revoke          End every connection
gemfingers password        Print the owner password
gemfingers level look      Gemini reads only; also: build, build --for 3h, wide (see docs/security.md)
gemfingers phone add       Let your phone approve with Face ID (see docs/security.md)
gemfingers push            Show the Git addresses that Gemini may push to; also: push remove ADDRESS
gemfingers doctor          Check mode, URL, and tunnel
gemfingers stdio --workspace /path/to/project
gemfingers help serve      Flags for serve (also: help stdio, help init, help config)
```

`serve` and `stdio` accept `--workspace`, `--hold-ms`, `--audit-log` / `--no-audit-log`, `--no-sandbox`, `--sandbox-ro`, `--sandbox-hide-secrets`, `--no-checkpoints`, and `--yolo`. `serve` also accepts `--plain` (a log in the place of the app), `--port`, `--listen-host`, `--setup`, `--stdio`, `--cf-token`, `--protocol`, `--proxy`, `--bearer-token`, and `--allow-bearer-without-login`.

Useful environment variables: `GEMFINGERS_HOME`, `GEMFINGERS_LANG`, `GEMFINGERS_NO_SANDBOX=1`, `GEMFINGERS_YOLO=1`, `GEMFINGERS_REQUEST_LOG=0` (disable remote HTTP request logging to `~/.gemfingers/requests.log`). Full list: [docs/reference.md](docs/reference.md).

Day to day:

| Command | What it does |
|---|---|
| `gemfingers serve` | Serve this folder |
| `gemfingers stop` | Stop |
| `gemfingers` | Open the app to see and change everything without commands |
| `gemfingers doctor` | Check the tunnel |
| `gemfingers config set language=zh` | Change the UI language; English is the default |

A running server uses new `allow-hosts` and a new `check-command` at once. All other config changes need `stop` and `serve`. Linux release binaries are statically linked (`CGO_ENABLED=0`).

## Troubleshooting

| Symptom | What to try |
|---|---|
| Gemini on the web cannot connect, or times out | Confirm `serve` is running. Paste the URL from this start (`gemfingers url`). It must be `https://…/mcp`. Run `gemfingers doctor`. If Gemini or the browser page says that pairing is closed, run `gemfingers pair --auto` and connect again. For Cloudflare, read `~/.gemfingers/cloudflared.log` |
| Forgot the owner password | `gemfingers password`, or the `Owner password:` line from `serve`. It is `ownerToken` in `~/.gemfingers/auth.json` |
| Port in use | `serve` tries the next ports (up to 30) and prints the one it chose. Or `gemfingers stop` and start again. If the server of another GemFingers data folder has the port, `serve` does not start and `stop` leaves that server alone: stop it where you started it, or choose another port |
| Command blocked | On a Mac, press Enter on the request in the app and [approve it with Touch ID](docs/security.md#approve-in-the-app). Or press **Approve once** on the console page of this computer (`http://127.0.0.1:7676/web`), or on the [approval page of your phone](docs/security.md#approve-from-your-phone), then write "go on" in the chat within 5 minutes. When a phone is set up, the command waits about 35 seconds for you. If you approve in this time, it runs by itself. Without your approval it does not run. In local mode with `sandbox: none`, confirm in chat and retry with `Confirm: true`. `--yolo` / `GEMFINGERS_YOLO=1` skips those prompts and keeps the OS sandbox and workspace limits |
| The server says that the sandbox does not work | On Linux, install `bubblewrap` so `bwrap` is on `PATH`, then start again. User-namespace restrictions can also fail the probe. `--no-sandbox` starts without a sandbox |
| A Git setting of the project is gone, such as `core.hooksPath` of husky | The server removes settings that can start a program until you accept them. Run `gemfingers git-settings`, look at the values, and type `yes`. See [Security](docs/security.md#files-that-start-programs) |
| macOS Gatekeeper quarantine | `xattr -d com.apple.quarantine ./gemfingers` |
| Windows console / guard | `run_command` uses `cmd.exe /C`. There is no OS sandbox, so the destructive-command guard stays on. Console output is decoded from the OEM code page when it is not UTF-8 |

More cases: [docs/connect.md](docs/connect.md#troubleshooting).

## Known limits

- It is made and used on macOS with Tailscale. The tests also run on Linux and Windows, but nobody uses it there every day.
- Linux needs `bubblewrap` for the sandbox (`sudo apt install bubblewrap`). The push with your Git login, the level `wide`, and the folder limits of roles work only on macOS.
- The push needs Git 2.46 or newer for a repository with branches such as `Foo` and `foo`. With an older Git (see `git --version`), a Mac mixes them up.
- Windows has no sandbox: a command can read and change what you can. The server asks before the dangerous commands that it knows. About one in ten tests does not run there, see [the list with the reasons](.github/windows-skip.txt).
- The check for dangerous commands does not know all of them. For example, `rsync --delete`, `git reset --keep`, and `git stash pop` can delete or replace files without a question. [Checkpoints](docs/security.md#checkpoints) bring back the files of the project, but not all that Git ignores: `.env` and key files are saved, a local database or a file in an ignored folder is not.
- What Gemini reads goes to Google. Do not use it on code that you may not share.
- While `serve` runs with a tunnel, its address is open to the internet. Only apps that you approved get in. Stop the server when you do not use it.
- Gemini works in one of the served projects at a time. Two chats cannot work in two projects at the same time.

## Detailed documentation

| Doc | Contents |
|---|---|
| [Connect Gemini](docs/connect.md) | Four connection modes, Tailscale Funnel first-time approval, Cloudflare quick/named tunnels, Gemini connector notes, audit page |
| [Tools](docs/tools.md) | Full MCP tool catalog, Code Mode, Git history, plan and note, roles, workspace index |
| [Security](docs/security.md) | Workspace isolation, levels, roles, approval page for the phone, Seatbelt / bubblewrap / WSL, secret files, home-secrets opt-in, destructive-command guard, OAuth, CORS, request logging |
| [CLI reference](docs/reference.md) | Commands, flags, config schema, environment variables, process and ports |

## License

[MIT](LICENSE). Parts of the code come from [Gemini Hands](https://github.com/luckfu/gemini-hands) by luckfu.
