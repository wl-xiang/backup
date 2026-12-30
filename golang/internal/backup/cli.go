package backup

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
)

func parseArgs(args []string, prog string) (Options, bool, int) {
	opts := Options{Mode: "backup"}
	modeSet := false
	setMode := func(newMode string) bool {
		if modeSet && opts.Mode != newMode {
			fmt.Fprintf(os.Stderr, "error: conflicting modes: %s and %s\n", opts.Mode, newMode)
			return false
		}
		opts.Mode = newMode
		opts.ModeSet = true
		modeSet = true
		return true
	}
	usageErr := func(format string, a ...any) (Options, bool, int) {
		fmt.Fprintf(os.Stderr, format+"\n", a...)
		return opts, true, 2
	}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "-h" || arg == "--help":
			printUsage(prog)
			return opts, true, 0
		case arg == "--version":
			return opts, true, -1 // handled by Execute with meta
		case arg == "--doctor":
			if !setMode("doctor") {
				return opts, true, 2
			}
		case arg == "--json":
			opts.JSON = true
		case arg == "--restore-file":
			if i+1 >= len(args) {
				return usageErr("error: --restore-file requires a value")
			}
			if args[i+1] == "" {
				return usageErr("error: --restore-file requires a non-empty value")
			}
			if !setMode("restore") {
				return opts, true, 2
			}
			if opts.RestoreLatest {
				return usageErr("error: --restore-file conflicts with --restore-latest")
			}
			opts.RestoreFile = args[i+1]
			i++
		case strings.HasPrefix(arg, "--restore-file="):
			if !setMode("restore") {
				return opts, true, 2
			}
			opts.RestoreFile = strings.TrimPrefix(arg, "--restore-file=")
			if opts.RestoreFile == "" {
				return usageErr("error: --restore-file requires a non-empty value")
			}
			if opts.RestoreLatest {
				return usageErr("error: --restore-file conflicts with --restore-latest")
			}
		case arg == "--restore-latest":
			if !setMode("restore") {
				return opts, true, 2
			}
			if opts.RestoreFile != "" {
				return usageErr("error: --restore-latest conflicts with --restore-file")
			}
			opts.RestoreLatest = true
		case arg == "--verify":
			if !setMode("verify") {
				return opts, true, 2
			}
		case arg == "--verify-all":
			if !setMode("verify") {
				return opts, true, 2
			}
			opts.VerifyAll = true
		case arg == "--list":
			if !setMode("list") {
				return opts, true, 2
			}
			if opts.ListFile != "" {
				return usageErr("error: --list conflicts with --list-file")
			}
			opts.ListLatest = true
		case arg == "--list-file":
			if i+1 >= len(args) {
				return usageErr("error: --list-file requires a value")
			}
			if args[i+1] == "" {
				return usageErr("error: --list-file requires a non-empty value")
			}
			if !setMode("list") {
				return opts, true, 2
			}
			if opts.ListLatest {
				return usageErr("error: --list-file conflicts with --list")
			}
			opts.ListFile = args[i+1]
			i++
		case strings.HasPrefix(arg, "--list-file="):
			if !setMode("list") {
				return opts, true, 2
			}
			opts.ListFile = strings.TrimPrefix(arg, "--list-file=")
			if opts.ListFile == "" {
				return usageErr("error: --list-file requires a non-empty value")
			}
			if opts.ListLatest {
				return usageErr("error: --list-file conflicts with --list")
			}
		case arg == "--status":
			if !setMode("status") {
				return opts, true, 2
			}
		case arg == "--target-dir":
			if i+1 >= len(args) {
				return usageErr("error: --target-dir requires a value")
			}
			if args[i+1] == "" {
				return usageErr("error: --target-dir requires a non-empty value")
			}
			opts.TargetDir = args[i+1]
			opts.TargetDirGiven = true
			i++
		case strings.HasPrefix(arg, "--target-dir="):
			opts.TargetDir = strings.TrimPrefix(arg, "--target-dir=")
			if opts.TargetDir == "" {
				return usageErr("error: --target-dir requires a non-empty value")
			}
			opts.TargetDirGiven = true
		case arg == "-y" || arg == "--yes":
			opts.AssumeYes = true
		case arg == "-q" || arg == "--quiet":
			opts.Quiet = true
		case arg == "--dry-run":
			opts.DryRun = true
		default:
			fmt.Fprintf(os.Stderr, "error: unknown option: %s\n", arg)
			fmt.Fprintf(os.Stderr, "try: %s --help\n", prog)
			return opts, true, 2
		}
	}
	if opts.Mode == "restore" && !opts.RestoreLatest && opts.RestoreFile == "" {
		opts.RestoreLatest = true
	}
	return opts, false, 0
}

func Execute(meta Meta, args []string) int {
	prog := "backup"
	if len(args) > 0 && args[0] != "" {
		prog = args[0]
	}
	argv := args
	if len(argv) > 0 {
		argv = argv[1:]
	}
	opts, immediate, code := parseArgs(argv, prog)
	if immediate {
		if code == -1 {
			fmt.Printf("backup %s (commit %s, built %s)\n", meta.Version, meta.Commit, meta.BuildDate)
			return 0
		}
		return code
	}

	dir := executableDir()
	cfg, err := LoadConfig(dir, opts)
	if err != nil {
		return 1
	}
	logger := NewLogger(opts.Quiet)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGHUP, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(sigCh)
	var sigMu sync.Mutex
	var gotSig syscall.Signal
	go func() {
		s, ok := <-sigCh
		if !ok {
			return
		}
		if ss, ok := s.(syscall.Signal); ok {
			sigMu.Lock()
			if gotSig == 0 {
				gotSig = ss
			}
			sigMu.Unlock()
		}
		cancel()
	}()

	app := NewApp(meta, cfg, &opts, ctx, logger)
	exitCode := 0
	func() {
		defer func() {
			if r := recover(); r != nil {
				if es, ok := r.(exitSignal); ok {
					exitCode = es.code
					return
				}
				logger.Errorf("internal error: %v", r)
				exitCode = 1
			}
		}()
		switch opts.Mode {
		case "backup":
			app.backupMode()
		case "restore":
			app.restoreMode()
		case "verify":
			app.verifyMode()
		case "list":
			app.listMode()
		case "status":
			app.statusMode()
		case "doctor":
			app.doctorMode()
		default:
			logger.Errorf("unknown mode: %s", opts.Mode)
			exitCode = 2
		}
	}()
	sigMu.Lock()
	s := gotSig
	sigMu.Unlock()
	if s != 0 {
		exitCode = 128 + int(s)
	}
	app.cleanup(exitCode)
	return exitCode
}

func printUsage(prog string) {
	fmt.Printf(`Linux Server Generic Backup / Restore Tool (Go implementation)

Usage:
  %s [OPTIONS]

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
  --doctor               Check the configuration and environment, print a
                         pass/warn/fail report and exit 1 on problems.
  --json                 With --status or --doctor, print machine-readable
                         JSON instead of text.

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
  --version              Show version information and exit.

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
  RETENTION_VERIFY           quick (default: trust sidecar, else readable) or
                  full (checksum + full read for every archive).
  BACKUP_PREFIX   Prefix for archive / log file names. Default: app
  LOG_DIR         Directory for logs, status and run temp files. Default: ./logs/
  STAGING_ENABLED 1 = mirror data into BACKUP_DIR/.staging while the service
                  runs, stop only for a final incremental sync, then archive
                  the mirror. Uses the built-in native mirror (no rsync).
  STRICT_TAR      1 = discard archives when the archiver reports non-trivial
                  warnings (e.g. files changed/unreadable). Default: 0.
  ARCHIVE_FORMAT  Archive format: tgz (default, tar+gzip; respects
                  COMPRESSOR) or zip. Native Go implementation: no external
                  tar/zip/unzip required.
  COMPRESSOR      gzip (default), pigz, zstd or none (tgz format only).
  GPG_RECIPIENT   Encrypt every archive with this GPG recipient.
  GPG_PASSPHRASE_FILE  Encrypt/decrypt archives symmetrically with this file.
  EXCLUDE_FILE    File with one exclude pattern per line. Supports glob-style
                  patterns, '**', trailing '/' for directories only, leading
                  '/' to anchor to the source root.
  EXCLUDE_PATTERNS  Whitespace separated exclude patterns (no spaces in a
                  pattern; use EXCLUDE_FILE for those).
  PRESERVE_XATTRS 1 = store extended attributes (user.*, ACLs where exposed as
                  xattrs) in tar archives. Default: 1
  ONE_FILE_SYSTEM 1 = do not cross mount points while archiving. Default: 0
  SYNC_TARGETS    Whitespace separated destinations (local dir or host:path)
                  that receive archive, checksum and manifest. Local targets
                  are copied natively; remote host:path targets require rsync.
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
  (_1 .. _10), executed in order. Hooks run in /bin/sh and may use the tool's
  variables, e.g. PRE_BACKUP_COMMAND="dump.sh $SOURCE_DIR".
  Hook stdout/stderr is streamed to the log file; on failure the last 20 lines
  are echoed to stderr.
  Go implementation advantages over the shell script:
    - native tar.gz/tar/zip and SHA-256 (no external tar/zip/sha256sum/flock)
    - xattr/ACL preservation, hardlink deduplication
    - consistent exclude rules for tar, zip and staging
    - local SYNC_TARGETS copied natively; --doctor and --json diagnostics
    - process-group cleanup on signals and full rollback of partial restores

Files:
  .env                                                   Optional, next to this binary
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
  %s
  %s --target-dir /srv/app/data
  %s --restore-latest
  %s --restore-latest --target-dir /srv/app/newdata --yes
  %s --restore-file /var/backups/app/app_backup_20260101_020000.tar.gz --yes
  %s --list
  %s --status
  %s --doctor
  %s --status --json

Exit codes:
  0  success
  1  runtime failure
  2  invalid command-line usage
  3  restore cancelled by the user
  Signals: SIGHUP=129, SIGINT=130, SIGTERM=143
`, prog, prog, prog, prog, prog, prog, prog, prog, prog, prog)
}
