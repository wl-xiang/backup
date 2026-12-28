#!/bin/sh
# ============================================================================
#  Linux Server Generic Backup / Restore Script
#  Runs under /bin/sh (dash, busybox ash, bash) on any Linux distribution.
#
#  `local` is not in POSIX but is supported by dash, busybox ash, bash, ksh
#  and zsh; it is used here to keep helper variables out of the global scope.
#  shellcheck shell=sh disable=SC3043,SC1090,SC1091
#  Configurable via environment variables or a .env file next to this script.

umask 077
#
#  Usage:
#    ./backup.sh                                  # run a backup
#    ./backup.sh --restore-latest                 # restore the latest backup
#    ./backup.sh --restore-file FILE              # restore a specific archive
#    ./backup.sh --restore-latest --target-dir /new/path --yes
#    ./backup.sh --verify                         # fully read the newest archive
#    ./backup.sh --verify-all                     # fully read every archive
#    ./backup.sh --list                           # list the newest archive
#    ./backup.sh --status                         # show last backup status
#    ./backup.sh --help                           # show full usage
# ============================================================================

# ----------------------------------------------------------------------------
# Command line
# ----------------------------------------------------------------------------

print_usage() {
    cat <<'EOF'
Linux Server Generic Backup / Restore Script

Usage:
  ./backup.sh [OPTIONS]

Modes (mutually exclusive; default when no mode option is given is backup):
  (none)                 Run a backup of SOURCE_DIR.
  --restore-latest       Restore the latest usable backup archive into
                         SOURCE_DIR. Unreadable archives and archives whose
                         checksum does not match are skipped with a warning
                         and the next older one is used. Archives from a
                         single-file / glob source are merged into their
                         parent directory (or --target-dir) without deleting
                         unrelated files; directory archives replace the
                         target directory.
  --restore-file FILE    Restore a specific archive (absolute path, or
                         relative to the current working directory).
  --verify               Fully read the newest archive and check its checksum
                         and manifest.
  --verify-all           Same as --verify for every archive in BACKUP_DIR.
  --list                 Show the manifest and file listing of the newest
                         archive.
  --list-file FILE       Show the manifest and file listing of FILE.
  --status               Print the last backup status; exits 1 when the last
                         backup failed, the archive is missing, or it is older
                         than MAX_BACKUP_AGE_HOURS (when configured).

Options:
  --target-dir DIR       Override SOURCE_DIR for this run (applies to backup
  --target-dir=DIR       and restore). A relative DIR resolves against the
                         current working directory.
  -y, --yes              Non-interactive restore: skip both prompts and always
                         take a pre-restore safety snapshot first.
  -q, --quiet            Do not print INFO lines to the terminal (they are
                         still written to the log file).
  --dry-run              Validate and print what would happen; do not stop
                         services, write archives, or modify data.
  -h, --help             Show this help and exit.

Configuration (system env > .env file > built-in defaults):
  STOP_COMMAND    Command to stop the service before backup/restore.  (optional)
  START_COMMAND   Command to start the service after backup/restore. (required
                  when STOP_COMMAND is set)
  SOURCE_DIR      Path to back up / restore: a directory, a single file,
                  or a file pattern with a simple '*' wildcard in the
                  basename, e.g. /path/to/target/app_*.csv.            (required)
  BACKUP_DIR      Directory where archives are written.               (required)
  PRE_BACKUP_COMMAND / _1..10    Hooks run after the lock, before the service
                  stop (e.g. database dump).                         (optional)
  POST_BACKUP_COMMAND / _1..10   Hooks run after the archive is verified and
                  the service started, before retention.            (optional)
  PRE_RESTORE_COMMAND / _1..10   Hooks run after confirmation, before the
                  restore service stop.                             (optional)
  POST_RESTORE_COMMAND / _1..10  Hooks run after the restored data is in place
                  and the service has been started.                 (optional)
  ON_FAILURE_COMMAND / _1..10    Hooks run when a backup/restore run fails.
                  FAILURE_EXIT_CODE, FAILURE_MODE and FAILURE_REASON are set.
  STRICT_HOOKS    critical (default: PRE_BACKUP, PRE_RESTORE and POST_RESTORE
                  failures abort), all (every hook failure aborts), or none
                  (hook failures are warnings only).
  MAX_BACKUPS     Newest N archives and logs to keep. Default: 30
  MIN_BACKUPS     Never delete below this many archives. Default: 1
  MAX_PRE_RESTORE_SNAPSHOTS  Newest N pre-restore safety snapshots to keep
                  (0 disables the snapshot). Default: 3
  MAX_BACKUP_AGE_DAYS        Delete archives/logs older than N days (0 = off).
  MAX_BACKUP_TOTAL_MB        Delete oldest archives above N MB total (0 = off).
  RETENTION_VERIFY           quick (default: trust sidecar, else tar -t) or
                  full (checksum + full read for every archive).
  BACKUP_PREFIX   Prefix for archive / log file names. Default: app
  LOG_DIR         Directory for logs, status and run temp files. Default: ./logs/
  STAGING_ENABLED 1 = copy data with rsync while the service runs, stop only
                  for a final incremental sync, then archive the copy. Default: 0
  STRICT_TAR      1 = discard archives when tar reports non-trivial messages.
                  Default: 0 (tar exit 1 with readable archive is kept; exit 2
                  always fails).
  ARCHIVE_FORMAT  Archive format: tgz (default, tar+gzip; respects
                  COMPRESSOR) or zip. zip requires zip and unzip in PATH.
  COMPRESSOR      gzip (default), pigz, zstd or none (tgz format only).
  GPG_RECIPIENT   Encrypt every archive with this GPG recipient.
  GPG_PASSPHRASE_FILE  Encrypt/decrypt archives symmetrically with this file.
  EXCLUDE_FILE    File with one exclude pattern per line.
  EXCLUDE_PATTERNS  Whitespace separated exclude patterns (no spaces in a
                  pattern; use EXCLUDE_FILE for those).
  PRESERVE_XATTRS 1 = GNU tar stores ACLs, xattrs and sparse files. Default: 1
  ONE_FILE_SYSTEM 1 = GNU tar does not cross mount points. Default: 0
  SYNC_TARGETS    Whitespace separated rsync destinations (local dir or
                  host:path) that receive archive, checksum and manifest.
  SYNC_REQUIRED   1 = a failed sync makes the backup fail. Default: 1
  LOCK_IMPL       auto (default: flock when available, mkdir otherwise),
                  flock or mkdir.
  LOCK_WAIT       Seconds to wait for the lock (0 = fail immediately). Default: 0
  ALLOW_TOP_LEVEL_RESTORE       1 = allow restoring into a top-level directory
                  such as /opt. Default: 0 (refuse).
  ALLOW_SYSTEM_DIR_RESTORE      1 = allow restoring into a direct child of a
                  system directory (/etc, /usr, /var, ...). Default: 0 (refuse).
  ALLOW_BACKUP_INSIDE_SOURCE    1 = allow BACKUP_DIR / LOG_DIR inside
                  SOURCE_DIR; they are then excluded from the archive.
  ALLOW_LOW_SPACE               1 = warn instead of aborting when BACKUP_DIR
                  looks too small. Default: 0
  ALLOW_LOW_SPACE_RESTORE       1 = warn instead of aborting when the restore
                  target filesystem looks too small. Default: 0
  MANAGE_SERVICE_FOR_TARGET     1 = also stop/start the service and run hooks
                  when --target-dir differs from SOURCE_DIR. Default: 0
  MAX_BACKUP_AGE_HOURS          --status fails when the last successful backup
                  is older than N hours (0 = no freshness check). Default: 0

Notes:
  Deprecated short-name aliases are still accepted: STOP_CMD, START_CMD,
  SRC_DIR, PRE_BACKUP_CMD, POST_BACKUP_CMD (full names win when both are set).
  Each hook supports one unnumbered command plus up to 10 numbered commands
  (_1 .. _10), executed in order. Hooks run in a subshell and may use the
  script's variables, e.g. PRE_BACKUP_COMMAND="dump.sh $SOURCE_DIR".
  Hook stdout/stderr is streamed to the log file; on failure the last 20 lines
  are echoed to stderr.
  GNU tar honours the GZIP environment variable, e.g. GZIP=-1 ./backup.sh.

Files:
  .env                                                   Optional, next to this script
  <BACKUP_DIR>/<BACKUP_PREFIX>_backup_<timestamp><ext>       Backup archive
  <BACKUP_DIR>/<BACKUP_PREFIX>_backup_<timestamp><ext>.sha256 Checksum sidecar
  <BACKUP_DIR>/<BACKUP_PREFIX>_backup_<timestamp><ext>.manifest Metadata
  <BACKUP_DIR>/<BACKUP_PREFIX>_backup_before_restore_<timestamp><ext>
                                                             Pre-restore snapshot
  <BACKUP_DIR>/.staging/                                 Staging copy (STAGING_ENABLED=1)
  <LOG_DIR>/<BACKUP_PREFIX>_backup_<timestamp>.log       Backup log
  <LOG_DIR>/<BACKUP_PREFIX>_restore_<timestamp>.log      Restore log
  <LOG_DIR>/.<BACKUP_PREFIX>.status                      Last backup status
  <BACKUP_DIR>/.<BACKUP_PREFIX>.lock                     Lock file (flock)
  <BACKUP_DIR>/.<BACKUP_PREFIX>_run.lock/                Lock directory (mkdir fallback)

Examples:
  ./backup.sh
  ./backup.sh --target-dir /srv/app/data
  ./backup.sh --restore-latest
  ./backup.sh --restore-latest --target-dir /srv/app/newdata --yes
  ./backup.sh --restore-file /var/backups/app/app_backup_20260101_020000.tar.gz --yes
  ./backup.sh --list
  ./backup.sh --status

Exit codes:
  0  success
  1  runtime failure
  2  invalid command-line usage
  3  restore cancelled by the user
EOF
}

MODE=backup
MODE_SET=0
RESTORE_FILE=""
RESTORE_LATEST=0
TARGET_DIR=""
TARGET_DIR_GIVEN=0
ASSUME_YES=0
QUIET=0
VERIFY_ALL=0
DRY_RUN=0
LIST_FILE=""
LIST_LATEST=0

set_mode() {
    _new_mode="$1"
    if [ "$MODE_SET" -eq 1 ] && [ "$MODE" != "$_new_mode" ]; then
        printf 'error: conflicting modes: %s and %s\n' "$MODE" "$_new_mode" >&2
        exit 2
    fi
    MODE="$_new_mode"
    MODE_SET=1
}

while [ $# -gt 0 ]; do
    case "$1" in
        -h|--help)
            print_usage; exit 0 ;;
        --restore-file)
            [ $# -lt 2 ] && { printf 'error: --restore-file requires a value\n' >&2; exit 2; }
            [ -n "$2" ] || { printf 'error: --restore-file requires a non-empty value\n' >&2; exit 2; }
            set_mode restore
            [ "$RESTORE_LATEST" -eq 0 ] || { printf 'error: --restore-file conflicts with --restore-latest\n' >&2; exit 2; }
            RESTORE_FILE="$2"; shift 2 ;;
        --restore-file=*)
            set_mode restore
            RESTORE_FILE="${1#--restore-file=}"
            [ -n "$RESTORE_FILE" ] || { printf 'error: --restore-file requires a non-empty value\n' >&2; exit 2; }
            [ "$RESTORE_LATEST" -eq 0 ] || { printf 'error: --restore-file conflicts with --restore-latest\n' >&2; exit 2; }
            shift ;;
        --restore-latest)
            set_mode restore
            [ -z "$RESTORE_FILE" ] || { printf 'error: --restore-latest conflicts with --restore-file\n' >&2; exit 2; }
            RESTORE_LATEST=1; shift ;;
        --verify)
            set_mode verify; shift ;;
        --verify-all)
            set_mode verify; VERIFY_ALL=1; shift ;;
        --list)
            set_mode list
            [ -z "$LIST_FILE" ] || { printf 'error: --list conflicts with --list-file\n' >&2; exit 2; }
            LIST_LATEST=1; shift ;;
        --list-file)
            [ $# -lt 2 ] && { printf 'error: --list-file requires a value\n' >&2; exit 2; }
            [ -n "$2" ] || { printf 'error: --list-file requires a non-empty value\n' >&2; exit 2; }
            set_mode list
            [ "$LIST_LATEST" -eq 0 ] || { printf 'error: --list-file conflicts with --list\n' >&2; exit 2; }
            LIST_FILE="$2"; shift 2 ;;
        --list-file=*)
            set_mode list
            LIST_FILE="${1#--list-file=}"
            [ -n "$LIST_FILE" ] || { printf 'error: --list-file requires a non-empty value\n' >&2; exit 2; }
            [ "$LIST_LATEST" -eq 0 ] || { printf 'error: --list-file conflicts with --list\n' >&2; exit 2; }
            shift ;;
        --status)
            set_mode status; shift ;;
        --target-dir)
            [ $# -lt 2 ] && { printf 'error: --target-dir requires a value\n' >&2; exit 2; }
            [ -n "$2" ] || { printf 'error: --target-dir requires a non-empty value\n' >&2; exit 2; }
            TARGET_DIR="$2"; TARGET_DIR_GIVEN=1; shift 2 ;;
        --target-dir=*)
            TARGET_DIR="${1#--target-dir=}"
            [ -n "$TARGET_DIR" ] || { printf 'error: --target-dir requires a non-empty value\n' >&2; exit 2; }
            TARGET_DIR_GIVEN=1
            shift ;;
        -y|--yes)
            ASSUME_YES=1; shift ;;
        -q|--quiet)
            QUIET=1; shift ;;
        --dry-run)
            DRY_RUN=1; shift ;;
        *)
            printf 'error: unknown option: %s\n' "$1" >&2
            printf 'try: %s --help\n' "$0" >&2
            exit 2 ;;
    esac
done

# ----------------------------------------------------------------------------
# Configuration loading
# ----------------------------------------------------------------------------

SCRIPT_DIR=$(cd "$(dirname "$0")" && pwd)

# shellcheck disable=SC2034
HOOK_MAX=10
CONFIG_VARS="STOP_COMMAND START_COMMAND SOURCE_DIR BACKUP_DIR MAX_BACKUPS MIN_BACKUPS BACKUP_PREFIX LOG_DIR \
PRE_BACKUP_COMMAND POST_BACKUP_COMMAND PRE_RESTORE_COMMAND POST_RESTORE_COMMAND ON_FAILURE_COMMAND \
MAX_PRE_RESTORE_SNAPSHOTS STAGING_ENABLED STRICT_TAR LOCK_IMPL LOCK_WAIT \
ALLOW_TOP_LEVEL_RESTORE ALLOW_SYSTEM_DIR_RESTORE ALLOW_BACKUP_INSIDE_SOURCE ALLOW_LOW_SPACE ALLOW_LOW_SPACE_RESTORE \
STRICT_HOOKS MAX_BACKUP_AGE_DAYS MAX_BACKUP_TOTAL_MB RETENTION_VERIFY \
EXCLUDE_FILE EXCLUDE_PATTERNS ONE_FILE_SYSTEM PRESERVE_XATTRS \
SYNC_TARGETS SYNC_REQUIRED GPG_RECIPIENT GPG_PASSPHRASE_FILE \
COMPRESSOR ARCHIVE_FORMAT MANAGE_SERVICE_FOR_TARGET MAX_BACKUP_AGE_HOURS"
_n=1
while [ "$_n" -le "$HOOK_MAX" ]; do
    CONFIG_VARS="$CONFIG_VARS PRE_BACKUP_COMMAND_${_n} POST_BACKUP_COMMAND_${_n} \
PRE_RESTORE_COMMAND_${_n} POST_RESTORE_COMMAND_${_n} ON_FAILURE_COMMAND_${_n}"
    _n=$((_n + 1))
done
unset _n
ALIASES="STOP_COMMAND:STOP_CMD START_COMMAND:START_CMD SOURCE_DIR:SRC_DIR \
PRE_BACKUP_COMMAND:PRE_BACKUP_CMD POST_BACKUP_COMMAND:POST_BACKUP_CMD \
ARCHIVE_FORMAT:COMPRESS_FORMAT"
ALLOWED_VARS=" $CONFIG_VARS "
for _pair in $ALIASES; do
    ALLOWED_VARS="$ALLOWED_VARS${_pair#*:} "
done
unset _pair

# file_mode FILE: print octal permission bits (best effort).
file_mode() {
    stat -c %a "$1" 2>/dev/null || stat -f %Lp "$1" 2>/dev/null || printf ''
}

# shell_quote STRING: print STRING as a single-quoted shell word.
shell_quote() {
    printf "'%s'" "$(printf '%s' "$1" | sed "s/'/'\\\\''/g")"
}

# Load .env in a subshell. Only keys that are not already set in the
# environment are emitted, with single-quoted values (newlines preserved).
load_env_file() {
    [ -f "$SCRIPT_DIR/.env" ] || return 0
    _env_mode=$(file_mode "$SCRIPT_DIR/.env")
    case "$_env_mode" in
        ''|*00) ;;
        *) printf '[%s] [WARN] %s/.env is accessible by group/others (mode %s)\n' \
               "$(date +%Y%m%d_%H%M%S)" "$SCRIPT_DIR" "$_env_mode" >&2 ;;
    esac
    _env_out=$(mktemp 2>/dev/null) || { printf 'error: cannot create temp file\n' >&2; exit 1; }
    _env_err=$(mktemp 2>/dev/null) || { rm -f "$_env_out"; printf 'error: cannot create temp file\n' >&2; exit 1; }
    _env_unset=""
    for _k in $ALLOWED_VARS; do
        eval "[ \"\${$_k+set}\" ]" || _env_unset="$_env_unset $_k"
    done
    if ! (
        set -e
        . "$SCRIPT_DIR/.env" >/dev/null
        for _k in $_env_unset; do
            eval "[ \"\${$_k+set}\" ]" || continue
            printf '%s=' "$_k"
            eval "shell_quote \"\${$_k}\""
            printf '\n'
        done
        printf '# ok\n'
    ) >"$_env_out" 2>"$_env_err"; then
        printf '[%s] [ERROR] failed to load %s/.env\n' \
            "$(date +%Y%m%d_%H%M%S)" "$SCRIPT_DIR" >&2
        cat "$_env_err" >&2
        rm -f "$_env_out" "$_env_err"
        exit 1
    fi
    if ! grep -q '^# ok$' "$_env_out" 2>/dev/null; then
        printf '[%s] [ERROR] failed to load %s/.env (did not complete)\n' \
            "$(date +%Y%m%d_%H%M%S)" "$SCRIPT_DIR" >&2
        cat "$_env_err" >&2
        rm -f "$_env_out" "$_env_err"
        exit 1
    fi
    . "$_env_out"
    rm -f "$_env_out" "$_env_err"
    unset _env_mode _env_out _env_err _env_unset _k
}

load_env_file
unset _k

# Built-in defaults (lowest priority)
: "${MAX_BACKUPS:=30}"
: "${MIN_BACKUPS:=1}"
: "${MAX_PRE_RESTORE_SNAPSHOTS:=3}"
: "${MAX_BACKUP_AGE_DAYS:=0}"
: "${MAX_BACKUP_TOTAL_MB:=0}"
: "${RETENTION_VERIFY:=quick}"
: "${BACKUP_PREFIX:=app}"
: "${LOG_DIR:=./logs/}"
: "${STAGING_ENABLED:=0}"
: "${STRICT_TAR:=0}"
: "${LOCK_IMPL:=auto}"
: "${LOCK_WAIT:=0}"
: "${ALLOW_TOP_LEVEL_RESTORE:=0}"
: "${ALLOW_SYSTEM_DIR_RESTORE:=0}"
: "${ALLOW_BACKUP_INSIDE_SOURCE:=0}"
: "${ALLOW_LOW_SPACE:=0}"
: "${ALLOW_LOW_SPACE_RESTORE:=0}"
: "${STRICT_HOOKS:=critical}"
: "${COMPRESSOR:=gzip}"
: "${PRESERVE_XATTRS:=1}"
: "${ONE_FILE_SYSTEM:=0}"
: "${SYNC_TARGETS:=}"
: "${SYNC_REQUIRED:=1}"
: "${GPG_RECIPIENT:=}"
: "${GPG_PASSPHRASE_FILE:=}"
: "${EXCLUDE_FILE:=}"
: "${EXCLUDE_PATTERNS:=}"
: "${MANAGE_SERVICE_FOR_TARGET:=0}"
: "${MAX_BACKUP_AGE_HOURS:=0}"

# Backward-compatible aliases
for _pair in $ALIASES; do
    _full=${_pair%%:*}; _short=${_pair#*:}
    eval "[ -n \"\${$_full:-}\" ]" || eval "$_full=\${$_short:-}"
    eval "unset $_short"
done
unset _pair _full _short ALIASES

# Archive format: tgz (default) or zip. COMPRESSOR=zip/tgz is accepted as a
# shorthand when ARCHIVE_FORMAT is not set.
case "${COMPRESSOR:-gzip}" in
    zip)
        [ -n "${ARCHIVE_FORMAT:-}" ] || ARCHIVE_FORMAT=zip
        COMPRESSOR=gzip ;;
    tgz)
        [ -n "${ARCHIVE_FORMAT:-}" ] || ARCHIVE_FORMAT=tgz
        COMPRESSOR=gzip ;;
esac
: "${ARCHIVE_FORMAT:=tgz}"

# canonicalize_path DIR BASE: resolve DIR against BASE and collapse '.', '..'
# and duplicate separators lexically (path need not exist).
canonicalize_path() {
    local _in="$1" _base="$2" _out="" _ifs="$IFS" _seg
    case "$_in" in
        /*) ;;
        *)  _in="$_base/$_in" ;;
    esac
    set -f
    IFS='/'
    # shellcheck disable=SC2086 # word splitting on '/' is intended
    set -- $_in
    IFS="$_ifs"
    for _seg in "$@"; do
        case "$_seg" in
            ''|.) ;;
            ..)  _out="${_out%/*}" ;;
            *)   _out="$_out/$_seg" ;;
        esac
    done
    set +f
    printf '%s' "${_out:-/}"
}

# resolve_physical PATH: resolve an existing directory (or the parent
# directory of a file / glob pattern) to its physical path so that symlinks
# in SOURCE_DIR/BACKUP_DIR are handled correctly.
resolve_physical() {
    local _rp_in="$1" _rp_dir _rp_base _rp_pdir _rp_target
    if [ -d "$_rp_in" ]; then
        (cd -P "$_rp_in" 2>/dev/null && pwd) || printf '%s' "$_rp_in"
        return 0
    fi
    _rp_dir=$(dirname "$_rp_in")
    _rp_base=$(basename "$_rp_in")
    if [ -d "$_rp_dir" ]; then
        _rp_pdir=$(cd -P "$_rp_dir" 2>/dev/null && pwd) || _rp_pdir="$_rp_dir"
        if [ -L "$_rp_in" ] && [ -e "$_rp_in" ] && command -v readlink >/dev/null 2>&1; then
            _rp_target=$(readlink -f "$_rp_in" 2>/dev/null)
            if [ -n "$_rp_target" ]; then
                printf '%s' "$_rp_target"
                return 0
            fi
        fi
        printf '%s/%s' "${_rp_pdir%/}" "$_rp_base"
    else
        printf '%s' "$_rp_in"
    fi
}

# Resolve configured paths first, then apply --target-dir (which resolves
# against the current working directory).
if [ -n "${SOURCE_DIR:-}" ]; then
    CONFIG_SOURCE_DIR=$(resolve_physical "$(canonicalize_path "$SOURCE_DIR" "$SCRIPT_DIR")")
else
    CONFIG_SOURCE_DIR=""
fi
if [ -n "$TARGET_DIR" ]; then
    SOURCE_DIR=$(resolve_physical "$(canonicalize_path "$TARGET_DIR" "$(pwd)")")
else
    SOURCE_DIR="$CONFIG_SOURCE_DIR"
fi
[ -n "${BACKUP_DIR:-}" ] && BACKUP_DIR=$(resolve_physical "$(canonicalize_path "$BACKUP_DIR" "$SCRIPT_DIR")")
[ -n "${LOG_DIR:-}" ]    && LOG_DIR=$(resolve_physical "$(canonicalize_path "$LOG_DIR" "$SCRIPT_DIR")")
[ -n "${EXCLUDE_FILE:-}" ] && EXCLUDE_FILE=$(canonicalize_path "$EXCLUDE_FILE" "$SCRIPT_DIR")
[ -n "${GPG_PASSPHRASE_FILE:-}" ] && GPG_PASSPHRASE_FILE=$(canonicalize_path "$GPG_PASSPHRASE_FILE" "$SCRIPT_DIR")
unset TARGET_DIR

# ----------------------------------------------------------------------------
# Logging and small helpers
# ----------------------------------------------------------------------------

LAST_ERROR=""
RUN_MODE=""
STATUS_WRITTEN=0
FAILURE_HOOK_RAN=0
RUN_TMP_DIR=""
PLAIN_TMP=""
PLAIN_FILE=""
TAB=$(printf '\t')

_log() {
    local level="$1" msg stream=1
    shift
    msg="[$(date +%Y%m%d_%H%M%S)] [$level] $*"
    [ "$level" = INFO ] || stream=2
    [ "$level" = ERROR ] && LAST_ERROR="$*"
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

die() {
    if [ $# -ge 2 ]; then
        log_error "$2"
        exit "$1"
    fi
    log_error "$1"
    exit 1
}

is_uint() {
    case "$1" in
        ''|*[!0-9]*) return 1 ;;
    esac
    return 0
}

require_vars() {
    local missing="" name
    for name in "$@"; do
        eval "[ -n \"\${$name:-}\" ]" || missing="$missing $name"
    done
    [ -z "$missing" ] || die "missing required config:$missing"
}

ensure_dir() {
    mkdir -p "$1" 2>/dev/null || die "cannot create $2: $1"
}

file_mtime() {
    stat -c %Y "$1" 2>/dev/null || stat -f %m "$1" 2>/dev/null || printf '0'
}

sync_fs() {
    sync 2>/dev/null || true
}

setup_run_tmp() {
    [ -n "${RUN_TMP_DIR:-}" ] && [ -d "$RUN_TMP_DIR" ] && return 0
    if [ -n "${LOG_DIR:-}" ] && [ -d "$LOG_DIR" ]; then
        RUN_TMP_DIR=$(mktemp -d "$LOG_DIR/.${BACKUP_PREFIX}_tmp.XXXXXX" 2>/dev/null) || RUN_TMP_DIR=""
    fi
    if [ -z "$RUN_TMP_DIR" ]; then
        RUN_TMP_DIR=$(mktemp -d 2>/dev/null) || die "cannot create temp directory"
    fi
}

detect_tar_gnu() {
    tar --version 2>/dev/null | grep -q 'GNU tar'
}

detect_sha_tool() {
    SHA_TOOL=""
    if command -v sha256sum >/dev/null 2>&1; then
        SHA_TOOL=sha256sum
    elif command -v shasum >/dev/null 2>&1 && shasum -a 256 /dev/null >/dev/null 2>&1; then
        SHA_TOOL=shasum
    fi
}

TAR_IS_GNU=0
detect_tar_gnu && TAR_IS_GNU=1

encryption_enabled() {
    [ -n "${GPG_RECIPIENT:-}" ] || [ -n "${GPG_PASSPHRASE_FILE:-}" ]
}

# Archive name extension derived from ARCHIVE_FORMAT, COMPRESSOR and
# encryption settings.
case "$ARCHIVE_FORMAT" in
    zip)
        ARCHIVE_BASE_EXT=".zip" ;;
    tgz)
        case "$COMPRESSOR" in
            gzip|pigz) ARCHIVE_BASE_EXT=".tar.gz" ;;
            zstd)      ARCHIVE_BASE_EXT=".tar.zst" ;;
            none)      ARCHIVE_BASE_EXT=".tar" ;;
            *)         ARCHIVE_BASE_EXT=".tar.gz" ;;
        esac ;;
    *)
        ARCHIVE_BASE_EXT=".tar.gz" ;;
esac
if encryption_enabled; then
    ARCHIVE_EXT="${ARCHIVE_BASE_EXT}.gpg"
else
    ARCHIVE_EXT="$ARCHIVE_BASE_EXT"
fi

validate_config_common() {
    local bool v
    check_prefix
    is_uint "$MAX_BACKUPS" || die "MAX_BACKUPS must be a positive integer (got: $MAX_BACKUPS)"
    [ "$MAX_BACKUPS" -ge 1 ] || die "MAX_BACKUPS must be >= 1"
    is_uint "$MIN_BACKUPS" || die "MIN_BACKUPS must be a positive integer (got: $MIN_BACKUPS)"
    [ "$MIN_BACKUPS" -ge 1 ] || die "MIN_BACKUPS must be >= 1"
    is_uint "$MAX_PRE_RESTORE_SNAPSHOTS" \
        || die "MAX_PRE_RESTORE_SNAPSHOTS must be a non-negative integer (got: $MAX_PRE_RESTORE_SNAPSHOTS)"
    is_uint "$MAX_BACKUP_AGE_DAYS" || die "MAX_BACKUP_AGE_DAYS must be a non-negative integer (got: $MAX_BACKUP_AGE_DAYS)"
    is_uint "$MAX_BACKUP_TOTAL_MB" || die "MAX_BACKUP_TOTAL_MB must be a non-negative integer (got: $MAX_BACKUP_TOTAL_MB)"
    is_uint "$LOCK_WAIT" || die "LOCK_WAIT must be a non-negative integer (got: $LOCK_WAIT)"
    is_uint "$MAX_BACKUP_AGE_HOURS" || die "MAX_BACKUP_AGE_HOURS must be a non-negative integer (got: $MAX_BACKUP_AGE_HOURS)"
    case "$STRICT_HOOKS" in
        critical|all|none) ;;
        *) die "STRICT_HOOKS must be critical, all or none (got: $STRICT_HOOKS)" ;;
    esac
    case "$RETENTION_VERIFY" in
        quick|full) ;;
        *) die "RETENTION_VERIFY must be quick or full (got: $RETENTION_VERIFY)" ;;
    esac
    case "$ARCHIVE_FORMAT" in
        tgz|zip) ;;
        *) die "ARCHIVE_FORMAT must be tgz or zip (got: $ARCHIVE_FORMAT)" ;;
    esac
    case "$COMPRESSOR" in
        gzip|pigz|zstd|none) ;;
        *) die "COMPRESSOR must be gzip, pigz, zstd or none (got: $COMPRESSOR)" ;;
    esac
    for bool in STAGING_ENABLED STRICT_TAR ALLOW_TOP_LEVEL_RESTORE ALLOW_SYSTEM_DIR_RESTORE ALLOW_BACKUP_INSIDE_SOURCE \
        ALLOW_LOW_SPACE ALLOW_LOW_SPACE_RESTORE ONE_FILE_SYSTEM PRESERVE_XATTRS SYNC_REQUIRED \
        MANAGE_SERVICE_FOR_TARGET; do
        eval "v=\${$bool:-0}"
        case "$v" in 0|1) ;; *) die "$bool must be 0 or 1 (got: $v)" ;; esac
    done
    case "$LOCK_IMPL" in
        auto|flock|mkdir) ;;
        *) die "LOCK_IMPL must be auto, flock or mkdir (got: $LOCK_IMPL)" ;;
    esac
    if [ -n "$EXCLUDE_FILE" ]; then
        [ -f "$EXCLUDE_FILE" ] || die "EXCLUDE_FILE does not exist: $EXCLUDE_FILE"
    fi
    if encryption_enabled; then
        command -v gpg >/dev/null 2>&1 || die "GPG encryption requires gpg in PATH"
        if [ -n "$GPG_PASSPHRASE_FILE" ]; then
            [ -f "$GPG_PASSPHRASE_FILE" ] || die "GPG_PASSPHRASE_FILE does not exist: $GPG_PASSPHRASE_FILE"
        fi
    fi
    if [ "$ARCHIVE_FORMAT" = zip ]; then
        command -v zip >/dev/null 2>&1 || die "ARCHIVE_FORMAT=zip requires zip in PATH"
        command -v unzip >/dev/null 2>&1 || die "ARCHIVE_FORMAT=zip requires unzip in PATH"
    else
        if [ "$COMPRESSOR" = pigz ] && ! command -v pigz >/dev/null 2>&1; then
            die "COMPRESSOR=pigz requires pigz in PATH"
        fi
        if [ "$COMPRESSOR" = zstd ] && ! command -v zstd >/dev/null 2>&1; then
            die "COMPRESSOR=zstd requires zstd in PATH"
        fi
        if [ "$COMPRESSOR" != gzip ] && [ "$COMPRESSOR" != none ] && [ "$TAR_IS_GNU" != 1 ]; then
            die "COMPRESSOR=$COMPRESSOR requires GNU tar"
        fi
    fi
    if [ -n "$SYNC_TARGETS" ]; then
        command -v rsync >/dev/null 2>&1 || die "SYNC_TARGETS requires rsync in PATH"
    fi
    if [ "$STAGING_ENABLED" = 1 ]; then
        command -v rsync >/dev/null 2>&1 || die "STAGING_ENABLED=1 requires rsync in PATH"
    fi
}

build_exclude_file() {
    EXCLUDE_COMBINED_FILE=""
    [ -n "$EXCLUDE_FILE" ] || [ -n "$EXCLUDE_PATTERNS" ] || return 0
    EXCLUDE_COMBINED_FILE="$RUN_TMP_DIR/exclude.$$"
    : >"$EXCLUDE_COMBINED_FILE" || die "cannot create exclude file"
    if [ -n "$EXCLUDE_FILE" ]; then
        cat "$EXCLUDE_FILE" >>"$EXCLUDE_COMBINED_FILE" || die "cannot read EXCLUDE_FILE: $EXCLUDE_FILE"
    fi
    if [ -n "$EXCLUDE_PATTERNS" ]; then
        for _pat in $EXCLUDE_PATTERNS; do
            printf '%s\n' "$_pat" >>"$EXCLUDE_COMBINED_FILE"
        done
    fi
}

check_prefix() {
    local _nl='
'
    case "$BACKUP_PREFIX" in
        ''|*/*) die "BACKUP_PREFIX must be a non-empty name without slashes (got: $BACKUP_PREFIX)" ;;
        *"$_nl"*) die "BACKUP_PREFIX must not contain newlines" ;;
    esac
    if printf '%s' "$BACKUP_PREFIX" | grep -q '[][*?\\]' 2>/dev/null \
        || printf '%s' "$BACKUP_PREFIX" | grep -q '[[:space:]]' 2>/dev/null; then
        die "BACKUP_PREFIX must not contain glob characters, backslashes or whitespace (got: $BACKUP_PREFIX)"
    fi
}

unique_timestamp() {
    local base ts n=2
    base=$(date +%Y%m%d_%H%M%S)
    ts="$base"
    while [ -e "$BACKUP_DIR/${BACKUP_PREFIX}_backup_${ts}${ARCHIVE_EXT}" ] \
        || [ -e "$LOG_DIR/${BACKUP_PREFIX}_backup_${ts}.log" ] \
        || [ -e "$BACKUP_DIR/${BACKUP_PREFIX}_backup_before_restore_${ts}${ARCHIVE_EXT}" ] \
        || [ -e "$LOG_DIR/${BACKUP_PREFIX}_restore_${ts}.log" ]; do
        ts="${base}_$(printf '%02d' "$n")"
        n=$((n + 1))
    done
    printf '%s' "$ts"
}

# ----------------------------------------------------------------------------
# Checksums, manifests and status
# ----------------------------------------------------------------------------

SHA_TOOL=""

sha256_of() {
    case "$SHA_TOOL" in
        sha256sum) sha256sum "$1" 2>/dev/null | awk 'NR==1{print $1}' ;;
        shasum)    shasum -a 256 "$1" 2>/dev/null | awk 'NR==1{print $1}' ;;
    esac
    return 0
}

write_checksum() {
    local hash tmp
    [ -n "$SHA_TOOL" ] || { log_info "no sha256 tool available; skipping checksum for $(basename "$1")"; return 0; }
    hash=$(sha256_of "$1")
    [ -n "$hash" ] || { log_warn "could not compute checksum for $1"; return 0; }
    tmp="${RUN_TMP_DIR:-${TMPDIR:-/tmp}}/checksum.$$.tmp"
    if printf '%s  %s\n' "$hash" "$(basename "$1")" >"$tmp"; then
        mv -f "$tmp" "$1.sha256" || { rm -f "$tmp" 2>/dev/null; log_warn "could not write $1.sha256"; }
    else
        rm -f "$tmp" 2>/dev/null
        log_warn "could not write $1.sha256"
    fi
}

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

manifest_value() {
    [ -f "$1" ] || return 0
    awk -F= -v k="$2" '$1==k { sub(/^[^=]*=/, ""); print; exit }' "$1" 2>/dev/null
}

write_manifest() {
    local file="$1" entries="$2" size_kb="$3" duration="$4" tar_rc="$5" tmp enc
    [ -n "$file" ] || return 0
    enc=0
    encryption_enabled && enc=1
    tmp="${RUN_TMP_DIR:-${TMPDIR:-/tmp}}/manifest.$$.tmp"
    {
        printf 'FORMAT=1\n'
        printf 'HOSTNAME=%s\n' "$(hostname 2>/dev/null || uname -n 2>/dev/null || printf unknown)"
        printf 'SOURCE_DIR=%s\n' "$SOURCE_DIR"
        printf 'SOURCE_KIND=%s\n' "${SRC_KIND:-dir}"
        printf 'ARCHIVE=%s\n' "$(basename "$file")"
        printf 'TIMESTAMP_LOCAL=%s\n' "$(date +%Y%m%d_%H%M%S)"
        printf 'TIMESTAMP_UTC=%s\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ 2>/dev/null || date -u 2>/dev/null || printf unknown)"
        printf 'TIMESTAMP_EPOCH=%s\n' "$(date +%s)"
        printf 'ENTRIES=%s\n' "${entries:-0}"
        printf 'ARCHIVE_KB=%s\n' "${size_kb:-0}"
        printf 'DURATION_SECONDS=%s\n' "${duration:-0}"
        printf 'TAR_RC=%s\n' "${tar_rc:-0}"
        printf 'ARCHIVE_FORMAT=%s\n' "$ARCHIVE_FORMAT"
        printf 'COMPRESSOR=%s\n' "$COMPRESSOR"
        printf 'ENCRYPTED=%s\n' "$enc"
    } >"$tmp"
    if mv -f "$tmp" "$file.manifest"; then
        :
    else
        rm -f "$tmp" 2>/dev/null
        log_warn "could not write manifest for $file"
    fi
}

write_status() {
    local result="$1" archive="$2" msg="$3" sf tmp
    [ -n "${LOG_DIR:-}" ] && [ -d "$LOG_DIR" ] || return 0
    [ -n "${BACKUP_PREFIX:-}" ] || return 0
    sf="$LOG_DIR/.${BACKUP_PREFIX}.status"
    tmp="$sf.tmp.$$"
    msg=$(printf '%s' "$msg" | tr '\n' ' ')
    {
        printf 'RESULT=%s\n' "$result"
        printf 'MODE=backup\n'
        printf 'ARCHIVE=%s\n' "$archive"
        printf 'TIMESTAMP_LOCAL=%s\n' "$(date +%Y%m%d_%H%M%S)"
        printf 'TIMESTAMP_UTC=%s\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ 2>/dev/null || date -u 2>/dev/null || printf unknown)"
        printf 'TIMESTAMP_EPOCH=%s\n' "$(date +%s)"
        printf 'MESSAGE=%s\n' "$msg"
    } >"$tmp"
    if mv -f "$tmp" "$sf"; then
        :
    else
        rm -f "$tmp" 2>/dev/null
        log_warn "could not write status file: $sf"
    fi
}

# ----------------------------------------------------------------------------
# Hooks and service commands
# ----------------------------------------------------------------------------

# run_captured CMD OUT RCF: run CMD with its combined output streamed to the
# log file and saved to OUT; write its exit code to RCF and print it.
# Runs in the background so a signal can terminate it promptly.
run_captured() {
    local _cmd="$1" _out="$2" _rcf="$3"
    if [ -n "${LOG_FILE:-}" ] && [ -f "$LOG_FILE" ]; then
        {
            ( ( eval "$_cmd" ) 9>&-; printf '%s\n' "$?" >"$_rcf" ) 2>&1 \
                | tee -a "$LOG_FILE" 9>&- >"$_out"
        } &
    else
        {
            ( ( eval "$_cmd" ) 9>&-; printf '%s\n' "$?" >"$_rcf" ) >"$_out" 2>&1
        } &
    fi
    CHILD_PID=$!
    wait "$CHILD_PID" 2>/dev/null
    CHILD_PID=""
    local _rc_val
    _rc_val=$(head -n 1 "$_rcf" 2>/dev/null)
    [ -n "$_rc_val" ] || _rc_val=1
    printf '%s\n' "$_rc_val"
}

run_hook() {
    local name="$1" cmd="$2" rc=0 out="" rcf=""
    [ -n "$cmd" ] || return 0
    log_info "running hook ${name}: ${cmd}"
    if [ -n "${RUN_TMP_DIR:-}" ] && [ -d "$RUN_TMP_DIR" ]; then
        out="$RUN_TMP_DIR/hook.out.$$"
        rcf="$RUN_TMP_DIR/hook.rc.$$"
        rc=$(run_captured "$cmd" "$out" "$rcf")
        case "$rc" in ''|*[!0-9]*) rc=1 ;; esac
        if [ "$rc" -ne 0 ]; then
            log_warn "hook ${name} failed (exit code: ${rc})"
            [ -f "$out" ] && tail -n 20 "$out" 2>/dev/null \
                | while IFS= read -r line; do printf '    %s\n' "$line" >&2; done
        fi
        rm -f "$out" "$rcf" 2>/dev/null
    else
        ( eval "$cmd" ) 9>&- 2>&1 &
        CHILD_PID=$!
        wait "$CHILD_PID" 2>/dev/null
        rc=$?
        CHILD_PID=""
        [ "$rc" -eq 0 ] || log_warn "hook ${name} failed (exit code: ${rc})"
    fi
    return "$rc"
}

hook_required() {
    [ "$1" = ON_FAILURE ] && return 1
    case "$STRICT_HOOKS" in
        all) return 0 ;;
        none) return 1 ;;
        critical)
            case "$1" in
                PRE_BACKUP|PRE_RESTORE|POST_RESTORE) return 0 ;;
                *) return 1 ;;
            esac ;;
    esac
    return 1
}

run_hook_chain() {
    local label="$1" base="$2" n=1 cmd required=0
    hook_required "$label" && required=1
    eval "cmd=\${${base}:-}"
    if [ -n "$cmd" ]; then
        if ! run_hook "$label" "$cmd" && [ "$required" -eq 1 ]; then
            log_error "required hook ${label} failed; aborting"
            return 1
        fi
    fi
    while [ "$n" -le "$HOOK_MAX" ]; do
        eval "cmd=\${${base}_${n}:-}"
        if [ -n "$cmd" ]; then
            if ! run_hook "${label}_${n}" "$cmd" && [ "$required" -eq 1 ]; then
                log_error "required hook ${label}_${n} failed; aborting"
                return 1
            fi
        fi
        n=$((n + 1))
    done
    return 0
}

run_service_command() {
    local rc=0 out rcf
    if [ -n "${RUN_TMP_DIR:-}" ] && [ -d "$RUN_TMP_DIR" ]; then
        out="$RUN_TMP_DIR/service.out.$$"
        rcf="$RUN_TMP_DIR/service.rc.$$"
        rc=$(run_captured "$1" "$out" "$rcf")
        case "$rc" in ''|*[!0-9]*) rc=1 ;; esac
        if [ "$rc" -ne 0 ] && [ -f "$out" ]; then
            tail -n 20 "$out" 2>/dev/null \
                | while IFS= read -r line; do printf '    %s\n' "$line" >&2; done
        fi
        rm -f "$out" "$rcf" 2>/dev/null
    else
        ( eval "$1" ) 9>&- >/dev/null 2>&1 &
        CHILD_PID=$!
        wait "$CHILD_PID" 2>/dev/null
        rc=$?
        CHILD_PID=""
    fi
    return "$rc"
}

# ----------------------------------------------------------------------------
# Compression, encryption and archive helpers
# ----------------------------------------------------------------------------

tar_flag_for_compression() {
    case "$1" in
        gzip) printf '%s' '-z' ;;
        zstd) printf '%s' '--use-compress-program=zstd' ;;
        *)    printf '' ;;
    esac
}

detect_compression() {
    local magic
    magic=$(dd if="$1" bs=1 count=4 2>/dev/null | od -An -tx1 2>/dev/null | tr -d ' \n')
    case "$magic" in
        1f8b*)     printf 'gzip' ;;
        28b52ffd*) printf 'zstd' ;;
        *)
            case "$1" in
                *.tar.gz*)  printf 'gzip' ;;
                *.tar.zst*) printf 'zstd' ;;
                *)          printf 'none' ;;
            esac ;;
    esac
}

# detect_archive_format FILE: detect tar vs zip from the file header magic,
# falling back to the extension for empty/unknown files.
detect_archive_format() {
    local magic
    magic=$(dd if="$1" bs=1 count=4 2>/dev/null | od -An -tx1 2>/dev/null | tr -d ' \n')
    case "$magic" in
        504b0304*|504b0506*|504b0708*) printf 'zip' ;;
        *)
            case "$1" in
                *.zip|*.zip.*) printf 'zip' ;;
                *)             printf 'tar' ;;
            esac ;;
    esac
}


gpg_encrypt_file() {
    local in="$1" out="$2"
    if [ -n "$GPG_RECIPIENT" ]; then
        gpg --batch --yes --quiet --trust-model always \
            --recipient "$GPG_RECIPIENT" --output "$out" --encrypt "$in" \
            2>>"${LOG_FILE:-/dev/null}"
    else
        gpg --batch --yes --quiet --pinentry-mode loopback \
            --passphrase-file "$GPG_PASSPHRASE_FILE" --symmetric \
            --output "$out" "$in" 2>>"${LOG_FILE:-/dev/null}"
    fi
}

gpg_decrypt_file() {
    local in="$1" out="$2"
    if [ -n "$GPG_PASSPHRASE_FILE" ]; then
        gpg --batch --yes --quiet --pinentry-mode loopback \
            --passphrase-file "$GPG_PASSPHRASE_FILE" --decrypt "$in" >"$out" \
            2>>"${LOG_FILE:-/dev/null}"
    else
        gpg --batch --yes --quiet --decrypt "$in" >"$out" \
            2>>"${LOG_FILE:-/dev/null}"
    fi
}

prepare_plain_archive() {
    local file="$1" _pbase
    PLAIN_TMP=""
    PLAIN_FILE="$file"
    case "$file" in
        *.gpg)
            command -v gpg >/dev/null 2>&1 \
                || die "gpg is required to read encrypted archive: $file"
            if [ -z "${GPG_RECIPIENT:-}" ] && [ -z "${GPG_PASSPHRASE_FILE:-}" ]; then
                die "archive is encrypted but neither GPG_RECIPIENT nor GPG_PASSPHRASE_FILE is configured: $file"
            fi
            [ -n "${RUN_TMP_DIR:-}" ] || die "internal error: no temp directory for decryption"
            _pbase=$(basename "${file%.gpg}")
            PLAIN_TMP="$RUN_TMP_DIR/${_pbase:-plain.$$}"
            gpg_decrypt_file "$file" "$PLAIN_TMP" \
                || die "failed to decrypt archive: $file"
            PLAIN_FILE="$PLAIN_TMP" ;;
    esac
    return 0
}

cleanup_plain_archive() {
    [ -n "${PLAIN_TMP:-}" ] && rm -f "$PLAIN_TMP" 2>/dev/null
    PLAIN_TMP=""
    PLAIN_FILE=""
}

tar_create_bg() {
    tar "$@" 2>>"${LOG_FILE:-/dev/null}" 9>&- &
    CHILD_PID=$!
    wait "$CHILD_PID" 2>/dev/null
    _rc=$?
    CHILD_PID=""
    return $_rc
}

tar_list_bg() {
    local out="$1" file="$2" flag
    flag=$(tar_flag_for_compression "$(detect_compression "$file")")
    if [ -n "$flag" ]; then
        tar "$flag" -tf "$file" >"$out" 2>>"${LOG_FILE:-/dev/null}" 9>&- &
    else
        tar -tf "$file" >"$out" 2>>"${LOG_FILE:-/dev/null}" 9>&- &
    fi
    CHILD_PID=$!
    wait "$CHILD_PID" 2>/dev/null
    _rc=$?
    CHILD_PID=""
    return $_rc
}

tar_verbose_bg() {
    local out="$1" file="$2" flag
    flag=$(tar_flag_for_compression "$(detect_compression "$file")")
    if [ -n "$flag" ]; then
        tar "$flag" -tvf "$file" >"$out" 2>>"${LOG_FILE:-/dev/null}" 9>&- &
    else
        tar -tvf "$file" >"$out" 2>>"${LOG_FILE:-/dev/null}" 9>&- &
    fi
    CHILD_PID=$!
    wait "$CHILD_PID" 2>/dev/null
    _rc=$?
    CHILD_PID=""
    return $_rc
}

tar_extract_bg() {
    local file="$1" dest="$2" flag
    flag=$(tar_flag_for_compression "$(detect_compression "$file")")
    set -- -xf "$file" -C "$dest"
    if [ "$TAR_IS_GNU" = 1 ] && [ "$PRESERVE_XATTRS" = 1 ]; then
        set -- --acls --xattrs "$@"
    fi
    if [ "$TAR_IS_GNU" = 1 ] && [ "$(id -u 2>/dev/null || printf 0)" != 0 ]; then
        set -- --no-same-owner "$@"
    fi
    if [ -n "$flag" ]; then
        tar "$flag" "$@" >/dev/null 2>>"${LOG_FILE:-/dev/null}" 9>&- &
    else
        tar "$@" >/dev/null 2>>"${LOG_FILE:-/dev/null}" 9>&- &
    fi
    CHILD_PID=$!
    wait "$CHILD_PID" 2>/dev/null
    _rc=$?
    CHILD_PID=""
    return $_rc
}

tar_extract_stdout_bg() {
    local file="$1" flag
    flag=$(tar_flag_for_compression "$(detect_compression "$file")")
    if [ -n "$flag" ]; then
        tar "$flag" -xf "$file" -O >/dev/null 2>>"${LOG_FILE:-/dev/null}" 9>&- &
    else
        tar -xf "$file" -O >/dev/null 2>>"${LOG_FILE:-/dev/null}" 9>&- &
    fi
    CHILD_PID=$!
    wait "$CHILD_PID" 2>/dev/null
    _rc=$?
    CHILD_PID=""
    return $_rc
}

unzip_list_bg() {
    local out="$1" file="$2"
    unzip -Z1 "$file" >"$out" 2>>"${LOG_FILE:-/dev/null}" 9>&- &
    CHILD_PID=$!
    wait "$CHILD_PID" 2>/dev/null
    _rc=$?
    CHILD_PID=""
    return $_rc
}

unzip_verbose_bg() {
    local out="$1" file="$2"
    unzip -Z -l "$file" >"$out" 2>>"${LOG_FILE:-/dev/null}" 9>&- &
    CHILD_PID=$!
    wait "$CHILD_PID" 2>/dev/null
    _rc=$?
    CHILD_PID=""
    return $_rc
}

unzip_long_bg() {
    local out="$1" file="$2"
    unzip -l "$file" >"$out" 2>>"${LOG_FILE:-/dev/null}" 9>&- &
    CHILD_PID=$!
    wait "$CHILD_PID" 2>/dev/null
    _rc=$?
    CHILD_PID=""
    return $_rc
}

unzip_test_bg() {
    local file="$1"
    unzip -qq -t "$file" >/dev/null 2>>"${LOG_FILE:-/dev/null}" 9>&- &
    CHILD_PID=$!
    wait "$CHILD_PID" 2>/dev/null
    _rc=$?
    CHILD_PID=""
    return $_rc
}

unzip_extract_bg() {
    local file="$1" dest="$2"
    unzip -qq -o "$file" -d "$dest" >/dev/null 2>>"${LOG_FILE:-/dev/null}" 9>&- &
    CHILD_PID=$!
    wait "$CHILD_PID" 2>/dev/null
    _rc=$?
    CHILD_PID=""
    return $_rc
}

zip_create_bg() {
    local _zbase="$1"
    shift
    ( cd "$_zbase" && zip "$@" ) 2>>"${LOG_FILE:-/dev/null}" 9>&- &
    CHILD_PID=$!
    wait "$CHILD_PID" 2>/dev/null
    _rc=$?
    CHILD_PID=""
    return $_rc
}

is_plain_archive_readable() {
    if [ "$(detect_archive_format "$1")" = zip ]; then
        unzip_list_bg /dev/null "$1"
    else
        tar_list_bg /dev/null "$1"
    fi
}

list_plain_to() {
    if [ "$(detect_archive_format "$2")" = zip ]; then
        unzip_list_bg "$1" "$2"
    else
        tar_list_bg "$1" "$2"
    fi
}

is_archive_readable() {
    prepare_plain_archive "$1" || return 1
    list_plain_to /dev/null "$PLAIN_FILE"
    _r=$?
    cleanup_plain_archive
    return $_r
}

list_archive_to() {
    local out="$1" file="$2"
    prepare_plain_archive "$file" || return 1
    list_plain_to "$out" "$PLAIN_FILE"
    _r=$?
    cleanup_plain_archive
    return $_r
}

list_archive_verbose() {
    local file="$1" out="$RUN_TMP_DIR/verbose.$$"
    prepare_plain_archive "$file" || return 1
    if [ "$(detect_archive_format "$PLAIN_FILE")" = zip ]; then
        unzip_verbose_bg "$out" "$PLAIN_FILE"
    else
        tar_verbose_bg "$out" "$PLAIN_FILE"
    fi
    _r=$?
    cleanup_plain_archive
    [ "$_r" -eq 0 ] && cat "$out"
    rm -f "$out" 2>/dev/null
    return $_r
}

extract_archive() {
    local file="$1" dest="$2"
    prepare_plain_archive "$file" || return 1
    if [ "$(detect_archive_format "$PLAIN_FILE")" = zip ]; then
        unzip_extract_bg "$PLAIN_FILE" "$dest"
    else
        tar_extract_bg "$PLAIN_FILE" "$dest"
    fi
    _r=$?
    cleanup_plain_archive
    return $_r
}

verify_full_read() {
    local file="$1"
    prepare_plain_archive "$file" || return 1
    if [ "$(detect_archive_format "$PLAIN_FILE")" = zip ]; then
        unzip_test_bg "$PLAIN_FILE"
    else
        tar_extract_stdout_bg "$PLAIN_FILE"
    fi
    _r=$?
    cleanup_plain_archive
    return $_r
}

estimate_extract_kb() {
    local file="$1" out="$RUN_TMP_DIR/tv.$$" kb fmt
    prepare_plain_archive "$file" || return 1
    fmt=$(detect_archive_format "$PLAIN_FILE")
    if [ "$fmt" = zip ]; then
        unzip_long_bg "$out" "$PLAIN_FILE"
    else
        tar_verbose_bg "$out" "$PLAIN_FILE"
    fi
    _r=$?
    cleanup_plain_archive
    kb=""
    if [ "$_r" -eq 0 ] && [ -f "$out" ]; then
        if [ "$fmt" = zip ]; then
            kb=$(awk '
                /^---------/ { body = !body; next }
                body && NF >= 4 { s += $1 }
                END { print s + 0 }' "$out" 2>/dev/null)
        else
            kb=$(awk '{s+=$3} END{print s+0}' "$out" 2>/dev/null)
        fi
    fi
    rm -f "$out" 2>/dev/null
    [ -n "$kb" ] || kb=0
    printf '%s' "$kb"
}

# validate_tar_members FILE: refuse absolute/traversal member names,
# device/fifo entries, and absolute or escaping symlink/hardlink targets.
validate_tar_members() {
    local file="$1" names="$RUN_TMP_DIR/names.$$" tv="$RUN_TMP_DIR/tv.$$" n bad=0
    tar_list_bg "$names" "$file"
    _r1=$?
    tar_verbose_bg "$tv" "$file"
    _r2=$?
    if [ "$_r1" -ne 0 ] || [ "$_r2" -ne 0 ]; then
        rm -f "$names" "$tv" 2>/dev/null
        log_error "cannot read archive members: $file"
        return 1
    fi
    while IFS= read -r n; do
        case "$n" in
            /*|..|../*|*/..|*/../*)
                log_error "archive contains unsafe member path: $n"
                bad=1; break ;;
        esac
    done <"$names"
    if [ "$bad" -eq 0 ]; then
        if awk '
            {
                t = substr($1, 1, 1)
                if (t ~ /[bcp]/) { print; exit 1 }
            }' "$tv" | grep -q .; then
            log_error "archive contains unsupported member type (device/fifo): $file"
            bad=1
        fi
    fi
    if [ "$bad" -eq 0 ]; then
        if awk '
            {
                t = ""
                if ((i = index($0, " -> ")) > 0) t = substr($0, i + 4)
                else if ((i = index($0, " link to ")) > 0) t = substr($0, i + 9)
                if (t != "" && (t ~ /^\// || t ~ /(^|\/)\.\.($|\/)/)) { print; exit 1 }
            }' "$tv" | grep -q .; then
            log_error "archive contains unsafe link target: $file"
            bad=1
        fi
    fi
    rm -f "$names" "$tv" 2>/dev/null
    return "$bad"
}

# validate_zip_members FILE: same safety rules as tar, adapted to zip.
validate_zip_members() {
    local file="$1" names="$RUN_TMP_DIR/names.$$" tv="$RUN_TMP_DIR/tv.$$"
    local links="$RUN_TMP_DIR/links.$$" n link bad=0
    unzip_list_bg "$names" "$file"
    _r1=$?
    unzip_verbose_bg "$tv" "$file"
    _r2=$?
    if [ "$_r1" -ne 0 ] || [ "$_r2" -ne 0 ]; then
        rm -f "$names" "$tv" "$links" 2>/dev/null
        log_error "cannot read archive members: $file"
        return 1
    fi
    while IFS= read -r n; do
        case "$n" in
            /*|..|../*|*/..|*/../*)
                log_error "archive contains unsafe member path: $n"
                bad=1; break ;;
        esac
    done <"$names"
    if [ "$bad" -eq 0 ]; then
        if awk 'substr($0, 1, 1) ~ /[bcp]/ && $3 == "unx" { print; exit 1 }' "$tv" \
            | grep -q .; then
            log_error "archive contains unsupported member type (device/fifo): $file"
            bad=1
        fi
    fi
    if [ "$bad" -eq 0 ]; then
        awk '
            substr($0, 1, 1) == "l" {
                line = $0
                for (i = 0; i < 9; i++) sub(/^[[:space:]]*[^[:space:]]+/, "", line)
                sub(/^[[:space:]]+/, "", line)
                if (line != "") print line
            }' "$tv" >"$links" 2>/dev/null
        while IFS= read -r n; do
            [ -n "$n" ] || continue
            link=$(unzip -p "$file" "$n" 2>/dev/null)
            case "$link" in
                /*|..|../*|*/..|*/../*)
                    log_error "archive contains unsafe link target: $n"
                    bad=1; break ;;
            esac
        done <"$links"
    fi
    rm -f "$names" "$tv" "$links" 2>/dev/null
    return "$bad"
}

# validate_archive_members FILE: dispatch to the format-specific validator.
validate_archive_members() {
    local file="$1" fmt
    prepare_plain_archive "$file" || return 1
    fmt=$(detect_archive_format "$PLAIN_FILE")
    if [ "$fmt" = zip ]; then
        validate_zip_members "$PLAIN_FILE"
    else
        validate_tar_members "$PLAIN_FILE"
    fi
    _r=$?
    cleanup_plain_archive
    return $_r
}

# add_zip_exclude_pattern PATTERN: translate a tar-style exclude pattern to
# zip -x patterns (a bare name matches any path component, like tar).
add_zip_exclude_pattern() {
    local _zp="$1"
    while :; do
        case "$_zp" in
            */) _zp="${_zp%/}" ;;
            *) break ;;
        esac
    done
    [ -n "$_zp" ] || return 0
    case "$_zp" in
        /*)
            _zp="${_zp#/}"
            printf '%s\n' "$_zp" "$_zp/*" ;;
        *)
            printf '%s\n' "$_zp" "$_zp/*" "*/$_zp" "*/$_zp/*" ;;
    esac
}

write_zip_exclude_patterns() {
    local _out="$1" _line
    : >"$_out" || die "cannot create exclude list"
    if [ "$SRC_KIND" = dir ]; then
        if [ -n "${_rel_backup:-}" ]; then
            printf '%s\n' "${SRC_MEMBER}/${_rel_backup}" "${SRC_MEMBER}/${_rel_backup}/*" >>"$_out"
        fi
        if [ -n "${_rel_log:-}" ]; then
            printf '%s\n' "${SRC_MEMBER}/${_rel_log}" "${SRC_MEMBER}/${_rel_log}/*" >>"$_out"
        fi
    fi
    if [ -n "${EXCLUDE_COMBINED_FILE:-}" ] && [ -f "$EXCLUDE_COMBINED_FILE" ]; then
        while IFS= read -r _line; do
            add_zip_exclude_pattern "$_line" >>"$_out"
        done <"$EXCLUDE_COMBINED_FILE"
    fi
}

tar_create_archive() {
    local _out="$1" _m
    set --
    if [ "$SRC_KIND" = dir ]; then
        [ -z "${_rel_backup:-}" ] || set -- "$@" "--exclude=${SRC_MEMBER}/${_rel_backup}" "--exclude=${SRC_MEMBER}/${_rel_backup}/*"
        [ -z "${_rel_log:-}" ] || set -- "$@" "--exclude=${SRC_MEMBER}/${_rel_log}" "--exclude=${SRC_MEMBER}/${_rel_log}/*"
    fi
    [ -z "${EXCLUDE_COMBINED_FILE:-}" ] || set -- "$@" "--exclude-from=${EXCLUDE_COMBINED_FILE}"
    if [ "$TAR_IS_GNU" = 1 ] && [ "$PRESERVE_XATTRS" = 1 ]; then
        set -- "$@" --acls --xattrs --sparse
    fi
    if [ "$TAR_IS_GNU" = 1 ] && [ "$ONE_FILE_SYSTEM" = 1 ]; then
        set -- "$@" --one-file-system
    fi
    set -- "$@" -C "$SRC_BASE" --
    while IFS= read -r _m; do
        [ -n "$_m" ] || continue
        set -- "$@" "$_m"
    done <"$SRC_MEMBERS_FILE"
    case "$COMPRESSOR" in
        gzip) tar_create_bg -zcf "$_out" "$@" ;;
        pigz) tar_create_bg --use-compress-program=pigz -cf "$_out" "$@" ;;
        zstd) tar_create_bg --use-compress-program=zstd -cf "$_out" "$@" ;;
        none) tar_create_bg -cf "$_out" "$@" ;;
        *)    tar_create_bg -zcf "$_out" "$@" ;;
    esac
}

zip_create_archive() {
    local _out="$1" _m _excl
    _excl="$RUN_TMP_DIR/zip_excl.$$"
    write_zip_exclude_patterns "$_excl"
    set -- -q -r -y "$_out"
    if [ -s "$_excl" ]; then
        set -- "$@" -x
        while IFS= read -r _m; do
            [ -n "$_m" ] || continue
            set -- "$@" "$_m"
        done <"$_excl"
    fi
    set -- "$@" --
    while IFS= read -r _m; do
        [ -n "$_m" ] || continue
        set -- "$@" "$_m"
    done <"$SRC_MEMBERS_FILE"
    rm -f "$_excl" 2>/dev/null
    zip_create_bg "$SRC_BASE" "$@"
}

# make_archive OUT: atomically create, verify and finalize an archive from the
# resolved source globals (SRC_KIND, SRC_BASE, SRC_MEMBERS_FILE).
# Sets ARCHIVE_ENTRIES, ARCHIVE_SIZE_KB and ARCHIVE_TAR_RC.
make_archive() {
    local out="$1" part plain tool_out rc lst vrc entries size_kb start nerr
    part="$out.part.$$"
    plain=""
    if [ -z "${SRC_MEMBERS_FILE:-}" ] || [ ! -s "$SRC_MEMBERS_FILE" ]; then
        log_error "no source files to archive"
        return 1
    fi

    if encryption_enabled; then
        plain="${out}.plain.$$"
        tool_out="$plain"
        PLAIN_TMP="$plain"
        BACKUP_TMP="$part"
    else
        tool_out="$part"
        BACKUP_TMP="$part"
    fi

    start=$(wc -l <"$LOG_FILE" 2>/dev/null | tr -d '[:space:]')
    rc=0
    if [ "$ARCHIVE_FORMAT" = zip ]; then
        zip_create_archive "$tool_out" || rc=$?
        ARCHIVE_TAR_RC="$rc"
        if [ "$rc" -ne 0 ]; then
            log_error "zip archive failed (exit code: $rc). See $LOG_FILE"
            rm -f "$tool_out" "$part" 2>/dev/null
            PLAIN_TMP=""; BACKUP_TMP=""
            return 1
        fi
    else
        tar_create_archive "$tool_out" || rc=$?
        ARCHIVE_TAR_RC="$rc"
        if [ "$rc" -ne 0 ]; then
            if [ "$rc" -eq 1 ] && [ -f "$tool_out" ] && is_plain_archive_readable "$tool_out"; then
                nerr=$(count_tar_messages "$start")
                if [ "$nerr" -gt 0 ] && [ "$STRICT_TAR" = 1 ]; then
                    log_error "tar exited with code $rc and reported $nerr non-trivial message(s); discarding archive (STRICT_TAR=1). See $LOG_FILE"
                    rm -f "$tool_out" "$part" 2>/dev/null
                    PLAIN_TMP=""; BACKUP_TMP=""
                    return 1
                fi
                if [ "$nerr" -gt 0 ]; then
                    log_warn "tar exited with code $rc and reported $nerr non-trivial message(s); archive verified OK and is kept (set STRICT_TAR=1 to discard it). See $LOG_FILE"
                else
                    log_warn "tar exited with code $rc (non-fatal warnings only); archive verified OK and is kept"
                fi
            else
                log_error "tar archive failed (exit code: $rc). See $LOG_FILE"
                rm -f "$tool_out" "$part" 2>/dev/null
                PLAIN_TMP=""; BACKUP_TMP=""
                return 1
            fi
        fi
    fi

    [ -f "$tool_out" ] || {
        log_error "archive was not created: $out"
        PLAIN_TMP=""; BACKUP_TMP=""
        return 1
    }

    # Integrity check and entry count.
    lst="$RUN_TMP_DIR/verify.$$"
    list_plain_to "$lst" "$tool_out"
    vrc=$?
    entries=""
    [ -f "$lst" ] && entries=$(wc -l <"$lst" 2>/dev/null | tr -d '[:space:]')
    rm -f "$lst" 2>/dev/null
    if [ "$vrc" -ne 0 ] || [ -z "$entries" ] || [ "$entries" -eq 0 ]; then
        log_error "archive failed integrity check: $tool_out"
        rm -f "$tool_out" "$part" 2>/dev/null
        PLAIN_TMP=""; BACKUP_TMP=""
        return 1
    fi
    ARCHIVE_ENTRIES="$entries"

    if encryption_enabled; then
        if ! gpg_encrypt_file "$plain" "$part"; then
            log_error "failed to encrypt archive: $out"
            rm -f "$plain" "$part" 2>/dev/null
            PLAIN_TMP=""; BACKUP_TMP=""
            return 1
        fi
        rm -f "$plain" 2>/dev/null
        PLAIN_TMP=""
    fi

    mv -f "$part" "$out" || {
        log_error "cannot finalize archive: $out"
        rm -f "$part" 2>/dev/null
        BACKUP_TMP=""
        return 1
    }
    BACKUP_TMP=""
    size_kb=$(du -k "$out" 2>/dev/null | awk 'NR==1{print $1}')
    ARCHIVE_SIZE_KB="${size_kb:-0}"
    return 0
}

# Messages tar may print for conditions that do not invalidate an archive.
TAR_BENIGN='file changed as we read it|file removed before we read it|socket ignored|Removing leading|directory changed while reading|Unix domain socket'

count_tar_messages() {
    local n
    n=$(sed -n "$(($1 + 1)),\$p" "$LOG_FILE" 2>/dev/null | grep -v -E "$TAR_BENIGN" | grep -c . 2>/dev/null)
    printf '%s' "${n:-0}"
}

# ----------------------------------------------------------------------------
# Concurrency lock (stored in BACKUP_DIR so all configurations sharing the
# archive directory exclude each other)
# ----------------------------------------------------------------------------

LOCK_TYPE=""
LOCK_DIR=""
LOCK_FILE=""
LOCK_FD=9

acquire_lock() {
    local opid moved_pid stale _flock_rc waited=0
    LOCK_DIR="$BACKUP_DIR/.${BACKUP_PREFIX}_run.lock"
    LOCK_FILE="$BACKUP_DIR/.${BACKUP_PREFIX}.lock"

    if [ "$LOCK_IMPL" != mkdir ] && command -v flock >/dev/null 2>&1 \
        && eval "exec $LOCK_FD>\"\$LOCK_FILE\"" 2>/dev/null; then
        while :; do
            if [ "$LOCK_WAIT" -gt 0 ]; then
                flock -w "$LOCK_WAIT" "$LOCK_FD" 2>/dev/null
            else
                flock -n "$LOCK_FD" 2>/dev/null
            fi
            _flock_rc=$?
            case "$_flock_rc" in
                0)
                    LOCK_TYPE=flock
                    printf '%s\n' "$$" >&"$LOCK_FD"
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
                    die "another instance is already running (lock: $LOCK_FILE)" ;;
                *)
                    if [ "$LOCK_IMPL" = flock ]; then
                        die "LOCK_IMPL=flock requested but flock is not usable on $BACKUP_DIR (exit code $_flock_rc)"
                    fi
                    log_warn "flock is not supported on $BACKUP_DIR (exit code $_flock_rc); falling back to a mkdir lock"
                    eval "exec $LOCK_FD>&-" 2>/dev/null
                    break ;;
            esac
        done
    elif [ "$LOCK_IMPL" = flock ]; then
        die "LOCK_IMPL=flock requested but flock is not available"
    fi

    while :; do
        if mkdir "$LOCK_DIR" 2>/dev/null; then
            printf '%s\n' "$$" >"$LOCK_DIR/pid" 2>/dev/null
            LOCK_TYPE="mkdir"
            return 0
        fi
        opid=$(cat "$LOCK_DIR/pid" 2>/dev/null)
        if [ -n "$opid" ] && [ "$opid" != "$$" ] && kill -0 "$opid" 2>/dev/null; then
            if [ "$LOCK_WAIT" -gt 0 ] && [ "$waited" -lt "$LOCK_WAIT" ]; then
                sleep 1
                waited=$((waited + 1))
                continue
            fi
            die "another instance is already running (pid $opid, lock: $LOCK_DIR)"
        fi
        log_warn "removing stale lock (owner pid ${opid:-unknown} is not running): $LOCK_DIR"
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
        if [ "$LOCK_WAIT" -gt 0 ] && [ "$waited" -lt "$LOCK_WAIT" ]; then
            sleep 1
            waited=$((waited + 1))
            continue
        fi
        die "cannot acquire lock: $LOCK_DIR"
    done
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
    LOCK_TYPE=""
    return 0
}

# ----------------------------------------------------------------------------
# Service lifecycle, cleanup and exit handling
# ----------------------------------------------------------------------------

START_ATTEMPTED=0
STOP_ATTEMPTED=0
BACKUP_TMP=""
RESTORE_TMP=""
OLD_SIDE=""
STAGING_DIR=""
CHILD_PID=""
RESTORE_SWAP_STARTED=0
RESTORE_SWAP_DONE=0
PARTIAL_RESTORE_STARTED=0
PARTIAL_RESTORE_DONE=0
PARTIAL_TARGET=""
PARTIAL_OLD_DIR=""
PARTIAL_PLACED_FILE=""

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

on_signal() {
    _sig_code="$1"
    if [ -n "${CHILD_PID:-}" ]; then
        kill -TERM "$CHILD_PID" 2>/dev/null
        wait "$CHILD_PID" 2>/dev/null
    fi
    exit "$_sig_code"
}

on_exit() {
    local _pn _po _pon
    _exit_rc="${1:-0}"
    [ -z "$BACKUP_TMP" ] || rm -f "$BACKUP_TMP" 2>/dev/null
    [ -z "$PLAIN_TMP" ] || rm -f "$PLAIN_TMP" 2>/dev/null
    [ -z "$RESTORE_TMP" ] || rm -rf "$RESTORE_TMP" 2>/dev/null
    if [ -n "$STAGING_DIR" ]; then
        rm -rf "$STAGING_DIR" 2>/dev/null
        rmdir "$(dirname "$STAGING_DIR")" 2>/dev/null || true
    fi
    if [ "$PARTIAL_RESTORE_STARTED" = 1 ] && [ "$PARTIAL_RESTORE_DONE" != 1 ]; then
        if [ -n "$PARTIAL_PLACED_FILE" ] && [ -f "$PARTIAL_PLACED_FILE" ] \
            && [ -n "$PARTIAL_OLD_DIR" ] && [ -d "$PARTIAL_OLD_DIR" ]; then
            while IFS= read -r _pn; do
                [ -n "$_pn" ] || continue
                if [ ! -e "$PARTIAL_OLD_DIR/$_pn" ] && [ ! -L "$PARTIAL_OLD_DIR/$_pn" ]; then
                    rm -f "${PARTIAL_TARGET:?}/$_pn" 2>/dev/null
                fi
            done <"$PARTIAL_PLACED_FILE"
        fi
        if [ -n "$PARTIAL_OLD_DIR" ] && [ -d "$PARTIAL_OLD_DIR" ]; then
            for _po in "$PARTIAL_OLD_DIR"/* "$PARTIAL_OLD_DIR"/.[!.]* "$PARTIAL_OLD_DIR"/..?*; do
                [ -e "$_po" ] || [ -L "$_po" ] || continue
                _pon=$(basename "$_po")
                rm -rf "${PARTIAL_TARGET:?}/$_pon" 2>/dev/null
                mv "$_po" "$PARTIAL_TARGET/$_pon" 2>/dev/null \
                    || log_error "rollback failed for: $PARTIAL_TARGET/$_pon"
            done
            rm -rf "$PARTIAL_OLD_DIR" 2>/dev/null
        fi
        log_warn "partial restore interrupted; previous files restored in $PARTIAL_TARGET"
    elif [ "$PARTIAL_RESTORE_DONE" = 1 ] && [ -n "$PARTIAL_OLD_DIR" ]; then
        rm -rf "$PARTIAL_OLD_DIR" 2>/dev/null
    fi
    if [ -n "$OLD_SIDE" ] && [ -e "$OLD_SIDE" ]; then
        if [ "$RESTORE_SWAP_STARTED" = 1 ] && [ "$RESTORE_SWAP_DONE" != 1 ]; then
            # The swap did not complete: drop any partial new data and put the
            # original data back.
            rm -rf "$SOURCE_DIR" 2>/dev/null
            if mv "$OLD_SIDE" "$SOURCE_DIR" 2>/dev/null; then
                log_warn "restore interrupted; previous data moved back to $SOURCE_DIR"
            else
                log_error "restore interrupted; previous data left at: $OLD_SIDE (move it back manually)"
            fi
        elif [ ! -e "$SOURCE_DIR" ] && [ ! -L "$SOURCE_DIR" ] \
            && mv "$OLD_SIDE" "$SOURCE_DIR" 2>/dev/null; then
            log_warn "restore interrupted; previous data moved back to $SOURCE_DIR"
        else
            log_error "restore interrupted; previous data left at: $OLD_SIDE (move it back manually)"
        fi
    fi
    if [ "$_exit_rc" -ne 0 ] && [ "$RUN_MODE" = backup ] && [ "$STATUS_WRITTEN" -eq 0 ] \
        && [ -n "${LOG_DIR:-}" ] && [ -d "$LOG_DIR" ]; then
        write_status failure "${ARCHIVE_PATH:-}" "${LAST_ERROR:-backup failed}"
    fi
    ensure_service_started
    if [ "$_exit_rc" -ne 0 ] && [ "$_exit_rc" -ne 3 ] && [ "$FAILURE_HOOK_RAN" -eq 0 ]; then
        FAILURE_HOOK_RAN=1
        FAILURE_EXIT_CODE="$_exit_rc"
        FAILURE_MODE="$RUN_MODE"
        FAILURE_REASON="${LAST_ERROR:-}"
        export FAILURE_EXIT_CODE FAILURE_MODE FAILURE_REASON
        if [ -n "${ON_FAILURE_COMMAND:-}" ] || [ -n "${ON_FAILURE_COMMAND_1:-}" ]; then
            run_hook_chain ON_FAILURE ON_FAILURE_COMMAND
        fi
    fi
    [ -z "$RUN_TMP_DIR" ] || rm -rf "$RUN_TMP_DIR" 2>/dev/null
    release_lock
}
trap 'on_exit $?' EXIT
trap 'on_signal 129' HUP
trap 'on_signal 130' INT
trap 'on_signal 143' TERM

# ----------------------------------------------------------------------------
# Shared validation and archive helpers
# ----------------------------------------------------------------------------

guard_restore_target() {
    local _g_rest _g_partial="${1:-0}"
    [ "$SOURCE_DIR" != "/" ] || die "refusing to restore to root directory"
    case "$SOURCE_DIR" in
        /*/*) ;;
        *)
            [ "$ALLOW_TOP_LEVEL_RESTORE" = 1 ] \
                || die "refusing to restore into top-level directory: $SOURCE_DIR (set ALLOW_TOP_LEVEL_RESTORE=1 to override)" ;;
    esac
    case "$SOURCE_DIR" in
        /etc/*|/usr/*|/var/*|/bin/*|/sbin/*|/lib/*|/lib64/*|/boot/*|/root/*|/proc/*|/sys/*|/dev/*)
            _g_rest=${SOURCE_DIR#/}
            _g_rest=${_g_rest#*/}
            case "$_g_rest" in
                */*) ;;
                *)
                    [ "$ALLOW_SYSTEM_DIR_RESTORE" = 1 ] \
                        || die "refusing to restore into system directory: $SOURCE_DIR (set ALLOW_SYSTEM_DIR_RESTORE=1 to override)" ;;
            esac ;;
    esac
    if [ "$_g_partial" != 1 ]; then
        case "$BACKUP_DIR/" in
            "$SOURCE_DIR"/*) die "refusing to restore into $SOURCE_DIR: it contains BACKUP_DIR ($BACKUP_DIR)" ;;
        esac
        case "$LOG_DIR/" in
            "$SOURCE_DIR"/*) die "refusing to restore into $SOURCE_DIR: it contains LOG_DIR ($LOG_DIR)" ;;
        esac
    fi
}

_rel_backup=""
_rel_log=""
SRC_KIND=""
SRC_BASE=""
SRC_MEMBER=""
SRC_PATTERN=""
SRC_MEMBERS_FILE=""
SOURCE_MATCH_COUNT=0

# config_source_kind: classify the configured SOURCE_DIR (before --target-dir)
# as dir, file or glob.
config_source_kind() {
    case "${CONFIG_SOURCE_DIR:-}" in
        '') printf 'dir' ;;
        *'*'*) printf 'glob' ;;
        *)
            if [ -f "$CONFIG_SOURCE_DIR" ]; then
                printf 'file'
            else
                printf 'dir'
            fi ;;
    esac
}

# count_source_members: count regular files matched by SRC_PATTERN in SRC_BASE.
count_source_members() {
    (
        cd "$SRC_BASE" 2>/dev/null || exit 1
        set +f
        IFS=
        _c=0
        for _f in $SRC_PATTERN; do
            [ -f "$_f" ] || continue
            _c=$((_c + 1))
        done
        printf '%s' "$_c"
    )
}

# resolve_source: validate SOURCE_DIR and set SRC_KIND / SRC_BASE / member spec.
resolve_source() {
    local _dir _pat _count
    case "$SOURCE_DIR" in
        *'*'*)
            _dir=$(dirname "$SOURCE_DIR")
            _pat=$(basename "$SOURCE_DIR")
            case "$_dir" in
                *'*'*) die "wildcards are only supported in the file name: $SOURCE_DIR" ;;
            esac
            [ -d "$_dir" ] || die "source directory does not exist: $_dir"
            SRC_KIND=glob
            SRC_BASE=$(resolve_physical "$_dir")
            SRC_PATTERN="$_pat"
            SRC_MEMBER=""
            SOURCE_DIR="${SRC_BASE%/}/$SRC_PATTERN"
            _count=$(count_source_members)
            is_uint "$_count" || _count=0
            [ "$_count" -gt 0 ] || die "source pattern matches no files: $SOURCE_DIR"
            SOURCE_MATCH_COUNT="$_count"
            ;;
        *)
            if [ -d "$SOURCE_DIR" ]; then
                SRC_KIND=dir
                SRC_BASE=$(dirname "$SOURCE_DIR")
                SRC_MEMBER=$(basename "$SOURCE_DIR")
                SRC_PATTERN=""
                SOURCE_MATCH_COUNT=1
            elif [ -f "$SOURCE_DIR" ]; then
                SRC_KIND="file"
                SRC_BASE=$(dirname "$SOURCE_DIR")
                SRC_MEMBER=$(basename "$SOURCE_DIR")
                SRC_PATTERN=""
                SOURCE_MATCH_COUNT=1
            elif [ -e "$SOURCE_DIR" ] || [ -L "$SOURCE_DIR" ]; then
                die "source is not a regular file or directory: $SOURCE_DIR"
            else
                die "source does not exist: $SOURCE_DIR"
            fi
            ;;
    esac
}

# write_source_members: write the member paths (relative to SRC_BASE) used for
# archiving into SRC_MEMBERS_FILE.
write_source_members() {
    SRC_MEMBERS_FILE="$RUN_TMP_DIR/members.$$"
    : >"$SRC_MEMBERS_FILE" || die "cannot create source member list"
    case "$SRC_KIND" in
        dir|file)
            printf '%s\n' "$SRC_MEMBER" >>"$SRC_MEMBERS_FILE"
            ;;
        glob)
            (
                cd "$SRC_BASE" 2>/dev/null || exit 1
                set +f
                IFS=
                for _f in $SRC_PATTERN; do
                    [ -f "$_f" ] || continue
                    printf '%s\n' "$_f"
                done
            ) >>"$SRC_MEMBERS_FILE" || die "cannot enumerate source files"
            ;;
    esac
    [ -s "$SRC_MEMBERS_FILE" ] || die "no source files matched: $SOURCE_DIR"
}

# source_size_kb: approximate size of the backup source in KB (best effort).
source_size_kb() {
    local _total=0 _kb _m
    command -v du >/dev/null 2>&1 || return 0
    case "$SRC_KIND" in
        dir|file)
            du -sk "$SOURCE_DIR" 2>/dev/null | awk 'NR==1{print $1}' ;;
        glob)
            [ -f "$SRC_MEMBERS_FILE" ] || return 0
            while IFS= read -r _m; do
                [ -n "$_m" ] || continue
                _kb=$(du -sk "$SRC_BASE/$_m" 2>/dev/null | awk 'NR==1{print $1}')
                is_uint "$_kb" || continue
                _total=$((_total + _kb))
            done <"$SRC_MEMBERS_FILE"
            printf '%s' "$_total" ;;
    esac
}

check_nesting() {
    _rel_backup=""; _rel_log=""
    [ "$BACKUP_DIR" != "/" ] || die "BACKUP_DIR must not be /"
    [ "$LOG_DIR" != "/" ] || die "LOG_DIR must not be /"
    if [ "$SRC_KIND" != dir ]; then
        return 0
    fi
    [ "$SOURCE_DIR" != "/" ] || die "refusing to back up root directory: /"
    [ "$BACKUP_DIR" != "$SOURCE_DIR" ] || die "BACKUP_DIR must not be the same directory as SOURCE_DIR"
    [ "$LOG_DIR" != "$SOURCE_DIR" ] || die "LOG_DIR must not be the same directory as SOURCE_DIR"
    case "$BACKUP_DIR/" in "$SOURCE_DIR"/*) _rel_backup="${BACKUP_DIR#"$SOURCE_DIR"/}" ;; esac
    case "$LOG_DIR/" in "$SOURCE_DIR"/*) _rel_log="${LOG_DIR#"$SOURCE_DIR"/}" ;; esac
    if { [ -n "$_rel_backup" ] || [ -n "$_rel_log" ]; } && [ "$ALLOW_BACKUP_INSIDE_SOURCE" != 1 ]; then
        die "BACKUP_DIR/LOG_DIR is inside SOURCE_DIR and would be archived on every run (set ALLOW_BACKUP_INSIDE_SOURCE=1 to exclude it instead)"
    fi
}

check_free_space() {
    local need avail extra=0
    command -v df >/dev/null 2>&1 && command -v du >/dev/null 2>&1 || return 0
    need=$(source_size_kb)
    avail=$(df -Pk "$BACKUP_DIR" 2>/dev/null | awk 'NR==2{print $4}')
    is_uint "$need" || return 0
    is_uint "$avail" || return 0
    [ "$STAGING_ENABLED" != 1 ] || extra=$need
    if [ "$avail" -lt $((need + extra)) ]; then
        if [ "$ALLOW_LOW_SPACE" = 1 ]; then
            log_warn "free space on $BACKUP_DIR is ${avail} KB; source is ${need} KB$( [ "$extra" -gt 0 ] && printf ' + %s KB for the staging copy' "$extra") - the run may fail with 'no space left'"
        else
            die "insufficient free space on $BACKUP_DIR: available ${avail} KB, needed $((need + extra)) KB (set ALLOW_LOW_SPACE=1 to continue anyway)"
        fi
    fi
    return 0
}

existing_parent() {
    local _p="$1"
    while [ -n "$_p" ] && [ ! -d "$_p" ]; do
        case "$_p" in
            /) break ;;
            *) _p=$(dirname "$_p") ;;
        esac
    done
    [ -n "$_p" ] || _p=/
    printf '%s' "$_p"
}

check_restore_space() {
    local archive="$1" need avail parent
    command -v df >/dev/null 2>&1 || return 0
    need=$(estimate_extract_kb "$archive")
    is_uint "$need" || return 0
    [ "$need" -gt 0 ] || return 0
    parent=$(existing_parent "$(dirname "$SOURCE_DIR")")
    avail=$(df -Pk "$parent" 2>/dev/null | awk 'NR==2{print $4}')
    is_uint "$avail" || return 0
    if [ "$avail" -lt "$need" ]; then
        if [ "$ALLOW_LOW_SPACE_RESTORE" = 1 ]; then
            log_warn "restore target filesystem ($parent) has ${avail} KB free; archive expands to about ${need} KB"
        else
            die "insufficient space on restore target filesystem ($parent): available ${avail} KB, needed about ${need} KB (set ALLOW_LOW_SPACE_RESTORE=1 to continue anyway)"
        fi
    fi
    return 0
}

# List backup archives (excluding before_restore snapshots) newest first by
# modification time. Output: "<mtime>\t<path>" per line.
list_archive_files() {
    local f
    for f in "$BACKUP_DIR"/"${BACKUP_PREFIX}"_backup_*; do
        [ -f "$f" ] || continue
        case "$f" in
            *.tar.gz|*.tar.zst|*.tar|*.tar.gz.gpg|*.tar.zst.gpg|*.tar.gpg|*.tgz|*.tgz.gpg|*.zip|*.zip.gpg) ;;
            *) continue ;;
        esac
        case "$f" in *before_restore*) continue ;; esac
        printf '%s\t%s\n' "$(file_mtime "$f")" "$f"
    done | sort -rn
}

# cleanup_old_files DIR GLOB KEEP VERIFY MIN_KEEP MAX_AGE_DAYS MAX_TOTAL_KB PROTECT
cleanup_old_files() {
    local dir="$1" glob="$2" keep="$3" verify="$4" min_keep="$5"
    local max_age_days="$6" max_total_kb="$7" protect="$8"
    local list_file f mtime now kept=0 total_kb=0 size_kb
    now=$(date +%s)
    list_file="$RUN_TMP_DIR/cleanup.$$"
    : >"$list_file"
    for f in "$dir"/$glob; do
        [ -f "$f" ] || continue
        case "$f" in
            *.sha256|*.manifest) continue ;;
            *before_restore*)
                case "$glob" in *before_restore*) ;; *) continue ;; esac ;;
        esac
        printf '%s\t%s\n' "$(file_mtime "$f")" "$f" >>"$list_file"
    done
    if [ ! -s "$list_file" ]; then
        rm -f "$list_file" 2>/dev/null
        return 0
    fi
    sort -rn "$list_file" -o "$list_file"
    while IFS="$TAB" read -r mtime f; do
        [ -n "$f" ] || continue
        if [ "$verify" = 1 ]; then
            if [ "$RETENTION_VERIFY" = full ]; then
                if ! check_checksum "$f" quiet || ! is_archive_readable "$f"; then
                    log_warn "skipping unreadable or corrupt archive in retention (delete it manually): $f"
                    continue
                fi
            elif [ ! -f "$f.sha256" ] && ! is_archive_readable "$f"; then
                log_warn "skipping unreadable archive in retention (delete it manually): $f"
                continue
            fi
        fi
        size_kb=$(du -k "$f" 2>/dev/null | awk 'NR==1{print $1}')
        is_uint "$size_kb" || size_kb=0
        if [ -n "$protect" ] && [ "$f" = "$protect" ]; then
            kept=$((kept + 1)); total_kb=$((total_kb + size_kb)); continue
        fi
        if [ "$kept" -lt "$min_keep" ]; then
            kept=$((kept + 1)); total_kb=$((total_kb + size_kb)); continue
        fi
        if [ "$max_age_days" -gt 0 ] && [ $((now - mtime)) -gt $((max_age_days * 86400)) ]; then
            rm -f "$f" "$f.sha256" "$f.manifest" 2>/dev/null || log_warn "failed to delete: $f"
            continue
        fi
        if [ "$kept" -ge "$keep" ]; then
            rm -f "$f" "$f.sha256" "$f.manifest" 2>/dev/null || log_warn "failed to delete: $f"
            continue
        fi
        if [ "$max_total_kb" -gt 0 ] && [ $((total_kb + size_kb)) -gt "$max_total_kb" ]; then
            rm -f "$f" "$f.sha256" "$f.manifest" 2>/dev/null || log_warn "failed to delete: $f"
            continue
        fi
        kept=$((kept + 1)); total_kb=$((total_kb + size_kb))
    done <"$list_file"
    rm -f "$list_file" 2>/dev/null
    return 0
}

cleanup_stale_artifacts() {
    local f a
    for f in "$BACKUP_DIR"/"${BACKUP_PREFIX}"_backup_*.part.*; do
        [ -f "$f" ] || continue
        rm -f "$f" 2>/dev/null && log_warn "removed stale partial archive: $f"
    done
    for f in "$BACKUP_DIR"/*.sha256.tmp.* "$BACKUP_DIR"/*.manifest.tmp.*; do
        [ -f "$f" ] || continue
        rm -f "$f" 2>/dev/null || true
    done
    for f in "$BACKUP_DIR"/*.sha256 "$BACKUP_DIR"/*.manifest; do
        [ -f "$f" ] || continue
        case "$f" in
            *.sha256)   a=${f%.sha256} ;;
            *.manifest) a=${f%.manifest} ;;
        esac
        if [ ! -e "$a" ]; then
            rm -f "$f" 2>/dev/null && log_warn "removed orphan metadata: $f"
        fi
    done
    if [ "$STAGING_ENABLED" != 1 ] && [ -d "$BACKUP_DIR/.staging" ]; then
        rm -rf "$BACKUP_DIR/.staging" 2>/dev/null || true
    fi
    rm -f "$LOG_DIR/.${BACKUP_PREFIX}_restore_entries."* 2>/dev/null || true
    rm -f "$LOG_DIR/.verify."* 2>/dev/null || true
}

rsync_bg() {
    rsync "$@" >>"${LOG_FILE:-/dev/null}" 2>&1 9>&- &
    CHILD_PID=$!
    wait "$CHILD_PID" 2>/dev/null
    _rc=$?
    CHILD_PID=""
    return $_rc
}

rsync_staging() {
    set -- -a --delete
    if [ "$SRC_KIND" = dir ]; then
        [ -z "$_rel_backup" ] || set -- "$@" "--exclude=/$_rel_backup"
        [ -z "$_rel_log" ] || set -- "$@" "--exclude=/$_rel_log"
    fi
    [ -z "${EXCLUDE_COMBINED_FILE:-}" ] || set -- "$@" "--exclude-from=$EXCLUDE_COMBINED_FILE"
    if [ "$TAR_IS_GNU" = 1 ] && [ "$PRESERVE_XATTRS" = 1 ]; then
        if rsync --version 2>/dev/null | grep -q 'ACLs'; then set -- "$@" -A; fi
        if rsync --version 2>/dev/null | grep -q 'xattrs'; then set -- "$@" -X; fi
    fi
    if [ "$SRC_KIND" = dir ]; then
        rsync_bg "$@" "$SOURCE_DIR/" "$STAGING_DIR/"
    else
        set -- "$@" "--files-from=$SRC_MEMBERS_FILE"
        rsync_bg "$@" "$SRC_BASE/" "$STAGING_DIR/"
    fi
}

sync_targets() {
    local archive="$1" target rc=0
    [ -n "${SYNC_TARGETS:-}" ] || return 0
    command -v rsync >/dev/null 2>&1 || die "SYNC_TARGETS requires rsync in PATH"
    for target in $SYNC_TARGETS; do
        log_info "syncing archive to: $target"
        case "$target" in
            *:*) ;;
            *) mkdir -p "$target" 2>/dev/null || { log_error "cannot create sync target: $target"; rc=1; continue; } ;;
        esac
        set -- -a --partial "$archive"
        [ -f "$archive.sha256" ] && set -- "$@" "$archive.sha256"
        [ -f "$archive.manifest" ] && set -- "$@" "$archive.manifest"
        if ! rsync_bg "$@" "$target/"; then
            log_error "sync to $target failed"
            rc=1
        fi
    done
    return "$rc"
}

# ----------------------------------------------------------------------------
# Backup mode
# ----------------------------------------------------------------------------

fail_backup() {
    [ -z "$BACKUP_TMP" ] || rm -f "$BACKUP_TMP" 2>/dev/null
    [ -z "$PLAIN_TMP" ] || rm -f "$PLAIN_TMP" 2>/dev/null
    BACKUP_TMP=""
    PLAIN_TMP=""
    ensure_service_started
    exit 1
}

backup_mode() {
    local ts file logf entries size_kb start_epoch elapsed
    local arc_start_epoch arc_elapsed _stage_name
    RUN_MODE=backup
    detect_sha_tool
    require_vars SOURCE_DIR BACKUP_DIR
    if [ -n "${STOP_COMMAND:-}" ] && [ -z "${START_COMMAND:-}" ]; then
        die "STOP_COMMAND is set but START_COMMAND is empty; refusing to stop without start"
    fi
    validate_config_common
    resolve_source
    check_nesting

    ts=$(date +%Y%m%d_%H%M%S)
    file="$BACKUP_DIR/${BACKUP_PREFIX}_backup_${ts}${ARCHIVE_EXT}"

    if [ "$DRY_RUN" -eq 1 ]; then
        log_info "dry-run: backup would run"
        log_info "source      : $SOURCE_DIR"
        log_info "source kind : $SRC_KIND (${SOURCE_MATCH_COUNT} file(s))"
        log_info "archive     : $file"
        log_info "format      : $ARCHIVE_FORMAT"
        log_info "compressor  : $COMPRESSOR (extension: $ARCHIVE_EXT)"
        [ -z "$EXCLUDE_FILE" ] || log_info "exclude file: $EXCLUDE_FILE"
        [ -z "$EXCLUDE_PATTERNS" ] || log_info "exclude pats: $EXCLUDE_PATTERNS"
        [ -z "$SYNC_TARGETS" ] || log_info "sync targets: $SYNC_TARGETS"
        log_info "service stop: ${STOP_COMMAND:-<none>}"
        log_info "service start: ${START_COMMAND:-<none>}"
        log_info "retention   : keep $MAX_BACKUPS archives (min $MIN_BACKUPS), age ${MAX_BACKUP_AGE_DAYS}d, total ${MAX_BACKUP_TOTAL_MB}MB"
        exit 0
    fi

    ensure_dir "$BACKUP_DIR" "backup directory"
    ensure_dir "$LOG_DIR" "log directory"
    setup_run_tmp
    build_exclude_file
    write_source_members

    acquire_lock
    cleanup_stale_artifacts
    start_epoch=$(date +%s)
    ts=$(unique_timestamp)
    file="$BACKUP_DIR/${BACKUP_PREFIX}_backup_${ts}${ARCHIVE_EXT}"
    ARCHIVE_PATH="$file"
    logf="$LOG_DIR/${BACKUP_PREFIX}_backup_${ts}.log"
    LOG_FILE="$logf"
    log_info "backup run started (timestamp: $ts)"
    log_info "source      : $SOURCE_DIR"
    log_info "source kind : $SRC_KIND (${SOURCE_MATCH_COUNT} file(s))"
    log_info "archive     : $file"
    log_info "format      : $ARCHIVE_FORMAT"
    log_info "log         : $logf"
    [ -n "${STOP_COMMAND:-}" ] || log_info "STOP_COMMAND not set; service lifecycle skipped"
    check_free_space

    if ! run_hook_chain PRE_BACKUP PRE_BACKUP_COMMAND; then
        log_error "pre-backup hook failed; aborting backup"
        fail_backup
    fi

    if [ "$STAGING_ENABLED" = 1 ]; then
        if [ "$SRC_KIND" = dir ]; then
            STAGING_DIR="$BACKUP_DIR/.staging/$(basename "$SOURCE_DIR")"
        else
            _stage_name=$(basename "$SRC_BASE")
            case "$_stage_name" in ''|/) _stage_name=root ;; esac
            STAGING_DIR="$BACKUP_DIR/.staging/$_stage_name"
        fi
        mkdir -p "$STAGING_DIR" || die "cannot create staging directory: $STAGING_DIR"
        log_info "pre-syncing to staging (service still running): $STAGING_DIR"
        rsync_staging || die "rsync pre-sync to staging failed"
    fi

    if [ -n "${STOP_COMMAND:-}" ]; then
        stop_service
    fi

    if [ "$STAGING_ENABLED" = 1 ]; then
        log_info "final sync to staging (service stopped)"
        if ! rsync_staging; then
            log_error "rsync final sync to staging failed"
            fail_backup
        fi
        ensure_service_started
        if [ "$SRC_KIND" = dir ]; then
            SRC_BASE=$(dirname "$STAGING_DIR")
            SRC_MEMBER=$(basename "$STAGING_DIR")
        else
            SRC_BASE="$STAGING_DIR"
        fi
    fi

    log_info "creating archive from: $SRC_BASE"
    arc_start_epoch=$(date +%s)
    if ! make_archive "$file"; then
        fail_backup
    fi
    entries="$ARCHIVE_ENTRIES"
    size_kb="$ARCHIVE_SIZE_KB"
    arc_elapsed=$(( $(date +%s) - arc_start_epoch ))
    write_checksum "$file"
    write_manifest "$file" "$entries" "$size_kb" "$arc_elapsed" "$ARCHIVE_TAR_RC"
    sync_fs
    log_info "archive created and verified successfully (${entries} entries, ${size_kb} KB)"

    # Start the service as soon as the data is safely captured.
    ensure_service_started

    if [ -n "$SYNC_TARGETS" ]; then
        if ! sync_targets "$file"; then
            if [ "$SYNC_REQUIRED" = 1 ]; then
                log_error "offsite sync failed (SYNC_REQUIRED=1)"
                exit 1
            fi
            log_warn "offsite sync failed (SYNC_REQUIRED=0); local archive is intact"
        fi
    fi

    if ! run_hook_chain POST_BACKUP POST_BACKUP_COMMAND; then
        log_error "post-backup hook failed"
        exit 1
    fi

    log_info "retention: keeping newest $MAX_BACKUPS archives/logs"
    cleanup_old_files "$BACKUP_DIR" "${BACKUP_PREFIX}_backup_*" \
        "$MAX_BACKUPS" 1 "$MIN_BACKUPS" "$MAX_BACKUP_AGE_DAYS" $((MAX_BACKUP_TOTAL_MB * 1024)) "$file"
    cleanup_old_files "$LOG_DIR" "${BACKUP_PREFIX}_backup_*.log" \
        "$MAX_BACKUPS" 0 1 "$MAX_BACKUP_AGE_DAYS" 0 "$logf"
    if [ "$MAX_PRE_RESTORE_SNAPSHOTS" -ge 1 ]; then
        cleanup_old_files "$BACKUP_DIR" "${BACKUP_PREFIX}_backup_before_restore_*" \
            "$MAX_PRE_RESTORE_SNAPSHOTS" 1 0 "$MAX_BACKUP_AGE_DAYS" 0 ""
    fi

    elapsed=$(( $(date +%s) - start_epoch ))
    log_info "backup completed successfully in ${elapsed}s: $file"
    write_status success "$file" "backup completed in ${elapsed}s"
    STATUS_WRITTEN=1
    exit 0
}

# ----------------------------------------------------------------------------
# Restore mode
# ----------------------------------------------------------------------------

require_decryption_for() {
    case "$1" in
        *.gpg)
            if [ -z "${GPG_RECIPIENT:-}" ] && [ -z "${GPG_PASSPHRASE_FILE:-}" ]; then
                die "archive is encrypted but neither GPG_RECIPIENT nor GPG_PASSPHRASE_FILE is configured: $1"
            fi ;;
    esac
}

select_archive() {
    local f newest="" list_file="$RUN_TMP_DIR/select.$$"
    if [ -n "$RESTORE_FILE" ]; then
        case "$RESTORE_FILE" in
            /*) ;;
            *)  RESTORE_FILE="$(pwd)/$RESTORE_FILE" ;;
        esac
        [ -f "$RESTORE_FILE" ] || die "restore archive not found: $RESTORE_FILE"
        require_decryption_for "$RESTORE_FILE"
        if [ -f "$RESTORE_FILE.sha256" ] && [ -n "$SHA_TOOL" ]; then
            check_checksum "$RESTORE_FILE" quiet || die "checksum mismatch for restore archive: $RESTORE_FILE"
        else
            is_archive_readable "$RESTORE_FILE" || die "backup archive is corrupt or unreadable: $RESTORE_FILE"
        fi
        printf '%s\n' "$RESTORE_FILE"
        return 0
    fi
    list_archive_files >"$list_file"
    while IFS="$TAB" read -r _mt f; do
        [ -n "$f" ] || continue
        if [ -f "$f.sha256" ] && [ -n "$SHA_TOOL" ]; then
            if check_checksum "$f" quiet; then
                newest="$f"; break
            fi
            log_warn "skipping archive with checksum mismatch: $f"
        else
            if is_archive_readable "$f"; then
                newest="$f"; break
            fi
            log_warn "skipping unreadable archive: $f"
        fi
    done <"$list_file"
    rm -f "$list_file" 2>/dev/null
    [ -n "$newest" ] || die "no readable backup archive found in $BACKUP_DIR (prefix: $BACKUP_PREFIX)"
    require_decryption_for "$newest"
    printf '%s\n' "$newest"
}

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
    [ -z "$3" ] || rm -f "$3" 2>/dev/null
    [ -z "$4" ] || rm -rf "$4" 2>/dev/null
    exit 1
}

# restore_partial_files ARCHIVE: merge the flat files of a single-file / glob
# backup into SOURCE_DIR without touching unrelated files in that directory.
restore_partial_files() {
    local archive="$1" parent tmp names_file old_dir name entries dest nentries
    parent=$(dirname "$SOURCE_DIR")
    mkdir -p "$parent" || die "cannot create parent directory: $parent"
    mkdir -p "$SOURCE_DIR" 2>/dev/null || die "cannot create restore target directory: $SOURCE_DIR"
    tmp=$(mktemp -d "$parent/.${BACKUP_PREFIX}_restore.XXXXXX" 2>/dev/null) \
        || die "cannot create temp dir in $parent"
    RESTORE_TMP="$tmp"
    if ! extract_archive "$archive" "$tmp"; then
        log_error "extraction failed. See $LOG_FILE"
        exit 1
    fi

    names_file="$RUN_TMP_DIR/partial_names.$$"
    : >"$names_file" || die "cannot create temp file"
    nentries=0
    for entries in "$tmp"/* "$tmp"/.[!.]* "$tmp"/..?*; do
        [ -e "$entries" ] || [ -L "$entries" ] || continue
        if [ -d "$entries" ] && [ ! -L "$entries" ]; then
            log_error "partial archive contains an unexpected directory entry: $(basename "$entries")"
            exit 1
        fi
        nentries=$((nentries + 1))
        printf '%s\n' "$(basename "$entries")" >>"$names_file"
    done
    if [ "$nentries" -eq 0 ]; then
        log_error "archive is empty"
        exit 1
    fi

    old_dir=$(mktemp -d "$parent/.${BACKUP_PREFIX}_restore_old.XXXXXX" 2>/dev/null) \
        || die "cannot create rollback directory in $parent"
    PARTIAL_TARGET="$SOURCE_DIR"
    PARTIAL_OLD_DIR="$old_dir"
    PARTIAL_PLACED_FILE="$RUN_TMP_DIR/partial_placed.$$"
    : >"$PARTIAL_PLACED_FILE" || die "cannot create temp file"
    PARTIAL_RESTORE_STARTED=1

    while IFS= read -r name; do
        [ -n "$name" ] || continue
        dest="$SOURCE_DIR/$name"
        if [ -d "$dest" ] && [ ! -L "$dest" ]; then
            log_error "refusing to overwrite directory with a file: $dest"
            exit 1
        fi
        if [ -e "$dest" ] || [ -L "$dest" ]; then
            if ! mv "$dest" "$old_dir/$name" 2>>"$LOG_FILE"; then
                log_error "failed to move existing file aside: $dest"
                exit 1
            fi
        fi
    done <"$names_file"

    while IFS= read -r name; do
        [ -n "$name" ] || continue
        if ! mv "$tmp/$name" "$SOURCE_DIR/$name" 2>>"$LOG_FILE"; then
            log_error "failed to move restored file into place: $name"
            exit 1
        fi
        printf '%s\n' "$name" >>"$PARTIAL_PLACED_FILE"
    done <"$names_file"

    PARTIAL_RESTORE_DONE=1
    rm -rf "$old_dir" 2>/dev/null
    PARTIAL_OLD_DIR=""
    rm -rf "$tmp" 2>/dev/null
    RESTORE_TMP=""
    sync_fs
}

restore_mode() {
    local ts archive answer option mode parent tmp entries nentries top old_side pre
    local start_epoch elapsed leftover manage_service need_kb
    local archive_kind restore_partial config_kind expected_target
    local names_list snap_members name snap_count
    RUN_MODE=restore
    detect_sha_tool
    require_vars BACKUP_DIR SOURCE_DIR BACKUP_PREFIX
    validate_config_common
    [ -d "$BACKUP_DIR" ] || die "backup directory does not exist: $BACKUP_DIR"
    if [ -n "${STOP_COMMAND:-}" ] && [ -z "${START_COMMAND:-}" ]; then
        die "STOP_COMMAND is set but START_COMMAND is empty; refusing to stop without start"
    fi

    setup_run_tmp
    archive=$(select_archive) || exit $?
    archive_kind=$(manifest_value "$archive.manifest" SOURCE_KIND)
    case "$archive_kind" in
        file|glob) restore_partial=1 ;;
        *)         restore_partial=0; archive_kind=dir ;;
    esac
    config_kind=$(config_source_kind)
    if [ "$restore_partial" -eq 1 ] && [ "$TARGET_DIR_GIVEN" -eq 0 ]; then
        case "$config_kind" in
            file|glob) SOURCE_DIR=$(dirname "$CONFIG_SOURCE_DIR") ;;
        esac
    elif [ "$restore_partial" -eq 0 ] && [ "$TARGET_DIR_GIVEN" -eq 0 ]; then
        case "$config_kind" in
            file|glob)
                die "archive is a full directory backup but SOURCE_DIR is not a directory: $CONFIG_SOURCE_DIR (use --target-dir DIR)" ;;
        esac
    fi
    guard_restore_target "$restore_partial"

    manage_service=1
    if [ "$restore_partial" -eq 1 ]; then
        case "$config_kind" in
            file|glob) expected_target=$(dirname "$CONFIG_SOURCE_DIR") ;;
            *)         expected_target="$CONFIG_SOURCE_DIR" ;;
        esac
        [ "$SOURCE_DIR" = "$expected_target" ] || manage_service=0
    else
        [ "$SOURCE_DIR" = "$CONFIG_SOURCE_DIR" ] || manage_service=0
    fi
    [ "$MANAGE_SERVICE_FOR_TARGET" = 1 ] && manage_service=1

    if [ "$DRY_RUN" -eq 0 ]; then
        ensure_dir "$LOG_DIR" "log directory"
        build_exclude_file
        acquire_lock
        start_epoch=$(date +%s)
        ts=$(unique_timestamp)
        LOG_FILE="$LOG_DIR/${BACKUP_PREFIX}_restore_${ts}.log"
        log_info "restore mode started (timestamp: $ts)"
    fi

    for leftover in "$SOURCE_DIR".pre_restore.*; do
        [ -e "$leftover" ] || continue
        die "found leftover from an interrupted restore: $leftover (move or remove it manually before restoring)"
    done

    log_info "archive to restore: $archive"
    if [ -f "$archive.manifest" ]; then
        log_info "archive source: $(manifest_value "$archive.manifest" SOURCE_DIR) (created $(manifest_value "$archive.manifest" TIMESTAMP_UTC))"
    fi
    if [ "$restore_partial" -eq 1 ]; then
        log_info "restore mode   : partial merge (source kind: $archive_kind)"
    fi
    validate_archive_members "$archive" || die "archive failed member validation; refusing to restore: $archive"
    check_restore_space "$archive"

    if [ "$DRY_RUN" -eq 1 ]; then
        need_kb=$(estimate_extract_kb "$archive")
        log_info "dry-run: restore would run"
        log_info "archive        : $archive"
        log_info "restore target : $SOURCE_DIR"
        log_info "expanded size  : ${need_kb:-0} KB"
        log_info "service manage : $manage_service"
        exit 0
    fi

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
        printf '     (saved as: %s_backup_before_restore_%s%s)\n' "$BACKUP_PREFIX" "$ts" "$ARCHIVE_EXT"
        printf '  3) Cancel\n'
        printf 'Enter option [1/2/3]: '
        read -r option
        case "$option" in
            1) mode=1 ;;
            2) mode=2 ;;
            *) log_info "restore cancelled by user"; exit 3 ;;
        esac
    fi

    if [ "$manage_service" -eq 1 ]; then
        if ! run_hook_chain PRE_RESTORE PRE_RESTORE_COMMAND; then
            log_error "pre-restore hook failed; aborting restore"
            exit 1
        fi
        if [ -n "${STOP_COMMAND:-}" ]; then
            stop_service
        else
            log_warn "STOP_COMMAND not set; restoring without stopping any service"
        fi
    else
        log_info "restore target differs from configured SOURCE_DIR; service commands and hooks skipped (set MANAGE_SERVICE_FOR_TARGET=1 to override)"
    fi

    if [ "$mode" -eq 2 ]; then
        if [ "$MAX_PRE_RESTORE_SNAPSHOTS" -lt 1 ]; then
            log_warn "MAX_PRE_RESTORE_SNAPSHOTS is 0; skipping the pre-restore snapshot"
        elif [ "$restore_partial" -eq 1 ]; then
            names_list="$RUN_TMP_DIR/restore_names.$$"
            snap_members="$RUN_TMP_DIR/snap_members.$$"
            snap_count=0
            if list_archive_to "$names_list" "$archive" && [ -f "$names_list" ]; then
                : >"$snap_members"
                while IFS= read -r name; do
                    [ -n "$name" ] || continue
                    case "$name" in */*) continue ;; esac
                    if [ -f "$SOURCE_DIR/$name" ] || [ -L "$SOURCE_DIR/$name" ]; then
                        printf '%s\n' "$name" >>"$snap_members"
                        snap_count=$((snap_count + 1))
                    fi
                done <"$names_list"
            fi
            if [ "$snap_count" -gt 0 ]; then
                pre="$BACKUP_DIR/${BACKUP_PREFIX}_backup_before_restore_${ts}${ARCHIVE_EXT}"
                log_info "creating pre-restore backup: $pre"
                SRC_KIND="glob"
                [ "$snap_count" -eq 1 ] && SRC_KIND="file"
                SRC_BASE="$SOURCE_DIR"
                SRC_MEMBER=""
                SRC_MEMBERS_FILE="$snap_members"
                if make_archive "$pre"; then
                    write_checksum "$pre"
                    write_manifest "$pre" "$ARCHIVE_ENTRIES" "$ARCHIVE_SIZE_KB" 0 "$ARCHIVE_TAR_RC"
                    sync_fs
                    log_info "pre-restore backup created"
                else
                    log_error "pre-restore backup failed. See $LOG_FILE"
                    exit 1
                fi
            else
                log_info "no existing target files to include in the pre-restore snapshot"
            fi
            rm -f "$names_list" "$snap_members" 2>/dev/null
        elif [ -e "$SOURCE_DIR" ] || [ -L "$SOURCE_DIR" ]; then
            pre="$BACKUP_DIR/${BACKUP_PREFIX}_backup_before_restore_${ts}${ARCHIVE_EXT}"
            log_info "creating pre-restore backup: $pre"
            SRC_KIND=dir
            SRC_BASE=$(dirname "$SOURCE_DIR")
            SRC_MEMBER=$(basename "$SOURCE_DIR")
            SRC_MEMBERS_FILE="$RUN_TMP_DIR/snapshot_members.$$"
            printf '%s\n' "$SRC_MEMBER" >"$SRC_MEMBERS_FILE" \
                || die "cannot create source member list"
            if make_archive "$pre"; then
                write_checksum "$pre"
                write_manifest "$pre" "$ARCHIVE_ENTRIES" "$ARCHIVE_SIZE_KB" 0 "$ARCHIVE_TAR_RC"
                sync_fs
                log_info "pre-restore backup created"
            else
                log_error "pre-restore backup failed. See $LOG_FILE"
                exit 1
            fi
        else
            log_warn "source dir does not exist, skipping pre-restore backup"
        fi
    fi

    if [ "$restore_partial" -eq 1 ]; then
        log_info "extracting archive (partial merge): $archive"
        restore_partial_files "$archive"
    else
        log_info "extracting archive: $archive"
        parent=$(dirname "$SOURCE_DIR")
        mkdir -p "$parent" || die "cannot create parent directory: $parent"
        tmp=$(mktemp -d "$parent/.${BACKUP_PREFIX}_restore.XXXXXX" 2>/dev/null) || die "cannot create temp dir in $parent"
        RESTORE_TMP="$tmp"
        if ! extract_archive "$archive" "$tmp"; then
            log_error "extraction failed. See $LOG_FILE"
            exit 1
        fi

        nentries=0
        top=""
        for entries in "$tmp"/* "$tmp"/.[!.]* "$tmp"/..?*; do
            [ -e "$entries" ] || [ -L "$entries" ] || continue
            nentries=$((nentries + 1))
            [ -n "$top" ] || top="$entries"
        done
        if [ "$nentries" -eq 0 ]; then
            log_error "archive is empty"
            exit 1
        fi

        old_side=""
        if [ -e "$SOURCE_DIR" ] || [ -L "$SOURCE_DIR" ]; then
            old_side="${SOURCE_DIR}.pre_restore.$$"
            OLD_SIDE="$old_side"
            RESTORE_SWAP_STARTED=1
            if ! mv "$SOURCE_DIR" "$old_side" 2>>"$LOG_FILE"; then
                log_error "failed to move existing data aside: $SOURCE_DIR. See $LOG_FILE"
                OLD_SIDE=""
                RESTORE_SWAP_STARTED=0
                exit 1
            fi
        fi

        if [ "$nentries" -eq 1 ] && [ -d "$top" ]; then
            if ! mv "$top" "$SOURCE_DIR" 2>>"$LOG_FILE"; then
                rollback_restore "failed to move restored data to $SOURCE_DIR" "$old_side" "" "$tmp"
            fi
        else
            mkdir -p "$SOURCE_DIR" 2>/dev/null \
                || rollback_restore "cannot create $SOURCE_DIR" "$old_side" "" "$tmp"
            for entries in "$tmp"/* "$tmp"/.[!.]* "$tmp"/..?*; do
                [ -e "$entries" ] || [ -L "$entries" ] || continue
                if ! mv "$entries" "$SOURCE_DIR"/ 2>>"$LOG_FILE"; then
                    rollback_restore "failed to move restored entry: $(basename "$entries")" "$old_side" "" "$tmp"
                fi
            done
        fi
        RESTORE_SWAP_DONE=1

        rm -rf "$tmp" 2>/dev/null
        RESTORE_TMP=""
        # Make sure the restored data is on disk before deleting the old copy.
        sync_fs
        if [ -n "$old_side" ] && [ -e "$old_side" ]; then
            rm -rf "$old_side" 2>/dev/null || log_warn "could not remove old data: $old_side"
        fi
        OLD_SIDE=""
    fi

    if [ "$manage_service" -eq 1 ]; then
        ensure_service_started
        if ! run_hook_chain POST_RESTORE POST_RESTORE_COMMAND; then
            log_error "post-restore hook failed"
            exit 1
        fi
    fi

    if [ "$MAX_PRE_RESTORE_SNAPSHOTS" -ge 1 ]; then
        cleanup_old_files "$BACKUP_DIR" "${BACKUP_PREFIX}_backup_before_restore_*" \
            "$MAX_PRE_RESTORE_SNAPSHOTS" 1 0 "$MAX_BACKUP_AGE_DAYS" 0 ""
    fi
    cleanup_old_files "$LOG_DIR" "${BACKUP_PREFIX}_restore_*.log" \
        "$MAX_BACKUPS" 0 1 "$MAX_BACKUP_AGE_DAYS" 0 "$LOG_FILE"

    elapsed=$(( $(date +%s) - start_epoch ))
    log_info "restore completed successfully in ${elapsed}s"
    log_info "restored from: $archive"
    log_info "restored to:   $SOURCE_DIR"
    exit 0
}

# ----------------------------------------------------------------------------
# Verify / list / status modes
# ----------------------------------------------------------------------------

check_manifest_entries() {
    local file="$1" expected actual tmp
    [ -f "$file.manifest" ] || return 0
    expected=$(manifest_value "$file.manifest" ENTRIES)
    is_uint "$expected" || return 0
    tmp="$RUN_TMP_DIR/entries.$$"
    if ! list_archive_to "$tmp" "$file"; then
        rm -f "$tmp" 2>/dev/null
        log_error "manifest check failed: cannot list archive: $file"
        return 1
    fi
    actual=$(wc -l <"$tmp" 2>/dev/null | tr -d '[:space:]')
    rm -f "$tmp" 2>/dev/null
    if [ "$actual" != "$expected" ]; then
        log_error "manifest entry count mismatch for $file (manifest: $expected, archive: ${actual:-0})"
        return 1
    fi
    return 0
}

verify_mode() {
    local list_file f n=0 failed=0 ok why
    detect_sha_tool
    require_vars BACKUP_DIR BACKUP_PREFIX
    validate_config_common
    [ -d "$BACKUP_DIR" ] || die "backup directory does not exist: $BACKUP_DIR"
    ensure_dir "$LOG_DIR" "log directory"
    setup_run_tmp
    acquire_lock

    list_file="$RUN_TMP_DIR/verify_list.$$"
    list_archive_files >"$list_file"
    if [ ! -s "$list_file" ]; then
        rm -f "$list_file" 2>/dev/null
        die "no backup archive found in $BACKUP_DIR (prefix: $BACKUP_PREFIX)"
    fi
    while IFS="$TAB" read -r _mt f; do
        [ -n "$f" ] || continue
        n=$((n + 1))
        ok=1; why=""
        if [ -f "$f.sha256" ] && [ -n "$SHA_TOOL" ]; then
            if ! check_checksum "$f" quiet; then
                ok=0; why="checksum mismatch"
            fi
        fi
        if [ "$ok" -eq 1 ] && ! verify_full_read "$f"; then
            ok=0; why="data error during full read"
        fi
        if [ "$ok" -eq 1 ] && ! check_manifest_entries "$f"; then
            ok=0; why="manifest mismatch"
        fi
        if [ "$ok" -eq 1 ]; then
            printf 'OK    %s\n' "$f"
        else
            printf 'FAIL  %s (%s)\n' "$f" "$why" >&2
            failed=1
        fi
        [ "$VERIFY_ALL" -eq 1 ] || break
    done <"$list_file"
    rm -f "$list_file" 2>/dev/null
    exit "$failed"
}

list_mode() {
    local f
    detect_sha_tool
    require_vars BACKUP_DIR BACKUP_PREFIX
    validate_config_common
    [ -d "$BACKUP_DIR" ] || die "backup directory does not exist: $BACKUP_DIR"
    ensure_dir "$LOG_DIR" "log directory"
    setup_run_tmp
    acquire_lock
    if [ -n "$LIST_FILE" ]; then
        case "$LIST_FILE" in
            /*) ;;
            *) LIST_FILE="$(pwd)/$LIST_FILE" ;;
        esac
        [ -f "$LIST_FILE" ] || die "archive not found: $LIST_FILE"
        f="$LIST_FILE"
    else
        f=$(select_archive) || exit $?
    fi
    if [ -f "$f.manifest" ]; then
        printf '%s\n' '--- manifest ---'
        cat "$f.manifest"
        printf '%s\n' '--- contents ---'
    fi
    list_archive_verbose "$f" || die "cannot list archive: $f"
    exit 0
}

status_mode() {
    local sf result archive epoch now age_hours
    require_vars LOG_DIR BACKUP_PREFIX
    check_prefix
    is_uint "$MAX_BACKUP_AGE_HOURS" || die "MAX_BACKUP_AGE_HOURS must be a non-negative integer (got: $MAX_BACKUP_AGE_HOURS)"
    sf="$LOG_DIR/.${BACKUP_PREFIX}.status"
    [ -f "$sf" ] || die "no status file found: $sf (run a backup first)"
    cat "$sf"
    result=$(manifest_value "$sf" RESULT)
    archive=$(manifest_value "$sf" ARCHIVE)
    epoch=$(manifest_value "$sf" TIMESTAMP_EPOCH)
    if [ "$result" != success ]; then
        log_error "last backup did not succeed (RESULT=${result:-unknown})"
        exit 1
    fi
    if [ -n "$archive" ] && [ ! -f "$archive" ]; then
        log_error "last backup archive is missing: $archive"
        exit 1
    fi
    if [ "$MAX_BACKUP_AGE_HOURS" -gt 0 ]; then
        is_uint "$epoch" || epoch=0
        now=$(date +%s)
        age_hours=$(( (now - epoch) / 3600 ))
        if [ "$age_hours" -gt "$MAX_BACKUP_AGE_HOURS" ]; then
            log_error "last successful backup is ${age_hours}h old (limit: ${MAX_BACKUP_AGE_HOURS}h)"
            exit 1
        fi
    fi
    exit 0
}

# ----------------------------------------------------------------------------
# Dispatch
# ----------------------------------------------------------------------------

case "$MODE" in
    backup)  backup_mode ;;
    restore) restore_mode ;;
    verify)  verify_mode ;;
    list)    list_mode ;;
    status)  status_mode ;;
esac
