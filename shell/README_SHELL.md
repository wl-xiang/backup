# backup（Shell 版）

Linux 服务器通用备份与恢复脚本。可在 `sh`（dash / BusyBox ash）与 `bash` 下运行，适配新旧各版本 Linux 发行版。通过 `.env` 文件或环境变量配置，无需改动脚本即可适配不同业务。

> **目录说明**：本文件是原 Shell 实现的说明文档。Shell 脚本、配置模板与测试已统一移至仓库的 `shell/` 目录；重构后的 Golang 版本位于 `golang/`，项目总览、Go 构建与 CI 用法见仓库根目录 [`README.md`](../README.md)。下文命令示例均假设当前目录为仓库根目录（`shell/` 之外的上一级）；若已 `cd shell`，把 `./shell/backup.sh` 写成 `./backup.sh` 即可，同时注意 `.env` 位于 `shell/` 目录下。

## 特性

- **POSIX 兼容**：仅使用标准语法与基础命令（`local` 是 dash / BusyBox / bash / ksh / zsh 均支持的扩展，用于隔离函数内变量）。
- **配置与逻辑分离**：所有可变参数通过 `.env` / 环境变量注入，脚本本体零修改复用。`.env` 在子 shell 中加载，支持多行值；`.env` 权限过宽时会告警；任何命令失败或语法错误都会直接终止运行并提示。
- **路径规范化与符号链接解析**：`SOURCE_DIR` / `BACKUP_DIR` / `LOG_DIR` 先按脚本目录解析为绝对路径，再做词法规范化（解析 `.`、`..`、重复 `/`），已存在的目录/文件还会解析为物理路径（符号链接不会导致只备份链接本身）。
- **多形态备份源**：`SOURCE_DIR` 支持目录、单个文件，以及末段文件名带简单 `*` 通配符的模式（如 `/path/to/target/app_*.csv`，仅匹配普通文件）。单文件/通配符归档以扁平文件名保存；恢复时只合并这些文件，不删除同目录下未匹配的其他文件。
- **生命周期钩子与失败校验**：备份与恢复各有 `PRE_*` / `POST_*` 两组钩子，另有 `ON_FAILURE` 失败钩子；每组支持一条基础命令和最多 10 条编号命令。钩子输出实时写入日志，失败时回显最后 20 行。`STRICT_HOOKS` 控制失败是否中止（默认 `critical`：备份前、恢复前、恢复后钩子失败会中止）。
- **并发锁**：锁文件位于 `BACKUP_DIR`，共享同一备份目录的所有配置互斥。优先使用内核 `flock`（进程退出即自动释放）；不支持时回退到 `mkdir` 锁，并通过原子重命名接管失效锁。支持 `LOCK_WAIT` 等待。
- **归档原子落盘**：归档先写入临时名（`*.part.<pid>`），通过完整性校验后才重命名为最终文件名；恢复前安全快照走同一流程。被中断的运行不会留下“看起来有效”的半成品。
- **完整性校验与回退**：每份归档生成 `.sha256` 校验文件和 `.manifest` 元数据；恢复前校验校验和与可读性，`--restore-latest` 会跳过损坏或校验和不匹配的归档并回退到上一份。`--verify` 可做校验和 + 全量读取 + manifest 条目数校验。
- **安全恢复**：恢复前校验归档成员（拒绝绝对路径、`..` 路径、设备/FIFO、绝对或越界的链接目标），检查目标文件系统剩余空间；完整目录归档按“解压到同文件系统临时目录 → 旧数据挪开 → 新数据原子就位 → `sync` 后删旧数据”换入；单文件/通配符归档按文件合并到父目录，只替换归档中的文件并可逐文件回滚。任一步失败或中断都会恢复旧数据。拒绝恢复到根目录、一级目录、系统目录的直接子目录；完整目录恢复还拒绝包含 `BACKUP_DIR`/`LOG_DIR` 的目录。
- **可选预同步模式**（`STAGING_ENABLED=1`）：服务在线时先用 `rsync` 完成大部分拷贝，只在最后一次增量同步期间停服，停服窗口从“完整压缩时间”缩短到“增量同步时间”。
- **可配置归档格式、压缩与加密**：`ARCHIVE_FORMAT` 选择 `tgz`（默认，tar + gzip，可继续用 `COMPRESSOR` 选 `gzip` / `pigz` / `zstd` / 不压缩）或 `zip`（需要 `zip` / `unzip`）；可选 GPG 公钥或对称口令加密（归档后缀 `.gpg`）。读取归档时按文件头魔数识别 tar/zip 与压缩格式，不依赖扩展名，切换格式后旧归档仍可恢复/校验/清理。
- **异地副本**：`SYNC_TARGETS` 可在备份成功后用 `rsync` 把归档、校验和与 manifest 同步到本地目录或远端 `host:path`。
- **元数据、状态与告警**：每份归档写 `.manifest`（来源、主机、时间、条目数、大小、耗时、压缩/加密信息）；每次备份写状态文件 `LOG_DIR/.<prefix>.status`；`--status` 可检查最近一次备份结果与新鲜度；`ON_FAILURE_COMMAND` 在失败时执行。
- **增强保留策略**：按修改时间（而非文件名）排序，支持份数、最少保留份数、按天、按总容量；清理时可选择 `quick` 或 `full` 校验；不可读归档不计数、不删除，仅告警；当前刚生成的归档受保护。
- **文件系统元数据**：GNU tar 默认保留 ACL、xattr 与 sparse 文件；可选 `ONE_FILE_SYSTEM=1` 不跨挂载点；恢复时非 root 自动使用 `--no-same-owner`。
- **可配置排除规则**：`EXCLUDE_FILE`（每行一个模式）或 `EXCLUDE_PATTERNS`，同时作用于 tar/zip 归档、staging 同步和恢复前快照（zip 模式会把 tar 风格模式转换为 `-x` 模式）。
- **服务管理可选**：不配置 `STOP_COMMAND` 时按纯数据目录备份/恢复，不触碰服务；恢复到其他 `--target-dir` 做演练时默认不停止/启动生产服务、不执行恢复钩子。
- **可观测性与运维**：日志包含条目数、归档大小、耗时；`--quiet` 静默 INFO；`--dry-run` 只校验并打印计划；`--list` / `--list-file` 查看 manifest 与归档内容；`--status` 输出状态并按 `MAX_BACKUP_AGE_HOURS` 判断是否过期。
- **安全默认**：脚本以 `umask 077` 运行，归档、日志、manifest 等文件默认仅属主可读写；`.env` 权限过宽时告警。

## 项目结构

```
shell/
├── backup.sh                # 原 Shell 备份 / 恢复脚本（POSIX）
├── .env.example             # 带注释配置模板（复制为 .env 后修改）
├── .env.simple              # 无注释配置模板（按逻辑分组，复制为 .env 后修改）
├── tests/run_tests.sh       # Shell 端到端测试（无需框架，sh 直接运行）
├── docs/review/             # 代码审查报告与修复记录
├── docs/render_readme_html.py # 由 README_SHELL.md 生成本 HTML
├── README_SHELL.md          # 本文档（Shell 版说明）
└── README_SHELL.html        # 本文档的 HTML 版本
```

仓库根目录另有 `golang/`（Golang 重构版本）、`Makefile`（统一入口：`make build` / `make check` / `make test`）、`.github/workflows/build.yml`（手动触发的构建与打包工作流）以及根 `README.md`（项目总览）。

运行后会在配置目录下生成备份包与日志
运行后会在配置目录下生成备份包与日志（`<ext>` 为 `.tar.gz` / `.tar.zst` / `.tar` 或 `ARCHIVE_FORMAT=zip` 时的 `.zip`，启用加密时追加 `.gpg`）：

```
{BACKUP_DIR}/{PREFIX}_backup_{YYYYMMDD_HHMMSS}<ext>           # 备份压缩包
{BACKUP_DIR}/{PREFIX}_backup_{YYYYMMDD_HHMMSS}<ext>.sha256    # 校验和
{BACKUP_DIR}/{PREFIX}_backup_{YYYYMMDD_HHMMSS}<ext>.manifest  # 元数据
{BACKUP_DIR}/{PREFIX}_backup_before_restore_{时间戳}<ext>     # 恢复前安全快照（可选）
{BACKUP_DIR}/.staging/                                        # 预同步副本（STAGING_ENABLED=1）
{LOG_DIR}/{PREFIX}_backup_{YYYYMMDD_HHMMSS}.log               # 备份运行日志
{LOG_DIR}/{PREFIX}_restore_{YYYYMMDD_HHMMSS}.log              # 恢复运行日志
{LOG_DIR}/.{PREFIX}.status                                    # 最近一次备份状态
{BACKUP_DIR}/.{PREFIX}.lock                                   # 运行锁文件（flock）
{BACKUP_DIR}/.{PREFIX}_run.lock/                              # 运行锁目录（mkdir 回退）
```

## 快速开始

1. 复制配置模板并填写必填项（`.env.example` 带完整注释；`.env.simple` 为无注释版，按逻辑分组并以空行分隔，变量集合与 `.env.example` 一致）。`.env` 必须与 `backup.sh` 位于同一目录（即 `shell/.env`）：

   ```sh
   cp shell/.env.example shell/.env
   # 或使用无注释版：
   # cp shell/.env.simple shell/.env
   chmod 600 shell/.env
   vi shell/.env
   ```

2. 编辑 `.env`，至少填写源目录和备份目录；需要停/启服务时再填写服务命令：

   ```sh
   STOP_COMMAND="systemctl stop myapp"
   START_COMMAND="systemctl start myapp"
   SOURCE_DIR="/opt/myapp/data"
   BACKUP_DIR="/var/backups/myapp"
   ```

3. 赋予执行权限并运行备份：

   ```sh
   chmod +x shell/backup.sh
   ./shell/backup.sh
   ```

4. （可选）加入定时任务，每天凌晨 2:30 执行：

   ```sh
   crontab -e
   # 添加：
   30 2 * * * /path/to/shell/backup.sh --quiet
   ```

## 使用方式

```
./shell/backup.sh                                  # 执行备份
./shell/backup.sh --dry-run                        # 只校验并打印备份计划
./shell/backup.sh --restore-latest                 # 恢复最新可用备份
./shell/backup.sh --restore-latest --target-dir /new/path --yes
                                             # 恢复到指定目录（演练默认不停服）
./shell/backup.sh --restore-file FILE --yes        # 恢复指定归档（非交互）
./shell/backup.sh --verify                         # 全量读取并校验最新归档
./shell/backup.sh --verify-all                     # 校验所有归档
./shell/backup.sh --list                           # 查看最新归档的 manifest 与内容
./shell/backup.sh --list-file FILE                 # 查看指定归档
./shell/backup.sh --status                         # 查看最近一次备份状态
```

| 选项 | 说明 |
| --- | --- |
| `--restore-latest` | 将 `BACKUP_DIR` 中最新的**可用**备份恢复到 `SOURCE_DIR`（交互式，带完整性预检与失败回滚）。不可读或校验和不匹配的归档会告警并自动改用上一份。 |
| `--restore-file <文件>` / `--restore-file=<文件>` | 恢复指定的归档文件（绝对路径，或相对当前工作目录）。校验和不匹配时直接失败。 |
| `--verify` / `--verify-all` | 对最新 / 全部归档执行校验和、全量解压读取与 manifest 条目数校验，输出 `OK` / `FAIL`，任一失败退出码为 1。不修改数据。 |
| `--list` / `--list-file <文件>` | 打印归档的 manifest（若有）和 `tar -tvf` 文件列表；加密归档会先解密。 |
| `--status` | 打印最近一次备份状态。上次备份失败、归档缺失或超过 `MAX_BACKUP_AGE_HOURS` 时退出码为 1。 |
| `--target-dir <目录>` / `--target-dir=<目录>` | 覆盖 `SOURCE_DIR`，对备份和恢复模式均生效（最高优先级；相对路径相对当前工作目录）。 |
| `-y`, `--yes` | 非交互恢复：跳过两步确认，始终先做恢复前安全快照。 |
| `-q`, `--quiet` | 终端不输出 INFO 行（WARN / ERROR 仍输出，日志文件仍完整记录）。 |
| `--dry-run` | 校验配置/归档并打印将要执行的操作；不停服、不写归档、不修改数据。 |
| `-h`, `--help` | 显示完整帮助并退出。 |

模式选项互斥，同时给出冲突模式（如 `--restore-latest --verify`）会以退出码 2 报错；`--target-dir ""`、`--restore-file ""` 等空值同样以退出码 2 报错。

### 退出码

| 退出码 | 含义 |
| --- | --- |
| `0` | 成功 |
| `1` | 运行时故障 |
| `2` | 命令行用法错误 |
| `3` | 恢复被用户取消（不会触发 `ON_FAILURE`） |

## 配置说明

所有变量遵循优先级：**系统环境变量 > `.env` 文件 > 内置默认值**。已存在的系统环境变量不会被 `.env` 覆盖（包括设置为空值的情况），支持运行时临时覆写。

相对路径（`SOURCE_DIR`、`BACKUP_DIR`、`LOG_DIR`、`EXCLUDE_FILE`、`GPG_PASSPHRASE_FILE`）在配置中一律相对**脚本所在目录**解析；`--target-dir` 的相对路径相对**当前工作目录**解析。解析后统一做词法规范化：`/opt/app/../data` 会变成 `/opt/data`；已存在的目录还会解析符号链接到物理路径，因此根目录保护、嵌套检查等判断都以真实路径为准。

**兼容别名**：旧的短名 `STOP_CMD`、`START_CMD`、`SRC_DIR`、`PRE_BACKUP_CMD`、`POST_BACKUP_CMD` 仍然可用（已废弃）；当新旧同时设置时，全称优先。

| 变量 | 必填 | 默认值 | 说明 |
| --- | :---: | --- | --- |
| `STOP_COMMAND` | 否 | — | 停止服务的命令；为空时备份/恢复不触碰服务 |
| `START_COMMAND` | 配置了 `STOP_COMMAND` 时必填 | — | 启动服务的命令 |
| `SOURCE_DIR` | 是 | — | 待备份/恢复的源路径：目录、单个文件，或末段带 `*` 通配符的文件模式（如 `/path/to/target/app_*.csv`）。自动规范化并解析符号链接/父目录。单文件与通配符归档只含匹配文件（扁平），恢复时合并到其父目录（或 `--target-dir`），不删除未匹配文件 |
| `BACKUP_DIR` | 是 | — | 备份压缩包存放目录（不存在自动创建），也是锁文件所在目录。目录备份时默认不得位于 `SOURCE_DIR` 内 |
| `STRICT_HOOKS` | 否 | `critical` | `critical`：`PRE_BACKUP` / `PRE_RESTORE` / `POST_RESTORE` 失败中止；`all`：所有钩子失败中止；`none`：仅告警 |
| `PRE_BACKUP_COMMAND` | 否 | — | 备份前置钩子：加锁后、停服与打包前执行（如数据库导出、GC） |
| `PRE_BACKUP_COMMAND_1..10` | 否 | — | 前置钩子的编号扩展，按 `_1` 到 `_10` 升序在基础命令之后执行 |
| `POST_BACKUP_COMMAND` | 否 | — | 备份后置钩子：归档校验通过、启服之后、滚动清理之前执行 |
| `POST_BACKUP_COMMAND_1..10` | 否 | — | 后置钩子的编号扩展 |
| `PRE_RESTORE_COMMAND` | 否 | — | 恢复前置钩子：确认之后、停服之前执行 |
| `PRE_RESTORE_COMMAND_1..10` | 否 | — | 恢复前置钩子的编号扩展 |
| `POST_RESTORE_COMMAND` | 否 | — | 恢复后置钩子：新数据就位、服务启动之后执行（如索引重建、健康检查） |
| `POST_RESTORE_COMMAND_1..10` | 否 | — | 恢复后置钩子的编号扩展 |
| `ON_FAILURE_COMMAND` / `_1..10` | 否 | — | 备份/恢复失败时执行；`FAILURE_EXIT_CODE`、`FAILURE_MODE`、`FAILURE_REASON` 会导出给钩子 |
| `MAX_BACKUPS` | 否 | `30` | 备份包与日志各自保留的最大份数（正整数） |
| `MIN_BACKUPS` | 否 | `1` | 备份包最少保留份数（正整数），按天/容量清理也不会低于此值 |
| `MAX_PRE_RESTORE_SNAPSHOTS` | 否 | `3` | 恢复前安全快照保留份数（非负整数，`0` 表示不做快照） |
| `MAX_BACKUP_AGE_DAYS` | 否 | `0` | 删除超过 N 天的归档/快照/日志（`0` 关闭） |
| `MAX_BACKUP_TOTAL_MB` | 否 | `0` | 备份归档总容量上限（MB，`0` 关闭），超限时从最旧的开始删除（不低于 `MIN_BACKUPS`） |
| `RETENTION_VERIFY` | 否 | `quick` | `quick`：有 sidecar 则信任，否则 `tar -t`；`full`：清理时对每份归档做校验和 + 可读校验 |
| `BACKUP_PREFIX` | 否 | `app` | 备份包、日志文件名前缀，也是锁文件名的一部分（不得含 `/`、通配符、反斜杠或空白） |
| `LOG_DIR` | 否 | `./logs/` | 日志、状态文件与运行临时目录（不存在自动创建）。默认不得位于 `SOURCE_DIR` 内 |
| `STAGING_ENABLED` | 否 | `0` | `1` 启用预同步模式，需要 `rsync` 和一份源目录大小的额外空间 |
| `STRICT_TAR` | 否 | `0` | `1` 时 `tar` 输出任何非忽略级别的消息都视为失败并丢弃归档；`tar` 退出码 ≥ 2 始终失败 |
| `ARCHIVE_FORMAT` | 否 | `tgz` | 归档格式：`tgz`（tar+gzip，受 `COMPRESSOR` 控制）或 `zip`（需要 `zip` 与 `unzip`，忽略 `COMPRESSOR`，不保留 ACL/xattr/sparse）。`COMPRESSOR=zip`/`tgz` 也可作为未显式设置 `ARCHIVE_FORMAT` 时的简写；`COMPRESS_FORMAT` 为兼容别名 |
| `COMPRESSOR` | 否 | `gzip` | `tgz` 格式的压缩器：`gzip`、`pigz`、`zstd`、`none`；`pigz`/`zstd` 需要 GNU tar。`ARCHIVE_FORMAT=zip` 时忽略 |
| `GPG_RECIPIENT` | 否 | — | 使用该 GPG 公钥加密归档 |
| `GPG_PASSPHRASE_FILE` | 否 | — | 使用该口令文件做 GPG 对称加密/解密（与 `GPG_RECIPIENT` 二选一，优先公钥） |
| `EXCLUDE_FILE` | 否 | — | 每行一个排除模式的模板文件（模式含空格时使用它） |
| `EXCLUDE_PATTERNS` | 否 | — | 空白分隔的排除模式（单个模式不能含空格） |
| `PRESERVE_XATTRS` | 否 | `1` | `1` 时 GNU tar 保留 ACL、xattr、sparse 文件；rsync 预同步也尝试保留 |
| `ONE_FILE_SYSTEM` | 否 | `0` | `1` 时 GNU tar 不跨挂载点 |
| `SYNC_TARGETS` | 否 | — | 空白分隔的 rsync 目标（本地目录或 `host:path`），成功后复制归档、`.sha256`、`.manifest` |
| `SYNC_REQUIRED` | 否 | `1` | `1` 时任一同步目标失败会让备份失败；`0` 时仅告警 |
| `LOCK_IMPL` | 否 | `auto` | 锁实现：`auto`（优先 `flock`，不可用时回退 `mkdir`）、`flock`、`mkdir` |
| `LOCK_WAIT` | 否 | `0` | 等待锁的秒数（`0` 表示立即失败） |
| `ALLOW_TOP_LEVEL_RESTORE` | 否 | `0` | `1` 允许恢复到 `/opt` 这类一级目录 |
| `ALLOW_SYSTEM_DIR_RESTORE` | 否 | `0` | `1` 允许恢复到 `/etc/nginx`、`/var/lib` 这类系统目录的直接子目录 |
| `ALLOW_BACKUP_INSIDE_SOURCE` | 否 | `0` | `1` 允许 `BACKUP_DIR` / `LOG_DIR` 位于 `SOURCE_DIR` 内，此时它们会被排除在归档、预同步和快照之外；注意原地恢复仍会被拒绝 |
| `ALLOW_LOW_SPACE` | 否 | `0` | `1` 时备份目录空间不足仅告警，不中止（默认在停服前中止） |
| `ALLOW_LOW_SPACE_RESTORE` | 否 | `0` | `1` 时恢复目标空间不足仅告警，不中止（默认在解压前中止） |
| `MANAGE_SERVICE_FOR_TARGET` | 否 | `0` | `1` 时使用 `--target-dir` 恢复也执行停/启服与恢复钩子（默认演练模式跳过） |
| `MAX_BACKUP_AGE_HOURS` | 否 | `0` | `--status` 的新鲜度阈值：最近成功备份超过 N 小时则退出 1（`0` 关闭） |

压缩速度：GNU tar 会读取 `GZIP` 环境变量，例如 `GZIP=-1 ./shell/backup.sh` 以压缩率换取速度；也可直接设置 `COMPRESSOR=pigz` 或 `COMPRESSOR=zstd`。需要 zip 格式时设置 `ARCHIVE_FORMAT=zip`（或简写 `COMPRESSOR=zip`），归档后缀为 `.zip`，同样支持 GPG 加密（`.zip.gpg`）。

### 钩子说明

- **执行顺序**
  - 备份模式：解析源路径/通配符 → 加锁 → 清理陈旧临时文件 → 磁盘空间检查 → 前置钩子 → 预同步（可选）→ 停服 → 增量同步（可选）→ 打包（tgz/zip）→ 校验 → 启服 → 异地同步（可选）→ 后置钩子 → 滚动清理 → 写状态。
  - 恢复模式：加锁 → 选择并校验归档 → 确认 → 恢复前置钩子 → 停服 → 恢复前快照 → 成员校验/空间检查 → 安全换入/合并 → 启服 → 恢复后置钩子 → 清理快照/日志。
- **失败语义**：默认 `STRICT_HOOKS=critical`，`PRE_BACKUP`、`PRE_RESTORE`、`POST_RESTORE` 任一命令失败会中止当前操作；`POST_BACKUP` 失败仅告警（设为 `all` 时也中止，设为 `none` 时全部仅告警）。被中止的钩子链不会再执行后续命令。
- **隔离执行**：每条钩子在独立子 shell 中运行，无法修改脚本内部状态；钩子内的 `exit` 只结束该条钩子。钩子可以引用脚本变量，例如 `PRE_BACKUP_COMMAND="dump.sh $SOURCE_DIR"`。
- **输出**：钩子 stdout/stderr 实时追加到当次运行日志；失败时最后 20 行同时回显到 stderr。钩子临时文件位于 `LOG_DIR` 下的运行临时目录，退出时清理。
- **作用范围**：备份钩子只在备份模式执行，恢复钩子只在恢复模式执行；恢复到不同 `--target-dir` 时默认跳过恢复钩子（见 `MANAGE_SERVICE_FOR_TARGET`）。
- **失败通知**：`ON_FAILURE_COMMAND` 链在任意非 0 退出（用户取消退出码 3 除外）时执行，可访问 `FAILURE_EXIT_CODE`、`FAILURE_MODE`、`FAILURE_REASON`。

## 备份工作流程

脚本严格按「校验 → 加锁 → 预检 → 前置钩子 → 停服 → 打包 → 校验 → 启服 → 同步/后置钩子 → 清理 → 写状态」顺序执行：

1. **前置校验**：加载配置 → 解析/规范化/解析物理路径 → 检查必填项与数值/枚举配置 → 解析 `SOURCE_DIR`（目录 / 单文件 / 末段 `*` 通配符；通配符必须至少匹配一个普通文件，目录被忽略）→ 目录备份时检查 `BACKUP_DIR`/`LOG_DIR` 嵌套 → 检查 `zip`/`unzip`、压缩器、GPG、rsync、排除文件等依赖。
2. **获取锁**：在 `BACKUP_DIR/.{PREFIX}.lock` 上取 `flock`（支持 `LOCK_WAIT`）；不支持时回退到 `.{PREFIX}_run.lock` 目录锁。已有存活进程持锁则报错退出。
3. **清理陈旧临时文件**：删除本 prefix 遗留的 `*.part.*`、`*.sha256.tmp.*`、孤儿 sidecar/manifest、旧版本 entries 文件；`STAGING_ENABLED!=1` 时清理 `.staging`。
4. **磁盘空间检查**：用 `du` / `df` 对比源目录/匹配文件总大小与备份目录剩余空间（预同步模式下再加一份副本大小）；默认不足时在停服前报错退出，`ALLOW_LOW_SPACE=1` 时仅告警。
5. **前置钩子**：执行 `PRE_BACKUP_COMMAND` 链；默认失败即中止。
6. **（可选）预同步**：`STAGING_ENABLED=1` 时在服务仍在线时用 `rsync -a --delete`（含排除规则与 ACL/xattr 支持）镜像到 `BACKUP_DIR/.staging/`。
7. **停止服务**（配置了 `STOP_COMMAND` 时）。
8. **数据备份**：预同步模式下先做最后一次增量同步并**立即启服**，再从副本打包（通配符模式只同步匹配文件）；否则直接打包源。目录备份按源目录 basename 打包，单文件/通配符备份按匹配文件名扁平打包。`ARCHIVE_FORMAT=tgz` 用 `tar`（按 `COMPRESSOR` 压缩），`ARCHIVE_FORMAT=zip` 用 `zip -r -y`（`-x` 转换排除规则）。先写临时名 `*.part.<pid>`（启用加密时先写明文临时文件，校验后再加密为临时密文）。
9. **完整性校验**：对临时归档列出条目统计数量（tar 用 `tar -t`，zip 用 `unzip -Z1`）。`tar` 退出码 1 且归档可读时：仅含 benign 消息则告警保留；含其他消息默认告警保留，`STRICT_TAR=1` 时丢弃；`tar` 退出码 ≥ 2 始终失败；`zip` 非 0 退出码直接失败。
10. **原子落盘**：校验通过后重命名为最终文件名，生成 `.sha256` 和 `.manifest`，并执行 `sync` 落盘。
11. **启动服务**：执行 `START_COMMAND`；失败仅告警，不影响已生成的备份。
12. **异地同步**：配置 `SYNC_TARGETS` 时用 `rsync` 复制归档、校验和与 manifest；`SYNC_REQUIRED=1` 时失败会让本次备份失败（本地归档仍保留）。
13. **后置钩子**：执行 `POST_BACKUP_COMMAND` 链。
14. **滚动清理**：仅备份成功后执行，对备份包、日志、恢复前快照分别按份数/天数/容量保留；刚生成的归档受保护。
15. **写状态**：成功写入 `RESULT=success`；任意失败路径由退出处理写入 `RESULT=failure` 并执行失败钩子。

## 恢复工作流程（`--restore-latest` / `--restore-file`）

将备份归档恢复到 `SOURCE_DIR`。交互式流程；若配置了 `STOP_COMMAND` / `START_COMMAND`，会在改数据前停服、结束后启服。传入 `--yes` 可跳过交互。

恢复方式取决于归档 manifest 中的 `SOURCE_KIND`（旧归档或无 manifest 的归档按完整目录归档处理）：

- **完整目录归档**（`SOURCE_KIND=dir`）：恢复到目标目录并整体替换旧目录，流程见下方第 7 步。
- **单文件/通配符归档**（`SOURCE_KIND=file` / `glob`）：归档内是扁平文件列表。若配置的 `SOURCE_DIR` 是文件或通配符且未指定 `--target-dir`，恢复到其父目录；否则恢复到 `SOURCE_DIR` / `--target-dir` 目录。只合并归档中的文件，覆盖同名文件，不删除目录里未匹配的其他文件；任一步失败/中断按文件回滚。若归档是完整目录归档但配置的 `SOURCE_DIR` 是文件/通配符且未给 `--target-dir`，会拒绝并提示使用 `--target-dir`。

1. **目标保护**：规范化并解析物理路径后，拒绝 `/`、一级目录（`ALLOW_TOP_LEVEL_RESTORE=1` 放行）、系统目录的直接子目录（如 `/etc/nginx`、`/var/lib`，`ALLOW_SYSTEM_DIR_RESTORE=1` 放行）；完整目录恢复还拒绝包含 `BACKUP_DIR`/`LOG_DIR` 的目录（合并恢复不会删除同目录其他内容，因此不触发该限制）。以上均在文件系统操作前完成。
2. **获取锁**：正常恢复在 `BACKUP_DIR` 上取锁，防止并发备份删除归档；`--dry-run` 不取锁、不写日志。
3. **选择并校验归档**：`--restore-latest` 按修改时间从新到旧遍历归档（跳过 `before_restore` 快照），跳过不可读或校验和不匹配的归档并告警；`--restore-file` 只检查指定文件，校验和不匹配直接失败。归档格式（tar / zip）按文件头魔数识别，与当前 `ARCHIVE_FORMAT` 配置无关。校验和通过时选择阶段不再额外做一次完整列出。随后校验归档成员（拒绝绝对路径、`..`、设备/FIFO、绝对或含 `..` 的链接目标）并检查目标空间，全部在确认与停服之前完成。
4. **确认恢复**：打印备份路径、恢复目标与 manifest 来源信息；输入 `y` / `yes` 继续，否则取消并以退出码 `3` 结束。`--yes` 跳过此步。
5. **选择现有数据处理方式**：
   - `1` — 直接覆盖现有数据目录（仍走可回滚的换入流程）。
   - `2` — 先将当前数据备份为 `{PREFIX}_backup_before_restore_{时间戳}<ext>`（原子落盘、带校验和与 manifest），再覆盖。完整目录恢复快照整个目标目录；单文件/通配符恢复只快照本次将被覆盖的同名现有文件（若没有同名文件则跳过快照）。快照按 `MAX_PRE_RESTORE_SNAPSHOTS` 滚动保留（默认 3 份，`0` 表示不做快照）。`--yes` 始终采用此选项。
   - `3` — 取消。
6. **恢复前置钩子与停服**：仅当恢复目标等于配置的 `SOURCE_DIR`（单文件/通配符恢复时为其父目录），或显式设置 `MANAGE_SERVICE_FOR_TARGET=1` 时执行；否则记录“演练模式跳过服务与钩子”。
7. **安全换入**：
   - **完整目录恢复**：在 `SOURCE_DIR` 的**父目录**中创建隐藏临时目录（同文件系统，保证原子重命名）→ 解压并确认非空 → 旧 `SOURCE_DIR` 重命名挪到一侧（`{SOURCE_DIR}.pre_restore.$$`）→ 新数据重命名就位（单顶层目录直接替换；多顶层条目全部移入 `SOURCE_DIR`，支持含空格/换行的文件名）→ `sync` 后删除临时目录与旧数据。任一步失败或中断自动把旧数据挪回原位。进程被 `kill -9` 等无法执行 `trap` 时，下次运行若发现 `{SOURCE_DIR}.pre_restore.*` 遗留目录会拒绝继续并要求人工确认。
   - **单文件/通配符合并恢复**：解压到目标父目录下的临时目录 → 确认顶层均为普通文件/链接（不允许意外目录）→ 将目标目录中将被覆盖的同名文件挪到临时回滚目录 → 新文件逐个重命名就位 → `sync` 后删除回滚目录。失败/中断时按已放置清单删除新增文件，并把挪开的旧文件逐个挪回；不会触碰未匹配的其他文件。
8. **启服 → 恢复后置钩子 → 快照/恢复日志清理**。

恢复默认读取配置中的 `SOURCE_DIR` 和 `BACKUP_DIR`。如需恢复到其他位置或指定归档：

```sh
# 通过 CLI 参数（最高优先级；相对路径相对当前工作目录）
./shell/backup.sh --restore-latest --target-dir /opt/myapp/data_restored --yes

# 通过系统环境变量
SOURCE_DIR=/opt/myapp/data_restored ./shell/backup.sh --restore-latest

# 恢复指定归档，非交互
./shell/backup.sh --restore-file /var/backups/app/app_backup_20260101_020000.tar.gz --yes
```

### 恢复目标保护

脚本拒绝以下恢复目标，并且**在任何文件系统操作之前**拒绝：

- 根目录 `/`；
- 一级目录（如 `/opt`、`/var`、`/home`），除非显式设置 `ALLOW_TOP_LEVEL_RESTORE=1`；
- 系统目录的直接子目录（如 `/etc/nginx`、`/var/lib`、`/usr/local`），除非显式设置 `ALLOW_SYSTEM_DIR_RESTORE=1`；
- 规范化后等于或包含 `BACKUP_DIR` / `LOG_DIR` 的目录（仅完整目录恢复；单文件/通配符合并恢复不会删除目录内容，因此允许）。

路径规范化与符号链接解析保证 `/opt/app/..`、指向根目录的符号链接等写法在判断前已被折叠，因此无法绕过保护。

> 注意：`ALLOW_BACKUP_INSIDE_SOURCE=1` 允许备份目录嵌套在数据目录内，但完整目录的原地恢复会被上述保护拒绝（否则挪走旧数据时会一并挪走备份）；请使用 `--target-dir` 恢复到其他目录。单文件/通配符归档的原地恢复只覆盖匹配文件，可以保留嵌套备份目录。

## 异常与兜底

`trap ... EXIT` 捕获正常退出、报错退出与中断信号（`HUP` / `INT` / `TERM`，分别以 129 / 130 / 143 退出）。长时间子进程（`tar`、`rsync`、钩子、服务命令）在后台运行并记录 PID，收到信号时会转发 `TERM` 并等待，然后执行退出清理：先删除未完成的临时归档、明文临时文件、解压临时目录与 staging 副本，再恢复被挪开的旧数据（若恢复未完成）、尝试启服、写失败状态、执行失败钩子、清理运行临时目录，最后释放运行锁。

所有由脚本启动的长运行子进程（停服 / 启服 / 钩子 / `tar` / `rsync`）都会关闭锁文件描述符，因此子进程或守护进程不会意外继承锁。

分级失败策略（备份模式）：

| 场景 | 行为 |
| --- | --- |
| 已有存活实例持锁 | 不执行任何操作；报错退出 |
| `BACKUP_DIR` / `LOG_DIR` 位于 `SOURCE_DIR` 内且未显式放行 | 不执行任何操作；报错退出 |
| 磁盘空间不足（默认） | 停服前报错退出 |
| 前置钩子失败（`STRICT_HOOKS=critical/all`） | 不执行备份；报错退出 |
| 停服失败 | 不执行备份；尝试启服；释放锁；报错退出 |
| `tar` 退出码 ≥ 2 / `zip` 非 0 退出码 | 删除临时文件；启服；报错退出 |
| `tar` 退出码 1 且归档可读 | 默认告警保留；`STRICT_TAR=1` 时丢弃并失败 |
| 通配符模式没有匹配任何文件 | 不执行备份；报错退出 |
| 打包/校验失败 | 删除临时文件；启服；报错退出；不执行清理 |
| 启服失败 | 仅输出告警；备份已生效 |
| 异地同步失败 | `SYNC_REQUIRED=1` 时备份失败（本地归档保留）；`0` 时仅告警 |
| 后置钩子失败 | `critical` 下仅告警；`all` 下失败 |
| 清理失败 | 不影响主流程；记录告警日志 |
| 运行中被信号中断 | 终止子进程；删除临时文件；启服；写失败状态；执行失败钩子；释放锁；以信号对应退出码退出 |

分级失败策略（恢复模式）：

| 场景 | 行为 |
| --- | --- |
| 没有任何可用归档 | 停服前拒绝；不碰现有数据 |
| 校验和不匹配（`--restore-file`） | 停服前拒绝；不碰现有数据 |
| 恢复目标为根目录 / 一级目录 / 系统目录直接子目录（完整目录恢复还含备份目录） | 停服前拒绝；不碰现有数据 |
| 完整目录归档但 `SOURCE_DIR` 是文件/通配符且未给 `--target-dir` | 停服前拒绝；不碰现有数据 |
| 归档成员校验失败 | 不碰现有数据；报错退出（若已停服则启服） |
| 恢复目标空间不足（默认） | 不碰现有数据；报错退出（若已停服则启服） |
| 停服失败 | 不改数据；尝试启服；解锁；报错退出 |
| 挪开旧数据失败 | 保留旧数据原位；清理临时目录；报错退出 |
| 新数据就位失败 | 完整目录恢复：旧数据自动挪回；合并恢复：已放置文件按清单回滚并挪回旧文件；报错退出；启服 |
| 用户取消 | 退出码 3；不触发失败钩子 |

## 滚动清理

- **匹配规则**：备份包匹配 `{PREFIX}_backup_*` 中所有支持的归档后缀（含 `.gpg`），恢复前快照匹配 `{PREFIX}_backup_before_restore_*`，备份日志匹配 `{PREFIX}_backup_*.log`，恢复日志匹配 `{PREFIX}_restore_*.log`；`.sha256` / `.manifest` 随归档一起处理。
- **排序规则**：按文件修改时间（mtime）降序排列，不依赖文件名字典序，因此时钟回拨或未来时间戳文件不会把刚生成的备份挤出保留窗口；刚生成的归档与日志受显式保护。
- **保留维度**：`MAX_BACKUPS`（份数）、`MIN_BACKUPS`（最少份数）、`MAX_BACKUP_AGE_DAYS`（按天）、`MAX_BACKUP_TOTAL_MB`（备份归档总容量）。
- **执行时机**：备份与恢复成功后分别执行，避免失败时误删历史可用备份。同一秒内的多次运行会自动追加 `_02`、`_03` 后缀，不会互相覆盖。
- **校验级别**：`RETENTION_VERIFY=quick` 时，有 `.sha256` 的归档视为创建时已校验，不再重复解压；无 sidecar 的归档用 `tar -t` 检查；`full` 时对每份归档做校验和 + 可读校验。
- **不可读归档**：不计数、不自动删除，每次清理都会以 `[WARN]` 提示手工处理。
- **孤儿清理**：下次成功备份加锁后会清理没有对应归档的 `.sha256` / `.manifest`、陈旧 `.part.*` / `*.tmp.*` 与旧版 entries 文件。

## 日志、manifest 与状态

- **每轮备份一个独立日志文件**：`{PREFIX}_backup_{YYYYMMDD_HHMMSS}.log`，与归档共用时间戳。
- **恢复日志按次命名**：`{PREFIX}_restore_{YYYYMMDD_HHMMSS}.log`，不再被下一次恢复清空。
- **写入方式**：每条日志先写入日志文件，再输出到终端：`INFO` 走 stdout，`WARN` / `ERROR` 走 stderr；钩子与服务命令的输出实时追加到日志。
- **manifest**：`<archive>.manifest`，包含 `FORMAT`、`HOSTNAME`、`SOURCE_DIR`、`SOURCE_KIND`（`dir` / `file` / `glob`，决定恢复是整体替换还是按文件合并）、`ARCHIVE`、`TIMESTAMP_LOCAL`、`TIMESTAMP_UTC`、`TIMESTAMP_EPOCH`、`ENTRIES`、`ARCHIVE_KB`、`DURATION_SECONDS`、`TAR_RC`、`ARCHIVE_FORMAT`、`COMPRESSOR`、`ENCRYPTED`。恢复、`--list`、`--verify` 会读取并展示/校验。
- **状态文件**：`LOG_DIR/.{PREFIX}.status`，记录最近一次备份的 `RESULT`、`ARCHIVE`、时间戳与 `MESSAGE`；失败路径也会写入 `RESULT=failure`。`--status` 输出该文件，并在失败、归档缺失或超过 `MAX_BACKUP_AGE_HOURS` 时返回 1。
- **数量上限**：备份日志、备份包与恢复日志各自按 `MAX_BACKUPS` 保留，恢复前快照按 `MAX_PRE_RESTORE_SNAPSHOTS` 保留，并受天数/容量策略约束。
- **没有按大小的日志轮转**：日志只按份数/天数清理，钩子输出量极大时需自行在钩子内控制输出。

## 使用示例

**运行时覆写参数**（不改 `.env`）：

```sh
MAX_BACKUPS=10 BACKUP_PREFIX=db ./shell/backup.sh
```

**配置钩子**（`.env` 中，多步前置导出 + 编号扩展）：

```sh
PRE_BACKUP_COMMAND="mysqldump --single-transaction mydb > /var/tmp/mydb.sql"
PRE_BACKUP_COMMAND_1="tar -zcf /var/tmp/mydb.sql.tar.gz -C /var/tmp mydb.sql"
PRE_BACKUP_COMMAND_2="rm -f /var/tmp/mydb.sql"
POST_BACKUP_COMMAND="rm -rf /var/tmp/cache"
POST_BACKUP_COMMAND_1="find /var/tmp -name '*.tmp' -mtime +7 -delete"
```

**配置恢复钩子与失败通知**（`.env` 中）：

```sh
PRE_RESTORE_COMMAND="mysqldump --single-transaction mydb > /var/tmp/mydb_before_restore.sql"
POST_RESTORE_COMMAND="curl -fsS http://127.0.0.1:8080/health || exit 1"
ON_FAILURE_COMMAND="echo \"backup/restore failed: mode=\$FAILURE_MODE code=\$FAILURE_EXIT_CODE reason=\$FAILURE_REASON\" | logger -t backup"
```

**缩短停服窗口**（大目录）：

```sh
STAGING_ENABLED=1 ./shell/backup.sh
```

**使用 zstd / zip / 加密 / 异地副本**：

```sh
COMPRESSOR=zstd ./shell/backup.sh
ARCHIVE_FORMAT=zip ./shell/backup.sh
GPG_RECIPIENT="backup@example.com" ./shell/backup.sh
GPG_PASSPHRASE_FILE=/root/.backup-pass ./shell/backup.sh
SYNC_TARGETS="/mnt/offsite/backup backup@nas:/volume1/backup" ./shell/backup.sh
```

**备份单个文件或通配符匹配的多个文件**：

```sh
SOURCE_DIR=/opt/myapp/data/config.yaml ./shell/backup.sh
SOURCE_DIR='/opt/myapp/data/app_*.csv' ./shell/backup.sh
ARCHIVE_FORMAT=zip SOURCE_DIR='/opt/myapp/data/app_*.csv' ./shell/backup.sh
```

单文件/通配符归档内是扁平文件名；`--restore-latest --yes` 会把这些文件合并回其父目录（或用 `--target-dir` 指定目录），不会删除父目录中未匹配的文件。

**排除缓存与临时文件**：

```sh
EXCLUDE_FILE=/etc/backup-excludes.txt ./shell/backup.sh
# /etc/backup-excludes.txt:
# cache/
# *.tmp
# node_modules/
```

**定期恢复演练**（恢复到临时目录，不停生产服务、不跑恢复钩子）：

```sh
./shell/backup.sh --restore-latest --target-dir /var/tmp/restore_drill --yes \
  && diff -r /opt/myapp/data /var/tmp/restore_drill
```

**校验所有归档可完整读取**：

```sh
./shell/backup.sh --verify-all
```

**查看归档内容与最近状态**：

```sh
./shell/backup.sh --list
./shell/backup.sh --status
```

**监控最近备份是否新鲜**（cron 中可接告警）：

```sh
MAX_BACKUP_AGE_HOURS=26 ./shell/backup.sh --status
```

## 开发与测试

```sh
make shell-check   # shellcheck + Shell 端到端测试（等价于 make shell-lint shell-test）
make shell-test    # 仅 Shell 端到端测试（shell/tests/run_tests.sh，无需安装任何框架）
make check         # 全量检查：Shell + Golang 的静态检查与测试
```

也可以直接进入 `shell/` 目录执行 `sh tests/run_tests.sh`（或 `./backup.sh --help` 查看脚本内帮助）。`make readme-html` 会用 `shell/docs/render_readme_html.py` 由 `README_SHELL.md` 重新生成 `README_SHELL.html`。

测试在临时目录中运行脚本的私有副本（不会读取仓库里的 `.env`），覆盖：备份与校验和、manifest/状态/列表、恢复（覆盖 / 先快照 / 取消 / 指定归档 / 多条目归档 / 单文件归档 / 相对路径）、单文件备份与原地合并恢复、`*` 通配符备份/部分恢复/无匹配报错（含空格文件名）、`ARCHIVE_FORMAT=zip`（备份/排除/校验/列表/恢复/symlink 校验）与 `COMPRESSOR=zip` 简写、zip 通配符部分恢复、校验和不匹配回退与显式拒绝、根目录/一级目录/系统目录保护、符号链接源解析、`..` 路径折叠、无匹配通配符路径不展开、`BACKUP_DIR` 嵌套检查与排除（含空格路径）、保留策略（份数/天数/不可读归档不计数/未来时间戳）、`flock` 与 `mkdir` 两种锁、`.env` 优先级与失败即终止、钩子链顺序/严格失败语义/输出回显/失败钩子、恢复钩子与演练跳过服务、信号中断清理与快照原子性、`STAGING_ENABLED`、`COMPRESSOR=zstd`、GPG 加密、`SYNC_TARGETS`、排除规则、dry-run、归档成员校验、参数校验与退出码。

## 兼容性

- 语法：POSIX `sh`，另使用 `local`（dash / BusyBox ash / bash / ksh / zsh 均支持）。
- 命令：`tar`、`mktemp`、`awk`、`sed`、`grep`、`du`、`df`、`stat`、`od`、`dd`、`sync`、`wc`、`tr`、`basename`、`dirname`；`zip` 与 `unzip`（`ARCHIVE_FORMAT=zip` 时需要）、`flock`（可选，缺失时自动回退 `mkdir` 锁）、`rsync`（`STAGING_ENABLED=1` 或 `SYNC_TARGETS` 时需要）、`sha256sum` 或 `shasum -a 256`（可选，缺失时跳过校验和）、`pigz`/`zstd`（对应 `COMPRESSOR` 时需要）、`gpg`（启用加密时需要）。
- GNU tar 额外使用 `--acls`、`--xattrs`、`--sparse`、`--one-file-system`、`--use-compress-program`；非 GNU tar 会自动跳过这些扩展（`pigz`/`zstd` 需要 GNU tar）。zip 格式使用 `zip -q -r -y`（保留符号链接为链接）与 `unzip` 读取，不支持 ACL/xattr/sparse。
- 归档读取通过文件头魔数识别 tar / zip 与 gzip / zstd / 不压缩，加密归档按 `.gpg` 后缀识别；`--restore-latest`、`--verify`、`--list` 与清理同时支持两种格式混合存在。
- 已在 dash、bash 下通过全部端到端测试；BusyBox 环境会自动跳过 GNU tar/rsync 扩展能力。

## 常见问题

- **报错 "missing required config"**：`.env` 中缺少 `SOURCE_DIR` 或 `BACKUP_DIR`，按提示补齐。
- **报错 "source pattern matches no files"**：`SOURCE_DIR` 含 `*` 但该模式没有匹配到普通文件（通配符只支持最后一段路径，匹配目录会被忽略）。检查路径/模式；如只想匹配文件可写成 `/path/to/target/app_*.csv`。
- **报错 "wildcards are only supported in the file name"**：`*` 出现在目录部分（如 `/data/*/app.csv`）。当前仅支持末段文件名通配，请把 `SOURCE_DIR` 指到具体父目录。
- **报错 "ARCHIVE_FORMAT=zip requires zip/unzip in PATH"**：安装 `zip` 与 `unzip`，或改回 `ARCHIVE_FORMAT=tgz`。zip 模式不支持 ACL/xattr/sparse 与 `STRICT_TAR` 的 tar 消息宽容逻辑。
- **单文件/通配符归档恢复后为什么同目录其他文件没变**：这是有意的合并恢复，只覆盖归档里的文件；如果配置的 `SOURCE_DIR` 是文件/通配符且未指定 `--target-dir`，目标目录自动取其父目录。完整目录归档仍会整体替换目标目录。
- **报错 "STOP_COMMAND is set but START_COMMAND is empty"**：配置了停服命令但没有启服命令；补齐 `START_COMMAND` 或清空 `STOP_COMMAND`。
- **报错 "failed to load .env"**：`.env` 中有语法错误、某个命令返回非 0，或执行了 `exit` 导致加载未完成。`.env` 是被 shell 直接执行的，请检查其中的引号、`$(...)` 和命令。
- **报错 "inside SOURCE_DIR and would be archived on every run"**：`BACKUP_DIR` 或 `LOG_DIR` 位于 `SOURCE_DIR` 内。把目录移出去，或设置 `ALLOW_BACKUP_INSIDE_SOURCE=1` 让脚本自动排除它们（此时原地恢复仍会被拒绝，请用 `--target-dir`）。
- **报错 "refusing to restore into top-level directory"**：恢复目标规范化后是一级目录（如 `/opt`）。检查 `SOURCE_DIR` 是否漏写了子目录；确需恢复时设置 `ALLOW_TOP_LEVEL_RESTORE=1`。
- **报错 "refusing to restore into system directory"**：恢复目标是 `/etc/nginx`、`/var/lib` 这类系统目录的直接子目录；确需恢复时设置 `ALLOW_SYSTEM_DIR_RESTORE=1`。
- **报错 "archive contains unsafe member path / unsafe link target / unsupported member type"**：归档包含绝对路径、`..`、设备/FIFO 或指向绝对/越界目标的链接，脚本拒绝解压。确认归档来源可信后再人工处理。
- **报错 "insufficient free space"**：备份目录或恢复目标空间不足；清理磁盘，或分别用 `ALLOW_LOW_SPACE=1` / `ALLOW_LOW_SPACE_RESTORE=1` 跳过中止（不建议）。
- **报错 "required hook ... failed; aborting"**：`PRE_BACKUP` / `PRE_RESTORE` / `POST_RESTORE` 钩子失败。修复钩子命令；若该钩子本就可失败，改为 `STRICT_HOOKS=none` 或 `POST_BACKUP`。
- **报错 "found leftover from an interrupted restore"**：上一次恢复被 `kill -9` 等强制中断，原数据留在 `{SOURCE_DIR}.pre_restore.*`。确认内容后手工挪回或清理，再重新恢复。
- **报错 "another instance is already running"**：已有备份/恢复在执行；等待结束或确认进程已死后重跑。使用 `mkdir` 锁回退方案时，极端情况下 PID 可能被无关进程复用，此时需手工删除 `BACKUP_DIR/.{PREFIX}_run.lock`。
- **报错 "checksum mismatch, refusing to restore"**：`--restore-file` 指定的归档与 `.sha256` 不一致；`--restore-latest` 会跳过该归档并回退到上一份。用 `--verify-all` 找出所有损坏归档。
- **报错 "no readable backup archive found"**：目录中没有一份归档能通过校验；日志中列出了每份被跳过的归档及原因。
- **报错 "archive failed integrity check" / "tar archive failed"**：`tar` 失败或临时归档不可读；查看当次日志。`tar` 退出码 ≥ 2 一律失败；退出码 1 默认在归档可读时保留并告警，`STRICT_TAR=1` 时丢弃。
- **日志中出现 "tar exited with code 1 and reported N non-trivial message(s)"**：归档可读，但 `tar` 报告了权限不足之类的消息，部分文件可能没有进入归档。查看当次日志；若需要严格保证完整，设置 `STRICT_TAR=1`。
- **日志中出现 "skipping unreadable archive in retention"**：备份目录里有一份无法读取的归档。脚本不会把它当作有效备份，也不会自动删除；确认后手工删除即可。
- **备份成功但 `--status` 返回 1**：检查 `RESULT`、`ARCHIVE` 是否存在以及 `MAX_BACKUP_AGE_HOURS`；失败备份会写入 `RESULT=failure`，下次成功备份会覆盖。
- **恢复演练为什么没有停服务**：恢复到不同于配置 `SOURCE_DIR` 的 `--target-dir` 时默认按演练处理，跳过停/启服与恢复钩子；需要完整流程时设置 `MANAGE_SERVICE_FOR_TARGET=1`。
- **切换 `COMPRESSOR` / `ARCHIVE_FORMAT` 或启用加密后旧归档还能用吗**：`--restore-latest`、`--verify-all`、`--list` 和保留清理会扫描所有支持的归档后缀，并按文件头魔数识别 tar/zip 与压缩格式，tgz 与 zip 混合存在时旧归档仍可被发现、恢复和清理；但加密归档需要当前配置对应的 GPG 密钥/口令才能读取。
- **旧版本生成的归档恢复时按什么方式处理**：旧 manifest 没有 `SOURCE_KIND` 字段，按完整目录归档处理（整体替换目标目录）；新版本生成的单文件/通配符归档写入 `SOURCE_KIND=file` / `glob`，恢复时走按文件合并与逐文件回滚。
- **异地同步是否管理远端保留份数**：`SYNC_TARGETS` 只负责复制当前归档、校验和与 manifest；远端保留策略请通过 `POST_BACKUP_COMMAND` 或远端存储生命周期管理。
- **是否支持增量/去重备份**：当前每次生成完整归档（可用 `STAGING_ENABLED=1` 缩短停服窗口、用 `COMPRESSOR=zstd` 降低体积与耗时）；增量/去重可结合外部工具（如 restic/borg）或自行在钩子中扩展。
- **cron 日志位置不对**：确认 `.env` 中路径；相对路径已锚定 `shell/backup.sh` 所在目录（即 `shell/`），不应再依赖 cron 的 HOME。
