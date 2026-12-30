# backup

Linux 服务器通用备份与恢复工具。仓库同时保留两套实现：

- **`golang/`（主实现，推荐）**：单二进制、零外部依赖的 Go 重构版。原生完成 tar/tar.gz/zip、SHA-256、并发锁、staging 增量镜像、本地异地同步、硬链接去重与 xattr 保留，并补齐 Shell 版难以稳定实现的能力（`--doctor`、`--json`、统一排除规则、信号/进程组清理、聚合配置校验等）。
- **`shell/`（原版，兼容保留）**：POSIX `sh` 脚本，可通过 `sh` / `dash` / BusyBox ash 运行；逻辑保持重构前不变，适合已有部署平滑沿用。详见 [`shell/README_SHELL.md`](shell/README_SHELL.md)。

两套实现生成的 `.tar.gz` / `.zip` 归档、`.sha256`、`.manifest` 与状态文件**互相兼容**：Go 版可读取/恢复/校验 Shell 版归档，Shell 版也可恢复 Go 版归档。

## 目录结构

```
.
├── golang/                       # Golang 重构版
│   ├── go.mod                    # module backup（仅标准库，go 1.20+）
│   ├── main.go                   # 入口与版本信息注入
│   ├── internal/backup/          # 核心实现（配置、归档、锁、钩子、恢复、校验、CLI）
│   ├── e2e/                      # 端到端测试（构建真实二进制后黑盒验证）
│   └── bin/                      # 本机构建产物（gitignore）
├── shell/                        # 原 Shell 版（脚本、配置模板、文档、测试）
│   ├── backup.sh
│   ├── .env.example / .env.simple
│   ├── tests/run_tests.sh
│   ├── docs/render_readme_html.py
│   ├── docs/review/
│   ├── README_SHELL.md
│   └── README_SHELL.html
├── .github/
│   ├── workflows/build.yml       # 手动触发的构建/打包工作流
│   └── scripts/                  # 工作流步骤记录与中文 Summary 渲染脚本
├── Makefile                      # 统一开发入口
├── README.md                     # 本文件（项目总览）
└── .gitignore
```

## Golang 版增强能力

相比 Shell 脚本，Go 重构版在保持命令行、配置变量、归档布局与流程语义一致的前提下，重点深化了以下方面：

| 方面 | Shell 版的限制 | Golang 版做法 |
| --- | --- | --- |
| 归档与校验和 | 依赖外部 `tar` / `zip` / `unzip` / `gzip` / `sha256sum`，版本与行为随发行版漂移 | 纯 Go 实现 tar、tar.gz、tar（无压缩）、zip 与 SHA-256；`COMPRESSOR=pigz/zstd`、GPG 仍调用外部命令 |
| 硬链接与扩展属性 | GNU tar 选项在非 GNU 环境失效；不同工具的 xattr 表达不一致 | tar 归档自动做硬链接去重；Linux 下以 PAX `SCHILY.xattr.*` 保留 xattr（`PRESERVE_XATTRS=1` 默认开启，ACL 以 xattr 形式保留） |
| 排除规则 | tar 模式、zip `-x` 转换、rsync 过滤三套规则语义不同，易出现“打包排除了但 staging 没排除” | 统一匹配器：支持 `**`、尾 `/` 仅匹配目录、前导 `/` 锚定源根、无 `/` 匹配任意层级组件；同时作用于归档、staging、快照与 Go 版 zip |
| staging 预同步 | 依赖 `rsync`，未安装时不可用 | Go 原生增量镜像（size+mtime 快速检查、元数据同步、删除多余项），不再依赖 `rsync` |
| 异地同步 | 全部依赖 `rsync` | 本地目录目标由 Go 原生复制；仅 `host:path` 远端目标需要 `rsync` |
| 可诊断性 | 缺少结构化输出与配置体检 | 新增 `--doctor`（配置/依赖/路径体检，`pass/warn/fail`）与 `--status --json` / `--doctor --json`；`--version` 输出构建信息 |
| 并发与信号 | 依赖 `trap` 与子进程清理，容易遗漏后代进程；配置问题逐个报错 | 信号取消上下文，子进程放入独立进程组并按 `TERM → KILL` 清理；先聚合校验全部配置再报错 |
| 恢复回滚 | 失败路径靠 shell 函数与 trap 协作，分支多且难覆盖 | 状态机式的 partial/full 恢复回滚、旧数据保护与遗留快照检测，e2e 测试覆盖中断和部分失败场景 |

## 快速开始（Golang 版）

要求：`go 1.20` 及以上（运行时零依赖；仅 `pigz` / `zstd` / `gpg` / 远端 `rsync` 按需调用外部命令）。

```sh
make build          # 自动探测本机 OS/架构，产物为 golang/bin/backup-<os>-<arch>
```

部署时把二进制与 `.env` 放在同一目录（`.env` 相对**可执行文件所在目录**解析；也支持系统环境变量，优先级：系统环境变量 > `.env` > 内置默认值）：

```sh
mkdir -p /opt/backup
cp golang/bin/backup-linux-amd64 /opt/backup/backup
cp shell/.env.example /opt/backup/.env
chmod 600 /opt/backup/.env
vi /opt/backup/.env          # 至少配置 SOURCE_DIR 与 BACKUP_DIR
/opt/backup/backup --doctor  # 检查配置与运行环境
/opt/backup/backup           # 执行备份
```

`.env` 的加载方式与 Shell 版一致：通过 `/bin/sh` 在子进程中 source，因此支持引号、多行值与 `$(...)`；任何命令失败都会终止加载。`.env` 权限对组/其他用户可读时会告警。常用配置项与 Shell 版完全同名，完整说明见 [`shell/README_SHELL.md`](shell/README_SHELL.md)；`./bin/backup-<os>-<arch> --help` 也列出了全部配置、默认值与退出码。

## 使用方式

```sh
backup-linux-amd64                              # 执行备份（默认模式）
backup-linux-amd64 --dry-run                    # 只校验并打印备份计划
backup-linux-amd64 --restore-latest             # 恢复最新可用备份（交互确认）
backup-linux-amd64 --restore-latest --target-dir /new/path --yes
backup-linux-amd64 --restore-file FILE --yes    # 恢复指定归档
backup-linux-amd64 --verify                     # 校验最新归档
backup-linux-amd64 --verify-all                 # 校验所有归档
backup-linux-amd64 --list                       # 查看最新归档 manifest 与内容
backup-linux-amd64 --list-file FILE             # 查看指定归档
backup-linux-amd64 --status                     # 最近一次备份状态（过期/失败返回 1）
backup-linux-amd64 --status --json              # 机器可读状态
backup-linux-amd64 --doctor                     # 配置/环境体检
backup-linux-amd64 --doctor --json
backup-linux-amd64 --version
```

退出码：`0` 成功，`1` 运行失败，`2` 参数错误，`3` 用户取消恢复；信号退出码 `SIGHUP=129`、`SIGINT=130`、`SIGTERM=143`。

## 构建、测试与 Makefile

```sh
make build              # 仅编译本机当前 OS/架构（go env GOOS/GOARCH 动态探测）
make build-linux-amd64  # 显式交叉编译 Linux amd64（CI/发布用）
make build-linux-arm64  # 显式交叉编译 Linux arm64（CI/发布用）
make build-all          # 同时构建两种 Linux 目标

make go-lint            # cd golang && go vet ./...
make go-test            # cd golang && go test -count=1 ./...（含 e2e，构建真实二进制黑盒测试）
make shell-lint         # shellcheck 检查 shell/backup.sh 与 shell/tests/run_tests.sh
make shell-test         # 运行 Shell 原版端到端测试
make shell-check        # shell-lint + shell-test
make test               # shell-test + go-test
make check              # lint + test（提交前全量检查）

make usage              # 构建并运行本机二进制 --help
make shell-usage        # 运行 shell/backup.sh --help
make readme-html        # 由 shell/README_SHELL.md 重新生成 shell/README_SHELL.html
make clean              # 清理 golang/bin、dist 与 __pycache__
```

版本信息通过 `-ldflags "-X main.version=... -X main.commit=... -X main.buildDate=..."` 注入，`--version` 可见。

## GitHub Actions 工作流

工作流文件：`.github/workflows/build.yml`，触发方式为 **Actions → Build → Run workflow**（`workflow_dispatch`）。

| 输入参数 | 类型 | 可选值 | 说明 |
| --- | --- | --- | --- |
| `target` | 下拉单选 | `shell` | 运行 Shell 静态检查与端到端测试，把 `shell/` 目录内容打包为 `backup-shell-<version>.tar.gz`（附 `.sha256`） |
| `target` | 下拉单选 | `bin_linux-amd64` | 运行 `go vet`、`go test`，静态编译 Linux amd64 可执行文件 `backup-linux-amd64`（附 `.sha256`） |
| `target` | 下拉单选（默认） | `bin_linux-arm64` | 同上，目标为 Linux arm64，产物 `backup-linux-arm64`（默认项） |

- Artifact 名称分别为 `backup-shell`、`backup-linux-amd64`、`backup-linux-arm64`，保留 14 天，可在 Run 页面底部 Artifacts 下载。
- 每次运行结束后，工作流会自动写入中文 **Job Summary**：一眼展示运行结果与耗时、本次配置（触发人、分支/Commit、target 与产物说明、运行链接、北京时间）、执行步骤与各步骤耗时/状态、校验结果、产物文件名/大小/SHA-256、下载与使用说明；失败时附上失败步骤日志尾部。
- 工作流只使用 `contents: read` 权限，不会推送代码或创建 Release。

本地模拟渲染 Summary（无需 GitHub 环境，直接读取仓库中的 `.ci-logs/` 与 `dist/`）：

```sh
python3 .github/scripts/render_summary.py
# 或指定运行元数据：
TARGET=bin_linux-arm64 VERSION=dev COMMIT=abc1234 JOB_STATUS=success \
  STARTED_EPOCH=$(($(date +%s)-42)) python3 .github/scripts/render_summary.py
```

## 归档互操作与迁移

- Go 版与 Shell 版的归档命名、`.sha256`、`.manifest` 字段、状态文件与锁文件位置一致，可在同一 `BACKUP_DIR` 上平滑切换实现。
- 互操作行为已纳入 Go e2e 测试（`golang/e2e` 中的 `TestShellInteroperability`）：Go 备份后由 Shell 恢复；Shell 备份后由 Go 执行 `--verify` / `--list` / 恢复；zip 归档双向验证。
- 从 Shell 版迁移：把旧脚本替换为编译好的 Go 二进制即可，`.env` 与历史归档无需改动；建议先用 `--doctor` 与 `--dry-run` 确认配置解析一致。

## 文档索引

- 项目总览与 Go 版说明：本文件
- Shell 原版完整说明（配置项、钩子、流程、FAQ）：[`shell/README_SHELL.md`](shell/README_SHELL.md)（HTML 版：[`shell/README_SHELL.html`](shell/README_SHELL.html)）
- Shell 原版代码审查报告：[`shell/docs/review/2026-12-18-backup.sh-code-review.md`](shell/docs/review/2026-12-18-backup.sh-code-review.md)