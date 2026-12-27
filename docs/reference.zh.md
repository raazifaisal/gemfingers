# 命令行与配置参考

> **注意：** 本中文文档尚未更新，部分安全设置和默认值已经改变。请以[英文版](./reference.md)为准。

<p>
  <a href="./reference.md">English</a> · <a href="./reference.zh.md">简体中文</a> · <a href="../README.zh.md">README</a>
</p>

## 命令

```text
gemfingers                 打开控制面板。没有配置时先打开设置界面
gemfingers open [目录]     选择 Gemini 使用的项目（默认是当前目录）
gemfingers projects        列出你的项目；也可以: projects remove 名称
gemfingers setup           直接进入修改
gemfingers config          查看当前配置（同 config show）
gemfingers config show
gemfingers config path     打印 ~/.gemfingers/config.json
gemfingers config set …    改单项，不必重写全部
gemfingers password        打印主人密码并复制到剪贴板
gemfingers url             打印网页版 Gemini 要填的 MCP 地址
gemfingers pair --auto     连接 Gemini：只需要地址，开放 15 分钟
gemfingers pair --approve 代码   批准浏览器里显示的代码
gemfingers pair --deny 代码      拒绝一个请求
gemfingers pair            第二种方式：生成 Client ID 和 Secret
gemfingers connections     列出已连接和想要连接的应用
gemfingers revoke          结束所有连接
gemfingers serve           按配置启动。没有配置就先打开界面
gemfingers serve --setup   先改配置再启动
gemfingers serve --stdio   同 stdio
gemfingers stop            停掉正在跑的 HTTP
gemfingers level           查看或修改运行中服务的级别：look、build、build --for 3h、wide
gemfingers phone           add、list 或 remove 名称：可以用面容 ID 批准请求的手机
gemfingers push            查看 Gemini 可以推送到的 Git 地址；收回：remove 地址（见安全）
gemfingers doctor          检查接法、地址、隧道
gemfingers status          同 doctor
gemfingers stdio           本机子进程，不必先配置
gemfingers help            长帮助，或 `help stdio` / `help serve` / `help init` / `help config`
gemfingers version         打印版本
gemfingers init            用参数写一整份配置（需要 --connect）
```

`config.json` 已经存在时，`gemfingers serve` 直接启动，不打开设置界面。`gemfingers setup` 或 `gemfingers serve --setup` 才会打开。

单独的 `gemfingers` 在终端里打开控制面板：查看和修改服务状态、项目、级别、手机、Gemini 的连接、`config set` 的所有设置，以及各工具的使用情况。可以用方向键、Enter 和鼠标操作，服务停止时也能用。关闭面板不会停止服务。从面板启动服务时，面板会结束，服务在这个窗口里运行，直到按 Ctrl+C 或关闭这个窗口。要再次打开面板，请在另一个窗口运行 `gemfingers`。有请求等待批准时，在“状态”页按 `o` 会打开控制台，可以在那里批准。把级别改为全网之前，面板会先询问。

## 选择项目

Gemini 一次只在一个项目目录里工作。服务保存一份你选过的目录列表，只有你能添加：用 `gemfingers open`，或在面板的“项目”页选择**添加目录**。不允许的目录和 `workspace` 一样，例如家目录。

- `gemfingers open` 使用当前目录，`gemfingers open 目录` 使用另一个目录，`gemfingers open 名称` 使用列表里的项目。
- 在面板里按 Enter 切换，按 `x` 把项目从列表移除。文件不会删除。
- Gemini 可以用 `workspace_context` 切换到列表里的项目。工具说明要求它只在你提出时才这样做。它只看到项目名称，看不到路径。如果列表里的目录现在指向别处（例如变成了链接），只有你能重新打开它。

正在运行的服务会结束它的命令，并在同一个终端里为新项目重新启动。Gemini 保持连接。等待你处理的请求、已有的批准和当前角色都会结束。切换不会提高级别：`look` 保持 `look`，`build` 的时间限制继续有效，`wide` 会结束。所有设置（包括 `allow-hosts` 和 `check-command`）对每个项目都有效。

切换后请开一个新对话。如果同时开着几个对话，只有第一个调用工具的对话会得知项目已切换，另一个可能在不知情的情况下在新项目里运行命令。

以下情况不会有任何改变，服务会说明原因：启动时用了 `--workspace`，使用临时 Cloudflare 地址（切换后地址会变），Tailscale 没有打开，或在 Windows 上。这时请依次运行 `gemfingers stop`、`gemfingers open` 和 `gemfingers serve`。有角色正在使用，或有修改过的设置等待下次启动时，Gemini 也不能切换。

## 参数

`stdio` 和 `serve`：

| 参数 | 含义 |
|---|---|
| `--workspace` | 工作目录 |
| `--hold-ms` | 返回后台 task id 前最多等待的毫秒数（默认 45000；远程模式下最多按 43000 计算） |
| `--audit-log` | JSONL 审计路径，或 `off` / `none` |
| `--no-audit-log` | 关闭 JSONL 审计 |
| `--no-sandbox` | 关闭 Seatbelt / bubblewrap |
| `--sandbox-ro` | 额外只读放行的宿主机路径（可重复） |
| `--sandbox-hide-secrets` | 可选：操作系统沙箱开启时隐藏真实家目录并丢掉名字像密钥的环境变量 |
| `--yolo` | 关闭确认提示；保留操作系统沙箱和工作区限制 |

`serve` 还可加：

| 参数 | 含义 |
|---|---|
| `--port` | HTTP 监听端口（默认 7676） |
| `--listen-host` | HTTP 监听地址：IP 地址或 `localhost` |
| `--stdio` | 同 `gemfingers stdio` |
| `--setup` | 先打开设置界面再启动 |
| `--cf-token` | Cloudflare 命名隧道 Token（`CLOUDFLARE_TUNNEL_TOKEN`） |
| `--protocol` | `auto`、`http2` 或 `quic`（`GEMFINGERS_TUNNEL_PROTOCOL`） |
| `--proxy` | `cloudflared` 出站代理 |
| `--bearer-token` | 除 OAuth 外在 `/mcp` 上接受的静态 Bearer Token |

`init` 接受 `--connect`、`--public-url`、`--port`、`--listen-host`、`--workspace`、`--language`、`--cf-token`、`--cf-token-stdin`、`--cf-protocol`、`--cf-proxy`、`--bearer-token`。

`gemfingers stdio --help` 和 `gemfingers serve --help` 会列出这些参数。

`--no-sandbox` 和 `GEMFINGERS_NO_SANDBOX=1` 关掉操作系统沙箱，改回 Confirm / 拒绝拦截。`--yolo`（或 `GEMFINGERS_YOLO=1`）默认关闭。`--sandbox-hide-secrets`（或 `GEMFINGERS_SANDBOX_HIDE_SECRETS=1`）同样默认关闭。见 [安全](./security.zh.md)。

```bash
gemfingers setup
gemfingers config set workspace /path/to/project
gemfingers config set connect=cloudflare
gemfingers config set connect=tailscale
gemfingers config set port=7676
gemfingers config set public-url=https://space.example.com
gemfingers config set workspace=/path/to/project connect=local
gemfingers config set allow-hosts=registry.npmjs.org,pypi.org
gemfingers config set language=zh
```

`config set` 可写：`connect`、`port`、`workspace`、`public-url`、`listen-host`、`hold-ms`、`language`、`network`、`allow-hosts`、`allow-ports`、`pass-env`、`allow-ssh`、`show-home`、`remote-console`、`level`、`approval-page`、`check-command`、`cf-token`、`cf-protocol`、`cf-proxy`、`bearer-token`。`level` 是服务启动时的级别：`build`（默认）或 `look`（只读）；`wide` 不能保存。`approval-page=tailnet` 通过 Tailscale 在你的手机上显示等待批准的请求，每次批准都要面容 ID（默认 `off`，仅 macOS），见 [Security](./security.md#approve-from-your-phone)。`check-command` 是工具 `check` 要运行的测试命令，例如 `check-command="make test"`；不设时由 `check` 自己找测试，改动在下一次检查时生效，无需重启。切换接法会清掉旧公网地址，让 Tailscale / Cloudflare 重新开通。

正在跑的服务在下一条命令时使用新的 `allow-hosts`，在下一次检查时使用新的 `check-command`。其他改动需要重新启动（`config set` 会提示）：

```bash
gemfingers stop
gemfingers serve
```

一次性写入。它会重新设置接法、端口、地址、工作区和语言，并保留 `network`、`allow-hosts`、`allow-ports`、`pass-env`、`allow-ssh`、`show-home`、`level`、`check-command`、`approval-page` 和 `remote-console`；不是默认值时会打印出来。只有从 `local` 改为远程接法时，`remote-console` 会重新关闭：

```bash
gemfingers init --connect cloudflare --port 7676 --workspace /path/to/project
gemfingers init --connect public --public-url https://space.example.com --port 7676 --workspace /path/to/project
```

## 配置文件

文件在 `~/.gemfingers/`（`GEMFINGERS_HOME` 可改）。若只有旧的 `~/.gemini-space`，第一次启动会改名。

| 文件 | 内容 |
|---|---|
| `config.json` | 接法、端口、工作目录、公网地址、语言 |
| `auth.json` | 主人密码 `ownerToken` |
| `phone.json` | 可以批准的手机：公钥、名称和你的 Tailscale 账号（`0600` 权限） |
| `oauth.json` | 持久化的 OAuth 客户端和令牌（重启不掉线，`0600` 权限） |
| `cloudflare.json` | 可选的 Cloudflare 命名隧道 Token、协议、代理与 Bearer Token（`0600` 权限） |
| `http.json` | 正在跑的 HTTP 进程（启动时写，退出时删） |
| `cloudflared.log` | Cloudflare 隧道日志 |
| `tailscale.log` | Funnel 日志 |
| `audit.jsonl` | 工具调用的 JSONL 审计，权限 `0600`。满 5 MiB 轮转到 `audit.jsonl.1`。默认开启 |
| `requests.log` | 远程 HTTP 请求日志，权限 `0600`。满 5 MiB 轮转到 `requests.log.1`。用 `GEMFINGERS_REQUEST_LOG=0` 关闭 |
| `push/` | 每个项目和 Git 地址：你对[推送](./security.zh.md#由服务端执行-git-push)的批准（`allowed.json`，`0600`）和一个小仓库。`gemfingers push remove` 会删除两者 |
| `bin/cloudflared` | 自动下载或托管的 `cloudflared` 二进制 |

| 字段 | 含义 | 默认 |
|---|---|---|
| `connect` | `local` / `tailscale` / `cloudflare` / `public` | 必填 |
| `listenPort` | 本机端口 | `7676` |
| `listenHost` | 一般不用填。所有接法默认 `127.0.0.1`。`init`、`serve`、`config set` 和面板只接受 IP 地址或 `localhost` | `null` |
| `publicBaseUrl` | https 根地址，不要带 `/mcp`。Tailscale / Cloudflare 可留空 | `null` |
| `workspace` | Gemini 使用的项目目录，也是 `run_command` 的起始目录。不能是家目录 | 无，必须设置 |
| `projects` | 你选过的目录。`workspace` 总是其中之一 | `workspace` |
| `holdMs` | 返回 task id 前最多等多少毫秒。远程模式下最多按 43000 计算 | `45000`（500–55000） |
| `language` | 界面语言 `zh` 或 `en` | `en` |

设置界面（`gemfingers setup`）顶部可选 **中文 / English**。控制面板（`gemfingers`）可以修改所有设置，在 Gemini 页面按 `s` 会显示主人密码。`serve` 每次启动也会打印。

## 环境变量

| 变量 | 含义 |
|---|---|
| `GEMFINGERS_HOME` | 配置目录，默认 `~/.gemfingers` |
| `GEMINI_SPACE_HOME` | 同上（旧名） |
| `GEMFINGERS_LANG` | `zh` 或 `en`，覆盖配置里的语言 |
| `GEMFINGERS_NO_SANDBOX` | 设为 `1` 时关闭 Seatbelt / bubblewrap，改用 Confirm 拦截 |
| `GEMFINGERS_YOLO` | 设为 `1` 时显式开启 YOLO 模式（关闭 MCP 工具确认弹窗与命令审批拦截，保留 OS 沙箱与工作区限制） |
| `GEMFINGERS_SANDBOX_RO` | 额外只读放行给沙箱的宿主机路径（按路径分隔符拼接，等同 `--sandbox-ro`） |
| `GEMFINGERS_SANDBOX_HIDE_SECRETS` | 设为 `1` 时，在操作系统沙箱开启的前提下隐藏真实家目录并丢掉名字像密钥的环境变量（等同 `--sandbox-hide-secrets`）。默认关闭。Windows 上或沙箱关闭时无效 |
| `GEMFINGERS_AUDIT_LOG` | 审计 JSONL 路径，或 `off` / `none` 关闭。默认 `~/.gemfingers/audit.jsonl` |
| `GEMFINGERS_REQUEST_LOG` | 设为 `0`、`false`、`off` 或 `no` 时关闭远程 HTTP 请求日志 |
| `GEMFINGERS_NO_LOGIN_PATH` | 设为 `1` 时不为图形界面启动去探测 Unix 登录 shell 的 `PATH` |
| `GEMFINGERS_CLOUDFLARED` | 显式指定 `cloudflared` 二进制路径 |
| `GEMFINGERS_CLOUDFLARED_VERSION` | 覆盖固定的 cloudflared 下载版本 |
| `GEMFINGERS_CLOUDFLARED_BASE_URL` | 覆盖 cloudflared 下载根地址 |
| `GEMFINGERS_TUNNEL_PROTOCOL` | Cloudflare 隧道协议（`auto` / `http2` / `quic`） |
| `GEMFINGERS_TUNNEL_PROXY` | Cloudflare 隧道使用的代理 URL |
| `GEMFINGERS_BEARER_TOKEN` | 除 OAuth 外在 `/mcp` 上接受的静态 Bearer Token |
| `CLOUDFLARE_TUNNEL_TOKEN` | `serve` 时覆盖 Cloudflare 命名隧道 Token |
| `HTTPS_PROXY` / `HTTP_PROXY` / `ALL_PROXY` | 未设置 `GEMFINGERS_TUNNEL_PROXY` 时，`cloudflared` 使用的回退代理 |

## 进程和端口

同一时间只跑一份 HTTP。再执行 `serve` 会打印已有 pid 和地址然后退出。

首选端口被别的程序占用时，会从该端口起往后找（最多 30 个），写入配置并打印换端口。若占用者就是自己这份进程，则不会再启一份。

`stop` 发 SIGTERM。Cloudflare 临时隧道随进程退出；Tailscale Funnel 是节点配置，下次 `serve` 会按新端口再开通。

## 安装说明

Linux 二进制静态链接（`CGO_ENABLED=0`），不依赖系统 glibc。macOS 二进制没有签名；若被 Gatekeeper 拦住，执行 `xattr -d com.apple.quarantine ./gemfingers`。Windows 上 `run_command` 使用 `cmd.exe /C`。

## 开发

```bash
go test ./...
make build
```

Go 模块 `gemfingers`，入口 `cmd/gemfingers`。HTTP 使用官方 Go MCP SDK（`github.com/modelcontextprotocol/go-sdk`）的 Streamable HTTP 传输；终端设置界面使用 Bubble Tea 和 Lip Gloss 构建。

另见：[接法](./connect.zh.md) · [工具](./tools.zh.md) · [安全](./security.zh.md)
