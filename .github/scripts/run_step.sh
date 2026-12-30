#!/usr/bin/env bash
# Usage: run_step.sh <id> <label> <log-path> -- <command...>
#
# Runs one build/test stage, streams its output to both the terminal and a log
# file, and records timing/exit-code metadata under .ci-logs/<id>.meta so that
# render_summary.py can report each stage accurately even after a failure.
set -uo pipefail

if [ "$#" -lt 5 ] || [ "${4:-}" != "--" ]; then
  echo "usage: $0 <id> <label> <log-path> -- <command...>" >&2
  exit 2
fi

id="$1"
label="$2"
log="$3"
shift 4

mkdir -p .ci-logs "$(dirname "$log")"
start="$(date +%s)"
printf '\n▶ %s\n' "$label"

set +e
"$@" 2>&1 | tee "$log"
rc="${PIPESTATUS[0]}"
set -e

end="$(date +%s)"
dur="$((end - start))"
printf '{"id":"%s","start":%s,"end":%s,"duration":%s,"rc":%s}\n' \
  "$id" "$start" "$end" "$dur" "$rc" > ".ci-logs/${id}.meta"

if [ "$rc" -ne 0 ]; then
  printf '\n✖ 步骤失败：%s（退出码 %s，耗时 %ss）\n' "$label" "$rc" "$dur"
else
  printf '\n✔ 步骤完成：%s（耗时 %ss）\n' "$label" "$dur"
fi
exit "$rc"
