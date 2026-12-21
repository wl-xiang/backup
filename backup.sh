#!/bin/sh
# ============================================================================
#  Linux Server Generic Backup / Restore Script
#  Runs under /bin/sh (dash, busybox ash, bash) on any Linux distribution.
#
#  `local` is not in POSIX but is supported by dash, busybox ash, bash, ksh
#  and zsh; it is used here to keep helper variables out of the global scope.
#  shellcheck shell=sh disable=SC3043,SC1091
#  Configurable via environment variables or a .env file next to this script.
#
#  Usage:
#    ./backup.sh                                  # run a backup
#    ./backup.sh --restore-latest                 # restore the latest backup
#    ./backup.sh --restore-file FILE              # restore a specific archive
#    ./backup.sh --restore-latest --target-dir /new/path --yes
#    ./backup.sh --verify                         # fully read the newest archive
#    ./backup.sh --help                           # show full usage
# ============================================================================

# ----------------------------------------------------------------------------
# Command line
# ----------------------------------------------------------------------------

# Print full usage: modes, options, configuration, files, examples, exit codes.
print_usage() {
    cat <<'EOF'
Linux Server Generic Backup / Restore Script

Usage:
  ./backup.sh [OPTIONS]

Modes (mutually exclusive; default when no mode option is given is backup):
  (none)                 Run a backup of SOURCE_DIR.
  --restore-latest       Restore the latest readable backup archive into
                         SOURCE_DIR. Corrupt archives are skipped with a
                         warning and the next older one is used.
  --restore-file FILE    Restore a specific archive (absolute path, or
                         relative to the current working directory).
  --verify               Fully read the newest archive and check its checksum.
  --verify-all           Same as --verify for every archive in BACKUP_DIR.

Options:
  --target-dir DIR       Override SOURCE_DIR for this run (applies to backup
  --target-dir=DIR       and restore). A relative DIR resolves against the
                         current working directory.
  -y, --yes              Non-interactive restore: skip both prompts and always
                         take a pre-restore safety snapshot first.
  -q, --quiet            Do not print INFO lines to the terminal (they are
                         still written to the log file).
  -h, --help             Show this help and exit.

Configuration (system env > .env file > built-in defaults):
  STOP_COMMAND    Command to stop the service before backup/restore.  (required)
  START_COMMAND   Command to start the service after backup/restore. (required)
  SOURCE_DIR      Directory to back up / restore into.                (required)
  BACKUP_DIR      Directory where archives are written.               (required)
  PRE_BACKUP_COMMAND   Pre-backup hook: runs after the lock, before
                       the service stop (e.g. database dump).         (optional)
  PRE_BACKUP_COMMAND_1..10   Extra numbered pre-backup hooks, executed
                       in ascending order after PRE_BACKUP_COMMAND;
                       empty entries are skipped.                     (optional)
  POST_BACKUP_COMMAND  Post-backup hook: runs after the service
                       start, before the rolling cleanup.             (optional)
  POST_BACKUP_COMMAND_1..10  Extra numbered post-backup hooks, same
                       rules as the numbered pre-backup hooks.        (optional)
  PRE_RESTORE_COMMAND / _1..10   Hooks run before the restore service
                       stop (same rules as the backup hooks).         (optional)
  POST_RESTORE_COMMAND / _1..10  Hooks run after the restored data is
                       in place and the service has been started.    (optional)
  MAX_BACKUPS     Newest N archives and logs to keep. Default: 30
  MAX_PRE_RESTORE_SNAPSHOTS  Newest N pre-restore safety snapshots to
                       keep (0 disables the snapshot). Default: 3
  BACKUP_PREFIX   Prefix for archive / log file names (no slashes).
                 Default: app
  LOG_DIR         Directory for logs and the run lock. Default: ./logs/
  STAGING_ENABLED 1 = copy the data with rsync while the service is still
                 running, then stop it only for a final incremental sync;
                 the archive is created from the copy. Needs rsync and
                 free space for one extra copy of SOURCE_DIR. Default: 0
  STRICT_TAR      1 = treat any non-trivial tar message (permission denied,
                 ...) as a failed backup. Default: 0 (keep the archive if
                 it verifies and only warn).
  LOCK_IMPL       auto (default: flock when available, mkdir otherwise),
                 flock or mkdir.
  ALLOW_TOP_LEVEL_RESTORE       1 = allow restoring into a top-level directory
                                such as /opt. Default: 0 (refuse).
  ALLOW_BACKUP_INSIDE_SOURCE    1 = allow BACKUP_DIR / LOG_DIR inside
                                SOURCE_DIR; they are then excluded from the
                                archive. Default: 0 (refuse).

Notes:
  Deprecated short-name aliases are still accepted: STOP_CMD, START_CMD,
  SRC_DIR, PRE_BACKUP_CMD, POST_BACKUP_CMD (full names win when both are set).
  A hook failure is logged as a warning and never aborts the run. Each hook
  supports one unnumbered command plus up to 10 numbered commands (_1 .. _10),
  executed in that order. Hooks run in a subshell of this script and may use
  its variables, e.g. PRE_BACKUP_COMMAND="dump.sh $SOURCE_DIR".
  GNU tar honours the GZIP environment variable, e.g. GZIP=-1 ./backup.sh
  trades compression ratio for speed.

Files:
  .env                                                   Optional, next to this script
  <BACKUP_DIR>/<BACKUP_PREFIX>_backup_<timestamp>.tar.gz           Backup archive
  <BACKUP_DIR>/<BACKUP_PREFIX>_backup_<timestamp>.tar.gz.sha256     Checksum sidecar
  <BACKUP_DIR>/<BACKUP_PREFIX>_backup_before_restore_<timestamp>.tar.gz
                                                               Pre-restore safety snapshot
  <BACKUP_DIR>/.staging/                                 Staging copy (STAGING_ENABLED=1)
  <LOG_DIR>/<BACKUP_PREFIX>_backup_<timestamp>.log                 Backup log
  <LOG_DIR>/<BACKUP_PREFIX>_restore_<timestamp>.log                Restore log
  <LOG_DIR>/.<BACKUP_PREFIX>.lock                          Lock file (flock)
  <LOG_DIR>/.<BACKUP_PREFIX>_run.lock/                    Lock directory (mkdir fallback)

Examples:
  ./backup.sh
  ./backup.sh --target-dir /srv/app/data
  ./backup.sh --restore-latest
  ./backup.sh --restore-latest --target-dir /srv/app/newdata
  ./backup.sh --restore-file /var/backups/app/app_backup_20260101_020000.tar.gz --yes

Exit codes:
  0  success
  1  runtime failure
  2  invalid command-line usage
  3  restore cancelled by the user
EOF
}

MODE=backup
RESTORE_FILE=""
TARGET_DIR=""
ASSUME_YES=0
QUIET=0
VERIFY_ALL=0

while [ $# -gt 0 ]; do
    case "$1" in
        -h|--help)
            print_usage; exit 0 ;;
        --restore-file)
            [ $# -lt 2 ] && { printf 'error: --restore-file requires a value\n' >&2; exit 2; }
            MODE=restore; RESTORE_FILE="$2"; shift 2 ;;
        --restore-file=*)
            MODE=restore; RESTORE_FILE="${1#--restore-file=}"; shift ;;
        --restore-latest)
            MODE=restore; shift ;;
        --verify)
            MODE=verify; shift ;;
        --verify-all)
            MODE=verify; VERIFY_ALL=1; shift ;;
        --target-dir)
            [ $# -lt 2 ] && { printf 'error: --target-dir requires a value\n' >&2; exit 2; }
            TARGET_DIR="$2"; shift 2 ;;
        --target-dir=*)
            TARGET_DIR="${1#--target-dir=}"; shift ;;
        -y|--yes)
            ASSUME_YES=1; shift ;;
        -q|--quiet)
            QUIET=1; shift ;;
        *)
            printf 'error: unknown option: %s\n' "$1" >&2
            printf 'try: %s --help\n' "$0" >&2
            exit 2 ;;
    esac
done

# ----------------------------------------------------------------------------
# Configuration loading
# ----------------------------------------------------------------------------

# Resolve this script's directory (used to locate .env and to anchor relative paths)
SCRIPT_DIR=$(cd "$(dirname "$0")" && pwd)

# Registry of all recognized configuration variables. Deprecated short names
# are listed in ALIASES and mapped to the full names below.
HOOK_MAX=10
CONFIG_VARS="STOP_COMMAND START_COMMAND SOURCE_DIR BACKUP_DIR MAX_BACKUPS BACKUP_PREFIX LOG_DIR \
PRE_BACKUP_COMMAND POST_BACKUP_COMMAND PRE_RESTORE_COMMAND POST_RESTORE_COMMAND \
MAX_PRE_RESTORE_SNAPSHOTS STAGING_ENABLED STRICT_TAR LOCK_IMPL \
ALLOW_TOP_LEVEL_RESTORE ALLOW_BACKUP_INSIDE_SOURCE"
_n=1
while [ "$_n" -le "$HOOK_MAX" ]; do
    CONFIG_VARS="$CONFIG_VARS PRE_BACKUP_COMMAND_${_n} POST_BACKUP_COMMAND_${_n} \
PRE_RESTORE_COMMAND_${_n} POST_RESTORE_COMMAND_${_n}"
    _n=$((_n + 1))
done
unset _n
ALIASES="STOP_COMMAND:STOP_CMD START_COMMAND:START_CMD SOURCE_DIR:SRC_DIR \
PRE_BACKUP_COMMAND:PRE_BACKUP_CMD POST_BACKUP_COMMAND:POST_BACKUP_CMD"
ALLOWED_VARS=" $CONFIG_VARS "
for _pair in $ALIASES; do
    ALLOWED_VARS="$ALLOWED_VARS${_pair#*:} "
done
unset _pair

# Load the .env file (file config, lower priority than the system environment).
# The file is sourced in a subshell so that it can never touch this script's
# own variables; only registered keys that are not already set in the
# invoking environment are copied back. Any failing command or syntax error
# in .env aborts the run. Caveat: values containing newlines are truncated.
if [ -f "$SCRIPT_DIR/.env" ]; then
    _env_dump=$( set -e; set -a; . "$SCRIPT_DIR/.env" 2>&1; env ) || {
        printf '[%s] [ERROR] failed to load %s/.env\n%s\n' \
            "$(date +%Y%m%d_%H%M%S)" "$SCRIPT_DIR" "$_env_dump" >&2
        exit 1
    }
    [ -n "$_env_dump" ] || {
        printf '[%s] [ERROR] failed to load %s/.env: no variables were exported\n' \
            "$(date +%Y%m%d_%H%M%S)" "$SCRIPT_DIR" >&2
        exit 1
    }
    # The loop must run in this shell (both sides of a pipeline are
    # subshells in POSIX sh, which would silently drop the assignments),
    # and a temp file is used instead of a heredoc so that values
    # containing "$( )" are never re-expanded.
    _env_file=$(mktemp 2>/dev/null) || {
        printf '[%s] [ERROR] cannot create temp file for .env processing\n' "$(date +%Y%m%d_%H%M%S)" >&2
        exit 1
    }
    printf '%s\n' "$_env_dump" >"$_env_file"
    while IFS= read -r _line; do
        _k=${_line%%=*}; _v=${_line#*=}
        case "$ALLOWED_VARS" in *" $_k "*) ;; *) continue ;; esac
        eval "[ \"\${$_k+set}\" ]" && continue
        eval "$_k=\$_v"
    done <"$_env_file"
    rm -f "$_env_file"
    unset _env_dump _line
fi
unset _k _v ALLOWED_VARS _env_file

# Built-in defaults (lowest priority)
: "${MAX_BACKUPS:=30}"
: "${MAX_PRE_RESTORE_SNAPSHOTS:=3}"
: "${BACKUP_PREFIX:=app}"
: "${LOG_DIR:=./logs/}"
: "${STAGING_ENABLED:=0}"
: "${STRICT_TAR:=0}"
: "${LOCK_IMPL:=auto}"
: "${ALLOW_TOP_LEVEL_RESTORE:=0}"
: "${ALLOW_BACKUP_INSIDE_SOURCE:=0}"

# Backward-compatible aliases: deprecated short names still work, but a full
# name always wins when both are set.
for _pair in $ALIASES; do
    _full=${_pair%%:*}; _short=${_pair#*:}
    eval "[ -n \"\${$_full:-}\" ]" || eval "$_full=\${$_short:-}"
    eval "unset $_short"
done
unset _pair _full _short ALIASES

# --target-dir overrides SOURCE_DIR (highest priority, applies to both modes).
# Relative CLI paths resolve against the current working directory (intuitive
# when typed interactively); config paths resolve against the script directory.
if [ -n "$TARGET_DIR" ]; then
    SOURCE_DIR="$TARGET_DIR"
    SOURCE_BASE="$(pwd)"
else
    SOURCE_BASE="$SCRIPT_DIR"
fi

# canonicalize_path DIR BASE: resolve DIR against BASE when relative, then
# remove '.', '..' and duplicate separators lexically (the path does not have
# to exist). Prints an absolute path without a trailing slash ("/" for root).
canonicalize_path() {
    local _in="$1" _base="$2" _out="" _ifs="$IFS" _seg
    case "$_in" in
        /*) ;;
        *)  _in="$_base/$_in" ;;
    esac
    IFS='/'
    # shellcheck disable=SC2086 # word splitting on '/' is intended here
    set -- $_in
    IFS="$_ifs"
    for _seg in "$@"; do
        case "$_seg" in
            ''|.) ;;
            ..)  _out="${_out%/*}" ;;
            *)   _out="$_out/$_seg" ;;
        esac
    done
    printf '%s' "${_out:-/}"
}

[ -n "${SOURCE_DIR:-}" ] && SOURCE_DIR=$(canonicalize_path "$SOURCE_DIR" "$SOURCE_BASE")
[ -n "${BACKUP_DIR:-}" ] && BACKUP_DIR=$(canonicalize_path "$BACKUP_DIR" "$SCRIPT_DIR")
[ -n "${LOG_DIR:-}" ]    && LOG_DIR=$(canonicalize_path "$LOG_DIR" "$SCRIPT_DIR")
unset TARGET_DIR SOURCE_BASE

# ----------------------------------------------------------------------------
# Logging and small helpers
# ----------------------------------------------------------------------------

# Unified log output: appended to the current log file (when available) and
# written to the terminal. INFO goes to stdout, WARN / ERROR to stderr;
# --quiet hides INFO lines from the terminal only.
_log() {
    local level="$1" msg stream=1
    shift
    msg="[$(date +%Y%m%d_%H%M%S)] [$level] $*"
    [ "$level" = INFO ] || stream=2
    if [ -n "${LOG_FILE:-}" ] && [ -d "${LOG_DIR:-}" ]; then
        printf '%s\n' "$msg" >>"$LOG_FILE" 2>/dev/null \
            || printf 'warning: cannot write log file: %s\n' "$LOG_FILE" >&2
    fi
    if [ "$level" != INFO ] || [ "$QUIET" -eq 0 ]; then
        printf '%s\n' "$msg" >&"$stream"
    fi
}
log_info()  { _log INFO  "$@"; }
log_warn()  { _log WARN  "$@"; }
log_error() { _log ERROR "$@"; }

# die [EXIT_CODE] MESSAGE: log an error and exit. Works before a log file
# exists (the message then goes to stderr only).
die() {
    if [ $# -ge 2 ]; then
        log_error "$2"
        exit "$1"
    fi
    log_error "$1"
    exit 1
}

# is_uint VALUE: succeed when VALUE is a non-negative integer.
is_uint() {
    case "$1" in
        ''|*[!0-9]*) return 1 ;;
    esac
    return 0
}

# require_vars NAME...: fail when any of the named variables is empty.
require_vars() {
    local missing="" name
    for name in "$@"; do
        eval "[ -n \"\${$name:-}\" ]" || missing="$missing $name"
    done
    [ -z "$missing" ] || die "missing required config:$missing"
}

# ensure_dir DIR LABEL: create DIR (and parents) or fail with a clear message.
ensure_dir() {
    mkdir -p "$1" 2>/dev/null || die "cannot create $2: $1"
}

# unique_timestamp: print a timestamp that does not collide with any existing
# archive/log name. Runs are serialized by the lock, so two runs started in the
# same second would otherwise overwrite each other's archive and log.
unique_timestamp() {
    local base ts n=1
    base=$(date +%Y%m%d_%H%M%S)
    ts="$base"
    while [ -e "$BACKUP_DIR/${BACKUP_PREFIX}_backup_${ts}.tar.gz" ] \
        || [ -e "$LOG_DIR/${BACKUP_PREFIX}_backup_${ts}.log" ] \
        || [ -e "$BACKUP_DIR/${BACKUP_PREFIX}_backup_before_restore_${ts}.tar.gz" ] \
        || [ -e "$LOG_DIR/${BACKUP_PREFIX}_restore_${ts}.log" ]; do
        n=$((n + 1))
        ts="${base}_${n}"
    done
    printf '%s' "$ts"
}

# check_prefix: the prefix is used as a file name and as a glob prefix.
check_prefix() {
    case "$BACKUP_PREFIX" in
        ''|*/*|*['*?']*)
            die "BACKUP_PREFIX must be a non-empty name without slashes or glob characters (got: $BACKUP_PREFIX)" ;;
    esac
}

# Run a user hook command in a subshell (isolated: the hook cannot modify
# script state, and an `exit` inside it only ends the hook). The hook's own
# output is appended to the current log file; when a hook fails, the last
# lines of its output are echoed to the terminal. A non-zero exit code is
# logged as a warning and never aborts the run. The lock descriptor is
# closed so that daemons started from a hook do not inherit the lock.
# Args: 1=hook name  2=command
run_hook() {
    local name="$1" cmd="$2" rc=0 out
    [ -n "$cmd" ] || return 0
    log_info "running hook ${name}: ${cmd}"
    out=$(mktemp 2>/dev/null)
    if [ -n "$out" ]; then
        ( eval "$cmd" ) >"$out" 2>&1 9>&-
        rc=$?
        if [ -n "${LOG_FILE:-}" ] && [ -f "$LOG_FILE" ]; then
            cat "$out" >>"$LOG_FILE" 2>/dev/null
        fi
        if [ "$rc" -ne 0 ]; then
            log_warn "hook ${name} failed (exit code: ${rc}); continuing. Last hook output lines:"
            tail -n 20 "$out" 2>/dev/null | while IFS= read -r line; do printf '    %s\n' "$line" >&2; done
        fi
        rm -f "$out"
    else
        # No temp file available: at least keep the hook output visible.
        if [ -n "${LOG_FILE:-}" ] && [ -f "$LOG_FILE" ]; then
            ( eval "$cmd" ) >>"$LOG_FILE" 2>&1 9>&-
        else
            ( eval "$cmd" ) 9>&-
        fi
        rc=$?
        [ "$rc" -eq 0 ] || log_warn "hook ${name} failed (exit code: ${rc}); continuing"
    fi
    return 0
}

# Run a chain of hook commands: the base (unnumbered) variable first, then
# the numbered variants _1 .. _10 in ascending order. Empty or unset entries
# are skipped and do NOT stop the chain. Each entry is executed through
# run_hook (isolated subshell, failures are warnings).
# Args: 1=chain label (e.g. PRE_BACKUP)  2=base variable name
run_hook_chain() {
    local label="$1" base="$2" n=1 cmd
    eval "cmd=\${${base}:-}"
    run_hook "$label" "$cmd"
    while [ "$n" -le "$HOOK_MAX" ]; do
        eval "cmd=\${${base}_${n}:-}"
        run_hook "${label}_${n}" "$cmd"
        n=$((n + 1))
    done
    return 0
}

# Run STOP_COMMAND / START_COMMAND. Output goes to the log file; on failure
# the last lines are echoed to the terminal like a failed hook. The lock
# descriptor is closed so a service started here does not inherit the lock.
run_service_command() {
    local rc=0 out
    out=$(mktemp 2>/dev/null)
    if [ -n "$out" ]; then
        ( eval "$1" ) >"$out" 2>&1 9>&-
        rc=$?
        if [ -n "${LOG_FILE:-}" ] && [ -f "$LOG_FILE" ]; then
            cat "$out" >>"$LOG_FILE" 2>/dev/null
        fi
        if [ "$rc" -ne 0 ]; then
            tail -n 20 "$out" 2>/dev/null | while IFS= read -r line; do printf '    %s\n' "$line" >&2; done
        fi
        rm -f "$out"
    elif [ -n "${LOG_FILE:-}" ]; then
        ( eval "$1" ) >>"$LOG_FILE" 2>&1 9>&-
        rc=$?
    else
        ( eval "$1" ) >/dev/null 2>&1 9>&-
        rc=$?
    fi
    return "$rc"
}

# ----------------------------------------------------------------------------
# Checksums (sha256 sidecar files, written next to each archive)
# ----------------------------------------------------------------------------

SHA_TOOL=""
detect_sha_tool() {
    if command -v sha256sum >/dev/null 2>&1; then
        SHA_TOOL=sha256sum
    elif command -v shasum >/dev/null 2>&1 && shasum -a 256 /dev/null >/dev/null 2>&1; then
        SHA_TOOL=shasum
    else
        SHA_TOOL=""
    fi
}

sha256_of() {
    case "$SHA_TOOL" in
        sha256sum) sha256sum "$1" 2>/dev/null | awk 'NR==1{print $1}' ;;
        shasum)    shasum -a 256 "$1" 2>/dev/null | awk 'NR==1{print $1}' ;;
    esac
    return 0
}

# write_checksum FILE: write FILE.sha256 ("<hash>  <basename>") when a sha256
# tool is available; otherwise log that no checksum was written.
write_checksum() {
    local hash tmp
    [ -n "$SHA_TOOL" ] || { log_info "no sha256 tool available; skipping checksum for $(basename "$1")"; return 0; }
    hash=$(sha256_of "$1")
    [ -n "$hash" ] || { log_warn "could not compute checksum for $1"; return 0; }
    # Write to a temp file and rename, so an interrupted run never leaves a
    # half-written sidecar that would look like a corrupted archive.
    tmp="$1.sha256.tmp.$$"
    if printf '%s  %s\n' "$hash" "$(basename "$1")" >"$tmp"; then
        mv -f "$tmp" "$1.sha256" || { rm -f "$tmp" 2>/dev/null; log_warn "could not write $1.sha256"; }
    else
        rm -f "$tmp" 2>/dev/null
        log_warn "could not write $1.sha256"
    fi
}

# check_checksum FILE [quiet]: fail on a mismatch. A missing sidecar is not an
# error (older archives have none) unless STRICT_TAR=1.
check_checksum() {
    local expected actual
    if [ ! -f "$1.sha256" ]; then
        if [ "$STRICT_TAR" = 1 ]; then
            log_error "missing checksum sidecar: $1.sha256 (STRICT_TAR=1)"
            return 1
        fi
        [ "${2:-}" = quiet ] || log_info "no checksum sidecar for $(basename "$1"); skipping checksum check"
        return 0
    fi
    [ -n "$SHA_TOOL" ] || { log_warn "no sha256 tool available; cannot verify $1.sha256"; return 0; }
    expected=$(awk 'NR==1{print $1}' "$1.sha256" 2>/dev/null)
    actual=$(sha256_of "$1")
    if [ -n "$actual" ] && [ "$actual" = "$expected" ]; then
        return 0
    fi
    log_error "checksum mismatch for $1"
    return 1
}

# ----------------------------------------------------------------------------
# Concurrency lock
#   Primary: flock on LOG_DIR/.<PREFIX>.lock (released by the kernel when the
#   process dies, so no stale lock can exist). Fallback when flock is
#   unavailable or on filesystems that do not support it (flock exit code
#   other than 0/1): mkdir lock directory holding the owner pid; a stale
#   directory is taken over by an atomic rename so that only one of several
#   waiters can win.
# ----------------------------------------------------------------------------

LOCK_TYPE=""
LOCK_DIR=""
LOCK_FILE=""
LOCK_FD=9

acquire_lock() {
    local opid moved_pid stale _flock_rc
    LOCK_DIR="$LOG_DIR/.${BACKUP_PREFIX}_run.lock"
    # shellcheck disable=SC2034  # used through eval below
    LOCK_FILE="$LOG_DIR/.${BACKUP_PREFIX}.lock"

    if [ "$LOCK_IMPL" != mkdir ] && command -v flock >/dev/null 2>&1 \
        && eval "exec $LOCK_FD>\"\$LOCK_FILE\"" 2>/dev/null; then
        flock -n "$LOCK_FD" 2>/dev/null
        _flock_rc=$?
        case "$_flock_rc" in
            0)
                LOCK_TYPE=flock
                printf '%s\n' "$$" >&"$LOCK_FD"
                # A lock directory left by an older version of this script still
                # indicates a running instance; honour it once and clean it up.
                if [ -d "$LOCK_DIR" ]; then
                    opid=$(cat "$LOCK_DIR/pid" 2>/dev/null)
                    if [ -n "$opid" ] && [ "$opid" != "$$" ] && kill -0 "$opid" 2>/dev/null; then
                        flock -u "$LOCK_FD" 2>/dev/null
                        die "another instance is already running (pid $opid, lock: $LOCK_DIR)"
                    fi
                    log_warn "removing stale lock: $LOCK_DIR"
                    rm -rf "$LOCK_DIR" 2>/dev/null
                fi
                return 0 ;;
            1)
                # Exit code 1 is flock's "lock is held" answer.
                die "another instance is already running (lock: $LOCK_FILE)" ;;
            *)
                # Any other code means flock cannot work here (unsupported
                # filesystem, ...): fall back to the mkdir lock.
                if [ "$LOCK_IMPL" = flock ]; then
                    die "LOCK_IMPL=flock requested but flock is not usable on $LOG_DIR (exit code $_flock_rc)"
                fi
                log_warn "flock is not supported on $LOG_DIR (exit code $_flock_rc); falling back to a mkdir lock"
                eval "exec $LOCK_FD>&-" 2>/dev/null ;;
        esac
    elif [ "$LOCK_IMPL" = flock ]; then
        die "LOCK_IMPL=flock requested but flock is not available"
    fi

    if mkdir "$LOCK_DIR" 2>/dev/null; then
        printf '%s\n' "$$" >"$LOCK_DIR/pid" 2>/dev/null
        LOCK_TYPE="mkdir"
        return 0
    fi
    opid=$(cat "$LOCK_DIR/pid" 2>/dev/null)
    if [ -n "$opid" ] && [ "$opid" != "$$" ] && kill -0 "$opid" 2>/dev/null; then
        die "another instance is already running (pid $opid, lock: $LOCK_DIR)"
    fi
    log_warn "removing stale lock (owner pid ${opid:-unknown} is not running): $LOCK_DIR"
    # Rename instead of rm -rf: only one of several concurrent waiters can
    # rename the directory; a waiter that moved a fresh lock (pid differs
    # from the stale pid it read) puts it back and reports the running owner.
    stale="${LOCK_DIR}.stale.$$"
    if mv "$LOCK_DIR" "$stale" 2>/dev/null; then
        moved_pid=$(cat "$stale/pid" 2>/dev/null)
        if [ "$moved_pid" = "$opid" ]; then
            rm -rf "$stale" 2>/dev/null
        else
            mv "$stale" "$LOCK_DIR" 2>/dev/null
            die "another instance is already running (pid ${moved_pid:-unknown}, lock: $LOCK_DIR)"
        fi
    fi
    if mkdir "$LOCK_DIR" 2>/dev/null; then
        printf '%s\n' "$$" >"$LOCK_DIR/pid" 2>/dev/null
        LOCK_TYPE="mkdir"
        return 0
    fi
    die "cannot acquire lock: $LOCK_DIR"
}

release_lock() {
    local pid
    case "$LOCK_TYPE" in
        flock)
            flock -u "$LOCK_FD" 2>/dev/null
            eval "exec $LOCK_FD>&-" 2>/dev/null ;;
        mkdir)
            [ -n "$LOCK_DIR" ] && [ -d "$LOCK_DIR" ] || return 0
            pid=$(cat "$LOCK_DIR/pid" 2>/dev/null)
            [ "$pid" = "$$" ] && rm -rf "$LOCK_DIR" 2>/dev/null ;;
    esac
    return 0
}

# ----------------------------------------------------------------------------
# Service lifecycle and exit handling
# ----------------------------------------------------------------------------

START_ATTEMPTED=0
STOP_ATTEMPTED=0
BACKUP_TMP=""
RESTORE_TMP=""
OLD_SIDE=""
STAGING_DIR=""

# Safety net: ensure the service is (re)started on any exit, but only if a
# stop was actually attempted and a start command is configured. Idempotent.
ensure_service_started() {
    local rc
    [ "$START_ATTEMPTED" -eq 1 ] && return 0
    [ "${STOP_ATTEMPTED:-0}" -eq 0 ] && return 0
    [ -z "${START_COMMAND:-}" ] && return 0
    START_ATTEMPTED=1
    log_info "starting service: $START_COMMAND"
    run_service_command "$START_COMMAND"
    rc=$?
    [ "$rc" -eq 0 ] || log_warn "start service failed (exit code: $rc)"
    return 0
}

# Stop the service once; on failure try to start it again and abort.
stop_service() {
    local rc
    log_info "stopping service: $STOP_COMMAND"
    STOP_ATTEMPTED=1
    run_service_command "$STOP_COMMAND"
    rc=$?
    if [ "$rc" -ne 0 ]; then
        log_error "stop service failed (exit code: $rc)"
        ensure_service_started
        exit 1
    fi
    return 0
}

on_exit() {
    # Remove a partially written archive / extraction directory / staging copy
    # so that an interrupted run never leaves something that looks like a
    # valid backup.
    [ -z "$BACKUP_TMP" ] || rm -f "$BACKUP_TMP" 2>/dev/null
    [ -z "$RESTORE_TMP" ] || rm -rf "$RESTORE_TMP" 2>/dev/null
    if [ -n "$STAGING_DIR" ]; then
        rm -rf "$STAGING_DIR" 2>/dev/null
        rmdir "$(dirname "$STAGING_DIR")" 2>/dev/null || true
    fi
    # A restore interrupted between moving the old data aside and finishing
    # the swap would otherwise leave SOURCE_DIR missing and the original data
    # in an unreferenced *.pre_restore.* directory. Put it back when the
    # target is absent; never delete it.
    if [ -n "$OLD_SIDE" ] && [ -e "$OLD_SIDE" ]; then
        if [ ! -e "$SOURCE_DIR" ] && [ ! -L "$SOURCE_DIR" ] \
            && mv "$OLD_SIDE" "$SOURCE_DIR" 2>/dev/null; then
            log_warn "restore interrupted; previous data moved back to $SOURCE_DIR"
        else
            log_error "restore interrupted; previous data left at: $OLD_SIDE (move it back manually)"
        fi
    fi
    ensure_service_started
    release_lock
}
trap 'on_exit' EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM

# ----------------------------------------------------------------------------
# Shared validation and archive helpers
# ----------------------------------------------------------------------------

# guard_restore_target: refuse targets that would be catastrophic to swap.
guard_restore_target() {
    [ "$SOURCE_DIR" != "/" ] || die "refusing to restore to root directory"
    case "$SOURCE_DIR" in
        /*/*) ;;
        *)
            [ "$ALLOW_TOP_LEVEL_RESTORE" = 1 ] \
                || die "refusing to restore into top-level directory: $SOURCE_DIR (set ALLOW_TOP_LEVEL_RESTORE=1 to override)" ;;
    esac
    # Moving SOURCE_DIR aside and deleting it after a successful swap would
    # take the archives / logs with it when they live inside the target.
    case "$BACKUP_DIR/" in
        "$SOURCE_DIR"/*) die "refusing to restore into $SOURCE_DIR: it contains BACKUP_DIR ($BACKUP_DIR)" ;;
    esac
    case "$LOG_DIR/" in
        "$SOURCE_DIR"/*) die "refusing to restore into $SOURCE_DIR: it contains LOG_DIR ($LOG_DIR)" ;;
    esac
}

# check_nesting: BACKUP_DIR / LOG_DIR inside SOURCE_DIR would put previous
# archives and logs into every new archive (the archive grows on every run).
# Refuse unless the operator opts in; when allowed, the nested directories
# are excluded from the archive and from the staging sync.
_rel_backup=""
_rel_log=""
check_nesting() {
    [ "$BACKUP_DIR" != "$SOURCE_DIR" ] || die "BACKUP_DIR must not be the same directory as SOURCE_DIR"
    [ "$LOG_DIR" != "$SOURCE_DIR" ] || die "LOG_DIR must not be the same directory as SOURCE_DIR"
    _rel_backup=""; _rel_log=""
    case "$BACKUP_DIR/" in "$SOURCE_DIR"/*) _rel_backup="${BACKUP_DIR#"$SOURCE_DIR"/}" ;; esac
    case "$LOG_DIR/" in "$SOURCE_DIR"/*) _rel_log="${LOG_DIR#"$SOURCE_DIR"/}" ;; esac
    if { [ -n "$_rel_backup" ] || [ -n "$_rel_log" ]; } && [ "$ALLOW_BACKUP_INSIDE_SOURCE" != 1 ]; then
        die "BACKUP_DIR/LOG_DIR is inside SOURCE_DIR and would be archived on every run (set ALLOW_BACKUP_INSIDE_SOURCE=1 to exclude it instead)"
    fi
}

# tar_exclude_args BASENAME: print --exclude options for the nested directories
# (space separated; the caller disables globbing while expanding them).
tar_exclude_args() {
    local bn="$1"
    [ -z "$_rel_backup" ] || printf -- '--exclude=%s/%s --exclude=%s/%s/* ' "$bn" "$_rel_backup" "$bn" "$_rel_backup"
    [ -z "$_rel_log" ] || printf -- '--exclude=%s/%s --exclude=%s/%s/* ' "$bn" "$_rel_log" "$bn" "$_rel_log"
    return 0
}

# create_archive SRC OUT [EXTRA_TAR_ARGS...]: gzip-tar SRC (by its basename,
# so the archive is portable and can be restored to any target path) to OUT.
# tar diagnostics go to the log file. Returns tar's exit code.
create_archive() {
    local src="$1" out="$2"
    shift 2
    # 9>&-: a long-running tar must not inherit the lock file descriptor, or it
    # would keep the lock alive if this script is killed with SIGKILL.
    tar -zcf "$out" "$@" -C "$(dirname "$src")" "$(basename "$src")" 2>>"${LOG_FILE:-/dev/null}" 9>&-
}

# is_archive_readable FILE: tar can list the archive (gzip stream + headers OK).
is_archive_readable() {
    tar -tzf "$1" >/dev/null 2>&1 9>&-
}

# list_archive FILE: list the archive to stdout and return tar's exit status
# (unlike `tar -tzf | wc -l`, which would return wc's status).
list_archive() {
    tar -tzf "$1" 2>>"${LOG_FILE:-/dev/null}" 9>&-
}

# Messages tar may print for conditions that do not invalidate an archive.
TAR_BENIGN='file changed as we read it|file removed before we read it|socket ignored|Removing leading|directory changed while reading|Unix domain socket'

# count_tar_messages SINCE_LINE: number of non-benign tar messages appended to
# the log file after line SINCE_LINE.
count_tar_messages() {
    local n
    n=$(sed -n "$(($1 + 1)),\$p" "$LOG_FILE" 2>/dev/null | grep -v -E "$TAR_BENIGN" | grep -c . 2>/dev/null)
    printf '%s' "${n:-0}"
}

# check_free_space: warn when the free space on BACKUP_DIR is below what the
# archive (plus a staging copy, if enabled) may need. Best effort only.
check_free_space() {
    local need avail extra=0
    command -v df >/dev/null 2>&1 && command -v du >/dev/null 2>&1 || return 0
    need=$(du -sk "$SOURCE_DIR" 2>/dev/null | awk 'NR==1{print $1}')
    avail=$(df -Pk "$BACKUP_DIR" 2>/dev/null | awk 'NR==2{print $4}')
    { [ -n "$need" ] && [ -n "$avail" ]; } || return 0
    [ "$STAGING_ENABLED" != 1 ] || extra=$need
    if [ "$avail" -lt $((need + extra)) ]; then
        log_warn "free space on $BACKUP_DIR is ${avail} KB; source is ${need} KB$( [ "$extra" -gt 0 ] && printf ' + %s KB for the staging copy' "$extra") - the run may fail with 'no space left'"
    fi
    return 0
}

# cleanup_old_files DIR PATTERN KEEP VERIFY: keep the newest KEEP files in DIR
# matching PATTERN. Files are ordered by name descending (timestamp in the
# name => newest first), so ordering does not depend on file mtime. With
# VERIFY=1, unreadable archives are skipped and not counted. Files whose name
# contains "before_restore" are never touched unless the pattern asks for
# them. The checksum sidecar is removed together with its archive.
cleanup_old_files() {
    local dir="$1" pat="$2" keep="$3" verify="$4" kept=0 f list=""
    # First pass: collect the matches newest-first (glob order is ascending).
    for f in "$dir"/$pat; do
        [ -f "$f" ] || continue
        case "$f" in
            *before_restore*)
                case "$pat" in *before_restore*) ;; *) continue ;; esac ;;
        esac
        list="$f
$list"
    done
    [ -n "$list" ] || return 0
    # Second pass in a temp file: a pipeline would run the loop (and its
    # counter) in a subshell.
    local list_file
    list_file=$(mktemp 2>/dev/null) || list_file="$LOG_DIR/.retention.$$"
    printf '%s' "$list" >"$list_file"
    while IFS= read -r f; do
        [ -n "$f" ] || continue
        # A sidecar is only written after the archive passed the integrity
        # check, so archives with a sidecar skip the expensive full read here
        # (decompressing every archive on every run). Archives without one -
        # e.g. leftovers from a killed run - are still verified.
        if [ "$verify" = 1 ] && [ ! -f "$f.sha256" ] && ! is_archive_readable "$f"; then
            log_warn "skipping unreadable archive in retention (delete it manually): $f"
            continue
        fi
        kept=$((kept + 1))
        [ "$kept" -le "$keep" ] && continue
        rm -f "$f" "$f.sha256" 2>/dev/null || log_warn "failed to delete: $f"
    done <"$list_file"
    rm -f "$list_file" 2>/dev/null
    return 0
}

# rsync_staging: mirror SOURCE_DIR into STAGING_DIR (nested backup/log dirs
# excluded when ALLOW_BACKUP_INSIDE_SOURCE=1).
rsync_staging() {
    set -- -a --delete
    [ -z "$_rel_backup" ] || set -- "$@" "--exclude=/$_rel_backup"
    [ -z "$_rel_log" ] || set -- "$@" "--exclude=/$_rel_log"
    rsync "$@" "$SOURCE_DIR/" "$STAGING_DIR/" 9>&-
}

# ----------------------------------------------------------------------------
# Backup mode
# ----------------------------------------------------------------------------

# Abort a backup: drop any partial archive, restart the service and exit.
fail_backup() {
    [ -z "$BACKUP_TMP" ] || rm -f "$BACKUP_TMP" 2>/dev/null
    BACKUP_TMP=""
    ensure_service_started
    exit 1
}

backup_mode() {
    local ts file part logf src bn rc nerr start lst entries size start_epoch elapsed
    detect_sha_tool
    require_vars STOP_COMMAND SOURCE_DIR BACKUP_DIR START_COMMAND
    is_uint "$MAX_BACKUPS" || die "MAX_BACKUPS must be a positive integer (got: $MAX_BACKUPS)"
    [ "$MAX_BACKUPS" -ge 1 ] || die "MAX_BACKUPS must be >= 1"
    is_uint "$MAX_PRE_RESTORE_SNAPSHOTS" \
        || die "MAX_PRE_RESTORE_SNAPSHOTS must be a non-negative integer (got: $MAX_PRE_RESTORE_SNAPSHOTS)"
    check_prefix
    [ -d "$SOURCE_DIR" ] || die "source directory does not exist: $SOURCE_DIR"
    ensure_dir "$BACKUP_DIR" "backup directory"
    ensure_dir "$LOG_DIR" "log directory"
    check_nesting
    if [ "$STAGING_ENABLED" = 1 ]; then
        command -v rsync >/dev/null 2>&1 || die "STAGING_ENABLED=1 requires rsync in PATH"
    fi

    # Prevent concurrent runs (two crons / manual + cron) from clashing.
    acquire_lock
    start_epoch=$(date +%s)
    # Pick the timestamp after taking the lock so two runs in the same second
    # still get distinct archive / log names.
    ts=$(unique_timestamp)
    file="$BACKUP_DIR/${BACKUP_PREFIX}_backup_${ts}.tar.gz"
    part="$file.part.$$"
    logf="$LOG_DIR/${BACKUP_PREFIX}_backup_${ts}.log"
    LOG_FILE="$logf"
    log_info "backup run started (timestamp: $ts)"
    log_info "source      : $SOURCE_DIR"
    log_info "archive     : $file"
    log_info "log         : $logf"
    check_free_space

    # Step 0: pre-backup hooks. Run BEFORE the service stop so that hooks which
    # need a live service (e.g. a database dump) still work.
    run_hook_chain PRE_BACKUP PRE_BACKUP_COMMAND

    src="$SOURCE_DIR"
    if [ "$STAGING_ENABLED" = 1 ]; then
        # Step 1a: bulk copy while the service is still running.
        STAGING_DIR="$BACKUP_DIR/.staging/$(basename "$SOURCE_DIR")"
        mkdir -p "$STAGING_DIR" || die "cannot create staging directory: $STAGING_DIR"
        log_info "pre-syncing to staging (service still running): $STAGING_DIR"
        rsync_staging >>"$LOG_FILE" 2>&1 || die "rsync pre-sync to staging failed"
        src="$STAGING_DIR"
    fi

    # Step 1b: stop service (as late as possible).
    stop_service

    if [ "$STAGING_ENABLED" = 1 ]; then
        # Step 2a: final incremental sync, then start the service immediately;
        # the archive is created from the copy while the service is up.
        log_info "final sync to staging (service stopped)"
        if ! rsync_staging >>"$LOG_FILE" 2>&1; then
            log_error "rsync final sync to staging failed"
            fail_backup
        fi
        ensure_service_started
    fi

    # Step 2b: create the archive under a temporary name. Only a verified
    # archive gets the final name, so an interrupted run never leaves a
    # truncated file that looks like a valid backup.
    log_info "creating archive from: $src"
    bn=$(basename "$src")
    BACKUP_TMP="$part"
    start=$(wc -l <"$LOG_FILE" 2>/dev/null | tr -d '[:space:]')
    rc=0
    set -f
    # shellcheck disable=SC2046 # tar_exclude_args prints separate --exclude options
    create_archive "$src" "$part" $(tar_exclude_args "$bn") || rc=$?
    set +f
    if [ "$rc" -ne 0 ]; then
        # GNU tar can exit 1 on non-fatal warnings (sockets, changed files, ...).
        # Keep the archive only if it verifies AND (no non-trivial message was
        # reported or STRICT_TAR=0).
        if [ -f "$part" ] && is_archive_readable "$part"; then
            nerr=$(count_tar_messages "$start")
            if [ "$nerr" -gt 0 ] && [ "$STRICT_TAR" = 1 ]; then
                log_error "tar exited with code $rc and reported $nerr non-trivial message(s); discarding archive (STRICT_TAR=1). See $LOG_FILE"
                fail_backup
            fi
            if [ "$nerr" -gt 0 ]; then
                log_warn "tar exited with code $rc and reported $nerr non-trivial message(s); archive verified OK and is kept (set STRICT_TAR=1 to discard it). See $LOG_FILE"
            else
                log_warn "tar exited with code $rc (non-fatal warnings only); archive verified OK and is kept"
            fi
        else
            log_error "tar archive failed (exit code: $rc). See $LOG_FILE"
            fail_backup
        fi
    fi

    # Step 3: integrity check - never report success on an unreadable archive.
    [ -f "$part" ] || { log_error "archive was not created: $file"; fail_backup; }
    lst=$(mktemp "$LOG_DIR/.verify.XXXXXX" 2>/dev/null) || lst=""
    if [ -n "$lst" ]; then
        list_archive "$part" >"$lst"
        rc=$?
        entries=$(wc -l <"$lst" | tr -d '[:space:]')
        rm -f "$lst"
    else
        is_archive_readable "$part"
        rc=$?
        entries=""
    fi
    if [ "$rc" -ne 0 ] || [ -z "$entries" ] || [ "$entries" -eq 0 ]; then
        log_error "archive failed integrity check (tar -tzf): $part"
        fail_backup
    fi

    # Step 4: finalize under the real name (same-directory rename is atomic).
    mv -f "$part" "$file" || {
        log_error "cannot finalize archive: $file"
        fail_backup
    }
    BACKUP_TMP=""
    write_checksum "$file"
    size=$(du -k "$file" 2>/dev/null | awk 'NR==1{print $1}')
    log_info "archive created and verified successfully (${entries} entries, ${size:-?} KB)"

    # Step 5: start service (failure here is a warning only; backup is already saved)
    ensure_service_started

    # Step 6: post-backup hooks, only after the archive is verified.
    run_hook_chain POST_BACKUP POST_BACKUP_COMMAND

    # Step 7: rolling cleanup (only after a successful backup)
    log_info "retention: keeping newest $MAX_BACKUPS archives/logs"
    cleanup_old_files "$BACKUP_DIR" "${BACKUP_PREFIX}_backup_*.tar.gz" "$MAX_BACKUPS" 1
    cleanup_old_files "$LOG_DIR" "${BACKUP_PREFIX}_backup_*.log" "$MAX_BACKUPS" 0
    if [ "$MAX_PRE_RESTORE_SNAPSHOTS" -ge 1 ]; then
        cleanup_old_files "$BACKUP_DIR" "${BACKUP_PREFIX}_backup_before_restore_*.tar.gz" "$MAX_PRE_RESTORE_SNAPSHOTS" 1
    fi
    # Clean artifacts left by a killed run (no EXIT trap) or an earlier
    # staging configuration.
    for f in "$BACKUP_DIR"/"${BACKUP_PREFIX}_backup_"*.tar.gz.part.*; do
        [ -f "$f" ] || continue
        rm -f "$f" 2>/dev/null && log_warn "removed stale partial archive: $f"
    done
    if [ "$STAGING_ENABLED" != 1 ] && [ -d "$BACKUP_DIR/.staging" ]; then
        rm -rf "$BACKUP_DIR/.staging" 2>/dev/null
    fi

    elapsed=$(( $(date +%s) - start_epoch ))
    log_info "backup completed successfully in ${elapsed}s: $file"
    exit 0
}

# ----------------------------------------------------------------------------
# Restore mode
# ----------------------------------------------------------------------------

# select_archive: print the archive to restore - RESTORE_FILE when given,
# otherwise the newest readable regular backup (before_restore snapshots and
# unreadable archives are skipped).
select_archive() {
    local f newest="" list_file
    if [ -n "$RESTORE_FILE" ]; then
        case "$RESTORE_FILE" in
            /*) ;;
            *)  RESTORE_FILE="$(pwd)/$RESTORE_FILE" ;;
        esac
        [ -f "$RESTORE_FILE" ] || die "restore archive not found: $RESTORE_FILE"
        is_archive_readable "$RESTORE_FILE" || die "backup archive is corrupt or unreadable: $RESTORE_FILE"
        printf '%s\n' "$RESTORE_FILE"
        return 0
    fi
    # Write the candidate list to a temp file and read it line by line (same
    # pattern as verify_mode) so paths with spaces survive.
    list_file=$(mktemp 2>/dev/null) || die "cannot create temp file for archive list"
    for f in "$BACKUP_DIR"/"${BACKUP_PREFIX}"_backup_*.tar.gz; do
        [ -f "$f" ] || continue
        case "$f" in *before_restore*) continue ;; esac
        printf '%s\n' "$f"
    done | sort -r >"$list_file"
    while IFS= read -r f; do
        [ -n "$f" ] || continue
        if is_archive_readable "$f"; then
            newest="$f"
            break
        fi
        log_warn "skipping unreadable archive: $f"
    done <"$list_file"
    rm -f "$list_file" 2>/dev/null
    [ -n "$newest" ] || die "no readable backup archive found in $BACKUP_DIR (prefix: $BACKUP_PREFIX)"
    printf '%s\n' "$newest"
}

# rollback_restore MESSAGE OLD_SIDE TMP ENTRIES_LIST: put the previous data
# back in place, clean up and exit.
rollback_restore() {
    log_error "$1"
    if [ -n "$2" ] && [ -e "$2" ]; then
        rm -rf "$SOURCE_DIR" 2>/dev/null
        if mv "$2" "$SOURCE_DIR" 2>>"$LOG_FILE"; then
            log_info "previous data restored to $SOURCE_DIR"
        else
            log_error "rollback failed; previous data left at: $2"
        fi
    fi
    OLD_SIDE=""
    rm -f "$3" 2>/dev/null
    rm -rf "$4" 2>/dev/null
    exit 1
}

restore_mode() {
    local ts archive answer option mode parent tmp entries_list nentries top old_side pre start_epoch elapsed leftover
    detect_sha_tool
    require_vars BACKUP_DIR SOURCE_DIR BACKUP_PREFIX
    check_prefix
    is_uint "$MAX_BACKUPS" || die "MAX_BACKUPS must be a positive integer (got: $MAX_BACKUPS)"
    [ "$MAX_BACKUPS" -ge 1 ] || die "MAX_BACKUPS must be >= 1"
    is_uint "$MAX_PRE_RESTORE_SNAPSHOTS" \
        || die "MAX_PRE_RESTORE_SNAPSHOTS must be a non-negative integer (got: $MAX_PRE_RESTORE_SNAPSHOTS)"
    [ -d "$BACKUP_DIR" ] || die "backup directory does not exist: $BACKUP_DIR"
    guard_restore_target
    # Refuse stopping the service without a matching start command.
    if [ -n "${STOP_COMMAND:-}" ] && [ -z "${START_COMMAND:-}" ]; then
        die "STOP_COMMAND is set but START_COMMAND is empty; refusing to stop without start"
    fi
    ensure_dir "$LOG_DIR" "log directory"

    # Acquire lock before selecting the archive and prompting, so a concurrent
    # backup cannot start (or delete the archive) mid-restore.
    acquire_lock
    start_epoch=$(date +%s)
    ts=$(unique_timestamp)
    LOG_FILE="$LOG_DIR/${BACKUP_PREFIX}_restore_${ts}.log"
    log_info "restore mode started (timestamp: $ts)"

    # An earlier interrupted restore may have left the original data in a
    # *.pre_restore.* directory. Never overwrite it; require manual handling.
    for leftover in "$SOURCE_DIR".pre_restore.*; do
        [ -e "$leftover" ] || continue
        die "found leftover from an interrupted restore: $leftover (move or remove it manually before restoring)"
    done

    # Locate and integrity-check the archive BEFORE stopping anything or
    # touching data.
    archive=$(select_archive) || exit $?
    check_checksum "$archive" || die "checksum mismatch, refusing to restore: $archive"
    log_info "archive to restore: $archive"

    printf 'Backup archive : %s\n' "$archive"
    printf 'Restore target : %s\n' "$SOURCE_DIR"
    if [ "$ASSUME_YES" -eq 1 ]; then
        mode=2
        log_info "--yes given: restoring with a pre-restore safety snapshot"
    else
        printf 'Proceed with restore? [y/yes to confirm, others to cancel]: '
        read -r answer
        case "$answer" in
            [yY]|[yY][eE][sS]) ;;
            *) log_info "restore cancelled by user"; exit 3 ;;
        esac

        printf 'How to handle the existing data folder?\n'
        printf '  1) Overwrite existing data directly\n'
        printf '  2) Back up current data first, then overwrite\n'
        printf '     (saved as: %s_backup_before_restore_%s.tar.gz)\n' "$BACKUP_PREFIX" "$ts"
        printf '  3) Cancel\n'
        printf 'Enter option [1/2/3]: '
        read -r option
        case "$option" in
            1) mode=1 ;;
            2) mode=2 ;;
            *) log_info "restore cancelled by user"; exit 3 ;;
        esac
    fi

    # Step 1: pre-restore hooks (before the service stop, like the backup hooks).
    run_hook_chain PRE_RESTORE PRE_RESTORE_COMMAND

    # Step 2: stop the service (when configured) so data is not swapped under
    # a live process.
    if [ -n "${STOP_COMMAND:-}" ]; then
        stop_service
    else
        log_warn "STOP_COMMAND not set; restoring without stopping any service"
    fi

    # Step 3 (option 2): pre-restore safety snapshot of current data.
    if [ "$mode" -eq 2 ]; then
        if [ "$MAX_PRE_RESTORE_SNAPSHOTS" -lt 1 ]; then
            log_warn "MAX_PRE_RESTORE_SNAPSHOTS is 0; skipping the pre-restore snapshot"
        elif [ -d "$SOURCE_DIR" ]; then
            pre="$BACKUP_DIR/${BACKUP_PREFIX}_backup_before_restore_${ts}.tar.gz"
            log_info "creating pre-restore backup: $pre"
            if create_archive "$SOURCE_DIR" "$pre"; then
                write_checksum "$pre"
                log_info "pre-restore backup created"
            else
                log_error "pre-restore backup failed. See $LOG_FILE"
                rm -f "$pre"
                exit 1
            fi
        else
            log_warn "source dir does not exist, skipping pre-restore backup"
        fi
    fi

    # Step 4: extract next to the target (same filesystem, so the final move is
    # an atomic rename), then swap with rollback on failure.
    # Order: validate extract -> move current data aside (rename) -> move new
    # data into place -> delete old data only after success.
    log_info "extracting archive: $archive"
    parent=$(dirname "$SOURCE_DIR")
    mkdir -p "$parent" || die "cannot create parent directory: $parent"
    tmp=$(mktemp -d "$parent/.${BACKUP_PREFIX}_restore.XXXXXX" 2>/dev/null) || die "cannot create temp dir in $parent"
    RESTORE_TMP="$tmp"
    if ! tar -zxf "$archive" -C "$tmp" 2>>"$LOG_FILE" 9>&-; then
        log_error "extraction failed. See $LOG_FILE"
        exit 1
    fi

    nentries=$(ls -1A "$tmp" 2>/dev/null | wc -l | tr -d '[:space:]')
    if [ -z "$nentries" ] || [ "$nentries" -eq 0 ]; then
        log_error "archive is empty"
        exit 1
    fi

    # Move current data aside (same-filesystem rename = atomic).
    old_side=""
    if [ -e "$SOURCE_DIR" ] || [ -L "$SOURCE_DIR" ]; then
        old_side="${SOURCE_DIR}.pre_restore.$$"
        # Register before mv so a signal arriving right after the rename is
        # still handled by on_exit.
        OLD_SIDE="$old_side"
        if ! mv "$SOURCE_DIR" "$old_side" 2>>"$LOG_FILE"; then
            log_error "failed to move existing data aside: $SOURCE_DIR. See $LOG_FILE"
            OLD_SIDE=""
            exit 1
        fi
    fi

    entries_list="${LOG_DIR}/.${BACKUP_PREFIX}_restore_entries.$$"

    if [ "$nentries" -eq 1 ]; then
        top=$(ls -1A "$tmp" 2>/dev/null | head -n 1)
        if [ -d "$tmp/$top" ]; then
            # Normal case (our own backups): archive root is the source dir basename.
            if ! mv "$tmp/$top" "$SOURCE_DIR" 2>>"$LOG_FILE"; then
                rollback_restore "failed to move restored data to $SOURCE_DIR" "$old_side" "$entries_list" "$tmp"
            fi
        else
            # Single non-directory entry: place it inside SOURCE_DIR.
            mkdir -p "$SOURCE_DIR" 2>/dev/null || rollback_restore "cannot create $SOURCE_DIR" "$old_side" "$entries_list" "$tmp"
            if ! mv "$tmp/$top" "$SOURCE_DIR"/ 2>>"$LOG_FILE"; then
                rollback_restore "failed to move restored entry into $SOURCE_DIR" "$old_side" "$entries_list" "$tmp"
            fi
        fi
    else
        # Multi-entry archive (foreign/partial): move every entry into SOURCE_DIR.
        # Line-based read keeps spaces/special chars intact (no word-splitting).
        mkdir -p "$SOURCE_DIR" 2>/dev/null || rollback_restore "cannot create $SOURCE_DIR" "$old_side" "$entries_list" "$tmp"
        if ! ls -1A "$tmp" >"$entries_list" 2>/dev/null; then
            rollback_restore "failed to list archive entries" "$old_side" "$entries_list" "$tmp"
        fi
        while IFS= read -r top; do
            [ -n "$top" ] || continue
            if ! mv "$tmp/$top" "$SOURCE_DIR"/ 2>>"$LOG_FILE"; then
                rollback_restore "failed to move restored entry: $top" "$old_side" "$entries_list" "$tmp"
            fi
        done <"$entries_list"
    fi

    # Success: drop temp dir, entry list, and the aside-rename of old data.
    rm -f "$entries_list" 2>/dev/null
    rm -rf "$tmp" 2>/dev/null
    RESTORE_TMP=""
    if [ -n "$old_side" ] && [ -e "$old_side" ]; then
        rm -rf "$old_side" 2>/dev/null || log_warn "could not remove old data: $old_side"
    fi
    OLD_SIDE=""

    # Step 5: start the service, then run the post-restore hooks.
    ensure_service_started
    run_hook_chain POST_RESTORE POST_RESTORE_COMMAND

    if [ "$MAX_PRE_RESTORE_SNAPSHOTS" -ge 1 ]; then
        cleanup_old_files "$BACKUP_DIR" "${BACKUP_PREFIX}_backup_before_restore_*.tar.gz" "$MAX_PRE_RESTORE_SNAPSHOTS" 1
    fi
    cleanup_old_files "$LOG_DIR" "${BACKUP_PREFIX}_restore_*.log" "$MAX_BACKUPS" 0

    elapsed=$(( $(date +%s) - start_epoch ))
    log_info "restore completed successfully in ${elapsed}s"
    log_info "restored from: $archive"
    log_info "restored to:   $SOURCE_DIR"
    exit 0
}

# ----------------------------------------------------------------------------
# Verify mode: read every byte of the archive(s) and check the checksum.
# `tar -tzf` only proves that the gzip stream and headers are readable; the
# full extraction to /dev/null here also proves the payload is intact.
# ----------------------------------------------------------------------------

verify_mode() {
    local list_file f n=0 failed=0 ok why
    detect_sha_tool
    require_vars BACKUP_DIR BACKUP_PREFIX
    check_prefix
    [ -d "$BACKUP_DIR" ] || die "backup directory does not exist: $BACKUP_DIR"

    list_file=$(mktemp 2>/dev/null) || die "cannot create temp file"
    for f in "$BACKUP_DIR"/"${BACKUP_PREFIX}"_backup_*.tar.gz; do
        [ -f "$f" ] || continue
        case "$f" in *before_restore*) continue ;; esac
        printf '%s\n' "$f"
    done | sort -r >"$list_file"
    if [ ! -s "$list_file" ]; then
        rm -f "$list_file"
        die "no backup archive found in $BACKUP_DIR (prefix: $BACKUP_PREFIX)"
    fi

    while IFS= read -r f; do
        [ -n "$f" ] || continue
        n=$((n + 1))
        ok=1; why=""
        if ! is_archive_readable "$f"; then
            ok=0; why="unreadable archive"
        elif ! check_checksum "$f" quiet; then
            ok=0; why="checksum mismatch"
        elif ! tar -xzf "$f" -O >/dev/null 2>&1; then
            ok=0; why="data error during full read"
        fi
        if [ "$ok" -eq 1 ]; then
            printf 'OK    %s\n' "$f"
        else
            printf 'FAIL  %s (%s)\n' "$f" "$why" >&2
            failed=1
        fi
        [ "$VERIFY_ALL" -eq 1 ] || break
    done <"$list_file"
    rm -f "$list_file"
    exit "$failed"
}

# ----------------------------------------------------------------------------
# Dispatch
# ----------------------------------------------------------------------------

case "$MODE" in
    backup)  backup_mode ;;
    restore) restore_mode ;;
    verify)  verify_mode ;;
esac
