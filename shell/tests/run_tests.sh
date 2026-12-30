#!/bin/sh
# ----------------------------------------------------------------------------
#  End-to-end tests for backup.sh.
#  Plain POSIX sh, no test framework needed:   ./tests/run_tests.sh
#  Each test runs a private copy of backup.sh in a temporary directory
#  (so the repository .env is never read) and asserts on exit codes, output
#  and the files left behind.
#
#  `local` is supported by dash, busybox ash, bash, ksh and zsh.
#  shellcheck shell=sh disable=SC3043,SC2010,SC2126,SC2034
# ----------------------------------------------------------------------------
set -u

ROOT=$(cd "$(dirname "$0")/.." && pwd)
SRC="$ROOT/backup.sh"
TMP=$(mktemp -d 2>/dev/null) || { echo "cannot create temp dir" >&2; exit 1; }
trap 'rm -rf "$TMP"' EXIT
PASS=0
FAIL=0
N=0

ok() { PASS=$((PASS + 1)); printf 'ok   %2d  %s\n' "$N" "$1"; }
ko() { FAIL=$((FAIL + 1)); printf 'FAIL %2d  %s\n         %s\n' "$N" "$1" "$2"; }

# check NAME EXPECTED ACTUAL
check() {
    if [ "$2" = "$3" ]; then ok "$1"; else ko "$1" "expected [$2], got [$3]"; fi
}

# new_env: fresh sandbox with backup.sh, data/ and logs/, prints its path.
new_env() {
    local d
    d=$(mktemp -d "$TMP/case.XXXXXX")
    cp "$SRC" "$d/backup.sh"
    mkdir -p "$d/data/sub" "$d/logs" "$d/backups"
    echo v1 >"$d/data/a.txt"
    echo v2 >"$d/data/sub/b.txt"
    printf '%s' "$d"
}

# run_case DIR [ARGS...] with the standard config; stdin is /dev/null unless
# the caller provides input through STDIN_TEXT.
run_case() {
    local d="$1"; shift
    STOP_COMMAND="${STOP_COMMAND:-true}" START_COMMAND="${START_COMMAND:-true}" \
    SOURCE_DIR="${SOURCE_DIR:-$d/data}" BACKUP_DIR="${BACKUP_DIR:-$d/backups}" \
    LOG_DIR="${LOG_DIR:-$d/logs}" \
        "$d/backup.sh" "$@" </dev/null 2>&1
}

count_files() { ls -1 "$@" 2>/dev/null | wc -l | tr -d '[:space:]'; }

# ----------------------------------------------------------------------------
N=$((N + 1)); d=$(new_env)
out=$(run_case "$d"); rc=$?
check "backup exits 0 and writes archive + checksum" "0" "$rc"
check "archive root is the source basename" "data/" "$(tar -tzf "$d"/backups/app_backup_*.tar.gz | head -n 1)"
check "checksum sidecar exists" "1" "$(count_files "$d"/backups/*.tar.gz.sha256)"
check "log file written" "1" "$(count_files "$d"/logs/app_backup_*.log)"
check "summary line present" "1" "$(printf '%s\n' "$out" | grep -c 'backup completed successfully in .*s')"

# ----------------------------------------------------------------------------
N=$((N + 1)); d=$(new_env)
run_case "$d" >/dev/null
out=$(run_case "$d" --restore-latest --target-dir "$d/restored" --yes); rc=$?
check "restore --yes exits 0" "0" "$rc"
check "restored file content" "v1" "$(cat "$d/restored/a.txt" 2>/dev/null)"
check "restored nested file content" "v2" "$(cat "$d/restored/sub/b.txt" 2>/dev/null)"
check "restore log uses timestamped name" "1" "$(count_files "$d"/logs/app_restore_*.log)"
check "temp extraction dir cleaned up" "0" "$(count_files "$d"/.app_restore.*)"
check "old data not left beside target" "0" "$(count_files "$d"/restored.pre_restore.*)"

# ----------------------------------------------------------------------------
N=$((N + 1)); d=$(new_env)
run_case "$d" >/dev/null
out=$(printf 'y\n2\n' | SOURCE_DIR="$d/data" BACKUP_DIR="$d/backups" LOG_DIR="$d/logs" "$d/backup.sh" --restore-latest 2>&1); rc=$?
check "interactive restore (y + option 2) exits 0" "0" "$rc"
check "pre-restore snapshot created with timestamp" "1" "$(count_files "$d"/backups/app_backup_before_restore_*.tar.gz)"
check "original data still intact after restore" "v1" "$(cat "$d/data/a.txt")"

# ----------------------------------------------------------------------------
N=$((N + 1)); d=$(new_env)
run_case "$d" >/dev/null
out=$(run_case "$d" --restore-latest --target-dir "$d/out2"); rc=$?
check "restore without --yes and empty stdin is cancelled (exit 3)" "3" "$rc"
check "cancel message shown" "1" "$(printf '%s\n' "$out" | grep -c 'restore cancelled by user')"

# ----------------------------------------------------------------------------
N=$((N + 1)); d=$(new_env)
out=$(SOURCE_DIR="$d/data/.." run_case "$d"); rc=$?
check "SOURCE_DIR with '..' (resolves to the sandbox) is refused" "1" "$rc"
check "refusal explains the reason" "1" "$(printf '%s\n' "$out" | grep -c 'inside SOURCE_DIR')"
out=$(SOURCE_DIR="$TMP" run_case "$d"); rc=$?
check "SOURCE_DIR resolving to the sandbox root is still protected by the nesting check" "1" "$rc"

# ----------------------------------------------------------------------------
N=$((N + 1)); d=$(new_env)
run_case "$d" >/dev/null
out=$(run_case "$d" --restore-latest --target-dir / --yes); rc=$?
check "restore to / refused" "1" "$rc"
check "root refusal message" "1" "$(printf '%s\n' "$out" | grep -c 'refusing to restore to root')"
# /opt is a depth-1 directory; the guard fires before anything is touched
out=$(run_case "$d" --restore-latest --target-dir /opt --yes); rc=$?
check "restore into top-level directory refused by default" "1" "$rc"
check "top-level refusal mentions the override" "1" "$(printf '%s\n' "$out" | grep -c 'ALLOW_TOP_LEVEL_RESTORE=1')"
out=$(run_case "$d" --restore-latest --target-dir "$d" --yes); rc=$?
check "restore into a directory containing BACKUP_DIR refused" "1" "$rc"
check "nesting refusal names BACKUP_DIR" "1" "$(printf '%s\n' "$out" | grep -c 'contains BACKUP_DIR')"
check "nothing was moved when the target was refused" "1" "$(count_files "$d"/data/a.txt)"

# ----------------------------------------------------------------------------
N=$((N + 1)); d=$(new_env)
out=$(BACKUP_DIR="$d/data/backups" run_case "$d"); rc=$?
check "BACKUP_DIR inside SOURCE_DIR refused by default" "1" "$rc"
out=$(BACKUP_DIR="$d/data/backups" ALLOW_BACKUP_INSIDE_SOURCE=1 run_case "$d"); rc=$?
check "allowed nesting: backup succeeds" "0" "$rc"
check "allowed nesting: nested dir excluded from archive" "0" "$(tar -tzf "$d"/data/backups/app_backup_*.tar.gz | grep -c 'data/backups/')"

# ----------------------------------------------------------------------------
N=$((N + 1)); d=$(new_env)
run_case "$d" >/dev/null; sleep 1; run_case "$d" >/dev/null
# a truncated archive with the newest timestamp and an older good one
oldest=$(ls -1 "$d"/backups/app_backup_2*.tar.gz | head -n 1)
cp "$oldest" "$d/backups/app_backup_20200101_000000.tar.gz"
touch -t 202001010000 "$d/backups/app_backup_20200101_000000.tar.gz"
head -c 100 "$oldest" >"$d/backups/app_backup_20990101_000000.tar.gz"
out=$(MAX_BACKUPS=2 run_case "$d"); rc=$?
check "retention run succeeds with an unreadable archive present" "0" "$rc"
check "unreadable archive skipped and reported" "1" "$(printf '%s\n' "$out" | grep -c 'skipping unreadable archive in retention')"
check "good archives kept (newest 2), oldest good one removed" "2" "$(ls -1 "$d"/backups/app_backup_2*.tar.gz | grep -v 20990101 | wc -l | tr -d '[:space:]')"
check "checksum sidecar count equals archive count" "2" "$(ls -1 "$d"/backups/app_backup_2*.tar.gz.sha256 | wc -l | tr -d '[:space:]')"

# ----------------------------------------------------------------------------
N=$((N + 1)); d=$(new_env)
echo old >"$d/data/a.txt"; run_case "$d" >/dev/null; sleep 1
echo new >"$d/data/a.txt"; run_case "$d" >/dev/null
head -c 100 "$d"/backups/app_backup_*.tar.gz >"$d/backups/app_backup_20990101_000000.tar.gz"
out=$(run_case "$d" --restore-latest --target-dir "$d/out3" --yes); rc=$?
check "restore falls back to the next older readable archive" "0" "$rc"
check "fallback reported as warning" "1" "$(printf '%s\n' "$out" | grep -c 'skipping unreadable archive')"
check "fallback restored the readable archive's content" "new" "$(cat "$d/out3/a.txt")"
check "chosen archive logged" "1" "$(grep -c 'archive to restore' "$d"/logs/app_restore_*.log)"

# ----------------------------------------------------------------------------
N=$((N + 1)); d=$(new_env)
run_case "$d" >/dev/null; sleep 1; echo second >"$d/data/a.txt"; run_case "$d" >/dev/null
first=$(ls -1 "$d"/backups/app_backup_*.tar.gz | head -n 1)
out=$(run_case "$d" --restore-file "$first" --target-dir "$d/out4" --yes); rc=$?
check "--restore-file with an absolute path" "0" "$rc"
check "--restore-file restored the requested archive" "v1" "$(cat "$d/out4/a.txt")"
out=$(cd "$d/backups" && SOURCE_DIR="$d/data" BACKUP_DIR="$d/backups" LOG_DIR="$d/logs" \
      "$d/backup.sh" --restore-file "$(basename "$first")" --target-dir "$d/out5" --yes 2>&1); rc=$?
check "--restore-file with a relative path (cwd)" "0" "$rc"
out=$(run_case "$d" --restore-file "$d/nope.tar.gz" --yes); rc=$?
check "--restore-file with a missing file fails" "1" "$rc"
check "missing file message" "1" "$(printf '%s\n' "$out" | grep -c 'restore archive not found')"

# ----------------------------------------------------------------------------
N=$((N + 1)); d=$(new_env)
run_case "$d" >/dev/null
# keep the sidecar, but swap the archive for a different valid one
sleep 1; echo other >"$d/data/a.txt"; run_case "$d" >/dev/null
first=$(ls -1 "$d"/backups/app_backup_2*.tar.gz | head -n 1); last=$(ls -1 "$d"/backups/app_backup_2*.tar.gz | tail -n 1)
cp "$first" "$last"
out=$(run_case "$d" --restore-latest --target-dir "$d/out6" --yes); rc=$?
check "checksum mismatch skips to older archive" "0" "$rc"
check "fallback restored the older archive" "v1" "$(cat "$d/out6/a.txt" 2>/dev/null)"
check "checksum mismatch reported as warning" "1" "$(printf '%s\n' "$out" | grep -c 'skipping archive with checksum mismatch')"
out=$(run_case "$d" --restore-file "$last" --target-dir "$d/out6b" --yes); rc=$?
check "--restore-file refuses a checksum mismatch" "1" "$rc"
check "explicit mismatch reported" "1" "$(printf '%s\n' "$out" | grep -c 'checksum mismatch for restore archive')"
out=$(run_case "$d" --verify); rc=$?
check "--verify reports a tampered archive" "1" "$rc"

# ----------------------------------------------------------------------------
N=$((N + 1)); d=$(new_env)
run_case "$d" >/dev/null
out=$(run_case "$d" --verify); rc=$?
check "--verify passes on a good archive" "0" "$rc"
check "--verify prints OK" "1" "$(printf '%s\n' "$out" | grep -c '^OK ')"
run_case "$d" --verify-all >/dev/null; rc=$?
check "--verify-all passes" "0" "$rc"

# ----------------------------------------------------------------------------
N=$((N + 1)); d=$(new_env)
# a background process holding the flock (lock lives in BACKUP_DIR)
flock "$d/backups/.app.lock" sleep 2 &
holder=$!
sleep 0.3
out=$(run_case "$d"); rc=$?
check "flock held by another process blocks the run" "1" "$rc"
check "lock conflict reported" "1" "$(printf '%s\n' "$out" | grep -c 'another instance is already running')"
wait "$holder" 2>/dev/null
out=$(run_case "$d"); rc=$?
check "run succeeds after the lock holder exits" "0" "$rc"

# ----------------------------------------------------------------------------
N=$((N + 1)); d=$(new_env)
# mkdir fallback: a stale lock directory pointing to a dead pid
mkdir -p "$d/backups/.app_run.lock"; echo 999999 >"$d/backups/.app_run.lock/pid"
out=$(LOCK_IMPL="mkdir" run_case "$d"); rc=$?
check "mkdir lock: stale lock (dead pid) is taken over" "0" "$rc"
check "mkdir lock: stale lock warning" "1" "$(printf '%s\n' "$out" | grep -c 'removing stale lock')"
check "mkdir lock: released after the run" "0" "$(ls -d "$d"/backups/.app_run.lock 2>/dev/null | wc -l | tr -d '[:space:]')"
sleep 1
sleep 30 & live=$!
mkdir -p "$d/backups/.app_run.lock"; echo "$live" >"$d/backups/.app_run.lock/pid"
out=$(LOCK_IMPL="mkdir" run_case "$d"); rc=$?
check "mkdir lock: live pid blocks the run" "1" "$rc"
check "mkdir lock: conflict reported" "1" "$(printf '%s\n' "$out" | grep -c 'another instance is already running')"
kill "$live" 2>/dev/null; wait "$live" 2>/dev/null
rm -rf "$d/backups/.app_run.lock"

# ----------------------------------------------------------------------------
N=$((N + 1)); d=$(new_env)
cat >"$d/.env" <<EOF
STOP_COMMAND="echo stop >>$d/env.log"
START_COMMAND="echo start >>$d/env.log"
SOURCE_DIR="$d/data"
BACKUP_DIR="$d/backups"
LOG_DIR="$d/logs"
MAX_BACKUPS=5
TARGET_DIR="/nonexistent-from-dotenv"
EOF
out=$(cd "$TMP" && "$d/backup.sh" 2>&1); rc=$?
check ".env alone configures the run from another cwd" "0" "$rc"
check ".env values used (MAX_BACKUPS=5)" "1" "$(printf '%s\n' "$out" | grep -c 'keeping newest 5 ')"
check "STOP_COMMAND from .env executed" "1" "$(grep -c stop "$d/env.log")"
check "START_COMMAND from .env executed" "1" "$(grep -c start "$d/env.log")"
out=$(cd "$TMP" && MAX_BACKUPS=7 "$d/backup.sh" 2>&1); rc=$?
check "system env overrides .env" "1" "$(printf '%s\n' "$out" | grep -c 'keeping newest 7 ')"
out=$(cd "$TMP" && "$d/backup.sh" --target-dir "$d/data/sub" 2>&1); rc=$?
check "internal variable in .env (TARGET_DIR) is ignored, CLI wins" "0" "$rc"
check "backup archive root is the CLI target's basename" "sub/" "$(tar -tzf "$(ls -1 "$d"/backups/app_backup_*.tar.gz | tail -n 1)" | head -n 1)"

# ----------------------------------------------------------------------------
N=$((N + 1)); d=$(new_env)
cat >"$d/.env" <<'EOF'
this is not valid shell (((
EOF
out=$(cd "$TMP" && "$d/backup.sh" 2>&1); rc=$?
check "syntax error in .env is fatal" "1" "$rc"
check "fatal .env error mentions the file" "1" "$(printf '%s\n' "$out" | grep -c 'failed to load .*\.env')"
cat >"$d/.env" <<'EOF'
SOURCE_DIR="/nonexistent-xyz"
false
EOF
out=$(cd "$TMP" && "$d/backup.sh" 2>&1); rc=$?
check "failing command in .env is fatal" "1" "$rc"

# ----------------------------------------------------------------------------
N=$((N + 1)); d=$(new_env)
rm -f "$d/.env"
out=$(STOP_CMD=true START_CMD=true SRC_DIR="$d/data" run_case "$d"); rc=$?
check "deprecated aliases (STOP_CMD/START_CMD/SRC_DIR) still work" "0" "$rc"

# ----------------------------------------------------------------------------
N=$((N + 1)); d=$(new_env)
: >"$d/order"
out=$(STRICT_HOOKS=none PRE_BACKUP_COMMAND="echo 0 >>$d/order" PRE_BACKUP_COMMAND_1="echo 1 >>$d/order" \
      PRE_BACKUP_COMMAND_3="echo 3 >>$d/order" PRE_BACKUP_COMMAND_2="echo x >>$d/order; echo hook-stdout; exit 2" \
      POST_BACKUP_COMMAND="echo post >>$d/order" \
      STOP_COMMAND="echo stop >>$d/order" START_COMMAND="echo start >>$d/order" \
      run_case "$d"); rc=$?
check "hook chain: backup succeeds although a hook fails" "0" "$rc"
check "hook chain: order is pre hooks -> stop -> start -> post hooks" "0 1 x 3 stop start post" "$(tr '\n' ' ' <"$d/order" | sed 's/ $//')"
check "hook chain: failure reported with exit code" "1" "$(printf '%s\n' "$out" | grep -c 'hook PRE_BACKUP_2 failed (exit code: 2)')"
check "hook chain: hook output echoed on failure" "1" "$(printf '%s\n' "$out" | grep -c '^    hook-stdout$')"
check "hook chain: hook output in log file" "1" "$(grep -c '^hook-stdout$' "$d"/logs/app_backup_*.log)"

# ----------------------------------------------------------------------------
N=$((N + 1)); d=$(new_env)
run_case "$d" >/dev/null
: >"$d/rh"
out=$(MANAGE_SERVICE_FOR_TARGET=1 PRE_RESTORE_COMMAND="echo pre >>$d/rh" POST_RESTORE_COMMAND_1="echo post1 >>$d/rh" \
      POST_RESTORE_COMMAND="echo post >>$d/rh" STOP_COMMAND="echo stop >>$d/rh" START_COMMAND="echo start >>$d/rh" \
      run_case "$d" --restore-latest --target-dir "$d/out8" --yes); rc=$?
check "restore hooks: restore succeeds" "0" "$rc"
check "restore hooks: pre -> stop -> start -> post -> post1" "pre stop start post post1" "$(tr '\n' ' ' <"$d/rh" | sed 's/ $//')"

# ----------------------------------------------------------------------------
N=$((N + 1)); d=$(new_env)
run_case "$d" >/dev/null
out=$(MAX_PRE_RESTORE_SNAPSHOTS=1 run_case "$d" --restore-latest --target-dir "$d/data" --yes); rc=$?
check "restore over existing data (snapshot) succeeds" "0" "$rc"
check "snapshot created for existing target" "1" "$(count_files "$d"/backups/app_backup_before_restore_*.tar.gz)"
sleep 1
echo changed >"$d/data/a.txt"
out=$(MAX_PRE_RESTORE_SNAPSHOTS=1 run_case "$d" --restore-latest --target-dir "$d/data" --yes); rc=$?
check "second restore over existing data succeeds" "0" "$rc"
check "only MAX_PRE_RESTORE_SNAPSHOTS snapshots kept" "1" "$(count_files "$d"/backups/app_backup_before_restore_*.tar.gz)"
check "data restored from the archive" "v1" "$(cat "$d/data/a.txt")"
check "restored data keeps nested files" "1" "$(count_files "$d/data/sub/b.txt")"
out=$(MAX_PRE_RESTORE_SNAPSHOTS=0 run_case "$d" --restore-latest --target-dir "$d/data" --yes); rc=$?
check "MAX_PRE_RESTORE_SNAPSHOTS=0 skips the snapshot but restores" "0" "$rc"
check "no new snapshot written when disabled" "1" "$(count_files "$d"/backups/app_backup_before_restore_*.tar.gz)"

# ----------------------------------------------------------------------------
N=$((N + 1)); d=$(new_env)
mkdir -p "$d/foreign/a" "$d/foreign/b"; echo 1 >"$d/foreign/a/1"; echo 2 >"$d/foreign/b/2"
tar -czf "$d/backups/app_backup_20200101_000000.tar.gz" -C "$d/foreign" a b
out=$(run_case "$d" --restore-file "$d/backups/app_backup_20200101_000000.tar.gz" --target-dir "$d/out9" --yes); rc=$?
check "multi-entry (foreign) archive restores" "0" "$rc"
check "multi-entry archive: both entries placed inside the target" "2" "$(count_files "$d/out9/a/1" "$d/out9/b/2")"

# ----------------------------------------------------------------------------
N=$((N + 1)); d=$(new_env)
echo only >"$d/one.txt"
tar -czf "$d/backups/app_backup_20200101_000000.tar.gz" -C "$d" one.txt
out=$(run_case "$d" --restore-file "$d/backups/app_backup_20200101_000000.tar.gz" --target-dir "$d/out10" --yes); rc=$?
check "single-file archive restores into the target dir" "0" "$rc"
check "single-file archive: file placed inside the target" "only" "$(cat "$d/out10/one.txt" 2>/dev/null)"

# ----------------------------------------------------------------------------
N=$((N + 1)); d=$(new_env)
# a fake tar that creates the archive file, then hangs: killing the script
# during tar must remove the .part file and release the lock
mkdir -p "$d/fakebin"
cat >"$d/fakebin/tar" <<EOF
#!/bin/sh
sleep 1
case "\$1" in
    -zcf) : > "\$2" ;;
esac
sleep 30
exec /usr/bin/tar "\$@"
EOF
chmod +x "$d/fakebin/tar"
PATH="$d/fakebin:$PATH" STOP_COMMAND=true START_COMMAND=true SOURCE_DIR="$d/data" BACKUP_DIR="$d/backups" LOG_DIR="$d/logs" \
    "$d/backup.sh" >/dev/null 2>&1 &
pid=$!
sleep 2
kill -TERM "$pid" 2>/dev/null; wait "$pid" 2>/dev/null; rc=$?
check "SIGTERM during tar: script exits non-zero" "143" "$rc"
check "SIGTERM during tar: partial archive removed" "0" "$(count_files "$d"/backups/*.part.*)"
check "SIGTERM during tar: no archive with a final name" "0" "$(count_files "$d"/backups/*.tar.gz)"
out=$(run_case "$d"); rc=$?
check "lock released after SIGTERM (next run succeeds)" "0" "$rc"
rm -rf "$d/fakebin"

# ----------------------------------------------------------------------------
N=$((N + 1)); d=$(new_env)
# a fake tar that succeeds but prints a non-benign message and exits 1
mkdir -p "$d/fakebin"
cat >"$d/fakebin/tar" <<'EOF'
#!/bin/sh
/usr/bin/tar "$@"
rc=$?
if [ "$1" = "-zcf" ]; then
    echo "tar: /x/secret: Cannot open: Permission denied" >&2
    exit 1
fi
exit $rc
EOF
chmod +x "$d/fakebin/tar"
out=$(PATH="$d/fakebin:$PATH" run_case "$d"); rc=$?
check "non-trivial tar message with STRICT_TAR=0: archive kept" "0" "$rc"
check "non-trivial tar message reported as WARN" "1" "$(printf '%s\n' "$out" | grep -c '\[WARN\] tar exited with code 1 and reported 1 non-trivial')"
out=$(PATH="$d/fakebin:$PATH" STRICT_TAR=1 run_case "$d"); rc=$?
check "non-trivial tar message with STRICT_TAR=1: backup fails" "1" "$rc"
check "STRICT_TAR=1: only the earlier archive remains (new one discarded)" "1" "$(count_files "$d"/backups/app_backup_*.tar.gz)"
rm -rf "$d/fakebin"

# ----------------------------------------------------------------------------
N=$((N + 1)); d=$(new_env)
if command -v rsync >/dev/null 2>&1; then
    out=$(STAGING_ENABLED=1 run_case "$d"); rc=$?
    check "staging mode: backup succeeds" "0" "$rc"
    check "staging mode: archive layout unchanged (basename root)" "data/" "$(tar -tzf "$d"/backups/app_backup_*.tar.gz | head -n 1)"
    check "staging mode: order is pre-sync -> stop -> final sync -> start" "1" "$(printf '%s\n' "$out" | grep -A3 'pre-syncing' | grep -c 'final sync')"
    out=$(STAGING_ENABLED=1 BACKUP_DIR="$d/data/backups" ALLOW_BACKUP_INSIDE_SOURCE=1 run_case "$d"); rc=$?
    check "staging mode with nested BACKUP_DIR: backup succeeds" "0" "$rc"
    check "staging mode with nested BACKUP_DIR: not copied into archive" "0" "$(tar -tzf "$d"/data/backups/app_backup_*.tar.gz | grep -c 'data/backups/')"
    check "staging copy is removed after the run" "0" "$(ls -d "$d/data/backups/.staging" 2>/dev/null | wc -l | tr -d '[:space:]')"
else
    ok "staging mode: rsync not installed, skipped"
fi

# ----------------------------------------------------------------------------
N=$((N + 1)); d=$(new_env)
run_case "$d" >/dev/null
out=$(cd "$d" && SOURCE_DIR="$d/data" BACKUP_DIR="$d/backups" LOG_DIR="$d/logs" sh ./backup.sh --restore-latest --target-dir rel/out --yes 2>&1); rc=$?
check "relative --target-dir resolves against the cwd" "0" "$rc"
check "relative --target-dir restored into cwd-relative path" "v1" "$(cat "$d/rel/out/a.txt" 2>/dev/null)"
out=$(MAX_BACKUPS=abc run_case "$d"); rc=$?
check "MAX_BACKUPS must be an integer" "1" "$rc"
out=$(MAX_BACKUPS=0 run_case "$d"); rc=$?
check "MAX_BACKUPS must be >= 1" "1" "$rc"
out=$(BACKUP_PREFIX="a/b" run_case "$d"); rc=$?
check "BACKUP_PREFIX with a slash is refused" "1" "$rc"
out=$(run_case "$d" --bogus); rc=$?
check "unknown option exits 2" "2" "$rc"
out=$(run_case "$d" --target-dir); rc=$?
check "--target-dir without a value exits 2" "2" "$rc"
out=$(cd "$TMP" && STOP_COMMAND=true START_COMMAND=true BACKUP_DIR="$d/backups" LOG_DIR="$d/logs" "$d/backup.sh" 2>&1); rc=$?
check "missing required config exits 1" "1" "$rc"
check "missing config lists the variable" "1" "$(printf '%s\n' "$out" | grep -c 'SOURCE_DIR')"
out=$(SOURCE_DIR="$d/missing" run_case "$d"); rc=$?
check "missing source dir exits 1" "1" "$rc"
d=$(new_env)
out=$(STOP_COMMAND="false" run_case "$d"); rc=$?
check "stop failure aborts the backup" "1" "$rc"
check "stop failure produces no archive" "0" "$(count_files "$d"/backups/*.tar.gz)"
out=$(START_COMMAND="false" run_case "$d"); rc=$?
check "start failure is a warning only" "0" "$rc"
check "start failure warning present" "1" "$(printf '%s\n' "$out" | grep -c 'start service failed')"
out=$(SOURCE_DIR="$d/data" run_case "$d" -q); rc=$?
check "--quiet prints no INFO lines" "0" "$(printf '%s\n' "$out" | grep -c '\[INFO\]')"
check "--quiet still succeeds" "0" "$rc"

# ----------------------------------------------------------------------------
N=$((N + 1)); d=$(new_env)
out=$(run_case "$d"); rc1=$?
out2=$(run_case "$d"); rc2=$?
check "two backups in the same second both succeed" "0 0" "$rc1 $rc2"
check "two backups in the same second keep two distinct archives" "2" "$(count_files "$d"/backups/app_backup_*.tar.gz)"
check "two backups in the same second keep two distinct logs" "2" "$(count_files "$d"/logs/app_backup_*.log)"

# ----------------------------------------------------------------------------
N=$((N + 1)); d=$(new_env)
run_case "$d" >/dev/null
: >"$d/logs/app_restore_20200101_000001.log"
: >"$d/logs/app_restore_20200101_000002.log"
: >"$d/logs/app_restore_20200101_000003.log"
out=$(MAX_BACKUPS=2 run_case "$d" --restore-latest --target-dir "$d/outr" --yes); rc=$?
check "restore log retention run succeeds" "0" "$rc"
check "restore logs are rolled up to MAX_BACKUPS" "2" "$(count_files "$d"/logs/app_restore_*.log)"

# ----------------------------------------------------------------------------
N=$((N + 1)); d=$(new_env)
run_case "$d" >/dev/null
mkdir -p "$d/data.pre_restore.99999"
out=$(run_case "$d" --restore-latest --target-dir "$d/data" --yes); rc=$?
check "leftover pre_restore directory blocks the restore" "1" "$rc"
check "leftover refusal names the directory" "1" "$(printf '%s\n' "$out" | grep -c 'leftover from an interrupted restore')"
check "leftover directory is not deleted" "1" "$(ls -d "$d/data.pre_restore.99999" 2>/dev/null | wc -l | tr -d '[:space:]')"
check "original data untouched" "v1" "$(cat "$d/data/a.txt" 2>/dev/null)"

# ----------------------------------------------------------------------------
N=$((N + 1)); d=$(new_env)
: >"$d/backups/app_backup_20990101_000000.tar.gz.part.99999"
out=$(run_case "$d"); rc=$?
check "backup succeeds with a stale .part file present" "0" "$rc"
check "stale .part file removed by retention" "0" "$(count_files "$d"/backups/*.part.*)"
check "stale .part removal reported" "1" "$(printf '%s\n' "$out" | grep -c 'removed stale partial archive')"

# ----------------------------------------------------------------------------
N=$((N + 1)); d=$(new_env)
run_case "$d" >/dev/null
real_mv=$(command -v mv)
mkdir -p "$d/fakebin"
cat >"$d/fakebin/mv" <<EOF
#!/bin/sh
case "\$2" in
    *.pre_restore.*) "$real_mv" "\$@"; kill -TERM "\$PPID"; exit 0 ;;
esac
exec "$real_mv" "\$@"
EOF
chmod +x "$d/fakebin/mv"
PATH="$d/fakebin:$PATH" STOP_COMMAND=true START_COMMAND=true SOURCE_DIR="$d/data" BACKUP_DIR="$d/backups" LOG_DIR="$d/logs" \
    "$d/backup.sh" --restore-latest --target-dir "$d/data" --yes >/dev/null 2>&1
check "interrupted restore moves the previous data back" "v1" "$(cat "$d/data/a.txt" 2>/dev/null)"
check "interrupted restore leaves no pre_restore directory" "0" "$(count_files "$d"/data.pre_restore.*)"
rm -rf "$d/fakebin"

# ----------------------------------------------------------------------------
N=$((N + 1)); d=$(mktemp -d "$TMP/case.XXXXXX")
cp "$SRC" "$d/backup.sh"
mkdir -p "$d/real" "$d/backups" "$d/logs"; echo v1 >"$d/real/a.txt"; ln -s "$d/real" "$d/link"
out=$(STOP_COMMAND=true START_COMMAND=true SOURCE_DIR="$d/link" BACKUP_DIR="$d/backups" LOG_DIR="$d/logs" "$d/backup.sh" 2>&1); rc=$?
check "symlinked SOURCE_DIR is resolved to the physical directory" "0" "$rc"
check "symlinked source archive contains real data" "1" "$(tar -tzf "$d"/backups/app_backup_*.tar.gz | grep -c '^real/a.txt$')"
echo v2 >"$d/real/a.txt"
out=$(STOP_COMMAND=true START_COMMAND=true SOURCE_DIR="$d/link" BACKUP_DIR="$d/backups" LOG_DIR="$d/logs" "$d/backup.sh" --restore-latest --yes 2>&1); rc=$?
check "restore through a symlinked SOURCE_DIR succeeds" "0" "$rc"
check "restore through a symlink keeps the symlink" "1" "$([ -L "$d/link" ] && echo 1 || echo 0)"
check "restore through a symlink restored data" "v1" "$(cat "$d/real/a.txt" 2>/dev/null)"

# ----------------------------------------------------------------------------
N=$((N + 1)); d=$(new_env)
run_case "$d" >/dev/null
cp "$d"/backups/app_backup_*.tar.gz "$d/backups/app_backup_20990101_000000.tar.gz"
cp "$d"/backups/app_backup_*.tar.gz.sha256 "$d/backups/app_backup_20990101_000000.tar.gz.sha256"
sleep 1
out=$(MAX_BACKUPS=1 run_case "$d"); rc=$?
check "future-dated archive does not cause the new backup to be deleted" "0" "$rc"
check "only the newest archive remains after retention" "1" "$(ls -1 "$d"/backups/app_backup_2*.tar.gz | grep -vc 20990101)"
check "the newest archive is the newly created one" "1" "$(ls -1 "$d"/backups/app_backup_2*.tar.gz | grep -vc 20990101)"

# ----------------------------------------------------------------------------
N=$((N + 1)); d=$(new_env)
mkdir -p "$d/fakebin"
cat >"$d/fakebin/tar" <<'EOF'
#!/bin/sh
if [ "$1" = "-zcf" ]; then
    /usr/bin/tar "$@"
    echo "tar: fatal error" >&2
    exit 2
fi
exec /usr/bin/tar "$@"
EOF
chmod +x "$d/fakebin/tar"
out=$(PATH="$d/fakebin:$PATH" run_case "$d"); rc=$?
check "tar exit code 2 always fails the backup" "1" "$rc"
check "tar exit code 2 leaves no archive" "0" "$(count_files "$d"/backups/*.tar.gz)"
rm -rf "$d/fakebin"

# ----------------------------------------------------------------------------
N=$((N + 1)); d=$(mktemp -d "$TMP/case.XXXXXX")
cp "$SRC" "$d/backup.sh"
mkdir -p "$d/my data/backups" "$d/logs"; echo v1 >"$d/my data/a.txt"
out=$(STOP_COMMAND=true START_COMMAND=true SOURCE_DIR="$d/my data" BACKUP_DIR="$d/my data/backups" LOG_DIR="$d/logs" \
      ALLOW_BACKUP_INSIDE_SOURCE=1 "$d/backup.sh" 2>&1); rc=$?
check "nested BACKUP_DIR with a space in the path succeeds" "0" "$rc"
check "nested BACKUP_DIR with a space is excluded from the archive" "0" "$(tar -tzf "$d"/my\ data/backups/app_backup_*.tar.gz | grep -c 'backups')"

# ----------------------------------------------------------------------------
N=$((N + 1)); d=$(new_env)
out=$(run_case "$d" --target-dir "" --yes); rc=$?
check "empty --target-dir exits 2" "2" "$rc"
out=$(run_case "$d" --restore-file "" --yes); rc=$?
check "empty --restore-file exits 2" "2" "$rc"
out=$(run_case "$d" --restore-latest --verify); rc=$?
check "conflicting modes exit 2" "2" "$rc"
out=$(run_case "$d" --list --list-file "$d/x.tar.gz"); rc=$?
check "conflicting list options exit 2" "2" "$rc"

# ----------------------------------------------------------------------------
N=$((N + 1)); d=$(new_env)
out=$(PRE_BACKUP_COMMAND=false run_case "$d"); rc=$?
check "PRE_BACKUP hook failure aborts by default (STRICT_HOOKS=critical)" "1" "$rc"
check "failed required hook produces no archive" "0" "$(count_files "$d"/backups/*.tar.gz)"
out=$(STRICT_HOOKS=none PRE_BACKUP_COMMAND=false run_case "$d"); rc=$?
check "STRICT_HOOKS=none downgrades hook failure to warning" "0" "$rc"

# ----------------------------------------------------------------------------
N=$((N + 1)); d=$(new_env)
run_case "$d" >/dev/null
mkdir -p "$d/fakebin"
cat >"$d/fakebin/tar" <<'EOF'
#!/bin/sh
case "$1" in
    -zcf)
        case "$2" in
            *before_restore*) printf 'partial' >"$2"; sleep 30; exit 0 ;;
        esac ;;
esac
exec /usr/bin/tar "$@"
EOF
chmod +x "$d/fakebin/tar"
PATH="$d/fakebin:$PATH" STOP_COMMAND=true START_COMMAND=true SOURCE_DIR="$d/data" BACKUP_DIR="$d/backups" LOG_DIR="$d/logs" \
    "$d/backup.sh" --restore-latest --target-dir "$d/data" --yes >/dev/null 2>&1 &
pid=$!
sleep 2
kill -TERM "$pid" 2>/dev/null; wait "$pid" 2>/dev/null; rc=$?
check "interrupted pre-restore snapshot exits 143" "143" "$rc"
check "interrupted pre-restore snapshot leaves no final-named file" "0" "$(count_files "$d"/backups/app_backup_before_restore_*.tar.gz)"
check "interrupted pre-restore snapshot leaves no .part file" "0" "$(count_files "$d"/backups/*.part.*)"
rm -rf "$d/fakebin"

# ----------------------------------------------------------------------------
N=$((N + 1)); d=$(new_env)
out=$(BACKUP_PREFIX='a[bc]' run_case "$d"); rc=$?
check "BACKUP_PREFIX with glob bracket characters is refused" "1" "$rc"

# ----------------------------------------------------------------------------
N=$((N + 1)); d=$(mktemp -d "$TMP/case.XXXXXX")
cp "$SRC" "$d/backup.sh"
mkdir -p "$d/starXdir" "$d/backups" "$d/logs" "$d/cwd"; echo v1 >"$d/starXdir/a.txt"; echo x >"$d/cwd/starXdir"
out=$(cd "$d/cwd" && STOP_COMMAND=true START_COMMAND=true SOURCE_DIR="$d/star*dir" BACKUP_DIR="$d/backups" LOG_DIR="$d/logs" "$d/backup.sh" 2>&1); rc=$?
check "SOURCE_DIR with a glob character is not pathname-expanded" "1" "$rc"
check "glob path error shows the literal path" "1" "$(printf '%s\n' "$out" | grep -c 'star\*dir')"

# ----------------------------------------------------------------------------
N=$((N + 1)); d=$(new_env)
echo payload >"$d/data/single.csv"
echo keep >"$d/data/other.txt"
out=$(SOURCE_DIR="$d/data/single.csv" run_case "$d"); rc=$?
check "single-file backup exits 0" "0" "$rc"
check "single-file archive contains only the file" "single.csv" "$(tar -tzf "$d"/backups/app_backup_*.tar.gz)"
check "single-file manifest records source kind" "file" "$(awk -F= '$1=="SOURCE_KIND"{print $2}' "$d"/backups/app_backup_*.tar.gz.manifest)"
echo changed >"$d/data/single.csv"
out=$(SOURCE_DIR="$d/data/single.csv" run_case "$d" --restore-latest --yes); rc=$?
check "single-file in-place restore exits 0" "0" "$rc"
check "single-file in-place restore content" "payload" "$(cat "$d/data/single.csv")"
check "single-file restore leaves sibling untouched" "keep" "$(cat "$d/data/other.txt")"
check "single-file partial snapshot created" "1" "$(count_files "$d"/backups/app_backup_before_restore_*.tar.gz)"

# ----------------------------------------------------------------------------
N=$((N + 1)); d=$(new_env)
mkdir -p "$d/data/app_dir.csv"
echo one >"$d/data/app_1.csv"
echo two >"$d/data/app_2.csv"
echo three >"$d/data/app_3 x.csv"
echo other >"$d/data/other.txt"
out=$(SOURCE_DIR="$d/data/app_*.csv" run_case "$d"); rc=$?
check "glob backup exits 0" "0" "$rc"
check "glob archive contains matched files only" "app_1.csv app_2.csv app_3 x.csv" \
    "$(tar -tzf "$d"/backups/app_backup_*.tar.gz | sort | tr '\n' ' ' | sed 's/ $//')"
check "glob manifest records source kind" "glob" "$(awk -F= '$1=="SOURCE_KIND"{print $2}' "$d"/backups/app_backup_*.tar.gz.manifest)"
echo changed >"$d/data/app_1.csv"
out=$(SOURCE_DIR="$d/data/app_*.csv" run_case "$d" --restore-latest --yes); rc=$?
check "glob partial restore exits 0" "0" "$rc"
check "glob partial restore content" "one" "$(cat "$d/data/app_1.csv")"
check "glob partial restore keeps non-matched file" "other" "$(cat "$d/data/other.txt")"
snap=$(ls -1 "$d"/backups/app_backup_before_restore_*.tar.gz | head -n 1)
check "glob partial snapshot contains only matched files" "app_1.csv app_2.csv app_3 x.csv" \
    "$(tar -tzf "$snap" | sort | tr '\n' ' ' | sed 's/ $//')"
out=$(SOURCE_DIR="$d/data/nomatch_*.csv" run_case "$d"); rc=$?
check "glob pattern with no matches fails" "1" "$rc"
check "no-match error explains the pattern" "1" "$(printf '%s\n' "$out" | grep -c 'source pattern matches no files')"

# ----------------------------------------------------------------------------
N=$((N + 1)); d=$(new_env)
if command -v zip >/dev/null 2>&1 && command -v unzip >/dev/null 2>&1; then
    mkdir -p "$d/data/cache"
    echo c >"$d/data/cache/x"
    out=$(ARCHIVE_FORMAT=zip EXCLUDE_PATTERNS="cache" run_case "$d"); rc=$?
    check "zip backup exits 0" "0" "$rc"
    check "zip archive has .zip extension" "1" "$(count_files "$d"/backups/app_backup_*.zip)"
    check "zip archive root is the source basename" "data/" "$(unzip -Z1 "$d"/backups/app_backup_*.zip | head -n 1)"
    check "zip checksum sidecar exists" "1" "$(count_files "$d"/backups/*.zip.sha256)"
    check "zip manifest records format" "zip" "$(awk -F= '$1=="ARCHIVE_FORMAT"{print $2}' "$d"/backups/app_backup_*.zip.manifest)"
    check "zip exclude pattern applied" "0" "$(unzip -Z1 "$d"/backups/app_backup_*.zip | grep -c 'cache')"
    out=$(ARCHIVE_FORMAT=zip run_case "$d" --verify); rc=$?
    check "zip --verify passes" "0" "$rc"
    check "zip --verify prints OK" "1" "$(printf '%s\n' "$out" | grep -c '^OK ')"
    out=$(ARCHIVE_FORMAT=zip run_case "$d" --list); rc=$?
    check "zip --list shows archive contents" "1" "$(printf '%s\n' "$out" | grep -c 'data/a.txt')"
    out=$(ARCHIVE_FORMAT=zip run_case "$d" --restore-latest --target-dir "$d/zout" --yes); rc=$?
    check "zip restore exits 0" "0" "$rc"
    check "zip restore content" "v1" "$(cat "$d/zout/a.txt" 2>/dev/null)"
    check "zip restore nested content" "v2" "$(cat "$d/zout/sub/b.txt" 2>/dev/null)"
    out=$(COMPRESSOR=zip BACKUP_DIR="$d/backups2" LOG_DIR="$d/logs2" run_case "$d"); rc=$?
    check "COMPRESSOR=zip shorthand creates a zip archive" "1" "$(count_files "$d"/backups2/app_backup_*.zip)"
else
    ok "zip not installed, skipped"
fi

# ----------------------------------------------------------------------------
N=$((N + 1)); d=$(new_env)
if command -v zip >/dev/null 2>&1 && command -v unzip >/dev/null 2>&1; then
    echo one >"$d/data/app_1.csv"
    echo two >"$d/data/app_2.csv"
    echo other >"$d/data/other.txt"
    out=$(ARCHIVE_FORMAT=zip SOURCE_DIR="$d/data/app_*.csv" run_case "$d"); rc=$?
    check "zip glob backup exits 0" "0" "$rc"
    check "zip glob archive contains matched files only" "app_1.csv app_2.csv" \
        "$(unzip -Z1 "$d"/backups/app_backup_*.zip | sort | tr '\n' ' ' | sed 's/ $//')"
    echo changed >"$d/data/app_1.csv"
    out=$(ARCHIVE_FORMAT=zip SOURCE_DIR="$d/data/app_*.csv" run_case "$d" --restore-latest --yes); rc=$?
    check "zip glob partial restore exits 0" "0" "$rc"
    check "zip glob partial restore content" "one" "$(cat "$d/data/app_1.csv")"
    check "zip glob partial restore keeps sibling" "other" "$(cat "$d/data/other.txt")"
else
    ok "zip not installed, skipped"
fi

# ----------------------------------------------------------------------------
N=$((N + 1)); d=$(new_env)
if command -v zip >/dev/null 2>&1 && command -v unzip >/dev/null 2>&1; then
    ln -s /etc/passwd "$d/data/badlink"
    out=$(ARCHIVE_FORMAT=zip run_case "$d"); rc=$?
    check "zip backup with a symlink succeeds" "0" "$rc"
    out=$(ARCHIVE_FORMAT=zip run_case "$d" --restore-latest --target-dir "$d/zoutbad" --yes); rc=$?
    check "zip restore refuses absolute symlink targets" "1" "$rc"
    check "zip member validation error is reported" "1" "$(printf '%s\n' "$out" | grep -c 'unsafe link target')"
else
    ok "zip not installed, skipped"
fi

# ----------------------------------------------------------------------------
N=$((N + 1)); d=$(new_env)
out=$(SOURCE_DIR=/ run_case "$d"); rc=$?
check "backup of / is refused" "1" "$rc"

# ----------------------------------------------------------------------------
N=$((N + 1)); d=$(new_env)
out=$(SOURCE_DIR="$d/data" BACKUP_DIR="$d/backups" LOG_DIR="$d/logs" "$d/backup.sh" 2>&1); rc=$?
check "service commands are optional for a plain data directory" "0" "$rc"
check "optional service skip is logged" "1" "$(printf '%s\n' "$out" | grep -c 'service lifecycle skipped')"

# ----------------------------------------------------------------------------
N=$((N + 1)); d=$(new_env)
run_case "$d" >/dev/null
: >"$d/svc"
out=$(STOP_COMMAND="echo STOP >>$d/svc" START_COMMAND="echo START >>$d/svc" \
      SOURCE_DIR="$d/data" BACKUP_DIR="$d/backups" LOG_DIR="$d/logs" \
      "$d/backup.sh" --restore-latest --target-dir "$d/drill" --yes 2>&1); rc=$?
check "drill restore to another target succeeds" "0" "$rc"
check "drill restore does not stop/start the production service" "0" "$(grep -c . "$d/svc")"
out=$(MANAGE_SERVICE_FOR_TARGET=1 STOP_COMMAND="echo STOP >>$d/svc" START_COMMAND="echo START >>$d/svc" \
      SOURCE_DIR="$d/data" BACKUP_DIR="$d/backups" LOG_DIR="$d/logs" \
      "$d/backup.sh" --restore-latest --target-dir "$d/drill2" --yes 2>&1); rc=$?
check "MANAGE_SERVICE_FOR_TARGET=1 restores service management for drills" "0" "$rc"
check "MANAGE_SERVICE_FOR_TARGET=1 stops and starts the service" "2" "$(grep -c . "$d/svc")"

# ----------------------------------------------------------------------------
N=$((N + 1)); d=$(new_env)
out=$(run_case "$d"); rc=$?
check "backup writes manifest and status" "2" "$(count_files "$d"/backups/app_backup_*.tar.gz.manifest "$d"/logs/.app.status)"
check "manifest records entry count" "4" "$(awk -F= '$1=="ENTRIES"{print $2}' "$d"/backups/app_backup_*.tar.gz.manifest)"
out=$(run_case "$d" --status); rc=$?
check "--status reports success" "0" "$rc"
check "--status prints the status" "1" "$(printf '%s\n' "$out" | grep -c '^RESULT=success$')"
out=$(run_case "$d" --list); rc=$?
check "--list succeeds" "0" "$rc"
check "--list shows archive contents" "1" "$(printf '%s\n' "$out" | grep -c 'data/a.txt')"
out=$(STOP_COMMAND=false run_case "$d"); rc=$?
check "failed backup exits 1" "1" "$rc"
check "failed backup records failure status" "1" "$(grep -c '^RESULT=failure$' "$d"/logs/.app.status)"
out=$(run_case "$d" --status); rc=$?
check "--status exits 1 after a failed backup" "1" "$rc"

# ----------------------------------------------------------------------------
N=$((N + 1)); d=$(new_env)
out=$(ON_FAILURE_COMMAND="echo FAIL=\$FAILURE_EXIT_CODE MODE=\$FAILURE_MODE >$d/fail.txt" \
      STOP_COMMAND=false run_case "$d"); rc=$?
check "failed backup triggers ON_FAILURE hook" "1" "$(grep -c 'FAIL=1 MODE=backup' "$d/fail.txt")"

# ----------------------------------------------------------------------------
N=$((N + 1)); d=$(new_env)
: >"$d/empty-ex"
out=$(EXCLUDE_FILE="$d/empty-ex" run_case "$d"); rc=$?
check "empty EXCLUDE_FILE is accepted" "0" "$rc"
mkdir -p "$d/data/cache"; echo c >"$d/data/cache/x"; printf 'cache\n' >"$d/ex"
out=$(EXCLUDE_FILE="$d/ex" run_case "$d"); rc=$?
check "excluded directory is not archived" "0" "$(tar -tzf "$(ls -1t "$d"/backups/app_backup_*.tar.gz | head -1)" | grep -c 'cache')"

# ----------------------------------------------------------------------------
N=$((N + 1)); d=$(new_env)
out=$(run_case "$d" --dry-run); rc=$?
check "backup --dry-run succeeds" "0" "$rc"
check "backup --dry-run writes no archive" "0" "$(count_files "$d"/backups/*.tar.gz)"
run_case "$d" >/dev/null
out=$(run_case "$d" --restore-latest --target-dir "$d/dryout" --yes --dry-run); rc=$?
check "restore --dry-run succeeds" "0" "$rc"
check "restore --dry-run modifies nothing" "0" "$(count_files "$d/dryout")"

# ----------------------------------------------------------------------------
N=$((N + 1)); d=$(new_env)
mkdir -p "$d/remote"
out=$(SYNC_TARGETS="$d/remote" run_case "$d"); rc=$?
check "SYNC_TARGETS backup succeeds" "0" "$rc"
check "SYNC_TARGETS receives archive, sidecar and manifest" "3" "$(count_files "$d"/remote/*)"
out=$(SYNC_TARGETS="$d/data/a.txt" run_case "$d"); rc=$?
check "failed required sync fails the backup" "1" "$rc"

# ----------------------------------------------------------------------------
N=$((N + 1)); d=$(new_env)
if command -v zstd >/dev/null 2>&1; then
    out=$(COMPRESSOR=zstd run_case "$d"); rc=$?
    check "zstd backup succeeds" "0" "$rc"
    check "zstd archive has .tar.zst extension" "1" "$(count_files "$d"/backups/app_backup_*.tar.zst)"
    out=$(COMPRESSOR=zstd run_case "$d" --restore-latest --target-dir "$d/zout" --yes); rc=$?
    check "zstd restore succeeds" "0" "$rc"
    check "zstd restored content" "v1" "$(cat "$d/zout/a.txt" 2>/dev/null)"
else
    ok "zstd not installed, skipped"
fi

# ----------------------------------------------------------------------------
N=$((N + 1)); d=$(new_env)
if command -v gpg >/dev/null 2>&1; then
    printf 'test-passphrase\n' >"$d/pass"; chmod 600 "$d/pass"
    out=$(GPG_PASSPHRASE_FILE="$d/pass" run_case "$d"); rc=$?
    check "encrypted backup succeeds" "0" "$rc"
    check "encrypted archive has .gpg extension" "1" "$(count_files "$d"/backups/app_backup_*.tar.gz.gpg)"
    check "encrypted archive does not expose plaintext" "0" "$(tar -tzf "$d"/backups/app_backup_*.tar.gz.gpg 2>/dev/null | grep -c .)"
    out=$(GPG_PASSPHRASE_FILE="$d/pass" run_case "$d" --restore-latest --target-dir "$d/eout" --yes); rc=$?
    check "encrypted restore succeeds" "0" "$rc"
    check "encrypted restored content" "v1" "$(cat "$d/eout/a.txt" 2>/dev/null)"
    out=$(GPG_PASSPHRASE_FILE="$d/pass" run_case "$d" --verify); rc=$?
    check "encrypted verify succeeds" "0" "$rc"
    out=$(GPG_PASSPHRASE_FILE="$d/pass" run_case "$d" --list); rc=$?
    check "encrypted list succeeds" "0" "$rc"
else
    ok "gpg not installed, skipped"
fi

# ----------------------------------------------------------------------------
N=$((N + 1)); d=$(new_env)
run_case "$d" >/dev/null
mkdir -p "$d/bad"; echo x >"$d/bad/ok"; ln -s /etc/passwd "$d/bad/link"
tar -czf "$d/backups/app_backup_20200101_000000.tar.gz" -C "$d/bad" ok link
out=$(run_case "$d" --restore-file "$d/backups/app_backup_20200101_000000.tar.gz" --target-dir "$d/outbad" --yes); rc=$?
check "restore refuses absolute symlink targets in archive" "1" "$rc"
check "member validation error is reported" "1" "$(printf '%s\n' "$out" | grep -c 'unsafe link target')"

# ----------------------------------------------------------------------------
N=$((N + 1)); d=$(new_env)
run_case "$d" >/dev/null
old=$(ls -1 "$d"/backups/app_backup_*.tar.gz | head -1)
cp "$old" "$d/backups/app_backup_20200101_000000.tar.gz"
cp "$old.sha256" "$d/backups/app_backup_20200101_000000.tar.gz.sha256"
touch -t 202001010000 "$d/backups/app_backup_20200101_000000.tar.gz"
out=$(MAX_BACKUP_AGE_DAYS=1 run_case "$d"); rc=$?
check "age-based retention succeeds" "0" "$rc"
check "old archive is deleted by age retention" "0" "$(count_files "$d"/backups/app_backup_20200101_000000.tar.gz)"

# ----------------------------------------------------------------------------
N=$((N + 1)); d=$(new_env)
run_case "$d" >/dev/null
out=$(run_case "$d" --restore-latest --target-dir /etc/nginx --yes); rc=$?
check "restore into a direct child of a system directory is refused" "1" "$rc"
check "system directory refusal mentions the override" "1" "$(printf '%s\n' "$out" | grep -c 'ALLOW_SYSTEM_DIR_RESTORE=1')"

# ----------------------------------------------------------------------------
N=$((N + 1)); d=$(new_env)
run_case "$d" >/dev/null
sed 's/^TIMESTAMP_EPOCH=.*/TIMESTAMP_EPOCH=1/' "$d/logs/.app.status" >"$d/status.tmp"
mv "$d/status.tmp" "$d/logs/.app.status"
out=$(MAX_BACKUP_AGE_HOURS=1 run_case "$d" --status); rc=$?
check "--status fails when the last backup is older than MAX_BACKUP_AGE_HOURS" "1" "$rc"
check "stale status error is reported" "1" "$(printf '%s\n' "$out" | grep -c 'last successful backup is')"

# ----------------------------------------------------------------------------
N=$((N + 1)); d=$(new_env)
out=$(RETENTION_VERIFY=full run_case "$d"); rc=$?
check "RETENTION_VERIFY=full backup succeeds" "0" "$rc"

# ----------------------------------------------------------------------------
N=$((N + 1)); d=$(new_env)
out=$(STOP_COMMAND=true START_COMMAND=true BACKUP_DIR="$d/backups" LOG_DIR="$d/logs" "$d/backup.sh" 2>&1); rc=$?
check "missing SOURCE_DIR exits 1" "1" "$rc"

# ----------------------------------------------------------------------------
printf '\n%d passed, %d failed\n' "$PASS" "$FAIL"
[ "$FAIL" -eq 0 ]
