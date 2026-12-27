# Connect GemFingers

<p>
  <a href="./connect.md">English</a> · <a href="./connect.zh.md">简体中文</a> · <a href="../README.md">README</a>
</p>

GemFingers always listens on this machine. Gemini on the web reaches it through HTTPS. Local clients can use `stdio` or `http://127.0.0.1:7676/mcp`.

<p align="center"><img src="./architecture.svg" alt="Gemini on the web reaches this computer over HTTPS. GemFingers listens locally and works with files and commands."></p>

<p align="center"><img src="./modes.svg" alt="local, tailscale, cloudflare, and public connection modes"></p>

Default port: `7676`. All modes listen on `127.0.0.1`, unless you set `listenHost`.

You do not need to buy a domain. Tailscale Funnel and Cloudflare quick tunnels already give Gemini an HTTPS hostname.

## Four connection modes

| Mode | `connect` | Gemini on the web | Who opens the tunnel |
|---|---|---|---|
| This machine only | `local` | cannot connect | none. Use `http://127.0.0.1:7676/mcp` or stdio |
| Tailscale Funnel | `tailscale` | `https://machine.ts.net/mcp` | `serve` runs `tailscale funnel --bg --yes <port>` |
| Cloudflare tunnel | `cloudflare` | `https://xxxx.trycloudflare.com/mcp` or your domain | `serve` runs `cloudflared` (quick or named tunnel) |
| Existing public HTTPS | `public` | your `https://domain/mcp` | your reverse proxy forwards 443 |

In all commands, put your own project folder in the place of `/path/to/project`. It must be one project, not your home folder. `init` keeps the settings about what commands can reach (`allow-hosts`, `allow-ports`, and so on) and prints them.

### local

For clients on this computer. No OAuth. Use it for the Gemini app, debugging, or `stdio`.

```bash
gemfingers init --connect local --workspace /path/to/project
gemfingers serve
```

### tailscale

1. Install and sign in to the local Tailscale app ([downloads](https://tailscale.com/download)). Make sure the system tray / menu-bar icon shows **Connected**.
2. In [Tailscale Admin → DNS](https://login.tailscale.com/admin/dns), turn on **MagicDNS** and **HTTPS Certificates**.
3. **First-time Funnel browser approval.** Tailscale Funnel does not have a toggle on the DNS page. The first time Funnel is requested on your tailnet, `tailscale funnel` prints a one-time approval URL (`https://login.tailscale.com/f/funnel?node=...`) and waits until you open that link and click **Enable**.
   - If `serve` waits at `Enabling Tailscale Funnel…`, open the printed `https://login.tailscale.com/f/...` link, or run:

     ```bash
     tailscale funnel --bg --yes 7676
     ```

     ```powershell
     & "C:\Program Files\Tailscale\tailscale.exe" funnel --bg --yes 7676
     ```

4. Run `gemfingers init --connect tailscale --workspace /path/to/project` then `gemfingers serve`. Leave the public URL empty; Funnel is enabled on start. If `tailscale` is missing, `serve` prints install notes and exits.
5. The hostname is `https://<machine>.<tailnet>.ts.net` and stays stable across restarts.

Typical installs: macOS app or `brew install --cask tailscale`; Windows installer or `winget install Tailscale.Tailscale`; Linux distro package or `curl -fsSL https://tailscale.com/install.sh | sh`.

### cloudflare

`cloudflared` is resolved from `GEMFINGERS_CLOUDFLARED`, an optional bundled binary (`make build-bundled`), `~/.gemfingers/bin/cloudflared`, `PATH`, or auto-downloaded with SHA256 verification on `serve`. Installing `cloudflared` on `PATH` is the simplest setup. Quick tunnels need no Cloudflare account and no purchased domain.

- **Quick Tunnel (`*.trycloudflare.com`)**:

  ```bash
  gemfingers init --connect cloudflare --workspace /path/to/project
  gemfingers serve
  ```

  `serve` prints the assigned public domain and `/mcp` URL. Gemini on the web must use the hostname printed **this** start.

- **Named Tunnel with your own domain and token (fixed URL)**:

  1. Create a tunnel in Cloudflare Zero Trust (**Networks → Tunnels**) and configure a **Public Hostname** pointing to `http://127.0.0.1:7676`.
  2. Save the tunnel token (stored in `~/.gemfingers/cloudflare.json` with `0600` permissions) and start. Put your token in the place of `CF_TUNNEL_TOKEN`:

     ```bash
     gemfingers init --connect cloudflare --workspace /path/to/project --cf-token CF_TUNNEL_TOKEN
     gemfingers serve
     ```

     If the network blocks QUIC, run `gemfingers config set cf-protocol=http2` and start again.

- **Restricted networks and other MCP clients**: `serve` supports `--protocol auto|http2|quic` (`GEMFINGERS_TUNNEL_PROTOCOL`), `--proxy <url>` (`GEMFINGERS_TUNNEL_PROXY` / `HTTPS_PROXY` / `HTTP_PROXY` / `ALL_PROXY`), `--cf-token` (`CLOUDFLARE_TUNNEL_TOKEN`), and `--bearer-token <token>` (`GEMFINGERS_BEARER_TOKEN`). `init` and `config set` use `cf-protocol`, `cf-proxy`, `cf-token`, and `bearer-token`; there, `bearer-token=auto` makes a random token. Gemini does not need a static Bearer token. It skips the login, so a remote mode starts with one only when you add `--allow-bearer-without-login`. See [Security](./security.md#static-bearer-token). Clear a saved token with `gemfingers config set cf-token=` to return to trycloudflare.
- **External daemon**: If you run `cloudflared` yourself, leave `--cf-token` unset and set `publicBaseUrl` to `https://space.your.domain` so `serve` does not start another `cloudflared`.

A Named Tunnel that forwards HTTPS to `http://127.0.0.1:7676` still sends the public hostname in `Host`. Because the server listens on loopback, the MCP SDK answers a non-loopback `Host` with HTTP 403 unless allowlisted. Putting the public origin in config allowlists that hostname and port 443 only.

To leave the SDK check untouched, in Cloudflare Zero Trust edit the published application route, open Additional application settings → HTTP Settings, and set **HTTP Host Header** to `127.0.0.1:7676`.

Typical `cloudflared` installs: `brew install cloudflared`; `winget install Cloudflare.cloudflared` or the `.msi`; Debian/Ubuntu apt or a GitHub Releases `.deb`; other Linux, the matching GitHub Releases binary on `PATH`.

### public

Nginx, Caddy, or a cloud load balancer already terminates TLS. GemFingers listens on `127.0.0.1:<port>`, so the proxy must be on this computer. For a proxy on another computer, set `listenHost`. Config holds the HTTPS origin that already opens in a browser, without `/mcp`.

```bash
gemfingers init --connect public --public-url https://space.example.com --port 7676 --workspace /path/to/project
gemfingers serve
```

When the proxy runs on the same computer, it must tell the server that a request came from outside. Caddy does this by itself. Nginx needs these lines next to `proxy_pass`; without them the console page is open at your public address, and only the password protects it:

```nginx
proxy_set_header Host $host;
proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
```

Test it: `curl -s -o /dev/null -w '%{http_code}\n' https://space.example.com/web/login` must print `403`.

## Connect Gemini on the web

```mermaid
sequenceDiagram
    participant You
    participant Hands as GemFingers
    participant Gemini as Gemini on the web
    You->>Hands: serve (Funnel or Cloudflare)
    You->>Hands: panel: Connect Gemini (open for 15 minutes)
    You->>Gemini: + Custom, paste the address, Connect
    Gemini->>Hands: registers itself, then authorize
    Hands-->>You: the browser shows a code, and the panel shows the same code
    You->>Hands: approve the code in the panel
    Hands-->>Gemini: login code (only to the callback address of this request)
    Gemini->>Hands: login code, for tokens
    Hands-->>Gemini: tokens. Pairing is closed again
    Gemini->>Hands: MCP tools
```

1. Keep `gemfingers serve` running. In a second terminal, run `gemfingers`. The control panel opens. Choose **Gemini**, then **Connect Gemini**. For 15 minutes, Gemini can connect with the address only.
2. After that, open [gemini.google.com/customize/connectors](https://gemini.google.com/customize/connectors) → **+ Custom**. Paste the address from the panel. Enter copies it. Leave everything else empty.
3. Press Connect. A page of your own server opens. It shows a code of 8 letters and digits, when the request started, and the callback address: the place that gets the access.
4. The panel shows "Gemini wants to connect" with the same code. Press Enter on it, compare the code, and choose **Approve**. **Approve only the code that your browser shows.** Everybody who knows your address can ask in these 15 minutes, and each request has its own code. Deny a request that is not yours.
5. The browser goes on by itself, back to Gemini. Select the connected app in the Gemini chat and ask it to use a tool.

The same without the panel:

```bash
gemfingers pair --auto
gemfingers pair --approve ABCD EFGH
```

Put the code from your browser in the place of `ABCD EFGH`. `gemfingers pair --deny ABCD EFGH` refuses a request, and `gemfingers connections` lists the open ones. The console page `http://127.0.0.1:7676/web` can do the same.

The page in the browser also has a field for the owner password. That is a second way to approve, for example when you are not at your computer. A page without a code means one of two things. It was opened in another browser than the one that asked: then the password does not work either, so press Connect in Gemini in this browser. Or five other requests are open already: then type the password, or deny the others in the panel and press Connect again.

The terminal of `serve` prints one line for each step, so you see where a connection stopped:

```text
[connect] Step 1 of 6: Gemini read the login addresses of this server.
[connect] Step 2 of 6: Gemini asks for approval with the code ABCD EFGH. Does your browser show the same code? Then run: gemfingers pair --approve ABCD EFGH
[connect] Step 3 of 6: approved. The access goes to https://oauth-redirect.googleusercontent.com/r/user_bound_custom-mcp-…
[connect] Step 4 of 6: Gemini got its tokens. Pairing is closed.
[connect] Step 5 of 6: Gemini started its first session.
[connect] Step 6 of 6: Gemini made its first tool call. The connection works.
```

Step 1 can be missing when you typed the authorization and token URLs yourself. When an app could not register itself, the terminal prints the reason: pairing was closed, or something in its request was wrong.

### With a client ID and a secret

This is the second way. Use it when Gemini says "This server doesn't support automatic registration" although pairing is open, or when you want that nobody else can even ask.

1. In the panel, choose **Gemini**, then **Connect with ID and secret**. Each value is a row, and Enter copies it. Without the panel, run:

   ```bash
   gemfingers pair
   ```

   Both open pairing for 15 minutes. The client secret is shown only this once.
2. In Gemini, choose **+ Custom** and enter the values. The names of the fields in Gemini may differ a little.

   | Field | Value |
   |---|---|
   | MCP server URL | `https://<your host>/mcp`. Also: `gemfingers url` |
   | Client ID | from the panel or `pair` |
   | Client secret | from the panel or `pair` |
   | Authorization URL | `https://<your host>/authorize` |
   | Token URL | `https://<your host>/token` |

3. Press Connect. A page of your own server opens. It shows when the request started and the full **callback address**. Compare it with the redirect URI that Gemini shows. Did you not press Connect a moment ago? Then close the page.
4. Type the owner password. The panel copies it (the row **Password**), or use the `Owner password:` line from `serve` or `gemfingers password`. It lives in `~/.gemfingers/auth.json` as `ownerToken`. It is not your Google password.

### When you connect again

- **The 15 minutes were too short, or a step failed.** Choose **Connect Gemini** again, or run `gemfingers pair --auto`, and press Connect in Gemini. If Gemini still says that something is wrong, remove the app there and add it again. With an ID and a secret, run `gemfingers pair`: you may keep the ID and the secret that you already entered in Gemini and only press Connect there. The last three unfinished IDs stay valid, but only while pairing is open.
- **A new app takes the place of the old one.** The old connection continues to work until the new app makes its first request with its new token. Then the old one ends, the commands that it started stop, and the terminal says so. An attempt that fails at any step before that changes nothing.
- **The connection has ended** (after 30 days without use, 180 days in any case, or because Gemini or you ended it). Run `gemfingers pair --auto` and press Connect in the same Gemini app. If the server does not know this app any more, remove it in Gemini and add it again. An app with an ID and a secret needs new ones then: `gemfingers pair`.
- **Your public hostname changed.** The tokens work only for the address they were made for. Add the app again with the new address. A trycloudflare hostname changes at every start; a Tailscale Funnel hostname or a Cloudflare Named Tunnel stays the same.

### If the callback address is refused

The server accepts only the addresses that Gemini uses for custom apps, `https://oauth-redirect.googleusercontent.com/r/user_bound_custom-mcp…` and `/a/…` (also on the `-sandbox` and `-test` hosts). Google changed their form once. The terminal prints a refused address. If it is exactly the redirect URI that the dialog in Gemini shows, allow this one:

```bash
gemfingers pair --redirect https://oauth-redirect.googleusercontent.com/r/...
```

The ID and the secret stay the same when they still wait for their connection. You can also give the address before the first approval, so that nothing else can ever use the ID.

### Who is connected

`gemfingers connections` lists each app, when it was last used, and when it ends. `gemfingers revoke` ends all connections and deletes the static Bearer token.

The panel and the console page show the same list and can disconnect one app.

Google binds a connector by **hostname**. A second test connector on the same host can produce 401s. Use another hostname for parallel tests (for example `*.ts.net` vs `*.trycloudflare.com`).

## Local stdio

```bash
gemfingers stdio --workspace /path/to/project
```

Protocol on stdout, human logs on stderr. If a config exists, its `holdMs` is reused, and also its `workspace` when you leave `--workspace` out. Stderr also prints the workspace, the sandbox mode, the audit log path, and a ready-to-copy `mcpServers` JSON block.

## Audit page and icon

- Console: `http://127.0.0.1:7676/web`, only on the computer that runs the server (`serve` prints it as **Web Console**). It asks for the owner password first. It shows the [use of each tool](security.md#audit-log), pending destructive command approvals, pairing and connected clients, internet addresses that commands were not allowed to reach, with an **Allow** button, running background commands with stop buttons, the plan and the note of `manage_plan`, a summary of the memory of scripts (`mem.*`), and the latest 200 tool calls. At the public address `/web` answers 403. To approve from your phone, use the [approval page](./security.md#approve-from-your-phone), which is not public and asks for Face ID. `gemfingers config set remote-console=true` opens this whole console at the public address; then only the owner password protects it.
- Icon: `https://hostname/icon.png` (also `/icon.svg`, `/favicon.png`, `/favicon.ico`)

MCP `initialize` sends `title` and `icons`. Gemini’s custom-app UI may still show a default glyph; the files are served.

Health check: `GET /healthz`.

## Troubleshooting

| Symptom | What to do |
|---|---|
| "Pairing is closed" | Choose **Connect Gemini** in the panel, or run `gemfingers pair --auto` on this computer. Then press Connect in Gemini within 15 minutes |
| Gemini asks for a client ID and a secret | Pairing was closed when Gemini read the address. Choose **Connect Gemini** in the panel first, then add the app in Gemini again. If it still asks, use [an ID and a secret](#with-a-client-id-and-a-secret) |
| The page shows no code and no field for the password | It is not in the browser that asked, or this browser keeps no cookies. Press Connect in Gemini in the same browser, or use [an ID and a secret](#with-a-client-id-and-a-secret) |
| The page shows no code, only the field for the password | Five other requests are open. Type the owner password, or deny the others and press Connect again |
| The panel shows a code that is not in your browser | Somebody else asks. Deny it |
| `POST /register` is 403, or "Refused a new connection because pairing is closed" | Run `gemfingers pair --auto` and press Connect again |
| "An app could not register itself" in the terminal | The line names the reason. Use [an ID and a secret](#with-a-client-id-and-a-secret) instead |
| "Unknown client ID" | The app was replaced or disconnected, or the ID was typed wrong. Remove the app in Gemini, run `gemfingers pair --auto`, and add it again. Or run `gemfingers pair` and enter the new ID and secret |
| "asked for tokens and was refused: invalid_client" in the terminal | The client secret in Gemini is wrong. Copy it again, or run `gemfingers pair` for new values |
| "Refused …: it wants the access sent to …" in the terminal | See [If the callback address is refused](#if-the-callback-address-is-refused) |
| It stopped after a step | Look at the last `[connect]` line. After step 1 or 2: the approval page did not open or was not answered. After 3: Gemini could not get its tokens; the reason is in the next line. After 4: remove the app in Gemini and add it again |
| `serve` does not start: "a static Bearer token is set" | Do what the message says. Gemini does not need that token |
| `/web` answers 403 | The console opens only on this computer, at the **Web Console** address that `serve` prints |
| Authorize page: what to paste? | Nothing, when it shows a code: approve the code in the panel. The password is in the panel, in `gemfingers password`, or in the `Owner password:` line from `serve` |
| 401 after approve | A second connector on the same hostname, or a trycloudflare host that already rotated |
| `POST /token` is 400 after the approval | The terminal prints the reason. The code works once and for 5 minutes: press Connect in Gemini again |
| POST /mcp is 403 through a named tunnel | The origin is loopback and `Host` is the public name. Set that origin in config, or set the tunnel HTTP Host Header to `127.0.0.1:<port>` |
| Connected, but no tools | In Gemini Web, select this connected app in the chat |
| `url` is only `http://127.0.0.1` | Remote mode has not started, or the tunnel is still coming up |
| Stuck at `Enabling Tailscale Funnel…` | Confirm Tailscale is signed in; enable MagicDNS and HTTPS Certificates; run `tailscale funnel --bg --yes 7676`, open the printed approval URL, and click **Enable** |
| Tailscale Funnel failed | Installed and signed in? Funnel / HTTPS certs on? On `PATH`? See `~/.gemfingers/tailscale.log` |
| `tailscale` not found | Tailscale mode needs the `tailscale` binary. Install it, then `serve` again |
| trycloudflare timed out | `~/.gemfingers/cloudflared.log`; the network must reach Cloudflare |
| Config changed but behavior did not | `gemfingers stop && gemfingers serve`. Only `allow-hosts` and `check-command` work without a restart |
| Port in use | Use the port printed at start, or `stop` then start. The other port is for this run only. In `public` mode your reverse proxy still points at the port in the config, so free that port and start again |

```bash
gemfingers doctor
curl -sS http://127.0.0.1:7676/healthz
curl -sS "$(gemfingers url | sed 's|/mcp$||')/healthz"
```

See also: [Tools](./tools.md) · [Security](./security.md) · [CLI reference](./reference.md)
