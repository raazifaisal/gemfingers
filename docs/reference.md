# CLI and configuration reference

[README](../README.md)

## Commands

```text
gemfingers                 Open the control panel. Without a config, the setup form comes first
gemfingers open [FOLDER]   Make a folder the project for Gemini (default: the folder where you are)
gemfingers projects        List your projects; also: projects remove NAME
gemfingers setup           Jump straight to the edit form
gemfingers config          Show current config (same as config show)
gemfingers config show     Also lists what you opened: hosts, ports, network, SSH, home folder
gemfingers config path     Print ~/.gemfingers/config.json
gemfingers config set …    Change fields without rewriting everything
gemfingers password        Print the owner password and copy it
gemfingers url             Print the MCP URL for Gemini on the web
gemfingers pair --auto     Let Gemini connect with the address only; pairing is open for 15 minutes
gemfingers pair --approve CODE   Approve the request with the code that your browser shows
gemfingers pair --deny CODE      Refuse a request
gemfingers pair            The second way: make a client ID and secret for Gemini, also for 15 minutes
gemfingers pair --redirect ADDRESS   The same, and accept only this callback address
gemfingers connections     Show who is connected or wants to connect, when it was last used, and when it ends
gemfingers revoke          End every connection and delete the static Bearer token
gemfingers serve           Open the app and serve this folder. Opens the form if config is missing
gemfingers serve --plain   Print a log in the place of the app
gemfingers serve --setup   Edit config, then start
gemfingers serve --stdio   Same as stdio
gemfingers stop            Stop the running HTTP server
gemfingers checkpoints     List the saved states; also: diff ID, restore ID (see Security)
gemfingers trust [DIR]     Show and accept the instruction files of a project (--show: only show)
gemfingers git-settings    Show the Git settings that the server removed, and set them again after yes (--show: only show; [DIR ...])
gemfingers allow HOST      Let commands reach one more host
gemfingers level           Show the level of the running server; also: look, build, build --for 3h, wide (see Security)
gemfingers phone           add, list, or remove NAME: the phones that can approve with Face ID (see Security)
gemfingers push            Show the Git addresses that Gemini may push to; also: remove ADDRESS (see Security)
gemfingers doctor          Check mode, URL, and tunnel
gemfingers status          Same as doctor
gemfingers stdio           Local subprocess; without a config it needs --workspace
gemfingers help            Long help, or `help COMMAND` for one command
gemfingers version         Print the version
gemfingers init            Write the config from flags (needs --connect and --workspace)
```

When `config.json` already exists, `gemfingers serve` skips the setup UI. `gemfingers setup` and `gemfingers serve --setup` open it.

A bare `gemfingers` opens the control panel in the terminal. It shows the state of the server and the use of each tool, and it changes the project, the level, the phones, the connection of Gemini, and every setting of `config set`. It works with the arrow keys, Enter and the mouse, and also when the server is stopped. The panel serves no folder before you start that. When you are in a Git repository or in a project of your list, the first button on the page Status starts the server for it.

`gemfingers serve` opens the same panel and serves the folder where you are, or the one of `--workspace`. It asks only when the folder is new. When a server runs already, it adds the folder to it. Without a terminal, for example with `nohup` or in a script, and with `--plain`, there is no panel: the server prints a log and serves the project that was chosen last.

The server ends with the panel that started it, also when that window closes or the panel crashes. `q` asks before that. In a second window, closing the panel changes nothing. Warnings of the server are on the page Status.

The page Live shows the last 30 calls of Gemini from their beginning, from the memory of the server. The page of Gemini shows them only when its answer is complete.

While a request waits, it is at the top of the pages Status and Live. On a Mac, press Enter on it, read it, and [approve it with Touch ID](./security.md#approve-in-the-app). The key `o` on the page Status opens the console, where you can approve it too. The panel asks before it changes the level to wide.

## Choose a project

Gemini sees the folders that you serve now, at most 20, and works in one of them at a time. A new start serves one folder. The panel also keeps a list of all folders that you have chosen, and Gemini does not see it. Only you can add one: with `gemfingers serve`, `gemfingers open`, or **Add a folder** on the page Projects of the panel. The same folders as for `workspace` are refused, such as your home folder.

- `gemfingers serve` in a folder serves it beside the others. The present project and its commands go on.
- `gemfingers open` switches to the folder where you are, `gemfingers open FOLDER` to another one, and `gemfingers open NAME` to one from the list. It is served then too.
- In the panel, Enter on a project serves it, and Enter on a served one switches to it. `x` stops serving it, and on one that is not served it takes it off the list. Its files stay.
- Gemini can switch to a served project with `workspace_context`. The tool tells it to do this when your request belongs to that project, and to ask when it is not sure. It sees the names of the projects, not their paths. When a folder on the list leads to another place now, such as through a link, only you can open it again.

A running server ends its commands and starts again for the new project in the same terminal. Gemini stays connected. Requests that wait for you, approvals, and the active role end. The level never gets higher by a switch: `look` stays `look`, the time limit of `build` goes on, and `wide` ends. All settings, also `allow-hosts` and `check-command`, count for every project.

After a switch, start a new chat. When several chats are open, only the first one that calls a tool is told about the new project. Another one can run a command there without knowing it.

Nothing changes, and the server says why, when it was started with `--workspace`, when it has a temporary Cloudflare address (that would change), when Tailscale is off, and on Windows. Then use `gemfingers stop`, `gemfingers open`, and `gemfingers serve`. Gemini also cannot switch while a role is active, or while a changed setting waits for the next start.

## Flags

`stdio` and `serve`:

| Flag | Meaning |
|---|---|
| `--workspace` | Workspace directory |
| `--hold-ms` | Wait before returning a background task id (default 45000; in a remote mode at most 43000 counts) |
| `--audit-log` | JSONL audit path, or `off` / `none` |
| `--no-audit-log` | Disable JSONL audit logging |
| `--no-sandbox` | Disable Seatbelt / bubblewrap |
| `--sandbox-ro` | Extra read-only host path (repeatable) |
| `--sandbox-hide-secrets` | Hide the home folder from commands even if `show-home` is on. Hiding is the default |
| `--no-checkpoints` | Allow changes without saving the files first. Use it only when checkpoints fail |
| `--yolo` | Skip this server's own approval step; keep OS sandbox and workspace limits. Gemini may still show its own cards |

`serve` also accepts:

| Flag | Meaning |
|---|---|
| `--port` | HTTP listen port (default 7676) |
| `--plain` | A log in the place of the app, for the project that was chosen last |
| `--attached` | Like `--plain`, and the server ends when its standard input closes. The app starts it so |
| `--listen-host` | HTTP listen address: an IP address or `localhost` |
| `--stdio` | Same as `gemfingers stdio` |
| `--setup` | Open the setup UI, then start |
| `--cf-token` | Cloudflare Named Tunnel token (`CLOUDFLARE_TUNNEL_TOKEN`) |
| `--protocol` | `auto`, `http2`, or `quic` (`GEMFINGERS_TUNNEL_PROTOCOL`) |
| `--proxy` | Outbound proxy for `cloudflared` |
| `--bearer-token` | Static Bearer token for `/mcp`. It skips the login |
| `--allow-bearer-without-login` | Start a remote mode although a static Bearer token is set |

`init` accepts `--connect`, `--public-url`, `--port`, `--listen-host`, `--workspace`, `--language`, `--cf-token`, `--cf-token-stdin`, `--cf-protocol`, `--cf-proxy`, and `--bearer-token`.

`--help` after any command explains the command and does nothing else. A command that gets a word or a flag that it does not know also does nothing, and says so.

`--no-sandbox` and `GEMFINGERS_NO_SANDBOX=1` turn the OS sandbox off and put the Confirm / Refuse guard back in charge. `--yolo` (or `GEMFINGERS_YOLO=1`) is opt-in. What sandboxed commands can reach is set in the config, see [Security](./security.md#what-a-command-can-reach).

```bash
gemfingers setup
gemfingers config set workspace /path/to/project
gemfingers config set connect=cloudflare
gemfingers config set connect=tailscale
gemfingers config set port=7676
gemfingers config set public-url=https://space.example.com
gemfingers config set workspace=/path/to/project connect=local
gemfingers config set allow-hosts=registry.npmjs.org,pypi.org
gemfingers config set allow-ports=5432
gemfingers config set language=zh
```

Without a config, `config set workspace=/path/to/project` makes one in `local` mode.

Keys for `config set` (`gemfingers help config` prints them too):

| Key | Meaning |
|---|---|
| `connect`, `port`, `workspace`, `public-url`, `listen-host`, `hold-ms`, `language` | The fields of `config.json`, see [below](#configuration-files). Switching `connect` clears the old public URL so Tailscale / Cloudflare can request a new one |
| `network` | Internet for commands: `list` (only `allow-hosts`, the default), `off`, or `open` |
| `allow-hosts` | Hosts that commands may reach, separated by commas. `*.example.com` works. `gemfingers allow HOST` adds one |
| `allow-ports` | Ports of other programs on this computer that commands may use, such as `5432` |
| `pass-env` | Extra environment variables that commands get |
| `allow-ssh` | `true` gives commands the SSH agent, `~/.ssh/config`, and `known_hosts` |
| `show-home` | `true` lets commands read the home folder |
| `remote-console` | `true` opens `/web` at the public address too |
| `approval-page` | `tailnet` shows what waits for you on your [phone](./security.md#approve-from-your-phone), through Tailscale and with Face ID. `off` is the default. macOS only |
| `level` | The level at the start of the server: `build` (the default) or `look`. `gemfingers level` changes the level of a running server and does not change this setting. `wide` cannot be stored |
| `check-command` | The command that the tool `check` runs, such as `check-command="make test"`. Without it, `check` finds the tests itself |
| `cf-token`, `cf-protocol`, `cf-proxy`, `bearer-token` | Stored in `cloudflare.json` |

An empty value, such as `allow-ports=`, clears a list. What these settings open is explained in [Security](./security.md#what-a-command-can-reach).

A running server picks up a change of `allow-hosts` with its next command, and a change of `check-command` with its next check. For everything else start it again (`config set` says so):

```bash
gemfingers stop
gemfingers serve
```

One-shot write. It sets mode, port, address, workspace, and language new. It keeps `network`, `allow-hosts`, `allow-ports`, `pass-env`, `allow-ssh`, `show-home`, `level`, `check-command`, `approval-page`, and `remote-console`, and prints them when they are not the default. Only when you change from `local` to a remote mode, `remote-console` is off again:

```bash
gemfingers init --connect cloudflare --port 7676 --workspace /path/to/project
gemfingers init --connect public --public-url https://space.example.com --port 7676 --workspace /path/to/project
```

## Configuration files

Files live in `~/.gemfingers/` (`GEMFINGERS_HOME` overrides). If only `~/.gemini-space` exists, the first start renames it.

| File | Contents |
|---|---|
| `config.json` | Mode, port, workspace, public URL, language, what commands can reach, the level at the start, and `check-command` |
| `config.json.lock` | Empty. While one program changes `config.json`, others wait |
| `auth.json` | Owner password `ownerToken` |
| `phone.json` | The phones that can approve: public keys, names, and your Tailscale login (mode `0600`) |
| `oauth.json` | Clients that you made or approved, and SHA-256 hashes of their secrets and tokens (survives restarts, mode `0600`) |
| `cloudflare.json` | Optional Cloudflare Named Tunnel token, protocol, proxy, and Bearer token (`0600`) |
| `watch/` | For each workspace, names and SHA-256 sums of the files that can start programs, and the Git settings that you accepted or that the server removed, with their values (`0600`) |
| `http.json` | Running HTTP process, and the secret with which `gemfingers pair`, `connections`, and `revoke` reach it (mode `0600`, written on start, removed on exit) |
| `cloudflared.log` | Cloudflare tunnel log, mode `0600`. At 5 MiB it rotates to `cloudflared.log.1` |
| `tailscale.log` | Funnel log, with the same limit |
| `audit.jsonl` | JSONL tool audit, mode `0600`. At 5 MiB it rotates to `audit.jsonl.1`. On by default |
| `requests.log` | Remote HTTP request log, mode `0600`. At 5 MiB it rotates to `requests.log.1`. Disable with `GEMFINGERS_REQUEST_LOG=0` |
| `bin/cloudflared` | Auto-downloaded or managed `cloudflared` binary |
| `checkpoints/` | Saved states of each workspace, with copies of small secret files such as `.env`. Up to 2 GB for each one, deleted after 30 days without use |
| `trust/` | Which project instruction files you have accepted |
| `roles/` | The [roles](./security.md#roles) that you have accepted, one folder for each workspace, one file `<name>.md` for each role (`0600`). Delete a file to remove the role |
| `push/` | For each project and Git address: your approval for [pushes](./security.md#git-push-by-the-server) (`allowed.json`, `0600`) and a small repository. `gemfingers push remove` deletes both |
| `plan/` | The plan and the note for the next chat, one file for each workspace, at most 12 KB (`0600`) |

| Field | Meaning | Default |
|---|---|---|
| `connect` | `local` / `tailscale` / `cloudflare` / `public` | required |
| `listenPort` | Local port | `7676` |
| `listenHost` | Usually omit. The default is `127.0.0.1` in all modes. `init`, `serve`, `config set` and the panel accept only an IP address or `localhost` | `null` |
| `publicBaseUrl` | HTTPS origin, no `/mcp`. Tailscale / Cloudflare may be empty | `null` |
| `remoteConsole` | `true` opens `/web` at the public address too | `false` |
| `workspace` | The one project folder that Gemini works in. The home folder and system folders are refused | none, you must set it |
| `projects` | The folders that you have chosen. `workspace` always counts as one of them | `workspace` |
| `holdMs` | How long to wait before returning a task id. In a remote mode at most 43000 counts | `45000` (500–55000) |
| `language` | `zh` or `en` for UI and terminal copy | `en` |
| `network`, `allowHosts`, `allowPorts`, `passEnv`, `allowSsh`, `showHome` | What commands can reach, see the keys above | `list`, and nothing open |
| `checkCommand` | The command that the tool `check` runs | empty: `check` finds the tests itself |

The setup form (`gemfingers setup`) can change mode, port, workspace, a fixed HTTPS origin, and **中文 / English**. The control panel (`gemfingers`) can change every setting. It shows the owner password on the page Gemini, after the key `s`. `serve` prints it every start.

## Environment

| Variable | Meaning |
|---|---|
| `GEMFINGERS_HOME` | Config directory, default `~/.gemfingers` |
| `GEMINI_SPACE_HOME` | Same (old name) |
| `GEMFINGERS_LANG` | `zh` or `en`, overrides `language` in config |
| `GEMFINGERS_NO_SANDBOX` | `1` disables Seatbelt / bubblewrap and uses the Confirm guard |
| `GEMFINGERS_YOLO` | `1` opts into YOLO mode (skips this server's own approval step; keeps OS sandbox and workspace limits; Gemini may still show its own cards) |
| `GEMFINGERS_CHAT_PANEL` | `1` offers Gemini a live panel for the chat: what runs now, and what waits for you. It shows requests and cannot approve one. A trial: Gemini decides whether it shows such panels. After a change, connect the app in Gemini again |
| `GEMFINGERS_SANDBOX_RO` | Extra read-only host paths for sandbox (path-list separated, same as `--sandbox-ro`) |
| `GEMFINGERS_SANDBOX_HIDE_SECRETS` | `1` hides the home folder from commands even if `show-home` is on (same as `--sandbox-hide-secrets`). Hiding is the default. No effect on Windows or when the sandbox is off |
| `GEMFINGERS_AUDIT_LOG` | Audit JSONL path, or `off` / `none` to disable. Default `~/.gemfingers/audit.jsonl` |
| `GEMFINGERS_REQUEST_LOG` | Set to `0`, `false`, `off`, or `no` to disable remote HTTP request logging |
| `GEMFINGERS_NO_LOGIN_PATH` | `1` skips probing the Unix login shell `PATH` for GUI launches |
| `GEMFINGERS_CLOUDFLARED` | Explicit path to the `cloudflared` binary |
| `GEMFINGERS_CLOUDFLARED_VERSION` | Override the pinned cloudflared download version |
| `GEMFINGERS_CLOUDFLARED_BASE_URL` | Override the cloudflared download base URL |
| `GEMFINGERS_TUNNEL_PROTOCOL` | Cloudflare tunnel protocol (`auto`, `http2`, `quic`) |
| `GEMFINGERS_TUNNEL_PROXY` | Proxy URL for Cloudflare tunnel traffic |
| `GEMFINGERS_BEARER_TOKEN` | Static Bearer token for `/mcp`. It skips the login, so a remote mode also needs `--allow-bearer-without-login` |
| `CLOUDFLARE_TUNNEL_TOKEN` | Cloudflare Named Tunnel token override for `serve` |
| `HTTPS_PROXY` / `HTTP_PROXY` / `ALL_PROXY` | Fallback proxy for `cloudflared` when `GEMFINGERS_TUNNEL_PROXY` is unset |

## Process and ports

Only one HTTP listener. A second `serve` prints the live pid and URLs and exits.

If the preferred port is taken by something else, the next 30 ports are tried (`7676 is in use; using 7677 instead`). The other port is for this run only; the config keeps yours. If the occupant is this same GemFingers process, it will not start a second copy.

`stop` sends SIGTERM. A Cloudflare quick tunnel dies with the process. Tailscale Funnel is node config and may still point at the old port until the next `serve`.

## Install notes

Linux binaries are statically linked (`CGO_ENABLED=0`) and do not depend on the system glibc. macOS binaries are unsigned; if Gatekeeper blocks one, run `xattr -d com.apple.quarantine ./gemfingers`. On Windows, `run_command` uses `cmd.exe /C`.

## Development

```bash
go test ./...
make build
```

Module `gemfingers`, entry `cmd/gemfingers`. HTTP uses the official Go MCP SDK (`github.com/modelcontextprotocol/go-sdk`) Streamable HTTP transport, and the setup TUI is built with Bubble Tea and Lip Gloss.

See also: [Connect](./connect.md) · [Tools](./tools.md) · [Security](./security.md)
