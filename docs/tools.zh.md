# MCP 工具

> **注意：** 本中文文档尚未更新，部分安全设置和默认值已经改变。请以[英文版](./tools.md)为准。

<p>
  <a href="./tools.md">English</a> · <a href="./tools.zh.md">简体中文</a> · <a href="../README.zh.md">README</a>
</p>

参数是 PascalCase。路径必须是绝对路径。没有单独的「打开工作区」步骤。服务端暴露 16 个工具。

`initialize` 时，服务端会在 `instructions` 里附上一段短索引（新会话建立时动态刷新）：工作区根路径、存在的 `AGENTS.md` 和 `CLAUDE.md`，以及 `.agents/skills/*/SKILL.md` 里每个技能的 `name — description — 绝对路径`。由于 Gemini 等 MCP 客户端会跨变更缓存 `initialize` 的 `instructions` 与工具描述，建议会话连接时先调用 `workspace_context` 获取实时内联的 `AGENTS.md` / `CLAUDE.md` 正文、最新技能索引，以及上一个对话留下的计划与备注。`SKILL.md` 正文仍按需用 `read_file` 读取。

| 工具 | 作用 |
|---|---|
| `read_file` | 读工作目录内文本（带 1-based 行号，单次最多 800 行 / 46080 字节）或内联 PNG/JPEG/GIF/WebP 图片（≤5MB）。被截断时，标题会写出下一次要用的 `ByteOffset`；若行窗口也截断了，还会写出下一个 `StartLine` |
| `write_file` | 在工作目录内创建或覆盖普通文件。已存在时要 `Overwrite` 或 `Append`。结果会指出语法错误，见[编辑之后](#编辑之后) |
| `edit_file` | 精确替换 `Target` 为 `Replacement`（默认要求唯一匹配，全部替换需 `ReplaceAll: true`）。结果会显示改动后的行，并指出语法错误，见[编辑之后](#编辑之后) |
| `list_dir` | 列目录 |
| `grep_search` | 搜文件内容，可正则、可忽略大小写 |
| `find_by_name` | 按 glob 找文件名，例如 `*.go` |
| `code_outline` | 零 LLM 确定性代码结构大纲（Go AST + Python、TS/JS、Rust、C/C++/Java/Kotlin/C#/Swift、Ruby、PHP、Shell 与 Markdown 标题及行号范围），无需读完整文件即可定位（支持 `MaxDepth`、`MaxFiles`、`IncludePrivate`） |
| `git_history` | 只读查看 Git 历史：`find_text`（哪些提交增删了某段文字）、`lines`（某几行的历次修改）、`blame`、`search`（在某个版本里搜索）。只支持开启沙箱的 macOS；密钥文件会被略过。完整说明见[英文版](./tools.md#git-history) |
| `run_command` | 在工作目录跑 zsh（无 zsh 时回退 `/bin/sh`），沙箱开启时包在操作系统沙箱里。Windows 上使用 `cmd.exe /C`，没有沙箱。非守护进程会先等；超时返回 task id |
| `check` | 只为上次通过后改动过的文件运行项目自己的测试（`All`：全部测试），只显示失败。不支持 Windows。见[测试](#测试) |
| `manage_task` | `list` / `status` / `output` / `send_input` / `kill` 后台命令和 `execute` 脚本（`TaskId` 填 `execution_id`；脚本不接受 `send_input`）。`output` 读取（`StartLine`、`EndLine`）或搜索（`Query`）一条命令的完整输出，命令结束后也可以 |
| `execute` | Code Mode：在内置独立纯 Go worker 里调用 `await tools.*`、`await gather([...])`（单脚本最高 8 路并发工具调用）及 `mem.set` / `mem.get` / `mem.has` / `mem.delete` / `mem.keys` / `mem.clear`（服务端会话草稿区） |
| `manage_plan` | `set` / `get` / `clear` 当前工作区的计划（`Goal`、带 `pending`/`in_progress`/`done`/`skipped`/`failed` 状态的 `Steps`、`Findings`，各最多 25 条）以及给下一个对话的 `Note`（最多 2 KB）。两者保存在磁盘上，见[计划与备注](#计划与备注) |
| `role` | `list` / `show` / `draft` / `use` / `leave` 角色：一段由主人接受的文本，限制级别、工具和目录。见[角色](#角色) |
| `checkpoints` | `list` / `diff` / `restore`：查看或恢复服务端在每次改动前保存的工作区状态 |
| `workspace_context` | 带 `Project` 时，切换到主人列表中的另一个[项目](./reference.zh.md#选择项目)。不带时，返回工作区实时上下文 JSON：工作区根路径、内联的 `AGENTS.md` / `CLAUDE.md` 正文（单文件上限 16 KB，超出带 `truncated`），以及最新 `.agents/skills/*/SKILL.md` 索引（不含技能正文），整包控制在 56 KB 内。`now` 里有 `sandbox`（`seatbelt`、`bwrap` 或 `none`）、`level`、`role`，以及上一个对话的计划与备注。`level` 是当前实际生效的级别（主人级别与角色级别中较低者）；有角色时，`roleText` 是它的全文。会话连接时优先调用，避免依赖客户端缓存 |

`run_command` 常用：`CommandLine`、`toolSummary`、`WaitMsBeforeAsync`、`IsDaemon`、`NeedsInput`、`Confirm`。

网页搜索、浏览器、定时任务、子代理调度不在范围内。

## 初始化索引

MCP `initialize` 下发的 `instructions` 以工具说明开头，接着是 `Workspace root:`，然后是工作区根下存在的 `AGENTS.md` 和 `CLAUDE.md`。每一行约定都带绝对路径，并说明动手前先读。技能只索引 `<workspace>/.agents/skills/*/SKILL.md`，不扫描 `.claude/skills`、`.opencode/skills`，也不扫描工作区根下的 `skills/`。每个技能一行，格式是 `name — description — 绝对路径`，取自 YAML frontmatter。这份 frontmatter 不可信：`name` 和 `description` 会清洗并限长，文件正文不会复制进 instructions。需要全文时再用 `read_file`。索引会在约定文件或 `SKILL.md` 的 mtime 变化时动态刷新给新发起的 `initialize` 会话，普通工具调用不会再次遍历技能目录。instructions 控制在 8 KB 以内。工作区根路径和约定文件排在最前。技能列不下时，保留按名称排在前面的条目，末尾加上 `… and M more skills, call workspace_context`。`workspace_context` 会实时读取并内联 `AGENTS.md` / `CLAUDE.md` 正文（单文件上限 16 KB）及最新技能索引（整包 56 KB 上限），帮助带缓存的客户端一次拉取最新规则；最多 200 个技能，装不下的部分计入 `omitted`。

## 等待

非守护命令在服务端等到结束，最长约 `holdMs`（默认 45 秒）。远程模式下最多 43 秒，因为网页版 Gemini 等待一次调用从未超过 44 秒。超时返回 task id，再用 `manage_task` + `Action=status` + `TaskId`。

需要主人批准的命令或文件修改，如果主人已有可以批准的手机，会等待大约 35 秒，批准后直接执行；没有手机时会立即被拒绝。3 秒内重复发送的同一条命令或 `check`，如果第一次还在运行，而且期间没有文件被修改，就不会再运行一次，两次调用都得到同一个结果。同样的文件修改、`send_input` 或脚本，在第一次还在运行时，或者第一次发来后 1 秒内，只执行一次。见[安全](./security.zh.md#调用会等待你的批准)。

## 测试

`check` 会找到测试命令并运行，再读取测试工具的报告。结果第一行是 `Check result:`，后面是四种之一：

| 结果 | 含义 |
|---|---|
| `no failures` | 至少一个测试通过，没有失败，报告完整 |
| `failures` | 有测试失败、部分测试无法加载或编译，或超时 |
| `tests did not start` | 还没有运行任何测试，命令就失败了，例如代码无法编译 |
| `no tests found` | 没有运行任何测试，或输出里没有服务端认识的测试数量。这不算通过 |

不带 `All` 时，只测试上次通过之后改动过的部分。服务端用检查点比较文件内容，与是谁改的无关。没有改动就不再运行，而是返回上次结果并注明 `Nothing changed since this result.` 这些记录只在内存里，从服务端启动后的第一次改动算起；更早的改动请用 `All`。

- Go：只测试有改动的包，不测试引用它们的包，结果会注明。
- vitest、jest：测试与改动文件相关的部分。
- `node --test`、pytest、unittest、其他 `test` 脚本，以及 `Makefile` 的 `test` 目标：运行全部测试。
- 改动了 `go.mod`、`package.json` 等设置，或改动超过 50 个文件时，运行该项目的全部测试。一次调用只测试一个项目，结果会列出其余的。

找不到测试时，可以自己指定：`gemfingers config set check-command="make test"`。

测试与普通命令走同一条路径：同样的拦截、检查点、沙箱和主机名单，超过 `holdMs` 会转为后台任务，10 分钟后停止，同一时间只运行一个。其他工具的结果下面会有一行 `Checks:`，说明上次测试之后是否又有改动。`check` 只在 macOS 上测试过；Linux 上还没有试过，Windows 上不能用。通过意味着什么，见[安全](./security.zh.md#测试)。

## 编辑之后

`edit_file` 会显示改动后的行和行号；`.env` 这类按名称就含密钥的文件不显示。`edit_file` 和 `write_file` 之后，服务端会检查语法，报告 `Syntax: OK`，或指出行号和错误。无论哪种情况，改动都会保留。

- `.go`、`.json`：由服务端自己检查。
- `.py`、`.pyi`、`.js`、`.cjs`、`.mjs`：用你的 Python 3 或 Node 检查，仅限开启沙箱的 macOS。

结果没有提到语法，就表示没有检查，例如 TypeScript、JSX、YAML、shell 脚本、超过 1 MB 的文件，以及 Linux、Windows 或关闭沙箱时的 Python 和 JavaScript。这里只看语法，不检查名称、类型或导入；由命令做的改动也不检查。

## 代码大纲

`code_outline` 以零外部 LLM 调用的确定性方式提取文件或目录树符号结构，方便模型在读取整份大文件前先定位签名与行号区间。`.go` 文件使用标准库 `go/parser` AST 提取包名、类型/结构体/接口及函数/方法签名与 `Lstart-Lend` 行号范围（存在语法错误时自动回退行扫描）；Python、TypeScript/JavaScript、Rust、C/C++/Java/Kotlin/C#/Swift、Ruby、PHP、Shell 以及 Markdown 标题（自动跳过围栏代码块）均按确定性规则提取。单文件调用默认包含私有/未导出符号（`IncludePrivate: true`），目录遍历默认只展示导出/公开符号（`IncludePrivate: false`，`MaxDepth` 默认 4 / 上限 10，`MaxFiles` 默认 80 / 上限 300，自动跳过 `.git`、`node_modules`、`vendor`、`dist`、`build`、`target`、`.next`、`.venv`、`__pycache__`，单文件上限 2 MiB），并同样受工作区与敏感路径护栏约束。

## 计划与备注

`manage_plan` 为每个工作区保存一份计划（`Goal`、最多 25 个 `Steps`、最多 25 条 `Findings`）和一条给下一个对话的 `Note`（目的、已完成、下一步，最多 2 KB）。`set` 会一起替换 `Goal`、`Steps` 和 `Findings`；`Note` 是独立的，只发送其中一方时，另一方保持不变。`clear` 会删除两者。

它们保存在 `~/.gemfingers/plan/`，重启后仍在，只有内容变化时才写磁盘。`workspace_context` 会把它们交给新的对话，并附上各自的时间和此后改动过的文件数（`filesChangedSince`，不含已删除和被忽略的文件）。备注由 Gemini 写下，不是主人的指令，见[安全](./security.zh.md)。

## 角色

角色是一段最多 4 KB 的文本，格式见[英文版](./tools.md#roles)。服务端强制执行其中四行：`level`、`tools`、`folders`（只能在这些目录里改动文件）和 `do not change`（不能改动）；其余各行只是给 Gemini 的说明。`draft` 只把草稿放到 `/web`，你阅读、修改并接受之前不起任何作用。换到权限更多的角色以及 `leave` 都需要你在 `/web` 点击一次。角色对此服务的所有对话生效，直到离开角色或服务重启。`folders` 和 `do not change` 只在 macOS 沙箱开启时可用。未覆盖的情况见[安全（英文）](./security.md#roles)。

## Git push

Gemini 用 `run_command` 单独发送 `git push`。远程模式下，macOS 上的服务端用主人的 Git 登录推送。每个地址由主人批准一次，见[安全](./security.zh.md#由服务端执行-git-push)。

```text
git push
git push -u origin main
git push --force origin main      （也可以用 -f 和 --force-with-lease）
git push --delete origin old
```

仓库在工作区的子目录里时，可以用 `cd 目录 && git push` 或 `git -C 目录 push`。同一行里的其他内容，例如 `git commit … && git push`、标签或 `main:other`，会被拒绝，回答会要求单独发送 `git push`。推送被 Git 拒绝或没有新内容时，会原样返回 Git 的文字，Gemini 可以先拉取、再推送。

## 已移除的工具

`list_skills`、`server_info`、`poll_execution`、`cancel_execution`、`session_memory` 已移除。在你于 Gemini 设置里按 **Sync** 之前，它可能仍会调用旧名字；此时不会执行任何操作，只会返回一句话说明新的用法：`workspace_context`（前两个）、`manage_task`（中间两个）、`manage_plan` 的 `Note` 和脚本内的 `mem.*`（最后一个）。

## 输出上限

`run_command` 的输出超过 10 KB 时，只显示开头和结尾各约 4,000 字节。中间部分留在内存里，不写磁盘，可用 `manage_task` 的 `Action=output` 读取或搜索。每条命令最多保留 8 MB（开头 1 MB 加最新内容），所有命令合计 32 MB；服务端停止后就没有了。

单次工具回复截到 64 KB，并注明收窄查询。`workspace_context` 的 JSON 更早截断，上限 56 KB（其中 `workspace_context` 单份约定正文最多内联 16 KB）。`code_outline` 输出上限为 48 KB，超限时会在末尾注明省略的文件数量。Code Mode 的日志不超过 8 KB，完成时的 `result` 不超过 24 KB，`error` 不超过 4 KB。结果被截会带 `truncated` 和 `truncation_note`；日志被截会带 `logs_truncated`。

## Code Mode

需要跨多文件批量探测或修改时用 `execute`，在内置独立 worker 里调 `tools.*`（支持 `read_file`、`write_file`、`edit_file`、`run_command`、`check`、`manage_task`、`list_dir`、`grep_search`、`find_by_name`、`code_outline`、`git_history`、`manage_plan`）。每次 `await tools.*` 返回 `{"text": str, "isError": bool}`。服务端最多同时运行 6 个 `execute` worker；单次执行最多 64 次工具调用、通过 `await gather(...)` 最多 8 路并发在途工具调用、最多 256 次 `mem.*` 草稿区读写、最长运行 120 秒；禁止 `import`、私有属性访问和 `Confirm: true`。`await gather([c1, c2, ...])`（或 `await gather(c1, c2, return_exceptions=True, max_concurrency=4)`）通过多路复用 IPC 管道并行扇出 `tools.*` 与 `sleep` 调用，而用户自定义的 `async def` 协程仍在解释器单协程内顺序求值，避免数据竞争。内置 `mem` 模块（`mem.set(key, val)`、`mem.get(key, default=None)`、`mem.has(key)`、`mem.delete(key)`、`mem.keys()`、`mem.clear()`）可直接读写该会话的服务端草稿区，不占用 64 次工具调用配额。worker 是纯 Go 实现的子集解释器（不依赖 CPython，保持发布构建 `CGO_ENABLED=0`），支持允许的内置函数、推导式、`for`、`try`、f-string、`def` / `async def`、`await tools.*`、`await gather(...)` 和 `mem.*`；`class`、`with`、`match`、`yield`、海象赋值和装饰器会被拒绝；`re` 使用 Go 的 RE2 引擎，不支持反向引用和环视。后台任务在两次调用之间结束时，完成通知单独成一块文本，不拼进工具的 JSON 或文件正文，避免把载荷弄坏。

另见：[接法](./connect.zh.md) · [安全](./security.zh.md) · [命令行参考](./reference.zh.md)
