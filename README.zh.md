# souffleur

[English](README.md) | 中文

给 Claude Code 换一具你自己写的系统提示词。

它替换系统提示词里的"主体部分"——开头那些讲你是谁、在做什么、怎么做事、用什么语气的段落——
换成你文件里的文字。终端、VS Code、macOS 桌面端，以及你通过 SSH 连的 Linux 机器上都生效。
工具列表、安全条款、项目说明这些其余内容保持 Claude Code 原样。

Go 写的，不引第三方模块，一个二进制，随插件一起分发。

## 环境要求

* macOS 或 Linux，`arm64` / `amd64`。**不支持 Windows**：插件的 hook 是 POSIX shell 脚本，
  Go 侧用到 `flock`、`exec`、`dup2`。
* Claude Code 2.1.332 及以上（它用的 mod 接口）。桌面端安装建议 2.1.345 以上，
  否则 `/souffleur` 命令无法自行清理状态文件。
* 自己编译需要 Go 1.27.5，版本必须完全一致（见 `scripts/go-version`）。

## 安装

```
/plugin marketplace add swapxss/souffleur
/plugin install souffleur@souffleur
```

然后写你的提示词：

```sh
mkdir -p ~/.claude/souffleur
$EDITOR ~/.claude/souffleur/prompt.md
```

开一个新会话即可。`prompt.md` 不存在、为空白或读不出来时，什么都不会被替换，
Claude Code 与原来完全一致——不存在"换了一半"的状态。

## 配置目录里每个文件做什么

配置目录默认 `~/.claude/souffleur`；设置 `SOUFFLEUR_DIR` 且其为绝对路径（开头的 `~/` 按
`$HOME` 展开）时用它。**相对路径会被忽略**，因为 hook 是在你的项目目录里跑的，
认相对路径会把状态撒进各个仓库。

| 文件 | 作用 |
| --- | --- |
| `prompt.md` | 你的文本替换组装出来的主体段落。终端、VS Code、无头会话主要看它。 |
| `append.md` | 替换桌面端追加的那段提示（`appendSystemPrompt` / `append_system_prompt` 控制消息）。原文里两段与 fork 相关的文字会原样保留在后面。 |
| `subagent-append.md` | 追加到子代理提示词里的文字（`appendSubagentSystemPrompt`）。 |
| `drop-sections` | 每行一个引擎段落 id，`#` 起注释，这些段从组装结果里删掉。 |
| `drop-servers` | 每行一个 MCP 服务器名，`#` 起注释，shim 转发时把它们从服务器列表里去掉。 |
| `websearch.md` | 加在每次 WebSearch 查询前面，后跟一个空行。 |
| `off` | 存在时，mod 和 shim 都不做事。 |
| `consent` | 存在时，SessionStart hook 才允许把 shim 装进桌面端的 CLI。 |
| `uninstall` | 存在时，hook 把桌面端 CLI 还原，装回去之后再删掉这个文件。 |
| `schema` | 配置结构版本号，空或不存在按 1 处理；本版本只认 1。 |

`prompt.md` 收任何文本（Markdown 也行），上限 4 MiB。读取永远不会阻塞：FIFO、设备文件、
目录、超大文件一律当作"没有"。

## 开关

会话里：

```
/souffleur status
/souffleur off
/souffleur on
/souffleur desktop on
/souffleur desktop off
```

`off` / `on` 就是创建和删除 `off` 文件；`desktop on` 记录同意并清掉安装的退避状态，
`desktop off` 让下次会话启动时卸载。这些开关本质都是文件，所以
`touch ~/.claude/souffleur/off` 效果一样。

## 桌面端

桌面端不吃"组装好的提示词"：它在 CLI 启动之后，用自己的控制消息把提示词追加进去。
所以 souffleur 在桌面端 CLI 的位置放了一个 shim。shim 启动前看清要启动的是哪个 CLI，
只有在真正交互的会话里才介入，边转发边改写控制消息。

* shim 由插件的 SessionStart hook 安装，前提是 `consent` 存在。hook 预算 25 秒
  （Claude Code 在 30 秒时杀掉它），装不完就回滚。
* 原 CLI 保留成旁边的 `claude.real`；macOS 上在动任何东西之前，整个 `claude.app`
  会先做逐字节备份。
* 安装记录写在目标旁边的 `.souffleur.json`，旁边的锁文件保证两个会话不会同时安装。
* 升级不降级；版本号相同但 commit 不同的构建不会自动替换。同一步骤连续失败会退避；
  七天内已经装过两次，第三次会被拒绝，直到清掉退避状态或重新记录同意。

管理器命令（同一个二进制）：

```
souffleur install [path]     装进所有找到的 CLI，或只装 path
souffleur uninstall [path]   还原所有已安装的 CLI，或只还原 path
souffleur status             装在哪、最近几次会话的报告
souffleur doctor             签名、哈希、残留暂存文件、锁；有问题退出码 1
souffleur version
```

SSH 连的 Linux 主机要手动装：把对应平台的二进制拷过去，再跑 `souffleur install`
（CLI 在 `~/.claude/remote/ccd-cli/<name>`，这一路是直接改名，不涉及重新签名）。

## 它不做什么

* 除了桌面端实际启动的那个 CLI 文件（且先做经过校验的备份），不动 Claude Code 本身；
  `uninstall` 把备份放回去。
* 不往外发任何东西。二进制里没有网络代码，插件也不声明任何网络主机。
* 不替你决定提示词内容。`prompt.md` 缺失、空白或读不出来时，什么都不改；
  只有桌面端的追加块是"空白即删除"。
* 不会让你丢掉原提示词：每次替换都把原文留在 `originals/latest.md`，
  最近 50 份不同内容另存为 `<sha12>.md`。

## 仓库结构

| 路径 | 内容 |
| --- | --- |
| `cmd/souffleur` | `main`：按名字和环境变量决定当前是 filter、shim 还是管理器 |
| `internal/shim` | shim、stdin 过滤器、stream-json 改写 |
| `internal/hook` | SessionStart hook：找 CLI、决策、安装、写报告 |
| `internal/install` | macOS 与 SSH 两种布局下的安装、升级、卸载 |
| `internal/config`、`internal/marker` | 配置目录与 marker 环境变量 |
| `plugin` | 插件实际分发的东西：`hooks.json`、`register.ts`、`launch.sh`、`dist/` |
| `scripts` | 构建、打包、发布及其测试 |
| `docs` | 设计、运行机制、覆盖面、排错、验证 |

`docs/design.md` 是代码注释里"契约"指向的那份。`docs/how-it-works.md` 跟一遍会话从启动到
提示词成形。`docs/prompts/` 存的是 Claude Code 自带提示词的抓取副本，留作 mod 替换段落 id 的
参照。

## 从源码构建

```sh
sh scripts/build.sh      # 四个平台的二进制进 plugin/dist，另写构建串
sh scripts/package.sh    # build/souffleur-<version>.zip 及其 sha256
```

`scripts/build.sh` 在 Go 版本与 `scripts/go-version` 不一致时拒绝出发布件；
编译用 `-trimpath -buildvcs=false -buildid=`，并把
`<version>+<最近一次改动 Go 代码的 commit 前 7 位>` 写进二进制，同一份源码出同样的字节。
`scripts/release.sh <version>` 在干净的 worktree 里打包并把 zip 的 sha256 写进
`.claude-plugin/marketplace.json`；发布 workflow 从 tag 重新构建，哈希对不上就不发布。

`sh scripts/test-launch.sh`、`sh scripts/test-manifest.sh`（需要 `jq`）、
`sh scripts/test-release.sh` 测 shell 侧；`go test -race ./...` 测 Go 侧。

## 许可

MIT，见 `LICENSE`。
