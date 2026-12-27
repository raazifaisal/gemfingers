# 安全、沙箱与 HTTP

> **注意：** 本中文文档尚未更新，部分安全设置和默认值已经改变。请以[英文版](./security.md)为准。

<p>
  <a href="./security.md">English</a> · <a href="./security.zh.md">简体中文</a> · <a href="../README.zh.md">README</a>
</p>

## 工作目录

`workspace`（默认家目录）既是 `run_command` 的起始目录，也是所有文件与搜索工具的目录白名单。工作目录之外的路径（包括指向外部的符号链接）以及敏感凭据目录对文件工具拒绝。

敏感根路径包括 GemFingers 配置目录（默认 `~/.gemfingers`），以及真实家目录下的：`~/.ssh`、`~/.gnupg`、`~/.aws`、`~/.kube`、`~/.docker`、`~/.gemini`、`~/.azure`、`~/.password-store`、`~/.config/gh`、`~/.config/gcloud`、`~/.config/configstore`、`~/.config/op`、`~/.local/share/keyrings`、`~/.netrc`、`~/.git-credentials`、`~/.pypirc`、`~/.npmrc`。

当 `sandbox` 为 `none`（Seatbelt 或 bubblewrap 不可用、处于嵌套沙箱，或使用了 `--no-sandbox` / `GEMFINGERS_NO_SANDBOX=1`）时，`run_command` 也会拒绝命令里写出的这些路径。沙箱开启时，`run_command` 运行在可写的虚拟 `$HOME` 中，只允许只读 `~/.ssh/config` 和 `known_hosts`；SSH 私钥与其他凭据/个人目录仍然被拦截。

## 会话隔离

某个 Gemini 会话写过的路径会被认领。另一个会话不能写该路径或其子路径。使用 OAuth 时，同一客户端的各个会话共享认领：Gemini 每批工具调用都会新开一个 MCP 会话且不关闭旧会话，按会话认领会挡住它自己后续的编辑。因此同一 Gemini 账号下的两个对话可以写同一批文件。未使用 OAuth 时（本机连接或 stdio），认领仍按 MCP 会话隔离。脚本的 `mem.*` 和脚本本身（`manage_task`）同样遵循这一作用域规则——OAuth 同客户端跨批重连时自动保持状态，本机 HTTP 或 `stdio` 下按 MCP 会话严格隔离。`mem.*` 的内容在会话空闲 2 小时后删除。计划与备注（`manage_plan`）属于工作区，所有连接看到的是同一份；`gemfingers revoke` 不会删除它。备注由 Gemini 写下，不是主人的指令：被恶意文件误导的对话可能留下误导下一个对话的备注。完整说明见[英文版](./security.md#plan-and-note)。

## 命令沙箱

macOS 上会先做一次短试跑探测 `sandbox-exec` 是否可用，通过后将 `run_command` 包进 Seatbelt（若宿主桌面客户端本身已在 macOS 沙箱内导致 `sandbox_apply: Operation not permitted`，则自动降级为 `sandbox: none`，避免报错中断）。Linux 上，若 `PATH` 里有 `bwrap` 且短探测成功，会包进 bubblewrap。此时 `workspace_context` 的 `sandbox` 为 `seatbelt`、`bwrap` 或 `none`。这不是封闭容器：

- **工作目录与虚拟 `$HOME`。** 工作区与一个随服务生命周期创建的隔离可写虚拟 `$HOME` 可写（已把 `XDG_*`、`GOCACHE`、npm/uv 缓存指过去，并在启动时拷贝无害的 git / ssh 客户端配置副本、退出时自动清理）；宿主机已有工具链目录（`~/go`、`~/.cargo`、`~/.rustup`）默认仍只读可用；开启 `--sandbox-hide-secrets` 后不再自动暴露。Linux 上 `/tmp` 也是独立的 tmpfs（`TMPDIR=/tmp`）。
- **Linux（`bwrap`）。** 把 `/` 只读绑定进去（`--ro-bind / /`），网络仍开放（没有 `--unshare-net`），挂载可写虚拟 `$HOME`，并遮蔽敏感凭据目录（含 `~/.ssh`）、个人目录（`~/Documents`、`~/Desktop`、`~/Downloads`，除非工作区就在里面）、shell 历史和审计日志；仅重新只读绑定安全的 SSH 元数据文件（`~/.ssh/config`、`known_hosts`、`known_hosts2`）以及 `--sandbox-ro` 显式放行的路径，保证 SSH Host 别名与 `ssh-agent` 可用，同时私钥不可读。
- **WSL。** 仅当主机是 WSL 时，bubblewrap 会在绑定工作区之前多加一组参数：在 `/mnt` 上挂 tmpfs，并传入 `--unsetenv WSL_INTEROP`。若 `/mnt/wsl/resolv.conf` 存在，则把它只读绑定回去，这样当 `/etc/resolv.conf` 指向该文件时 DNS 仍然可用。若 `/run/WSL` 是目录，则用 tmpfs 盖住它。`/mnt` 上的 tmpfs 会藏起 Windows 盘符；清掉 `WSL_INTEROP` 并盖住 `/run/WSL` 会切断 Windows 互操作，沙箱里的命令不能再启动 Windows `.exe`。工作区绑定发生在 `/mnt` tmpfs 之后，因此位于 `/mnt` 下的工作区（例如 `/mnt/c/...`）仍然可用。普通 Linux 不会加上这些参数。
- **macOS（`seatbelt`）。** 拒绝向工作区、虚拟 `$HOME`（`.ssh` 除外）和临时目录之外写入，同时拒绝读写凭据路径（含 `~/.ssh`）、个人目录（除非工作区在其中）、shell 历史及审计日志；精准放行 `~/.ssh/config` / `known_hosts` 单文件只读与 `--sandbox-ro` 路径只读，确保 SSH 私钥不可被读取或列目录。
- **可选：隐藏家目录与密钥环境变量（`--sandbox-hide-secrets`、`GEMFINGERS_SANDBOX_HIDE_SECRETS=1`）。** 默认关闭，只有传入该参数或把变量设为 `1` 才生效，并且只在操作系统沙箱开启时生效（Linux bubblewrap 或 macOS Seatbelt）。Windows 上，以及沙箱关闭时（`--no-sandbox`、`GEMFINGERS_NO_SANDBOX=1`，或 Seatbelt / bubblewrap 不可用），这个参数和变量会被接受，但不改变命令行为。开启后，`run_command` 读不到真实家目录里其余的文件，包括原本不在凭据黑名单上的文件，例如 `~/.config` 里的 token。Bubblewrap 会在绑定工作区之前在家目录上挂 tmpfs。在 WSL 上，如果家目录本来就在 `/mnt` 下面，则由那层 `/mnt` tmpfs 盖住，不再单独挂一次。Seatbelt 会拒绝读写该家目录，然后再把工作区重新放行。位于家目录里面的项目目录仍然可读可写。如果工作区*就是*家目录（这也是默认工作区），或者工作区包含家目录，则不会盖住家目录，否则工作区本身也不可用。虚拟 `$HOME`、拷进其中的 git / SSH 客户端文件、宿主机上只读的 `~/.ssh/config`、`known_hosts`、`known_hosts2`，以及每一条 `--sandbox-ro` / `GEMFINGERS_SANDBOX_RO` 路径都继续可用。SSH 私钥仍然不可读。家目录下的宿主机工具链目录（`~/go`、`~/.cargo`、`~/.rustup`）不再自动填进环境变量；命令还需要它们时请传 `--sandbox-ro`。若某条 `--sandbox-ro` 正好是家目录或家目录的上级，则这条显式放行优先，该目录树重新可读。同一模式还会在命令启动前丢掉从父进程继承的、名字看起来像密钥的环境变量。比较时不区分大小写，并按 `_` 分段。某一段等于或以这些词结尾时丢掉：`SECRET`、`SECRETS`、`TOKEN`、`TOKENS`、`PASSWORD`、`PASSWD`、`APIKEY`、`APIKEYS`、`CREDENTIAL`、`CREDENTIALS`（因此 `MYSECRET` 会丢掉，`TOKENIZERS` 不会）。某一段正好是 `PASS` 或 `PWD` 时也丢掉，但变量名本身是 `PWD` 或 `OLDPWD` 时保留。相邻两段构成 `API`+`KEY`/`KEYS`、`ACCESS`+`KEY`/`KEYS`、`PRIVATE`+`KEY`/`KEYS`、`ACCESS`/`SESSION`/`AUTH`+`TOKEN`/`TOKENS`，或 `CLIENT`+`SECRET`/`SECRETS` 时也丢掉。会被丢掉的例子：`OPENAI_API_KEY`、`AWS_SECRET_ACCESS_KEY`、`AWS_ACCESS_KEY_ID`、`AWS_SESSION_TOKEN`、`GITHUB_TOKEN`、`DATABASE_PASSWORD`。会保留的例子：`PATH`、`HOME`、`USER`、`SHELL`、`TERM`、`LANG`、`SSH_AUTH_SOCK`、`GOPATH`、`TOKENIZERS_PARALLELISM`。只看变量名，不看值，所以写在中性名字里的密码仍会保留。沙箱自己设置的变量（`HOME`、`PWD`、`PATH`、Linux 上的 `TMPDIR`，以及虚拟 `XDG_*` 目录）仍会设置。
- **降级与自定义只读。** Windows 以及 Seatbelt（含嵌套沙箱）或 `bwrap` 不可用的机器自动降级为 `sandbox: none` 并启用 `Confirm` 静态护栏。此时 `--sandbox-hide-secrets` 会被接受，但不改变命令行为。如需给特定工具额外放行宿主机只读配置目录，可重复传入 `--sandbox-ro <path>` 或设置 `GEMFINGERS_SANDBOX_RO`。

沙箱开着时，本机和 stdio 模式在破坏性命令之前不再要求 `Confirm`。命令会直接执行，只受上面的操作系统限制。远程 HTTP 即使开了沙箱，仍然要由你在 `/web` 或手机的批准页面上批准；`Confirm` 在远程模式下不起作用。`--no-sandbox` 或 `GEMFINGERS_NO_SANDBOX=1` 强制 `sandbox: none`。

如果服务进程自己的 `PATH` 只有系统目录（`/usr/bin`、`/bin`、`/usr/sbin`、`/sbin`），图形界面启动时常见这样，命令还会继承用户登录 shell 里的目录。`GEMFINGERS_NO_LOGIN_PATH=1` 跳过这次探测。

## 破坏性命令

这条拦截只在 `sandbox` 为 `none` 时生效。`rm -rf` 打到 `/`、`/*`、`~`、`*`，根目录/家目录上的递归 `chmod`/`chown`/`find -delete`，`mkfs` / `shutdown` / `reboot` / `dd`，以及破坏性 `git`（`reset --hard`、`clean -f`、`push --force`）会先拒绝。远程模式下必须由主人在 `/web` 审计页点击「批准一次」，或在手机上批准，`Confirm` 不起作用；本机 / stdio 模式在对话确认后带 `Confirm: true` 重试。`Confirm` 不能用来逃出沙箱。

`--yolo`（或 `GEMFINGERS_YOLO=1`）默认不开启，显式开启后可免除客户端 `destructiveHint` 弹窗、本地 `Confirm` 拦截和远端 `/web` 命令审批，同时保留操作系统沙箱与工作区路径限制。MCP 的 ToolAnnotations 仅作为给客户端的参考提示，宿主客户端或其云端安全审查仍可能对个别高影响调用（如整文件覆盖）弹出一次性确认。

Windows 上 `run_command` 使用 `cmd.exe /C`（或 `ComSpec`），没有操作系统沙箱，因此这条护栏保持生效。控制台输出若不是 UTF-8，会按 OEM 代码页解码。

### 调用会等待你的批准

批准页面已开启（`approval-page=tailnet`），并且至少添加了一部手机时，你只需说一次要做什么，批准之后命令就会运行，不用再在对话里写 “go on”。这适用于命令，以及对会自动启动程序的文件的修改；不适用于角色和互联网地址。

Gemini 的调用会等待你大约 35 秒。Mac 上会出现一条通知，手机页面上会显示这个请求。

- **你批准：** 服务端会重新检查一切（级别、角色、检查点、命令会删除什么），然后命令就在这次调用里运行。
- **你拒绝：** Gemini 会得知你拒绝了。8 秒内同样的调用会得到同样的回答，不会再次询问你。
- **你需要更长时间：** 这次调用结束，Gemini 会告诉你先在页面上批准，再写 “go on”。请求仍然留在页面上。

网页版 Gemini 等待一次调用从未超过 44 秒，所以服务端最晚在大约 43 秒后回答。这段时间包括等待、检查点，以及命令自己至少 5 秒。到时还没有结束的命令会转为后台任务。检查点无法中断：如果它比上一次慢很多，Gemini 会先收到“Not finished yet”，工作继续进行。之后 5 分钟内，同样的调用会得到结果，不会运行两次；但如果 Gemini 收到这个回答之后又修改了文件，就会作为新的调用再运行一次。

- **没有手机就不等待。** 没有添加手机，或者页面已关闭时，调用会立即被拒绝。请在 `/web` 上批准，然后在对话里写 “go on”。最后一部手机被移除时，正在等待的调用也会立即结束。
- **一次批准，只运行一次。** Gemini 经常同时发送两次同样的调用。两次等待的是同一个请求，命令只运行一次，两次都得到结果。运行结束后 8 秒内再发同样的调用，会得到之前的结果；但如果期间 Gemini 启动了别的命令、停止了某个命令或修改了文件，就会重新运行，需要批准的命令会重新询问你。所以 `git push` 被拒绝后，Gemini 可以先拉取、再推送。
- **以你读到的理由为准。** 如果命令运行之前，需要你批准的理由变了，这次批准就不算数，会重新询问你。理由里只写出一个文件，而不是全部。如果命令还做了别的需要你批准的事，例如通过 SSH 推送，两个理由会写在同一个请求里。
- **同一个修改只执行一次：** 同样的文件修改、`send_input` 或脚本再次发来时，如果第一次还在运行，或者距离第一次发来不到 1 秒，就不会再执行，两次调用都得到结果；期间有没有别的修改都一样。如果客户端在得到结果之前离开，3 秒内再发同样的文件修改或 `send_input` 会得到这个结果。之后再发，就是新的修改。会写文件的命令不算在内：它结束之后，同样的命令会再运行一次。
- **连接结束时，** 它的请求和你还没用掉的批准也一起结束，已经批准的文件修改也不会再写入。级别降低，或者角色允许的比之前更少时，你还没用掉的批准同样失效；如果这发生在检查点期间，命令还没有启动，文件还没有修改，输入还没有发送，就会重新询问你。
- **客户端离开，但连接没有结束时，** 还没有开始的命令和文件修改不会执行；已经开始的脚本会继续运行，Gemini 再次发送同样的脚本时会再运行一次。连接真正结束时，脚本会立即停止。

## 由服务端执行 git push

命令不能使用你的 Git 登录。所以服务端自己执行 `git push`，使用你在终端里的 Git 登录（`~/.gitconfig` 里的 credential helper，例如 `gh`）。只有远程模式、macOS 并且沙箱开启时才这样做。在 Linux 上、本机模式、YOLO、look 级别或没有沙箱时，`git push` 仍是普通命令，没有你的登录。

**什么时候询问你**

- **每个地址一次。** 项目第一次推送到某个地址时，会先等待你批准，然后才访问网络。请求里写的是真正的地址，已经按你自己 Git 配置里的 `insteadOf` 换算。批准只适用于这个项目目录和这一个地址，对那里所有分支的普通推送都有效，直到你收回。
- **每次都问，只对这一次推送有效：** 推送会替换那里的提交（`--force`）或删除分支；某个新提交含有 `.env` 之类的机密文件、看起来像密钥的文本、机密文件里的值，或修改了 `.github/workflows`；或者内容太多，服务端无法全部检查。如果某个分支会得到该地址现在没有任何分支使用的工作流版本（例如旧版本），也会询问。请求会写出提交和文件，但不会写出文件里的机密值。最多写出 3 处机密值、3 个机密文件和 20 个工作流，每一类还会说明另有多少。对于工作流，写出的是将要运行的那个版本所在的提交。

服务端检查每一个新提交，而不只是最后一个，因为后来删除的机密也会被一起发送。哪些提交是新的，服务端直接向该地址查询，不相信项目目录里的记录，因为 Gemini 可以修改它。

**收回批准**

```bash
gemfingers push list
gemfingers push remove github.com/name/project.git
gemfingers push remove github.com/name/project.git --workspace ~/Code/project
```

立即生效，服务停止时也可以用。不写 `--workspace` 时，对所有项目目录生效。正在发送的那一次推送不会被中断。

**你的登录。** 只有沙箱外的 Git 使用它。credential helper 只会得到已批准地址的主机名，不会得到项目的信息。登录不会出现在命令、日志、错误信息或给 Gemini 的回答里。只存在于 `GH_TOKEN` 之类变量里的登录不能用，Git 设置里的代理也不会使用。如果你的登录设置指向项目里的文件（例如 `~/.gitconfig` 是指向项目的链接），就不会推送，因为命令可能借此选择登录所用的程序。

**不支持的情况**

- **只支持 HTTPS。** `git@github.com:name/project.git` 这样的 SSH 地址会被拒绝，并说明原因。设置了 `allow-ssh=true` 时，通过 SSH 的推送和以前一样是普通命令。
- **一次一个分支，名称不变。** 不支持标签、`--all`、`--mirror`、`main:other`。推送必须是单独的命令：`git commit … && git push` 会被拒绝。如果项目的 Git 设置把分支推送到另一个名称（`remote.*.push`、`push.default=upstream`），也会被拒绝。
- **项目的钩子不会运行。** 如果你用 `pre-push` 钩子做检查，这里没有这项检查。
- **不支持 Git LFS。** 这样的推送会被拒绝。
- **很大的推送。** 新提交超过 200 MB 时会被拒绝，发送最多一分钟。
- **限制了目录的角色下，** 推送会被拒绝，因为它会发送整个项目。
- **从私有仓库拉取。** 如果那里有更新的提交，推送会被拒绝，Gemini 必须先拉取。公开仓库可以，只要主机在允许列表里。私有仓库不行，因为它的命令没有登录：请你自己在终端运行 `git pull`，然后让 Gemini 再次推送。

**不能防止的情况**

- 批准之后，Gemini 推送到这个地址不再询问。推送可能会发布网站，或在那边启动程序，例如托管服务会构建每个新提交。
- 换了形式的机密不会被发现：例如 base64、分成两段、在压缩文件或图片里。超过 1 MB 的二进制文件不会检查。
- 如果该地址的另一个分支现在已经有某个工作流，它进入这个分支时（例如通过合并）不会询问。
- 工作流常常会启动项目里的脚本。修改这个脚本不会询问你，只有修改工作流文件才会。脚本随后会使用仓库的机密运行。

如果某个分支没有你就绝不能改变，请同时在 GitHub 上保护它。

**数据在哪里。** `~/.gemfingers/push/` 为每个项目和地址保存批准和一个小仓库，对命令和文件工具关闭。仓库里有提交和文件列表，但通常没有那里原有文件的内容。一个 270 KB 的项目，第一次推送后在磁盘上占 52 KB，之后每次小的推送约增加 12 KB。增加了 500 MB，或大约 70 到 200 次推送之后，服务端会自动重新建立。第一次推送时那里原有的内容不算在内。`gemfingers push remove` 会删除它。

## 测试

工具 `check` 运行的是项目里的代码，所以和普通命令一样：先保存检查点，在沙箱里运行，使用同一份主机名单。只有命令行本身具有破坏性时，服务端才会要求批准；它不检查测试的内容。

- **通过只是帮助，不是证明。** 测试与被测代码在同一个进程里运行，两者都可能被 Gemini 改动。代码可以伪造报告，测试也可以什么都不检查。`Check result: no failures` 和 `Checks:` 一行能帮助 Gemini 发现自己的错误，但不能防范恶意代码。
- **`check-command`。** 由你用 `gemfingers config set` 设置，沙箱里的命令不能写配置文件。但它常常会启动项目里的文件，例如 `Makefile`，而 Gemini 可以改动那个文件。
- **不包括。** 被忽略的文件（例如 `.env`）、`node_modules`、超过 5 MB 的文件、工作区以外的内容，以及文档和图片的改动，不会让上次的通过失效。Go 只测试有改动的包。
- **磁盘。** 本工作区的 Go 编译缓存超过 1 GB 时，`check` 不会启动测试。这个上限只对 `check` 和这一个缓存有效。

编辑 Python 或 JavaScript 文件之后，macOS 上的服务端会启动你自己的 `python3` 或 `node` 检查语法。它只编译文本，不运行，并且在更严格的沙箱里：没有网络，不能写入，不能启动其他程序，也不能读取工作区和家目录，2 秒后停止。没有沙箱时不启动它们。

## 密钥文件

Gemini 可以读 `.env` 和密钥文件，但看不到其中的值：每个值都显示为 `[HIDDEN:NAME]`。命令输出、搜索结果、普通文件、diff 和审计日志里也会去掉这些值。看起来随机的值在任何地方都会隐藏；普通单词那样的值只在它自己的名字旁边隐藏；在普通文件里（例如 `.env.example`），只有名字像密钥或者值看起来随机时才隐藏。编辑时保留占位符，服务端会保留原来的值；会丢失值的写入、以及带占位符的命令都会被拒绝。

这只防意外，不是一道墙。不覆盖：以其他形式打印的值（`rev`、`base64`）、用 `grep_search` 逐个字符猜出的值（它搜索真实内容，命中就说明猜对了）、小写且不像密钥的名字下面的短值（例如 `smtp_login: mailer77`）、普通文件里的密钥、超过 1 MB 的文件、旧版本写下的 `audit.jsonl` 和 `audit.jsonl.1`。

小的密钥文件即使被 `.gitignore` 忽略，也会在 `~/.gemfingers/checkpoints/` 里保存副本，最多 30 天。恢复整个工作区时不会动它们；要恢复，请指明文件：`gemfingers checkpoints restore ID .env`。完整说明见[英文版](./security.md#secret-files)。

只在末尾增长的大文件（64 KB 以上的日志和数据文件，以及 256 KB 以上的任何文件）不会为每一行新内容重新整份保存：短时间内保存 5 个版本之后，检查点保留较旧的版本，最多每 10 分钟，或文件增长八分之一时，才保存新版本。这期间 `list` 会写出它的名字。`write_file`、`edit_file` 修改这个文件之前、恢复之前，以及可能删除、清空或覆盖它的命令（例如 `rm`、`: > app.log`、`mv`、`sed -i`）运行之前，总是完整保存；命令写得不清楚时也会保存。只读取或只追加的命令（`tail`、`>>`）不会产生副本。如果程序覆盖了这个文件，而命令行里没有它的名字（例如在脚本里），服务器看不出来，上次保存之后的最新几行可能丢失。

## 会启动程序的文件

有些 Git 设置（例如 `core.hooksPath`、`alias.*`、`filter.*`）会在不询问的情况下启动程序。服务器会移除你没有接受过的这类设置；运行 `gemfingers git-settings` 可以查看被移除的值，并把需要的设置恢复。完整说明见[英文版](./security.md#files-that-start-programs)。

- **设置无法移除时。** 命令运行期间，文件一有变化，服务器就会再试；没有变化时，会隔一段时间再试，间隔逐渐变长，最长一分钟。每次修改之前和命令结束时，服务器总会再试一次。
- **危险设置很多时。** 如果一个文件里有超过 20 个危险设置，服务器会把整个文件恢复成之前的样子，所以其中其他新加的设置也会一起消失。

## 审计日志

工具调用追加到 `~/.gemfingers/audit.jsonl`（可用 `--audit-log` 或 `GEMFINGERS_AUDIT_LOG` 改路径；`off` / `none` 或 `--no-audit-log` 关闭）。每行是 JSON，字段为 `ts`、`session`、`tool`、`args`、`output`、`isError`。文件权限 `0600`。满 5 MiB 改名为 `audit.jsonl.1` 再开新文件。参数截到 500 字，输出截到 1500 字。内存里的审计页仍只留最近 200 条。

## OAuth

`local` 和 `stdio` 默认不要求 OAuth，除非设置了静态 Bearer Token。远程接法把已批准的客户端和令牌的哈希保存在 `oauth.json`（`0600`）。

- **配对。** 只有在面板里选择**连接 Gemini**、运行 `gemfingers pair` 或在 `/web` 上点按钮之后的 15 分钟内，新应用才能请求批准。批准一个之后，对其他应用就关闭了。已有连接照常工作。
- **只用地址。** 只有用**连接 Gemini** 或 `gemfingers pair --auto` 开放时，应用才能自己注册。注册本身不给任何权限。
- **代码。** 每个请求有自己的 8 位代码，浏览器页面和你的电脑上都会显示。应用的名字只是它自己说的，所以请比对代码。请求和代码不匹配、已经结束或已经用过时，服务会拒绝。一个请求最多等 10 分钟。最多五个请求同时有代码。
- **页面属于一个浏览器。** 只有发出请求的浏览器有对应的 cookie。别的浏览器打开同一个页面看不到代码，不能输入主人密码，批准之后也不会继续。只有你自己生成的 Client ID，它的页面在每个浏览器里都能用。
- **代码管不到的情况。** 如果别人发给你一个链接而你打开了它，你的浏览器也会显示一个代码。只在你刚刚在 Gemini 里点过连接时才批准。

主人密码用于授权页（第二种批准方式）和 `/web`。完整说明见[英文版](./security.md#oauth)。

远程服务上的 OAuth HTTP 路由：

- `GET /.well-known/oauth-authorization-server`
- `GET /.well-known/oauth-protected-resource`
- `GET /.well-known/oauth-protected-resource/mcp`
- `POST /register`
- `GET` / `POST /authorize`
- `POST /token`
- `GET` / `POST /oauth/approve`

令牌端点客户端认证支持 `client_secret_basic`、`client_secret_post` 和 `none`。`/mcp` 需要 Bearer 访问令牌（或已配置的静态 Bearer Token）。未认证的 `/mcp` 返回 HTTP 401，并在 `WWW-Authenticate` 中指向受保护资源元数据。

## CORS

远程 `/mcp` 发送 `Access-Control-Allow-Origin: *`，允许 `GET, POST, DELETE, OPTIONS`。允许的请求头包括 `Authorization`、`Content-Type`、`Accept`、`MCP-Protocol-Version`、`Mcp-Session-Id`、`Last-Event-ID`。暴露的响应头是 `WWW-Authenticate` 和 `Mcp-Session-Id`。`connect=local` 不会给 `/mcp` 打开 CORS，避免任意网页读取本机回环 MCP 响应。

远程模式下，OAuth 元数据、`/register`、`/authorize`、`/token` 也会带 CORS 头。

## 请求日志

远程 HTTP 会把每个请求记一行，写入 `~/.gemfingers/requests.log`（权限 `0600`，满 5 MiB 轮转到 `requests.log.1`）。令牌、密码和授权码会被抹掉。每行最多 500 字节；未登录的请求在前 200 行之后每 10 秒最多记一行。服务器的终端会显示同样的行，但 `nohup.out` 这类文件里不会有。用 `GEMFINGERS_REQUEST_LOG=0` 关闭（也接受 `false`、`off`、`no`）。本机模式不会套这层请求日志。

## HTTP 路由

| 路径 | 作用 |
|---|---|
| `/mcp`、`/mcp/` | Streamable MCP |
| `/healthz` | 健康检查 JSON |
| `/web`、`/web/` | 审计页（主人密码） |
| `/web/login` | 审计页登录 |
| `/web/approve`、`/web/deny` | 破坏性命令批准或拒绝 |
| `/web/kill` | 停止后台命令 |
| `/web/pair`、`/web/pair-approve`、`/web/pair-deny` | 开放配对，批准或拒绝一个请求（远程接法） |
| `/icon.png`、`/icon.svg`、`/favicon.png`、`/favicon.ico` | 图标 |
| `/` | 部分 MCP 客户端会探测的远程根路径 |

另见：[接法](./connect.zh.md) · [工具](./tools.zh.md) · [命令行参考](./reference.zh.md)
