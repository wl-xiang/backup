# backup

Linux 服务器通用备份与恢复脚本。可在 `sh`（dash / BusyBox ash）与 `bash` 下运行，适配新旧各版本 Linux 发行版。通过 `.env` 文件或环境变量配置，无需改动脚本即可适配不同业务。

## 特性

- **POSIX 兼容**：仅使用标准语法与基础命令（`local` 是 dash / BusyBox / bash / ksh / zsh 均支持的扩展，用于隔离函数内变量）。
- **配置与逻辑分离**：所有可变参数通过 `.env` / 环境变量注入，脚本本体零修改复用。`.env` 在子 shell 中加载，无法触碰脚本内部状态；`.env` 中任何命令失败或语法错误都会直接终止运行并提示。
- **路径规范化**：`SOURCE_DIR` / `BACKUP_DIR` / `LOG_DIR` 先按脚本目录解析为绝对路径，再做词法规范化（解析 `.`、`..`、重复 `/`），配置笔误不会静默扩大操作范围。
- **生命周期钩子**：备份与恢复各有 `PRE_*_COMMAND` / `POST_*_COMMAND` 两组钩子，每组支持一条基础命令和最多 10 条编号命令（`_1` 到 `_10`）。钩子在隔离子 shell 中执行，失败仅告警不中断，失败时会把钩子最后几行输出回显到终端。
- **并发锁**：优先使用内核 `flock`（进程退出即自动释放，不存在失效锁）；不支持 `flock` 的文件系统自动回退到 `mkdir` 锁，并通过原子重命名接管失效锁。
- **归档原子落盘**：归档先写入临时名（`*.part.<pid>`），通过 `tar -tzf` 校验后才重命名为最终文件名。被中断的运行不会留下"看起来有效"的半成品，也不会占用保留配额。
- **完整性校验**：每份归档生成 `.sha256` 校验文件；恢复前校验校验和与归档可读性，损坏的归档自动跳过并回退到上一份。
- **安全恢复**：解压到目标同文件系统的临时目录 → 旧数据重命名挪开 → 新数据原子重命名就位 → 成功后才删除旧数据；任一步失败自动回滚。拒绝恢复到根目录和一级目录。
- **可选预同步模式**（`STAGING_ENABLED=1`）：服务在线时先用 `rsync` 完成大部分拷贝，只在最后一次增量同步期间停服，停服窗口从"完整压缩时间"缩短到"增量同步时间"。
- **滚动清理**：按文件名（时间戳）保留最新 N 份备份、日志与恢复前快照；不可读的归档不计数、不删除，仅告警。
- **可观测性**：日志包含条目数、归档大小与总耗时；`--quiet` 可静默 INFO 输出；`--verify` 可对归档做全量读取校验。

## 项目结构

```
.
├── backup.sh          # 核心备份 / 恢复脚本（POSIX）
├── .env.example       # 配置模板（复制为 .env 后修改）
├── Makefile           # make check（shellcheck + 测试）
├── tests/run_tests.sh # 端到端测试（无需框架，sh 直接运行）
├── .gitignore         # 忽略 .env 与 logs/
├── docs/review/       # 代码审查报告与修复记录
└── README.md          # 项目说明
```

运行后会在配置目录下生成备份包与日志：

```
{BACKUP_DIR}/{PREFIX}_backup_{YYYYMMDD_HHMMSS}.tar.gz           # 备份压缩包
{BACKUP_DIR}/{PREFIX}_backup_{YYYYMMDD_HHMMSS}.tar.gz.sha256   # 校验和
{BACKUP_DIR}/{PREFIX}_backup_before_restore_{时间戳}.tar.gz    # 恢复前安全快照（可选）
{BACKUP_DIR}/.staging/                                         # 预同步副本（STAGING_ENABLED=1）
{LOG_DIR}/{PREFIX}_backup_{YYYYMMDD_HHMMSS}.log                 # 备份运行日志
{LOG_DIR}/{PREFIX}_restore_{YYYYMMDD_HHMMSS}.log                # 恢复运行日志
{LOG_DIR}/.{PREFIX}.lock                                       # 运行锁文件（flock）
```

## 快速开始

1. 复制配置模板并填写必填项：

   ```sh
   cp .env.example .env
   vi .env
   ```

2. 编辑 `.env`，至少填写 4 个必填变量（服务停止命令、源数据目录、备份目录、服务启动命令）：

   ```sh
   STOP_COMMAND="systemctl stop myapp"
   START_COMMAND="systemctl start myapp"
   SOURCE_DIR="/opt/myapp/data"
   BACKUP_DIR="/var/backups/myapp"
   ```

3. 赋予执行权限并运行备份：

   ```sh
   chmod +x backup.sh
   ./backup.sh
   ```

4. （可选）加入定时任务，每天凌晨 2:30 执行：

   ```sh
   crontab -e
   # 添加：
   30 2 * * * /path/to/backup.sh
   ```

## 使用方式

```
./backup.sh                                  # 执行备份
./backup.sh --restore-latest                 # 恢复最新可用备份
./backup.sh --restore-latest --target-dir /new/path
                                             # 恢复到指定目录
./backup.sh --restore-file FILE --yes        # 恢复指定归档（非交互）
./backup.sh --verify                         # 全量读取并校验最新归档
./backup.sh --verify-all                     # 校验所有归档
```

| 选项 | 说明 |
| --- | --- |
| `--restore-latest` | 将 `BACKUP_DIR` 中最新的**可读**备份恢复到 `SOURCE_DIR`（交互式，带完整性预检与失败回滚）。最新归档损坏时会告警并自动改用上一份。 |
| `--restore-file <文件>` / `--restore-file=<文件>` | 恢复指定的归档文件（绝对路径，或相对当前工作目录）。 |
| `--verify` / `--verify-all` | 对最新 / 全部归档执行校验和校验与完整解压读取，输出 `OK` / `FAIL`，任一失败退出码为 1。不修改任何数据。 |
| `--target-dir <目录>` / `--target-dir=<目录>` | 覆盖 `SOURCE_DIR`，对备份和恢复模式均生效（最高优先级；相对路径相对当前工作目录）。 |
| `-y`, `--yes` | 非交互恢复：跳过两步确认，始终先做恢复前安全快照。适合自动化恢复演练。 |
| `-q`, `--quiet` | 终端不输出 INFO 行（WARN / ERROR 仍输出，日志文件仍完整记录）。 |
| `-h`, `--help` | 显示完整帮助并退出。 |

### 退出码

| 退出码 | 含义 |
| --- | --- |
| `0` | 成功 |
| `1` | 运行时故障 |
| `2` | 命令行用法错误 |
| `3` | 恢复被用户取消 |

## 配置说明

所有变量遵循优先级：**系统环境变量 > `.env` 文件 > 内置默认值**。已存在的系统环境变量不会被 `.env` 覆盖（包括设置为空值的情况），支持运行时临时覆写。

相对路径（`SOURCE_DIR`、`BACKUP_DIR`、`LOG_DIR`）在配置中一律相对**脚本所在目录**解析；`--target-dir` 的相对路径相对**当前工作目录**解析（符合命令行直觉）。解析后统一做词法规范化：`/opt/app/../data` 会变成 `/opt/data`，因此根目录保护、嵌套检查等基于路径的判断都以真实路径为准。

**兼容别名**：旧的短名 `STOP_CMD`、`START_CMD`、`SRC_DIR`、`PRE_BACKUP_CMD`、`POST_BACKUP_CMD` 仍然可用（已废弃）；当新旧同时设置时，全称优先。

| 变量 | 必填 | 默认值 | 说明 |
| --- | :---: | --- | --- |
| `STOP_COMMAND` | 是（备份） | — | 停止服务的命令；恢复时若已配置也会先停服 |
| `START_COMMAND` | 是（备份） | — | 启动服务的命令；恢复时若配了 `STOP_COMMAND` 则必填 |
| `SOURCE_DIR` | 是 | — | 待备份/恢复的源数据目录（相对脚本目录或绝对路径，自动规范化） |
| `BACKUP_DIR` | 是 | — | 备份压缩包存放目录（不存在自动创建）。默认不得位于 `SOURCE_DIR` 内，见 `ALLOW_BACKUP_INSIDE_SOURCE` |
| `PRE_BACKUP_COMMAND` | 否 | — | 备份前置钩子：加锁后、停服与打包前执行（如数据库导出、GC） |
| `PRE_BACKUP_COMMAND_1..10` | 否 | — | 前置钩子的编号扩展，按 `_1` 到 `_10` 升序在 `PRE_BACKUP_COMMAND` 之后执行 |
| `POST_BACKUP_COMMAND` | 否 | — | 备份后置钩子：归档校验通过、启服之后、滚动清理之前执行（如收尾清理） |
| `POST_BACKUP_COMMAND_1..10` | 否 | — | 后置钩子的编号扩展，规则同前置编号钩子 |
| `PRE_RESTORE_COMMAND` | 否 | — | 恢复前置钩子：确认之后、停服之前执行（如对在线库做最后一次导出） |
| `PRE_RESTORE_COMMAND_1..10` | 否 | — | 恢复前置钩子的编号扩展 |
| `POST_RESTORE_COMMAND` | 否 | — | 恢复后置钩子：新数据就位、服务启动之后执行（如索引重建、健康检查） |
| `POST_RESTORE_COMMAND_1..10` | 否 | — | 恢复后置钩子的编号扩展 |
| `MAX_BACKUPS` | 否 | `30` | 备份包与日志各自保留的最大份数（正整数） |
| `MAX_PRE_RESTORE_SNAPSHOTS` | 否 | `3` | 恢复前安全快照保留份数（非负整数，`0` 表示不做快照） |
| `BACKUP_PREFIX` | 否 | `app` | 备份包、日志文件名前缀，也是锁文件名的一部分（不得含 `/` 或通配符） |
| `LOG_DIR` | 否 | `./logs/` | 日志与运行锁目录（不存在自动创建）。默认不得位于 `SOURCE_DIR` 内 |
| `STAGING_ENABLED` | 否 | `0` | `1` 启用预同步模式，需要 `rsync` 和一份源目录大小的额外空间 |
| `STRICT_TAR` | 否 | `0` | `1` 时 `tar` 输出任何非忽略级别的消息（如权限不足）都视为失败并丢弃归档 |
| `LOCK_IMPL` | 否 | `auto` | 锁实现：`auto`（优先 `flock`，不可用时回退 `mkdir`）、`flock`、`mkdir` |
| `ALLOW_TOP_LEVEL_RESTORE` | 否 | `0` | `1` 允许恢复到 `/opt` 这类一级目录；默认拒绝 |
| `ALLOW_BACKUP_INSIDE_SOURCE` | 否 | `0` | `1` 允许 `BACKUP_DIR` / `LOG_DIR` 位于 `SOURCE_DIR` 内，此时它们会被排除在归档和预同步之外 |

压缩速度：GNU tar 会读取 `GZIP` 环境变量，例如 `GZIP=-1 ./backup.sh` 以压缩率换取速度（BusyBox tar 不支持）。

### 钩子说明

- **执行顺序**
  - 备份模式：加锁 → 磁盘空间检查 → 前置钩子 → 停服 → 打包 → 校验 → 启服 → 后置钩子 → 滚动清理。
  - 恢复模式：校验归档 → 加锁 → 确认 → 恢复前置钩子 → 停服 → 恢复前快照 → 安全换入 → 启服 → 恢复后置钩子 → 快照清理。
  - 备份前置钩子位于停服之前，因此需要服务在线的操作（如 `mysqldump` / `pg_dump`）可以放在这里；恢复后置钩子位于启服之后，适合健康检查。
- **每组最多 11 条命令**：`PRE_BACKUP_COMMAND` / `POST_BACKUP_COMMAND` 等为基础命令（最先执行），`_1` 到 `_10` 为编号扩展，按序号从小到大依次执行。
- **空项跳过**：序号项未配置或为空时直接跳过，继续执行后续已配置的命令，不会中断整条钩子链；序号允许不连续（如只配 `_1` 和 `_7`）。
- **隔离执行**：每条钩子在独立子 shell 中运行，无法修改脚本内部状态；钩子内的 `exit` 只结束该条钩子。钩子可以引用脚本变量，例如 `PRE_BACKUP_COMMAND="dump.sh $SOURCE_DIR"`。
- **失败语义**：单条钩子返回非 0 仅记录 `[WARN]`、返回码与钩子最后 20 行输出并继续后续命令，**不会**中断备份/恢复或钩子链；停服 / 启服命令仍按原有严格策略执行（停服失败会中止）。
- **作用范围**：备份钩子只在备份模式执行，恢复钩子只在恢复模式执行。
- 钩子自身的 stdout / stderr 会按执行顺序追加写入当次运行日志文件。

## 备份工作流程

脚本严格按「校验 → 加锁 → 预检 → 前置钩子 → 停服 → 打包 → 校验 → 启服 → 后置钩子 → 清理」顺序执行，任一步失败走对应兜底分支：

1. **前置校验**：加载配置 → 解析并规范化路径 → 检查必填项 → 校验 `MAX_BACKUPS`、`MAX_PRE_RESTORE_SNAPSHOTS`、`BACKUP_PREFIX` → 校验源目录存在 → 自动创建备份/日志目录 → 检查 `BACKUP_DIR` / `LOG_DIR` 是否嵌套在 `SOURCE_DIR` 内。
2. **获取锁**：优先在 `LOG_DIR/.{PREFIX}.lock` 上取 `flock`；文件系统不支持时回退到 `LOG_DIR/.{PREFIX}_run.lock` 目录锁。已有存活进程持锁则报错退出，失效锁自动清除后重试。
3. **磁盘空间检查**：用 `du` / `df` 对比源目录大小与备份目录剩余空间（预同步模式下再加一份副本大小），不足时告警。
4. **前置钩子**：执行 `PRE_BACKUP_COMMAND` 链。失败仅告警，不中断。
5. **（可选）预同步**：`STAGING_ENABLED=1` 时在服务仍在线的情况下用 `rsync -a --delete` 把数据镜像到 `BACKUP_DIR/.staging/`。
6. **停止服务**：执行 `STOP_COMMAND` 并校验返回码。失败则尝试启动服务、释放锁后报错退出，不进入备份。
7. **数据备份**：`tar -zcf` 按源目录 basename 打包（保证归档可移植性），输出到临时文件 `*.part.<pid>`。预同步模式下先做最后一次增量同步并**立即启服**，再从副本打包。
8. **完整性校验**：对临时文件执行 `tar -tzf`，记录条目数。`tar` 返回非 0 但归档可读时：仅含"文件在读取时被修改"之类的非致命消息 → 告警保留；含其他消息（如权限不足）→ 默认告警保留，`STRICT_TAR=1` 时丢弃归档并失败。校验失败 → 删除临时文件、启服、报错退出，不执行钩子与清理。
9. **原子落盘**：校验通过后把临时文件重命名为最终文件名，并生成 `.sha256` 校验文件。
10. **启动服务**：执行 `START_COMMAND`。失败仅输出告警，不影响已生成的备份。
11. **后置钩子**：执行 `POST_BACKUP_COMMAND` 链。失败仅告警，不中断。
12. **滚动清理**：仅备份成功后执行，对备份包、日志、恢复前快照分别按各自上限保留最新 N 份。

## 恢复工作流程（`--restore-latest` / `--restore-file`）

将备份归档恢复到 `SOURCE_DIR`。交互式流程；若配置了 `STOP_COMMAND` / `START_COMMAND`，会在改数据前停服、结束后启服。传入 `--yes` 可跳过交互。

1. **校验归档**：`--restore-latest` 从新到旧逐个检查归档（跳过 `before_restore` 快照），取第一份 `tar -tzf` 可读的归档，损坏的归档会以 `[WARN]` 报告并跳过；`--restore-file` 只检查指定文件。随后校验 `.sha256`（存在时）。以上全部在加锁、停服之前完成。
2. **获取锁**：防止恢复进行中并发备份。
3. **确认恢复**：打印备份路径与恢复目标，询问确认。输入 `y` 或 `yes` 继续；其他输入取消并以退出码 `3` 结束（此时尚未停服）。`--yes` 跳过此步。
4. **选择现有数据处理方式**：
   - `1` — 直接覆盖现有数据目录（仍走「挪开旧数据 → 写入新数据 → 成功后删旧」的可回滚顺序）。
   - `2` — 先将当前数据备份为 `{PREFIX}_backup_before_restore_{时间戳}.tar.gz`，再覆盖。快照按 `MAX_PRE_RESTORE_SNAPSHOTS` 滚动保留（默认 3 份，`0` 表示不做快照），**不计入** `MAX_BACKUPS`。`--yes` 始终采用此选项。
   - `3` — 取消。
   - 输入非 `1` 非 `2` 的值均视为 `3`（取消）。
5. **恢复前置钩子**：执行 `PRE_RESTORE_COMMAND` 链（停服之前，服务仍在线）。
6. **停服**（若配置了 `STOP_COMMAND`；未配置则告警后继续）。
7. **安全换入**：
   - 在 `SOURCE_DIR` 的**父目录**中创建隐藏临时目录（与目标同一文件系统，保证最后的移动是原子重命名，也不占用 `/tmp` 空间）；
   - 解压到临时目录并确认非空；
   - 旧 `SOURCE_DIR` 重命名挪到一侧（`{SOURCE_DIR}.pre_restore.$$`）；
   - 新数据重命名就位（单顶层目录直接替换；多顶层条目全部移入 `SOURCE_DIR`）；
   - 全部成功后才删除临时目录与挪开的旧数据；
   - 任一步失败：自动把旧数据挪回原位，报错退出（`trap` 负责启服与解锁）；
   - 进程被 `kill -9` 等无法执行 `trap` 的情况：下次运行若发现 `{SOURCE_DIR}.pre_restore.*` 遗留目录，会拒绝继续并要求人工确认，绝不静默覆盖。
8. **启服 → 恢复后置钩子 → 快照清理**。

恢复默认读取配置中的 `SOURCE_DIR` 和 `BACKUP_DIR`。如需恢复到其他位置或指定归档：

```sh
# 通过 CLI 参数（最高优先级；相对路径相对当前工作目录）
./backup.sh --restore-latest --target-dir /opt/myapp/data_restored

# 通过系统环境变量
SOURCE_DIR=/opt/myapp/data_restored ./backup.sh --restore-latest

# 恢复指定归档，非交互
./backup.sh --restore-file /var/backups/app/app_backup_20260101_020000.tar.gz --yes
```

### 恢复目标保护

脚本拒绝以下恢复目标，并且**在任何文件系统操作之前**拒绝：

- 根目录 `/`；
- 一级目录（如 `/opt`、`/var`、`/home`），除非显式设置 `ALLOW_TOP_LEVEL_RESTORE=1`；
- 规范化后等于 `BACKUP_DIR` 或 `LOG_DIR` 的目录。

路径规范化保证 `/opt/app/..` 这类写法在判断前已被折叠为 `/opt`，因此无法绕过保护。

## 异常与兜底

`trap ... EXIT` 捕获正常退出、报错退出与中断信号（`HUP` / `INT` / `TERM`，分别以 129 / 130 / 143 退出）。退出时先清理未完成的临时归档（`*.part.<pid>`）、解压临时目录与 staging 副本，再尝试启服（若 `STOP_COMMAND` 曾实际执行），最后释放运行锁——任何退出路径都不会把服务留在停止状态、留下半成品归档或持有关锁。恢复中断导致旧数据被挪到 `*.pre_restore.*` 时，若目标目录已不存在会自动挪回，否则报错并保留现场。

所有由脚本执行的命令（停服 / 启服 / 钩子 / `tar` / `rsync`）都会关闭锁文件描述符，因此子进程或守护进程不会意外继承锁。

分级失败策略（备份模式）：

| 场景 | 行为 |
| --- | --- |
| 已有存活实例持锁 | 不执行任何操作；报错退出 |
| `BACKUP_DIR` / `LOG_DIR` 位于 `SOURCE_DIR` 内且未显式放行 | 不执行任何操作；报错退出 |
| 停服失败 | 不执行备份；尝试启服；释放锁；报错退出 |
| 打包/校验失败 | 删除临时文件；启服；释放锁；报错退出；不执行清理 |
| `tar` 非致命告警 | 归档保留并告警；`STRICT_TAR=1` 时视为失败 |
| 启服失败 | 仅输出告警；备份已生效；脚本正常结束 |
| 前置/后置钩子失败 | 仅记录 `[WARN]`、返回码与钩子输出；继续主流程 |
| 清理失败 | 不影响主流程；记录告警日志 |
| 运行中被信号中断 | 删除临时文件；启服；释放锁；以信号对应退出码退出 |

分级失败策略（恢复模式）：

| 场景 | 行为 |
| --- | --- |
| 没有任何可读归档 | 停服前拒绝；不碰现有数据 |
| 校验和不匹配 | 停服前拒绝；不碰现有数据 |
| 恢复目标为根目录 / 一级目录 | 停服前拒绝；不碰现有数据 |
| 停服失败 | 不改数据；尝试启服；解锁；报错退出 |
| 挪开旧数据失败 | 保留旧数据原位；解压临时目录清理；报错退出 |
| 新数据就位失败 | 旧数据自动挪回；报错退出；启服 |

## 滚动清理

- **匹配规则**：备份包匹配 `{PREFIX}_backup_*.tar.gz`，日志匹配 `{PREFIX}_backup_*.log`，恢复日志匹配 `{PREFIX}_restore_*.log`，恢复前快照匹配 `{PREFIX}_backup_before_restore_*.tar.gz`，各自按上限保留。
- **排序规则**：按文件名字典序倒序排列（文件名含时间戳，字典序等同于时间序），不依赖文件 mtime。
- **执行时机**：备份与恢复成功后分别执行，避免失败时误删历史可用备份。同一秒内的多次运行会自动追加 `_2`、`_3` 后缀，不会互相覆盖。
- **不可读归档**：没有校验和 sidecar 且无法通过 `tar -tzf` 的归档**不计数、不自动删除**，每次清理都会以 `[WARN]` 提示手工处理；带 sidecar 的归档视为创建时已校验，清理时不再重复全量解压。这样半成品永远不会把有效备份挤出保留窗口，同时避免每次备份都解压全部历史归档。

## 日志

- **每轮备份一个独立日志文件**：文件名与备份包一一对应（`{PREFIX}_backup_{YYYYMMDD_HHMMSS}.log`），共用同一时间戳。注册为 cron 每天执行时，每天写入的是**当天新建的日志文件**，不会追加到同一个文件。
- **恢复日志按次命名**：`{PREFIX}_restore_{YYYYMMDD_HHMMSS}.log`，不再被下一次恢复清空，便于追溯恢复历史。
- **写入方式**：每条日志先写入日志文件，再输出到终端：`INFO` 走 stdout，`WARN` / `ERROR` 走 stderr，便于 cron 分别收集。
- **内容**：包含源目录、归档路径、归档条目数与大小、总耗时；`tar`、停服 / 启服命令和钩子的输出也会追加到日志。
- **数量上限**：备份日志、备份包与恢复日志各自按 `MAX_BACKUPS` 保留（默认 30 份），恢复前快照按 `MAX_PRE_RESTORE_SNAPSHOTS` 保留。
- **没有按大小的上限**：轮转只看份数，不看单个日志体积。如钩子输出量极大，需自行在钩子内控制输出。

## 使用示例

**运行时覆写参数**（不改 `.env`）：

```sh
MAX_BACKUPS=10 BACKUP_PREFIX=db ./backup.sh
```

**配置钩子**（`.env` 中，多步前置导出 + 编号扩展）：

```sh
PRE_BACKUP_COMMAND="mysqldump --single-transaction mydb > /var/tmp/mydb.sql"
PRE_BACKUP_COMMAND_1="tar -zcf /var/tmp/mydb.sql.tar.gz -C /var/tmp mydb.sql"
PRE_BACKUP_COMMAND_2="rm -f /var/tmp/mydb.sql"
POST_BACKUP_COMMAND="rm -rf /var/tmp/cache"
POST_BACKUP_COMMAND_1="find /var/tmp -name '*.tmp' -mtime +7 -delete"
```

**配置恢复钩子**（`.env` 中）：

```sh
PRE_RESTORE_COMMAND="mysqldump --single-transaction mydb > /var/tmp/mydb_before_restore.sql"
POST_RESTORE_COMMAND="curl -fsS http://127.0.0.1:8080/health || exit 1"
```

**缩短停服窗口**（大目录）：

```sh
STAGING_ENABLED=1 ./backup.sh
```

**定期恢复演练**（恢复到临时目录并校验，不影响线上数据）：

```sh
./backup.sh --restore-latest --target-dir /var/tmp/restore_drill --yes \
  && diff -r /opt/myapp/data /var/tmp/restore_drill
```

**校验所有归档可完整读取**：

```sh
./backup.sh --verify-all
```

**查看最新日志**：

```sh
ls -t logs/*.log | head -1 | xargs less
```

## 开发与测试

```sh
make check   # shellcheck + 端到端测试
make test    # 仅端到端测试（sh tests/run_tests.sh，无需安装任何框架）
```

测试在临时目录中运行脚本的私有副本（不会读取仓库里的 `.env`），覆盖：备份与校验和、恢复（覆盖 / 先快照 / 取消 / 指定归档 / 多条目归档 / 单文件归档 / 相对路径）、回退到上一份可读归档、校验和不匹配拒绝、根目录与一级目录保护、`..` 路径折叠、`BACKUP_DIR` 嵌套检查与排除、保留策略（含不可读归档不计数）、`flock` 与 `mkdir` 两种锁、`.env` 优先级与失败即终止、钩子链顺序 / 失败告警 / 输出回显、恢复钩子、信号中断清理、`STAGING_ENABLED`、参数校验与退出码。

## 兼容性

- 语法：POSIX `sh`，另使用 `local`（dash / BusyBox ash / bash / ksh / zsh 均支持）。
- 命令：`tar -zcf`/`-zxf`/`-tzf` 搭配 `-C`、`mktemp`、`flock`（可选，缺失时自动回退 `mkdir` 锁）、`rsync`（仅 `STAGING_ENABLED=1` 时需要）、`sha256sum` 或 `shasum -a 256`（可选，缺失时跳过校验和）。
- `tar --exclude` 仅在 `ALLOW_BACKUP_INSIDE_SOURCE=1` 时使用（GNU tar 与 BusyBox tar 均支持）。
- 已在 dash、bash 与 BusyBox ash 下通过全部端到端测试。

## 常见问题

- **报错 "missing required config"**：`.env` 中有必填变量留空，按提示补齐。
- **报错 "failed to load .env"**：`.env` 中有语法错误或某个命令返回非 0。`.env` 是被 shell 直接执行的，请检查其中的引号、`$(...)` 和命令。
- **报错 "inside SOURCE_DIR and would be archived on every run"**：`BACKUP_DIR` 或 `LOG_DIR` 位于 `SOURCE_DIR` 内，每份归档都会包含之前所有归档。把目录移出去，或设置 `ALLOW_BACKUP_INSIDE_SOURCE=1` 让脚本自动排除它们。
- **报错 "refusing to restore into top-level directory"**：恢复目标规范化后是一级目录（如 `/opt`）。检查 `SOURCE_DIR` 是否漏写了子目录；确需恢复到一级目录时设置 `ALLOW_TOP_LEVEL_RESTORE=1`。
- **cron 日志文件太多/太大**：备份日志与恢复日志各自按 `MAX_BACKUPS`（默认 30 份）滚动删除，无需手动清理；如需保留更多天数，调大该值即可。没有按大小的轮转，钩子内请控制输出量。
- **钩子没有生效**：确认变量名拼写（`PRE_BACKUP_COMMAND` / `POST_BACKUP_COMMAND` / `PRE_RESTORE_COMMAND` / `POST_RESTORE_COMMAND`，编号扩展为 `..._1` 到 `..._10`），并且使用对应模式的钩子（备份钩子不会在恢复模式执行，反之亦然）。
- **钩子中途一条失败，后面的还执行吗**：执行。失败仅记录 `[WARN]`，链中后续命令与主流程都继续；空项同样只跳过自身。
- **钩子失败导致备份失败了吗**：没有。钩子失败仅记录 `[WARN]` 并继续；只有停服 / 打包 / 校验失败才会中止备份。
- **日志中出现 "skipping unreadable archive in retention"**：备份目录里有一份无法读取的归档（通常是磁盘写满或进程被 `kill -9` 后残留）。脚本不会把它当作有效备份，也不会自动删除；确认后手工删除即可。带 `.sha256` sidecar 的归档在清理时被视为创建时已校验，不再重复解压检查。
- **报错 "found leftover from an interrupted restore"**：上一次恢复被 `kill -9` 等强制中断，原数据留在 `{SOURCE_DIR}.pre_restore.*`。确认内容后手工挪回或清理，再重新恢复。
- **日志中出现 "tar exited with code 1 and reported N non-trivial message(s)"**：归档可读，但 `tar` 报告了权限不足之类的消息，部分文件可能没有进入归档。查看当次日志确认；若需要严格保证完整，设置 `STRICT_TAR=1`。
- **报错 "source directory does not exist"**：`SOURCE_DIR` 路径不存在或不是目录（相对路径以脚本目录为基准，`..` 会被折叠）。
- **报错 "MAX_BACKUPS must be a positive integer"**：`MAX_BACKUPS` 必须为 ≥ 1 的整数。
- **报错 "backup directory does not exist"**（恢复）：`BACKUP_DIR` 中需已有备份归档。
- **报错 "another instance is already running"**：已有备份/恢复在执行；等待结束或确认进程已死后重跑。使用 `mkdir` 锁回退方案时，极端情况下 PID 可能被无关进程复用，此时需手工删除 `LOG_DIR/.{PREFIX}_run.lock`。
- **报错 "checksum mismatch, refusing to restore"**：归档内容与 `.sha256` 不一致（传输损坏、被修改等）。用 `--verify-all` 找出所有损坏归档，换一份完好的归档恢复。
- **报错 "no readable backup archive found"**：目录中没有一份归档能通过 `tar -tzf`，日志中列出了每份被跳过的归档及原因。
- **报错 "STOP_COMMAND is set but START_COMMAND is empty"**：恢复前要停服就必须同时能启服，补齐 `START_COMMAND`。
- **备份/日志目录不存在**：脚本会自动递归创建，无需手动建立。
- **首次运行**：正常生成备份、校验和与日志，无历史时跳过清理。
- **启服告警但备份成功**：检查 `START_COMMAND` 是否正确；归档已生成且通过校验。
- **恢复被取消**：重新运行，在确认提示输入 `y`/`yes`，在操作提示输入 `1` 或 `2`；或加 `--yes` 非交互执行。
- **cron 日志位置不对**：确认 `.env` 中路径；相对路径已锚定脚本目录，不应再依赖 cron 的 HOME。
