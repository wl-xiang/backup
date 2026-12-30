#!/usr/bin/env python3
"""Render a human-readable Chinese Job Summary for the Build workflow.

Reads run metadata from environment variables, stage timing/exit metadata from
``.ci-logs/<stage>.meta`` (written by ``run_step.sh``), stage logs from
``.ci-logs/<stage>.log`` and build artifacts from ``dist/``.

Writes Markdown to ``$GITHUB_STEP_SUMMARY`` when set; otherwise prints it to
stdout so the summary can be previewed locally without GitHub Actions, e.g.:

    TARGET=bin_linux-arm64 VERSION=dev COMMIT=abc1234 JOB_STATUS=success \\
      STARTED_EPOCH=$(($(date +%s)-42)) \\
      python3 .github/scripts/render_summary.py
"""
from __future__ import annotations

import hashlib
import json
import os
import re
import sys
from datetime import datetime, timedelta, timezone
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
CI_LOGS = ROOT / ".ci-logs"
DIST = ROOT / "dist"

TARGETS = {
    "shell": {
        "label": "Shell 原版（运行检查与测试，并打包 shell/ 目录）",
        "artifact": "backup-shell",
        "stages": ["shell-lint", "shell-test", "package-shell"],
    },
    "bin_linux-amd64": {
        "label": "Linux amd64 可执行程序（静态编译，CGO_ENABLED=0）",
        "artifact": "backup-linux-amd64",
        "stages": ["go-env", "go-vet", "go-test", "build-bin", "smoke-bin"],
    },
    "bin_linux-arm64": {
        "label": "Linux arm64 可执行程序（静态编译，CGO_ENABLED=0）",
        "artifact": "backup-linux-arm64",
        "stages": ["go-env", "go-vet", "go-test", "build-bin", "smoke-bin"],
    },
}

STAGE_INFO = {
    "shell-lint": ("Shell 静态检查", "shellcheck -s sh -e SC2012,SC2094"),
    "shell-test": ("Shell 端到端测试", "shell/tests/run_tests.sh"),
    "package-shell": ("打包 shell/ 目录", "生成 backup-shell-<version>.tar.gz 与 .sha256"),
    "go-env": ("确认 Go 工具链", "go version"),
    "go-vet": ("Go 静态检查", "go vet ./..."),
    "go-test": ("Go 端到端测试", "go test ./...（构建真实二进制黑盒测试）"),
    "build-bin": ("交叉编译目标程序", "CGO_ENABLED=0 GOOS=linux GOARCH=<arch> go build"),
    "smoke-bin": ("产物冒烟检查", "检查文件类型 / 校验可执行版本输出"),
}

STATUS_STYLE = {
    "success": ("✅", "成功"),
    "failure": ("❌", "失败"),
    "cancelled": ("⏹️", "已取消"),
    "skipped": ("⏭️", "已跳过"),
}

ANSI_RE = re.compile(r"\x1b\[[0-9;]*[A-Za-z]")


def env(name: str, default: str = "") -> str:
    return os.environ.get(name, "") or default


def strip_ansi(text: str) -> str:
    return ANSI_RE.sub("", text)


def read_log(stage_id: str) -> str:
    path = CI_LOGS / f"{stage_id}.log"
    if not path.is_file():
        return ""
    try:
        return strip_ansi(path.read_text(encoding="utf-8", errors="replace"))
    except OSError:
        return ""


def read_meta(stage_id: str):
    path = CI_LOGS / f"{stage_id}.meta"
    if not path.is_file():
        return None
    try:
        data = json.loads(path.read_text(encoding="utf-8"))
        return {
            "duration": int(data.get("duration", 0)),
            "rc": int(data.get("rc", 1)),
        }
    except (OSError, ValueError, TypeError):
        return None


def nonempty_lines(text: str):
    return [ln.rstrip() for ln in text.splitlines() if ln.strip()]


def clean_cell(text: str, limit: int = 170) -> str:
    """Make arbitrary log text safe inside a single Markdown table cell."""
    one = " ".join(text.split())
    if len(one) > limit:
        one = one[: limit - 1] + "…"
    one = one.replace("|", "\\|")
    # Keep raw HTML/brackets from breaking table rendering; strip backticks.
    return one.replace("`", "'")


def fmt_duration(seconds: int) -> str:
    seconds = max(0, int(seconds))
    if seconds < 60:
        return f"{seconds} 秒"
    minutes, sec = divmod(seconds, 60)
    if minutes < 60:
        return f"{minutes} 分 {sec} 秒"
    hours, minutes = divmod(minutes, 60)
    return f"{hours} 小时 {minutes} 分 {sec} 秒"


def human_size(num: int) -> str:
    value = float(num)
    for unit in ("B", "KB", "MB", "GB"):
        if value < 1024 or unit == "GB":
            if unit == "B":
                return f"{int(value)} B"
            return f"{value:.1f} {unit}"
        value /= 1024
    return f"{num} B"


def sha256_file(path: Path) -> str:
    digest = hashlib.sha256()
    with path.open("rb") as fh:
        for chunk in iter(lambda: fh.read(1024 * 1024), b""):
            digest.update(chunk)
    return digest.hexdigest()


def collect_artifacts():
    if not DIST.is_dir():
        return [], []
    files = sorted(p for p in DIST.iterdir() if p.is_file())
    primary = [p for p in files if not p.name.endswith(".sha256")]
    checksums = [p for p in files if p.name.endswith(".sha256")]
    return primary, checksums


def summarize_stage(stage_id: str, rc: int, log: str) -> str:
    lines = nonempty_lines(log)
    if rc != 0:
        if not lines:
            return "失败（无日志输出），请查看该步骤的原始日志"
        tail = lines[-1]
        for ln in reversed(lines):
            if re.search(r"(?i)error|fail|错误|失败|refused|mismatch", ln):
                tail = ln
                break
        return clean_cell(tail)
    if stage_id == "go-env":
        return clean_cell(lines[0]) if lines else "Go 可用"
    if stage_id in ("go-vet", "shell-lint"):
        return "无告警" if not lines else f"通过（{len(lines)} 行输出）"
    if stage_id == "go-test":
        hits = [ln for ln in lines if ln.startswith(("ok ", "FAIL", "--- FAIL"))]
        if not hits:
            hits = [ln for ln in lines if ln.startswith("? ")]
        if hits:
            return clean_cell("；".join(hits[-4:]))
        return "通过"
    if stage_id == "shell-test":
        for ln in reversed(lines):
            if re.search(r"\bpassed\b|\bfailed\b", ln):
                return clean_cell(ln)
        return clean_cell(lines[-1]) if lines else "通过"
    if stage_id == "package-shell":
        return "归档已生成，见「构建产物」"
    if stage_id == "build-bin":
        return "可执行文件已生成，见「构建产物」"
    if stage_id == "smoke-bin":
        return clean_cell(lines[-1]) if lines else "通过"
    return clean_cell(lines[-1]) if lines else "通过"


def stage_state(stage_id: str, meta, job_status: str):
    if meta is not None:
        if meta["rc"] == 0:
            return "✅ 成功"
        return "❌ 失败"
    if job_status == "cancelled":
        return "⏹️ 未执行（已取消）"
    if job_status in ("failure", "skipped"):
        return "⏭️ 未执行（前序失败）"
    return "⚪ 未执行"


def failure_section(job_status: str, stages, run_url: str) -> str:
    if job_status == "success":
        return ""
    out = ["## ❌ 失败详情", ""]
    failed = [(sid, meta) for sid, meta in stages if meta is not None and meta["rc"] != 0]
    if failed:
        for sid, meta in failed:
            title, _ = STAGE_INFO[sid]
            out.append(f"### {title}（`{sid}`，退出码 {meta['rc']}）")
            out.append("")
            lines = nonempty_lines(read_log(sid))
            if lines:
                tail = [ln[:400] for ln in lines[-30:]]
                out.append(f"日志末尾 {len(tail)} 行：")
                out.append("")
                out.append("~~~text")
                out.append("\n".join(tail))
                out.append("~~~")
            else:
                out.append("该步骤没有捕获到日志输出。")
            out.append("")
    elif job_status == "cancelled":
        out.append("本次运行被取消，未记录到失败阶段。")
        out.append("")
    else:
        out.append("未记录到具体失败阶段的日志，失败可能发生在 Checkout、Setup Go、Prepare metadata 等前置步骤。")
        if run_url:
            out.append(f"请打开 [运行日志]({run_url}) 查看详细原因。")
        out.append("")
    return "\n".join(out)


def usage_section(target: str, primary_files, checksums) -> str:
    if not primary_files:
        return ""
    artifact = primary_files[0].name
    companion = next((p.name for p in checksums if p.name == f"{artifact}.sha256"), f"{artifact}.sha256")
    out = ["## 🧰 下载与使用", ""]
    out.append("在本次运行页面底部 **Artifacts** 区域下载对应压缩包并解压后：")
    out.append("")
    out.append("```sh")
    out.append(f"sha256sum -c {companion}   # 校验文件完整性（需与 {artifact} 位于同一目录）")
    if target == "shell":
        out.append("mkdir -p backup-shell && tar -xzf " + artifact + " -C backup-shell")
        out.append("cd backup-shell")
        out.append("cp .env.example .env && vi .env    # 至少填写 SOURCE_DIR 与 BACKUP_DIR")
        out.append("chmod +x backup.sh && ./backup.sh --help")
        out.append("```")
        out.append("")
        out.append("压缩包内即 `shell/` 目录内容（脚本、配置模板、测试与文档），不包含 `.env` 与运行时日志。")
    else:
        out.append(f"chmod +x {artifact}")
        out.append(f"./{artifact} --version")
        out.append(f"./{artifact} --doctor   # 需与 .env 放在同一目录，或通过环境变量提供配置")
        out.append("```")
        out.append("")
        out.append("该文件为静态编译的 Linux 可执行程序（`CGO_ENABLED=0`），请在目标架构的 Linux 主机上运行。")
    return "\n".join(out)


def main() -> int:
    target = env("TARGET", "bin_linux-arm64")
    spec = TARGETS.get(target, {
        "label": env("TARGET_LABEL", "未知目标"),
        "artifact": env("ARTIFACT_NAME", "unknown"),
        "stages": [],
    })
    target_label = env("TARGET_LABEL", spec["label"])
    artifact_name = env("ARTIFACT_NAME", spec["artifact"])
    artifact_kind = "Shell 源码/脚本包（tar.gz）" if target == "shell" else "Linux 可执行程序（ELF，静态编译）"

    job_status = env("JOB_STATUS", "unknown")
    icon, status_text = STATUS_STYLE.get(job_status, ("❔", job_status or "未知"))
    success = job_status == "success"

    version = env("VERSION", "unknown")
    commit = env("COMMIT", "unknown")
    build_date = env("BUILD_DATE", "unknown")
    run_number = env("RUN_NUMBER", "")
    run_url = env("RUN_URL", "")
    repository = env("REPOSITORY", "")
    ref_name = env("REF_NAME", "")
    actor = env("ACTOR", "")
    runner = " / ".join(x for x in (env("RUNNER_OS"), env("RUNNER_ARCH")) if x) or "ubuntu-latest"

    now = int(datetime.now(timezone.utc).timestamp())
    try:
        started_epoch = int(env("STARTED_EPOCH", str(now)))
    except ValueError:
        started_epoch = now
    total_seconds = max(0, now - started_epoch)
    bj_tz = timezone(timedelta(hours=8))
    started_bj = datetime.fromtimestamp(started_epoch, bj_tz).strftime("%Y-%m-%d %H:%M:%S")

    primary_files, checksum_files = collect_artifacts()

    # ---- stage evaluation -------------------------------------------------
    stage_ids = spec["stages"]
    stages = [(sid, read_meta(sid)) for sid in stage_ids]

    lines = []
    lines.append(f"# 📦 Backup 构建摘要 · {icon} {status_text}")
    lines.append("")
    if success:
        summary = (
            f"手动触发 `target={target}` → **{target_label}**；"
            f"运行结果 **{icon} {status_text}**，总耗时 **{fmt_duration(total_seconds)}**，"
            f"产物 `{artifact_name}` 已生成，可下载使用。"
        )
    elif job_status == "cancelled":
        summary = (
            f"手动触发 `target={target}` → **{target_label}**；"
            f"运行在 {fmt_duration(total_seconds)} 后被取消，未产出可用构建结果。"
        )
    else:
        summary = (
            f"手动触发 `target={target}` → **{target_label}**；"
            f"运行结果 **{icon} {status_text}**，总耗时 **{fmt_duration(total_seconds)}**，"
            "请查看下方「失败详情」或运行日志。"
        )
    lines.append(f"> **一句话结论：** {summary}")
    lines.append("")

    # ---- configuration ----------------------------------------------------
    lines.append("## ⚙️ 运行配置")
    lines.append("")
    lines.append("| 项目 | 内容 |")
    lines.append("| --- | --- |")
    run_cell = f"[Build #{run_number}]({run_url})" if run_url and run_number else (run_url or "本地模拟")
    lines.append(f"| 工作流运行 | {run_cell} |")
    lines.append("| 触发方式 | 手动触发（`workflow_dispatch`） |")
    if actor:
        lines.append(f"| 触发人 | `{clean_cell(actor)}` |")
    if repository or ref_name:
        lines.append(f"| 仓库 / 分支 | `{clean_cell(repository or '-')}` @ `{clean_cell(ref_name or '-')}` |")
    lines.append(f"| 提交 / 构建版本 | `{clean_cell(commit)}` / `{clean_cell(version)}` |")
    lines.append(f"| 输入参数 `target` | `{clean_cell(target)}` |")
    lines.append(f"| 目标说明 | {clean_cell(target_label)} |")
    lines.append(f"| 产物类型 | {artifact_kind} |")
    lines.append(f"| Artifact 名称 | `{clean_cell(artifact_name)}` |")
    lines.append(f"| 构建时间（UTC） | `{clean_cell(build_date)}` |")
    lines.append(f"| 开始时间（北京时间） | {started_bj}（UTC+8） |")
    lines.append(f"| 运行环境 | {clean_cell(runner)} · `ubuntu-latest` |")
    lines.append(f"| 总耗时 | **{fmt_duration(total_seconds)}** |")
    lines.append("")

    # ---- stages -----------------------------------------------------------
    lines.append("## 🚀 执行情况")
    lines.append("")
    if stages:
        lines.append("| 阶段 | 状态 | 耗时 | 结果摘要 |")
        lines.append("| --- | --- | ---: | --- |")
        for sid, meta in stages:
            title, _ = STAGE_INFO[sid]
            state = stage_state(sid, meta, job_status)
            if meta is None:
                lines.append(f"| {title}（`{sid}`） | {state} | — | — |")
            else:
                detail = summarize_stage(sid, meta["rc"], read_log(sid))
                lines.append(
                    f"| {title}（`{sid}`） | {state} | {fmt_duration(meta['duration'])} | {detail} |"
                )
        lines.append("")
        lines.append("各阶段均通过各自脚本/命令的退出码判定；日志完整保存在工作流对应步骤中。")
    else:
        lines.append("未识别的 `target` 输入，无法列出阶段状态。")
    lines.append("")

    # ---- artifacts --------------------------------------------------------
    lines.append("## 📦 构建产物")
    lines.append("")
    if primary_files:
        lines.append("| 产物文件 | 大小 | SHA-256 |")
        lines.append("| --- | ---: | --- |")
        for path in primary_files:
            try:
                size = human_size(path.stat().st_size)
                digest = sha256_file(path)
            except OSError as exc:
                size, digest = "—", f"读取失败：{exc}"
            lines.append(f"| `{path.name}` | {size} | `{digest}` |")
        lines.append("")
        if checksum_files:
            names = "、".join(f"`{p.name}`" for p in checksum_files)
            lines.append(f"已同时生成校验文件：{names}（内容格式与 `sha256sum -c` 兼容）。")
        else:
            lines.append("未找到 `.sha256` 校验文件，请检查打包/编译步骤。")
        lines.append("")
        lines.append(f"下载位置：本次运行页面底部 **Artifacts** → `{artifact_name}`。")
    else:
        if success:
            lines.append("⚠️ 工作流显示成功，但 `dist/` 中未找到构建产物，请检查打包/编译步骤。")
        else:
            lines.append("本次运行未生成构建产物。")
    lines.append("")

    lines.append(usage_section(target, primary_files, checksum_files))
    if primary_files:
        lines.append("")

    fail_md = failure_section(job_status, stages, run_url)
    if fail_md:
        lines.append(fail_md.rstrip())
        lines.append("")

    lines.append("---")
    lines.append(
        f"<sub>由 `.github/scripts/render_summary.py` 自动生成 · 汇总时间 {datetime.now(bj_tz).strftime('%Y-%m-%d %H:%M:%S')}（北京时间）</sub>"
    )
    lines.append("")

    output = "\n".join(lines)
    summary_path = os.environ.get("GITHUB_STEP_SUMMARY")
    if summary_path:
        with open(summary_path, "a", encoding="utf-8") as fh:
            fh.write(output)
    else:
        sys.stdout.write(output)
    return 0


if __name__ == "__main__":
    sys.exit(main())