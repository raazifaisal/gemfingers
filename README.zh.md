<p align="center">
  <img src="docs/icon.svg" width="112" height="112" alt="GemFingers 图标：以宝石为掌心的手">
</p>

<h1 align="center">GemFingers</h1>

<p align="center">
  <a href="./README.md">English</a> · <a href="./README.zh.md">简体中文</a>
</p>

<p align="center">
  给网页版 Gemini 用的本地 MCP：一个 Go 二进制，让 Gemini 能在这台电脑上读、搜、改文件并运行命令。
</p>

> **注意：** 本中文文档尚未更新，部分安全设置和默认值已经改变。请以[英文版](./README.md)为准。

## 能做什么

- 在选定工作区里读、写、改、搜文件，并生成代码大纲
- 运行本机命令，并管理后台任务
- 只为改动过的文件运行项目自己的测试（Go、vitest、jest、`node --test`、pytest、unittest，或你指定的命令），并在编辑后立即指出语法错误
- 文件工具限制在工作区内；本机支持时，`run_command` 走操作系统沙箱（macOS Seatbelt 或 Linux bubblewrap）；沙箱关闭时，破坏性命令要确认后才执行
- 单文件、跨平台 Go 二进制，无需额外运行时

## 三步上手

### 1. 构建

在本文件夹中构建（需要 Go 1.25+）：

```bash
make build
cd bin
```

下面的命令都以 `gemfingers` 开头，所以请把这个文件移到 `PATH` 中的文件夹：

```bash
sudo mkdir -p /usr/local/bin
sudo mv gemfingers /usr/local/bin/
gemfingers version
```

在 Windows 上，请把文件改名为 `gemfingers.exe`，并放进 `PATH` 中的文件夹。

### 2. 启动并配置

**不必自己买域名。** 网页版 Gemini 需要 HTTPS 地址。Tailscale Funnel 和 Cloudflare 都能提供。

| 接法 | `connect` | 网页版 Gemini |
|---|---|---|
| Tailscale Funnel | `tailscale` | 固定的 `https://机器名.ts.net/mcp` |
| Cloudflare | `cloudflare` | 临时的 `https://xxxx.trycloudflare.com/mcp`（每次启动主机名会变）。Named Tunnel 可以固定地址 |
| 只给本机 | `local` | 连不过来。用 `http://127.0.0.1:7676/mcp` 或 stdio |
| 自己的 HTTPS 反代 | `public` | 你的 `https://域名/mcp` |

Cloudflare 临时隧道不需要 Cloudflare 账号。`serve` 会优先使用 `PATH` 上的 `cloudflared`；若缺失，可把经过 SHA256 校验的副本下载到 `~/.gemfingers/bin`。把 `cloudflared` 装进 `PATH` 仍然最省事。

交互配置（还没有配置时会打开终端界面）：

```bash
gemfingers serve
```

或用命令行写入配置再启动。请把 `/path/to/project` 换成你自己的项目文件夹。它必须是一个项目，不能是你的家目录：

```bash
gemfingers init --connect cloudflare --workspace /path/to/project
gemfingers serve
```

启动日志会打印 MCP 地址和主人密码。之后可用 `gemfingers url` 和 `gemfingers password` 再看。

### 3. 接到网页版 Gemini

1. 保持 `gemfingers serve` 在跑。另开一个终端运行 `gemfingers`，打开控制面板。选择 **Gemini**，再选择**连接 Gemini**。15 分钟内，Gemini 只用地址就能连接。
2. 打开 [gemini.google.com/customize/connectors](https://gemini.google.com/customize/connectors)，选 **+ Custom**。粘贴面板里的地址（Enter 复制，以 `/mcp` 结尾）。其他都留空。
3. 点击连接。会打开你自己服务的页面，上面有一个代码，例如 `ABCD EFGH`。
4. 面板里会出现同样的代码。比对两边，只批准你的浏览器显示的代码。浏览器会自己继续。
5. 连上之后，在 Gemini 对话里选中这个应用，工具才会被调用。

不用面板也可以：先运行 `gemfingers pair --auto`，再运行 `gemfingers pair --approve ABCD EFGH`（换成你的代码）。

**如果 Gemini 要求填写 Client ID 和 Secret**，在面板里选择**用 ID 和 Secret 连接**，或者运行 `gemfingers pair`。把这些值填进 Gemini，点击连接，在打开的页面上输入主人密码。它在 `~/.gemfingers/auth.json`，不是 Google 账号密码。步骤见 [docs/connect.zh.md](docs/connect.zh.md#用-client-id-和-secret-连接)。

trycloudflare 每次启动主机名都会变，需要改 Connector。Tailscale Funnel 和 Cloudflare Named Tunnel 可以长期固定。详见 [docs/connect.zh.md](docs/connect.zh.md)。

### 选择项目

Gemini 一次只在一个项目目录里工作。要切换，请在终端进入那个目录：

```bash
cd ~/code/my-shop
gemfingers open
```

也可以打开面板（`gemfingers`），进入**项目**，在一个项目上按 Enter。**添加目录**会打开 macOS 的选择目录窗口。你还可以在对话里让 Gemini 切换到列表中的项目。

正在运行的服务会在几秒内为新项目重新启动。Gemini 保持连接，还在运行的命令会结束。请为新项目开一个新对话，因为旧对话还以为在原来的项目里。所有项目使用相同的设置，例如允许访问的主机。详见 [docs/reference.zh.md](docs/reference.zh.md#选择项目)。

## 本机 MCP 客户端（stdio 模式）

给 Gemini 桌面端、编辑器或任意本机 MCP 客户端。不监听端口，也不必先写配置：

```bash
gemfingers stdio --workspace /abs/path/to/project
```

```json
{
  "mcpServers": {
    "gemfingers": {
      "command": "gemfingers",
      "args": ["stdio", "--workspace", "/abs/path/to/project"]
    }
  }
}
```

协议走 stdout，给人看的日志在 stderr。

## 常用命令与常用开关

```text
gemfingers                 打开控制面板：状态、项目、级别、手机、Gemini 和所有设置
gemfingers open            让 Gemini 使用当前目录；也可以: open /path/to/project
gemfingers projects        列出你的项目；也可以: projects remove 名称
gemfingers serve           按 ~/.gemfingers/config.json 启动 HTTP
gemfingers stop            停掉正在跑的 HTTP
gemfingers setup           在终端界面改配置
gemfingers init --connect cloudflare --workspace /path/to/project
gemfingers config set connect=tailscale
gemfingers url             打印 HTTPS MCP 地址
gemfingers pair --auto     连接 Gemini：只需要地址，开放 15 分钟
gemfingers pair --approve 代码   批准浏览器里显示的代码
gemfingers pair            第二种方式：生成 Client ID 和 Secret
gemfingers password        打印主人密码
gemfingers doctor          检查接法、地址、隧道
gemfingers stdio           本机 MCP，走 stdin/stdout
gemfingers help serve      serve 的参数（还有 help stdio、help init）
```

`serve` 和 `stdio` 可加 `--workspace`、`--hold-ms`、`--audit-log` / `--no-audit-log`、`--no-sandbox`、`--sandbox-ro`、`--sandbox-hide-secrets`、`--yolo`。`serve` 还可加 `--port`、`--listen-host`、`--setup`、`--stdio`、`--cf-token`、`--protocol`、`--proxy`、`--bearer-token`。

常用环境变量：`GEMFINGERS_HOME`、`GEMFINGERS_LANG`、`GEMFINGERS_NO_SANDBOX=1`、`GEMFINGERS_YOLO=1`、`GEMFINGERS_REQUEST_LOG=0`（关闭远程 HTTP 请求日志 `~/.gemfingers/requests.log`）。完整列表见 [docs/reference.zh.md](docs/reference.zh.md)。

日常：

```bash
gemfingers serve      # 启动
gemfingers stop       # 停止
gemfingers            # 打开控制面板，查看和修改所有内容
gemfingers doctor     # 自检
gemfingers config set language=zh    # 界面语言；默认英文
```

正在跑的服务会立即使用新的 `allow-hosts` 和新的 `check-command`。其他配置改动需要先 `stop` 再 `serve`。Linux 发布二进制静态链接（`CGO_ENABLED=0`），不依赖系统 glibc。

## 常见问题速查表

| 现象 | 处理 |
|---|---|
| 网页版 Gemini 连不上或超时 | 确认 `serve` 在跑。粘贴这次启动打印的地址（`gemfingers url`），必须是 `https://…/mcp`。再跑 `gemfingers doctor`。Cloudflare 看 `~/.gemfingers/cloudflared.log` |
| 忘了主人密码 | `gemfingers password`，或启动日志 `Owner password:` /「主人密码:」。它是 `~/.gemfingers/auth.json` 里的 `ownerToken` |
| 端口被占 | `serve` 会往后试最多 30 个端口并打印实际端口。或先 `gemfingers stop` 再启动。如果端口属于另一个 GemFingers 数据文件夹的服务，`serve` 不会启动，`stop` 也不会停止它：请在启动它的地方停止它，或者换一个端口 |
| 命令被拦住 | 若 `workspace_context` 显示 `sandbox` 为 `none`，在对话里确认后带 `Confirm: true` 重试。远程模式要在这台电脑的控制台页面（`http://127.0.0.1:7676/web`）点「批准一次」，然后在对话里写 “go on”；已添加手机时，命令会等待你大约 35 秒，批准后自动运行。`--yolo` / `GEMFINGERS_YOLO=1` 会跳过这些确认，同时保留操作系统沙箱和工作区限制 |
| Linux 上 `sandbox` 为 `none` | 安装 `bubblewrap`，让 `bwrap` 出现在 `PATH`，然后重启。用户命名空间受限时探测也会失败 |
| macOS Gatekeeper 隔离 | `xattr -d com.apple.quarantine ./gemfingers` |
| Windows 控制台 / 护栏 | `run_command` 使用 `cmd.exe /C`。没有操作系统沙箱，破坏性命令护栏保持开启。控制台输出若不是 UTF-8，会按 OEM 代码页解码 |

更多情况见 [docs/connect.zh.md](docs/connect.zh.md#排错)。

## 已知限制

- 这是个人兴趣项目，不是正式产品，与 Google 无关。它让 AI 在你的电脑上改文件、运行命令，请先提交你的代码。
- 主要在 macOS + Tailscale 上使用；Linux、Windows 和 Cloudflare 用得少得多。
- 危险命令检查并不完整。例如 `rsync --delete`、`git reset --keep`、`git stash pop` 可能不经询问就删除或替换文件。检查点能恢复项目文件，但不包括所有被 Git 忽略的文件：`.env` 和密钥文件会保存，本地数据库和被忽略文件夹里的文件不会。
- Gemini 读到的内容会发送给 Google。不能外传的代码请不要使用。
- 使用隧道时，`serve` 运行期间地址对互联网开放，只有你批准的应用能连接。不用时请停止服务。

## 进阶文档

| 文档 | 内容 |
|---|---|
| [接到 Gemini](docs/connect.zh.md) | 四种接法、Tailscale Funnel 首次授权、Cloudflare 临时/命名隧道、Gemini Connector 说明、审计页 |
| [工具](docs/tools.zh.md) | 完整 MCP 工具目录、Code Mode、Git 历史、计划与备注、工作区索引 |
| [安全](docs/security.zh.md) | 工作区隔离、Seatbelt / bubblewrap / WSL、隐藏家目录与密钥的可选开关、破坏性命令护栏、OAuth、CORS、请求日志 |
| [命令行参考](docs/reference.zh.md) | 命令、参数、配置字段、环境变量、进程和端口 |

英文版：[connect.md](docs/connect.md) · [tools.md](docs/tools.md) · [security.md](docs/security.md) · [reference.md](docs/reference.md)

## 许可证

[MIT](LICENSE)。部分代码来自 luckfu 的 [Gemini Hands](https://github.com/luckfu/gemini-hands)。
