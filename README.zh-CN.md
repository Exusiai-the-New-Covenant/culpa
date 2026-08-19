# culpa

[English](README.md) · **简体中文**

**这个测试挂了，是我相对某个 Git 基线的改动搞的吗？**

```
culpa -- go test ./internal/api
```

默认基线是 `HEAD`，所以日常问题仍然是「是不是未提交改动造成的」。改动提交以后，可以
用 `--base HEAD^` 把当前版本与父提交比较。

一条命令，一个确定性判定，编码在退出码里。没有 MCP server，没有 LLM，没有配置
文件，没有依赖。你的工作区全程不会被改动。

> *culpa*，罗马法术语：无意造成的过错——与之相对的是 *dolus*，蓄意为之。你不是
> 故意弄坏那个测试的，这正是 culpa。这个工具告诉你这次是不是你的。

## 安装

```sh
go install github.com/KazdelPotatoLover/culpa@latest
```

或者从源码构建：

```sh
go build -o culpa .
```

需要 Go 1.21+。无第三方依赖。

## Agent 使用方法

测试挂了时，先跑 culpa 再尝试修复：

```sh
culpa -- <你的测试命令>
```

然后根据退出码分支处理：

```sh
culpa -- go test ./...
case $? in
  0) # not_reproduced — 失败消失了，什么都不用做
     ;;
  1) # caused_by_change — 是你的改动搞坏的，读 diff 然后修
     ;;
  2) # pre_existing — 你改动之前就挂了，直接往下走
     ;;
  3) # flaky — 结果不确定，不要据此行动
     ;;
  4) # inconclusive — 看 stderr 里的提示（通常是缺少 --link）
     ;;
esac
```

需要结构化输出时加 `--json`：

```sh
culpa --json -- go test ./...
```

verdict、新增失败、改动文件和 baseline SHA 都在 stdout；每次运行的进度在
stderr，所以 `--json` 管到哪里 JSON 都是干净的。

**对 agent 的意义。** 没有 culpa 时，测试挂了唯一的办法是重读改动文件然后猜。
每当失败本来就存在、或者 HEAD 也挂但原因不同，这个猜测就是错的——错误的猜测会
产生编辑循环，白白消耗 token 和时间。culpa 把归因变成一个机械事实而不是推理问题：
多跑一条命令，就能彻底避免这个循环。

把命令指向单个失败的测试可以让每次跑得更快：

```sh
culpa -- go test -run TestFoo ./pkg
```

`--runs 1` 只适合快速初筛，因为它会关闭 flaky 检测。

### 让 agent 自动使用 culpa

Agent 启动时会读取项目级别的指令文件。把 culpa 规则加进去，就不用每次会话单独
提醒了。

**Claude Code** — 加到仓库根目录的 `CLAUDE.md`（或 `~/.claude/CLAUDE.md` 全局生效）：

```markdown
## 测试失败处理

尝试修复失败的测试之前，始终先运行 culpa 判断失败是否由你的改动造成：

    culpa -- <测试命令>

| 退出码 | 判定               | 行动                                   |
|--------|--------------------|----------------------------------------|
| 0      | not_reproduced     | 无需处理                               |
| 1      | caused_by_change   | 读 diff，修复失败                      |
| 2      | pre_existing       | 不要尝试修复；继续下一个任务           |
| 3      | flaky              | 不要行动；记录后跳过                   |
| 4      | inconclusive       | 查看 stderr 的提示，再决定             |

需要结构化输出时用 `--json`。优先指向具体失败测试；只有明确接受关闭 flaky 检测时
才使用 `--runs 1`。
```

**Codex** — 加到仓库根目录的 `AGENTS.md`（或 `~/.codex/AGENTS.md` 全局生效）：

```markdown
## 测试失败处理

尝试修复失败的测试之前，始终先运行 culpa 判断失败是否由你的改动造成：

    culpa -- <测试命令>

| 退出码 | 判定               | 行动                                   |
|--------|--------------------|----------------------------------------|
| 0      | not_reproduced     | 无需处理                               |
| 1      | caused_by_change   | 读 diff，修复失败                      |
| 2      | pre_existing       | 不要尝试修复；继续下一个任务           |
| 3      | flaky              | 不要行动；记录后跳过                   |
| 4      | inconclusive       | 查看 stderr 的提示，再决定             |

需要结构化输出时用 `--json`。优先指向具体失败测试；只有明确接受关闭 flaky 检测时
才使用 `--runs 1`。
```

规则内容完全一样，只有文件名不同。



Agent 改完代码跑测试，挂了一个。它分不清三种情况：

- 这个测试在它动手之前就是挂的
- 这个测试本来就 flaky
- 它真的改坏了东西

于是它把改过的文件重读一遍，然后猜。猜错了就再改再跑。这个循环是 agent 编码里
最烧 token 的事情之一，而它完全可以避免——答案是关于这个仓库的一个机械事实，
不需要推理。

## 为什么不是 `git stash && go test`

因为那只能告诉你 HEAD 是不是**也**非零退出，不能告诉你它挂的是不是**同一件事**。

最常踩的一种：agent 新写了个文件还没提交，于是 HEAD 根本编译不过。
`git stash && go test` 看见 HEAD 也非零退出，就判「本来就挂」——把 agent 支去找
一个它没写过的 bug。下面是这个仓库的测试项目里的真实记录：

```
=== what a naive 'git stash && go test' concludes ===
  working tree : exit 1
  HEAD         : exit 1  -> both non-zero, so: PRE-EXISTING (wrong)

=== what culpa concludes ===
culpa: go test ./...
  current#1    FAIL     exit=1    115ms  TestAdd
  current#2    FAIL     exit=1    114ms  TestAdd
  current#3    FAIL     exit=1    115ms  TestAdd
  baseline#1   FAIL     exit=1     84ms  output digest e389cb89

CAUSED BY YOUR CHANGE

  TestAdd fails in your working tree and not at HEAD (1335c21).
  1 uncommitted file(s): calc/calc.go
  culpa does not narrow further than the change as a whole.
  HEAD also fails, but differently (output digest e389cb89), so it does not explain this failure.
```

匹配**挂的是哪一个失败**，而不是**有东西挂了**，是这东西值得写成一个程序、而不是
三行 shell 的全部理由。

## 安装

```sh
go install github.com/KazdelPotatoLover/culpa@latest
```

或者从源码构建：

```sh
go build -o culpa .
```

需要 Go 1.21+。无第三方依赖。

## 判定

| 退出码 | 判定               | 含义                                   |
| ------ | ------------------ | -------------------------------------- |
| 0      | `not_reproduced`   | 命令是过的，没什么可归因               |
| 1      | `caused_by_change` | 现在挂，且基线不以同样的方式挂         |
| 2      | `pre_existing`     | 基线以同样的方式挂，不是你的改动        |
| 3      | `flaky`            | 同一棵树多次运行结果不一致             |
| 4      | `inconclusive`     | 这个问题问不出来，看 hint              |

这个集合是封闭的——每条路径都恰好落在其中一个上。`inconclusive` 一定带失败阶段
和原因，能给出建议时也带建议。识别出的环境阻塞只会细化 `inconclusive`，不会新增
判定或退出码。

```sh
culpa -- pytest tests/ || case $? in
  1) echo "是我的，继续盯着 diff 看" ;;
  2) echo "不是我的，往下走" ;;
  3) echo "flaky，这个信号不可信" ;;
esac
```

## 它怎么工作

1. 在你的工作区跑一次命令。过了 → `not_reproduced`。
2. 再跑两次。结果或失败集合变了 → `flaky`，到此为止；对一个不稳定的失败做归因
   就是瞎猜。
3. 把选定基线检出到一个**临时 git worktree**，并在与当前目录相同的仓库相对目录中运行。
4. 比较两边各自产生了**哪一个**失败，然后回答。

第 3 步是你的工作区安全的原因：全程不 stash、不原地检出、不原地回滚。baseline
在它自己的目录里跑，跑完删掉。

### 失败签名

culpa 识别的是「哪一个失败」，不是数退出码。它认得 `go test`、`pytest`、
`jest`/`vitest`、`cargo test` 的输出，从中提取失败测试名的集合。认不出来的就退回
到对归一化后的输出末尾取摘要——指针、UUID、耗时、临时路径、home 目录、goroutine
编号、行列位置和时间戳会先被抹掉，所以同一个失败每次都 hash 成同一个值。

两个不同种类的签名永远不匹配：编译错误和断言失败不是同一件事，不管它们的退出码
看起来多像。

比较用的是**子集**，不是相等。如果你的树挂 `{TestA}` 而基线挂
`{TestA, TestB}`，你问的那个失败本来就存在，所以答案是 `pre_existing`。要求相等
的话会报出一个新失败，把你支去找一个你没写过的 bug。

用 `--signature-regex` 可以完全接管框架识别。每个匹配贡献它的第一个捕获组，没有
捕获组就用整个匹配。

### 多出来的运行次数花在哪

工作区跑 `--runs` 次（默认 3），用来证明这个失败是确定性的。baseline **过了就
只跑一次**，只有**挂了**才重复跑。

这个不对称是刻意的。代价大的那种错是：明明是你的，却告诉你「不是你的」——因为
你会就此停止查找。而这种错只可能由一个 flaky 的 baseline 造成，所以多出来的预算
全花在那里，别处一分不给。

## 比较已经提交的改动

`--base` 接受任意 commit、branch 或 tag。改动文件列表会包含相对该版本的已提交、
已暂存、未暂存和未跟踪文件：

```sh
culpa --base HEAD^ -- pnpm --dir ui test -- path/to/test.tsx
culpa --base main -- go test ./...
```

测试开始前会先把 revision 解析成确定的 commit，因此诊断过程中分支移动不会改变基线。

## 被 gitignore 掉的依赖

新检出的 baseline 里没有 `node_modules`，没有 `.venv`，没有 `target/`。culpa 会把一个
很短的默认白名单 symlink 进 baseline 检出。它会同时检查仓库根目录和当前子项目目录，
因此从 `ui/` 运行时会自动找到 `ui/node_modules`：

```sh
culpa --cwd ui -- pnpm test -- path/to/test.tsx
```

```
node_modules  .venv  venv  vendor  target  .next  .turbo
.env  .env.local  .env.test
```

刻意不在里面的：`__pycache__` 和 `.pytest_cache`（两个检出共享它们会因为字节码
过期而挂），以及 `dist`/`build`（通常本来就被 git 跟踪；就算没有，那也是产物，
没有哪个测试该依赖它）。Go 一条都不需要——它的 module 和 build 缓存在 `$HOME`
底下，本来就是共享的。

用 `--link`（可重复）加更多，或者用 `--no-default-links` 把默认的全去掉：

```sh
culpa --link .cache --link fixtures/big -- npm test
```

已经被 git 跟踪的会跳过——真实检出优先。绝对路径、以及逃出仓库的路径会被拒绝。

如果 baseline 挂在一个形如「找不到模块」的错误上，而你的工作区并没有产生这个
错误，culpa 会报 `inconclusive` 并指向 `--link`，而不是赖到你的改动头上。

链接的依赖仍然来自当前工作树，不能让 baseline 变成完全隔离的历史环境。如果共享依赖
目录的同时修改了 package manifest 或 lockfile，culpa 会输出警告，因为现有依赖可能
并不代表所选基线。

## 环境诊断

工作区第一次失败后，culpa 会先检查系统临时目录和 Git 公共元数据目录是否可写，再
花时间做重复运行。它还会保守识别几类外部问题：命令启动失败、超时、权限或沙箱
限制、端口绑定、地址占用、依赖缺失、外部服务不可用和资源耗尽。

出现环境标记并不会自动替改动免责。如果问题只出现在修改后的工作区而 HEAD 能通过，
判定仍是 `caused_by_change`。只有同一阻塞同时影响两棵树、阻止 baseline 运行，或者
让重复运行产生不同结果时，才返回 `inconclusive`。

**关于安全：**这些 symlink 指向的是你树里真实的目录，所以清理时会先显式地把它们
unlink 掉，再让 git 删除 worktree——`os.Remove` 作用在一个 symlink 上只会删掉那个
链接，绝不碰它指向的东西。有一个测试（`TestCloseNeverFollowsSymlinks`）会在
`node_modules` 底下写一个真文件，跑完整的创建/链接/清理流程，然后断言这个文件
还在、内容没变。

## JSON

```sh
culpa --json -- go test ./...
```

```json
{
  "verdict": "caused_by_change",
  "command": ["go", "test", "./..."],
  "signature": {
    "kind": "test_names",
    "value": ["TestAdd"],
    "framework": "go test"
  },
  "new_failures": ["TestAdd"],
  "runs": [
    {
      "tree": "current", "attempt": 1, "outcome": "fail",
      "exit_code": 1, "ms": 130,
      "stdout_log": "current-1.stdout.log",
      "stderr_log": "current-1.stderr.log"
    },
    {
      "tree": "current", "attempt": 2, "outcome": "fail", "exit_code": 1, "ms": 132,
      "stdout_log": "current-2.stdout.log", "stderr_log": "current-2.stderr.log"
    },
    {
      "tree": "current", "attempt": 3, "outcome": "fail", "exit_code": 1, "ms": 127,
      "stdout_log": "current-3.stdout.log", "stderr_log": "current-3.stderr.log"
    },
    {
      "tree": "baseline", "attempt": 1, "outcome": "fail", "exit_code": 1, "ms": 76,
      "stdout_log": "baseline-1.stdout.log", "stderr_log": "baseline-1.stderr.log",
      "signature": {"kind": "output_hash", "value": ["e389cb89…"]}
    }
  ],
  "baseline_ref": "HEAD",
  "baseline_sha": "1335c21d2a5b42b49167e025ecf04d9e98a2e88d",
  "changed_files": ["calc/calc.go"],
  "log_dir": "/tmp/culpa-logs-123456789",
  "notes": ["The baseline also fails, but differently (output digest e389cb89), so it does not explain this failure."]
}
```

字段说明：

- `signature.kind` 是 `test_names`、`regex` 或 `output_hash`。是 `output_hash`
  时，`value` 是单个十六进制摘要。
- `baseline_ref` 和 `baseline_sha` 标识解析后的比较点。
- `new_failures`——现在有、基线上没有的失败。`also_failing_at_head`——不该由你
  的改动负责的那些。
- `runs` 里的某次运行，**只有在签名和顶层不同时**才会带 `signature`。一次失败的
  运行没带，就说明它和顶层那个失败一致。这让一次挂五十个测试的套件也不会把报告
  撑爆。
- 每次运行都包含运行序号和退出码；`stdout_log`、`stderr_log` 是相对于 `log_dir`
  的文件名。
- `stage`、`reason` 和 `hint` 只在 `inconclusive` 时出现。识别到环境阻塞时还会有
  `environment`，包含 `kind`、`tree`、`attempt` 和 `marker`。
- 报告走 stdout，每次运行的进度走 stderr，所以 `--json` 管到哪儿都是干净的。
  `--quiet` 可以把进度整个关掉。

除了 `not_reproduced`，culpa 默认会把每次运行的完整 stdout/stderr 保存在私有临时
目录并输出路径；通过时会删除日志。用 `--log-dir` 指定父目录，或用
`--no-keep-logs` 关闭保留。测试输出可能含有敏感信息；日志文件权限为 `0600`，目录
权限为 `0700`，保留后不会自动删除。建议把目录放在工作树外，避免测试命令观察到
它自己的日志文件。

## 参数

```
--runs N              工作区的运行次数，用来证明确定性（默认 3）
--base REV            baseline 使用的 Git revision（默认 HEAD）
--cwd DIR             两棵树共同使用的工作目录
--timeout D           单次运行的最长时间（默认 10m）
--json                把报告以 JSON 输出到 stdout
--quiet               不在 stderr 上打每次运行的进度
--log-dir DIR         保留 stdout/stderr 日志的父目录
--no-keep-logs        不保留非通过判定的日志
--signature-regex RE  用这个正则来识别失败，取代框架自动识别
--link PATH           要 symlink 进 baseline 检出的 gitignored 路径（可重复）
--no-default-links    不链接内置的默认白名单
--version
```

## 已知取舍

- **要跑 2–4 次测试。** 慢套件上体感明显。`--runs 1` 用 flake 检测换速度；也可以
  把命令指向那一个失败的测试（`culpa -- go test -run TestFoo ./pkg`）而不是整个
  套件。
- **只支持 git。** 没有 hg，没有 svn，没有非版本化的目录。
- **依赖了默认白名单之外的 gitignored 目录的项目需要 `--link`，**否则 baseline
  跑不起来，你会拿到 `inconclusive`。
- **链接依赖是共享的，不是历史快照。**依赖元数据有改动时，已安装目录可能代表当前
  源码而不是 baseline；culpa 会警告，但不会自动重建旧版本依赖。
- **它回答的是归属，不是定位。** `caused_by_change` 的意思是「在你相对 baseline
  的改动里的某处」。它不会收敛到某个文件、某个 hunk 或某一行。
- **环境识别刻意保持保守。** culpa 不会主动探测任意 Docker、Redis 或数据库服务，
  只根据准备阶段错误和命令输出来分类已知阻塞。
- **保留日志可能包含敏感输出并占用磁盘。** 默认权限是私有的，但需要你自行删除。
- **不自洽的套件**——写共享数据库、绑定固定端口、依赖 cwd 的——在 baseline 检出
  里可能表现不同。两边使用相同的仓库相对 cwd，但绝对检出路径仍然不同。
- **Linux 和 macOS。** 它在 Windows 上能编译，CI 也只证明了这一点；测试套件没在
  那里跑过，而且 `os.Symlink` 需要提权或开发者模式，所以 `--link` 不可靠。在有人
  反馈之前，把 Windows 当作不支持。

## 不做的事（以及为什么）

**hunk 级 delta debugging。** 把未提交的 diff 二分到导致失败的那个具体 hunk，是
这个想法里最有意思的版本。它同时也需要 hunk 解析、对任意子集做 `git apply`、
三值 ddmin，以及一个预算控制器——而且每一步要花掉一次完整的测试运行，恰恰在它
最能帮上忙的慢套件上最不实用。

在有证据表明需要它之前，先不做。要看的是两件事：拿到 `caused_by_change` 的 agent
是不是还要好几轮才能找到真正那一行，以及 `inconclusive` 在实际使用中出现得有多
频繁。如果 `inconclusive` 很常见，该修的是 symlink 启发式，而不是加功能。

## 开发

```sh
go test ./...
```

基于 fixture 的集成测试会建一次性的 git 仓库，它们的「测试套件」就是一个 shell
脚本，所以每个场景都能被精确地触发，而且是毫秒级的。每个场景结束时都会断言
`git status --porcelain` 与运行前逐字节一致，且没有留下 worktree。

## 许可证

MIT——见 [LICENSE](LICENSE)。
