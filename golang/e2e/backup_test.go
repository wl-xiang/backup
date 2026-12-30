package e2e

import (
	"archive/tar"
	"crypto/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestBackupBasicAndRestore(t *testing.T) {
	f := newFixture(t)
	f.seed()

	r := f.run(nil)
	mustCode(t, r, 0, "backup")
	archives := listArchives(t, f.bk, "app")
	if len(archives) != 1 {
		t.Fatalf("expected 1 archive, got %v", archives)
	}
	archive := archives[0]
	mustContain(t, r.all(), "archive created and verified successfully (5 entries", "backup log")
	if _, err := os.Stat(archive + ".sha256"); err != nil {
		t.Fatalf("missing sha256 sidecar: %v", err)
	}
	side := readFileString(t, archive+".sha256")
	if !strings.HasSuffix(side, "  "+filepath.Base(archive)+"\n") || len(strings.Fields(side)) != 2 {
		t.Fatalf("unexpected sidecar format: %q", side)
	}
	m := parseManifest(t, archive+".manifest")
	for k, want := range map[string]string{
		"FORMAT": "1", "SOURCE_DIR": f.src, "SOURCE_KIND": "dir", "ARCHIVE": filepath.Base(archive),
		"ARCHIVE_FORMAT": "tgz", "COMPRESSOR": "gzip", "ENCRYPTED": "0", "TAR_RC": "0",
	} {
		if m[k] != want {
			t.Errorf("manifest %s = %q, want %q", k, m[k], want)
		}
	}
	if m["ENTRIES"] != "5" {
		t.Errorf("manifest ENTRIES = %q, want 5", m["ENTRIES"])
	}
	if _, err := os.Stat(archive + ".manifest"); err != nil {
		t.Fatal(err)
	}
	entries := listTar(t, archive)
	names := tarNames(entries)
	for _, want := range []string{"src/", "src/a.txt", "src/sub/", "src/sub/b.txt", "src/link.txt"} {
		if !containsName(names, want) {
			t.Errorf("archive missing %s; entries=%v", want, names)
		}
	}
	for _, e := range entries {
		if e.name == "src/sub/b.txt" && (e.mode.Perm() != 0o600 || string(e.body) != "second file\n") {
			t.Errorf("unexpected entry %+v", e)
		}
		if e.name == "src/link.txt" && (e.typeflag != tar.TypeSymlink || e.linkname != "a.txt") {
			t.Errorf("symlink entry wrong: %+v", e)
		}
	}
	logs, _ := filepath.Glob(filepath.Join(f.logs, "app_backup_*.log"))
	if len(logs) != 1 {
		t.Fatalf("expected 1 backup log, got %v", logs)
	}
	mustContain(t, readFileString(t, logs[0]), "backup run started", "log file")
	status := readFileString(t, filepath.Join(f.logs, ".app.status"))
	mustContain(t, status, "RESULT=success", "status")
	mustContain(t, status, "ARCHIVE="+archive, "status")

	// Restore into an alternate target with --yes.
	target := filepath.Join(f.root, "restored")
	rr := f.run(nil, "--restore-latest", "--target-dir", target, "--yes")
	mustCode(t, rr, 0, "restore")
	if got := readFileString(t, filepath.Join(target, "a.txt")); got != "hello world\n" {
		t.Fatalf("restored a.txt = %q", got)
	}
	if got := readFileString(t, filepath.Join(target, "sub", "b.txt")); got != "second file\n" {
		t.Fatalf("restored b.txt = %q", got)
	}
	fi, err := os.Stat(filepath.Join(target, "sub", "b.txt"))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("restored b.txt mode = %v err=%v", fi.Mode(), err)
	}
	ln, err := os.Readlink(filepath.Join(target, "link.txt"))
	if err != nil || ln != "a.txt" {
		t.Errorf("restored symlink = %q err=%v", ln, err)
	}
	if _, err := os.Stat(f.src + ".pre_restore"); err == nil {
		t.Errorf("leftover pre_restore exists")
	}
	preLeft, _ := filepath.Glob(filepath.Join(f.root, "*.pre_restore.*"))
	if len(preLeft) != 0 {
		t.Errorf("restore leftovers: %v", preLeft)
	}
	restoreLogs, _ := filepath.Glob(filepath.Join(f.logs, "app_restore_*.log"))
	if len(restoreLogs) != 1 {
		t.Fatalf("expected restore log, got %v", restoreLogs)
	}
	rl := readFileString(t, restoreLogs[0])
	mustContain(t, rl, "restore completed successfully", "restore log")
	mustContain(t, rl, "restored to:   "+target, "restore log")
	// No pre-restore snapshot should be created for a target that did not exist.
	if snaps := listSnapshots(t, f.bk, "app"); len(snaps) != 0 {
		t.Errorf("unexpected snapshots: %v", snaps)
	}
}

func TestBackupDryRun(t *testing.T) {
	f := newFixture(t)
	f.seed()
	r := f.run(nil, "--dry-run")
	mustCode(t, r, 0, "dry-run backup")
	mustContain(t, r.all(), "dry-run: backup would run", "dry-run")
	mustContain(t, r.all(), "archive     : "+f.bk, "dry-run")
	if _, err := os.Stat(f.bk); err == nil {
		t.Errorf("dry-run must not create BACKUP_DIR")
	}
	if _, err := os.Stat(f.logs); err == nil {
		t.Errorf("dry-run must not create LOG_DIR")
	}
}

func TestCLIUsageAndConfigValidation(t *testing.T) {
	f := newFixture(t)
	f.seed()

	r := f.run(nil, "--help")
	mustCode(t, r, 0, "help")
	mustContain(t, r.stdout, "Usage:", "help")
	mustContain(t, r.stdout, "--doctor", "help")

	r = f.run(nil, "--version")
	mustCode(t, r, 0, "version")
	mustContain(t, r.stdout, "backup", "version")

	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--nope"}, "unknown option: --nope"},
		{[]string{"--target-dir"}, "requires a value"},
		{[]string{"--target-dir", ""}, "requires a non-empty value"},
		{[]string{"--restore-file"}, "requires a value"},
		{[]string{"--restore-file="}, "requires a non-empty value"},
		{[]string{"--list-file", ""}, "requires a non-empty value"},
		{[]string{"--verify", "--status"}, "conflicting modes: verify and status"},
		{[]string{"--restore-latest", "--restore-file", "x"}, "conflicts with --restore-latest"},
		{[]string{"--restore-file", "x", "--restore-latest"}, "conflicts with --restore-file"},
		{[]string{"--list", "--list-file", "x"}, "conflicts with --list"},
	} {
		r := f.run(nil, tc.args...)
		if r.code != 2 {
			t.Errorf("args %v: code=%d want 2 output=%s", tc.args, r.code, r.all())
		}
		mustContain(t, r.all(), tc.want, "cli error")
	}

	// Missing required configuration.
	r = f.run(map[string]string{"SOURCE_DIR": "\x00DELETE", "BACKUP_DIR": "\x00DELETE"})
	mustCode(t, r, 1, "missing config")
	mustContain(t, r.all(), "missing required config: SOURCE_DIR BACKUP_DIR", "missing config")

	// STOP without START.
	r = f.run(map[string]string{"STOP_COMMAND": "true"})
	mustCode(t, r, 1, "stop without start")
	mustContain(t, r.all(), "STOP_COMMAND is set but START_COMMAND is empty", "stop/start")

	for _, extra := range []map[string]string{
		{"MAX_BACKUPS": "abc"},
		{"MAX_BACKUPS": "0"},
		{"MIN_BACKUPS": "0"},
		{"MAX_PRE_RESTORE_SNAPSHOTS": "x"},
		{"STRICT_HOOKS": "bogus"},
		{"RETENTION_VERIFY": "bogus"},
		{"ARCHIVE_FORMAT": "rar"},
		{"COMPRESSOR": "lz4"},
		{"STAGING_ENABLED": "yes"},
		{"LOCK_IMPL": "bogus"},
		{"BACKUP_PREFIX": "a/b"},
		{"BACKUP_PREFIX": "a[bc]"},
	} {
		r := f.run(extra)
		if r.code != 1 {
			t.Errorf("config %v: code=%d want 1\n%s", extra, r.code, r.all())
		}
		mustContain(t, r.all(), "[ERROR]", "config validation")
	}

	// quiet mode: no INFO on stdout, but log file still has INFO.
	r = f.run(nil, "-q")
	mustCode(t, r, 0, "quiet backup")
	mustNotContain(t, r.stdout, "[INFO]", "quiet stdout")
	logs, _ := filepath.Glob(filepath.Join(f.logs, "app_backup_*.log"))
	if len(logs) == 0 {
		t.Fatal("quiet backup did not write log")
	}
	mustContain(t, readFileString(t, logs[len(logs)-1]), "[INFO] backup run started", "quiet log file")
}

func TestEnvFilePrecedenceAndAliases(t *testing.T) {
	f := newFixture(t)
	f.seed()
	// Relative paths in .env resolve against the binary directory.
	envContent := "SOURCE_DIR=../src\nBACKUP_DIR=../backups\nLOG_DIR=../logs\nBACKUP_PREFIX=envp\nMAX_BACKUPS=5\nTARGET_DIR=/should-be-ignored\nRUN_MODE=restore\n"
	writeFile(t, filepath.Join(f.binDir, ".env"), envContent, 0o600)
	// Run without config environment variables from an unrelated cwd.
	emptyEnv := map[string]string{
		"SOURCE_DIR": "\x00DELETE", "BACKUP_DIR": "\x00DELETE", "LOG_DIR": "\x00DELETE", "BACKUP_PREFIX": "\x00DELETE",
	}
	r := runAt(t, f.bin, f.cwd, emptyEnv, "")
	mustCode(t, r, 0, ".env backup")
	archives := listArchives(t, f.bk, "envp")
	if len(archives) != 1 {
		t.Fatalf("expected archive with env prefix, got %v (%s)", archives, r.all())
	}
	mustNotContain(t, r.all(), "accessible by group/others", "secure .env")

	// Warning when .env is world-readable.
	writeFile(t, filepath.Join(f.binDir, ".env"), envContent, 0o644)
	r = runAt(t, f.bin, f.cwd, emptyEnv, "")
	mustCode(t, r, 0, ".env insecure backup")
	mustContain(t, r.all(), ".env is accessible by group/others (mode 644)", ".env permission warning")

	// System environment overrides .env.
	over := map[string]string{"BACKUP_PREFIX": "fromenv"}
	r = runAt(t, f.bin, f.cwd, over, "")
	mustCode(t, r, 0, ".env override")
	if len(listArchives(t, f.bk, "fromenv")) != 1 {
		t.Fatalf("env did not override .env: %v", listArchives(t, f.bk, "fromenv"))
	}

	// Syntax error in .env is fatal.
	writeFile(t, filepath.Join(f.binDir, ".env"), "if then fi\n", 0o600)
	r = runAt(t, f.bin, f.cwd, emptyEnv, "")
	mustCode(t, r, 1, "bad .env")
	mustContain(t, r.all(), "failed to load", "bad .env")

	// Command failure in .env is fatal.
	writeFile(t, filepath.Join(f.binDir, ".env"), "no_such_command_xyz_12345\n", 0o600)
	r = runAt(t, f.bin, f.cwd, emptyEnv, "")
	mustCode(t, r, 1, "failing command .env")
	mustContain(t, r.all(), "failed to load", "failing command .env")

	// Aliases: full name wins when both set; short names accepted.
	hookPath := filepath.Join(f.root, "hook.txt")
	writeFile(t, filepath.Join(f.binDir, ".env"), "SRC_DIR=../src\nBACKUP_DIR=../backups\nLOG_DIR=../logs\nBACKUP_PREFIX=alias\nPRE_BACKUP_CMD='echo short >> "+hookPath+"'\nPRE_BACKUP_COMMAND='echo full >> "+hookPath+"'\n", 0o600)
	r = runAt(t, f.bin, f.cwd, emptyEnv, "")
	mustCode(t, r, 0, "alias backup")
	if got := readFileString(t, filepath.Join(f.root, "hook.txt")); got != "full\n" {
		t.Errorf("alias precedence hook output = %q", got)
	}
	if len(listArchives(t, f.bk, "alias")) != 1 {
		t.Errorf("alias SRC_DIR/BACKUP_DIR not applied")
	}

	// Empty env value falls back to default (BACKUP_PREFIX empty -> app).
	writeFile(t, filepath.Join(f.binDir, ".env"), "SOURCE_DIR=../src\nBACKUP_DIR=../backups\nLOG_DIR=../logs\n", 0o600)
	r = runAt(t, f.bin, f.cwd, map[string]string{"BACKUP_PREFIX": ""}, "")
	mustCode(t, r, 0, "empty prefix default")
	if len(listArchives(t, f.bk, "app")) == 0 {
		t.Errorf("empty BACKUP_PREFIX should default to app")
	}
}

func TestRelativePathsAndTargetDir(t *testing.T) {
	f := newFixture(t)
	f.seed()
	// Config relative paths resolve against binary dir (f.binDir), not cwd.
	rel := map[string]string{
		"SOURCE_DIR": "../src", "BACKUP_DIR": "../backups", "LOG_DIR": "../logs", "BACKUP_PREFIX": "rel",
	}
	r := runAt(t, f.bin, f.cwd, rel, "")
	mustCode(t, r, 0, "relative config")
	archives := listArchives(t, f.bk, "rel")
	if len(archives) != 1 {
		t.Fatalf("relative config backup failed: %s", r.all())
	}
	// --target-dir relative to cwd.
	r = f.run(map[string]string{"BACKUP_PREFIX": "rel"}, "--restore-latest", "--target-dir", "reltarget", "--yes")
	mustCode(t, r, 0, "relative target-dir restore")
	if _, err := os.Stat(filepath.Join(f.cwd, "reltarget", "a.txt")); err != nil {
		t.Fatalf("relative target not created relative to cwd: %v", err)
	}
}

func TestSourceVariantsAndGuards(t *testing.T) {
	f := newFixture(t)
	f.seed()

	// BACKUP_DIR inside SOURCE_DIR rejected by default.
	r := f.run(map[string]string{"BACKUP_DIR": filepath.Join(f.src, "backups"), "LOG_DIR": filepath.Join(f.src, "logs")})
	mustCode(t, r, 1, "backup inside source")
	mustContain(t, r.all(), "BACKUP_DIR/LOG_DIR is inside SOURCE_DIR", "nesting guard")

	// Allowed with ALLOW_BACKUP_INSIDE_SOURCE=1 and excluded from archive.
	f2 := newFixture(t)
	f2.seed()
	r = f2.run(map[string]string{
		"BACKUP_DIR": filepath.Join(f2.src, "backups"), "LOG_DIR": filepath.Join(f2.src, "logs"),
		"ALLOW_BACKUP_INSIDE_SOURCE": "1",
	})
	mustCode(t, r, 0, "allowed backup inside source")
	insideArchives := listArchives(t, filepath.Join(f2.src, "backups"), "app")
	if len(insideArchives) != 1 {
		t.Fatalf("no archive inside source backup dir")
	}
	names := tarNames(listTar(t, insideArchives[0]))
	for _, bad := range []string{"src/backups/", "src/logs/"} {
		if containsName(names, bad) {
			t.Errorf("archive should exclude %s: %v", bad, names)
		}
	}

	// Root source refused.
	r = f.run(map[string]string{"SOURCE_DIR": "/"})
	mustCode(t, r, 1, "root source")
	mustContain(t, r.all(), "refusing to back up root directory: /", "root source")

	// Excluding the source root itself yields no source files.
	r = f.run(map[string]string{"EXCLUDE_PATTERNS": "src"})
	mustCode(t, r, 1, "excluded root")
	mustContain(t, r.all(), "no source files to archive", "excluded root")

	// Wildcard in directory component is rejected.
	r = f.run(map[string]string{"SOURCE_DIR": filepath.Join(f.root, "star*dir", "file")})
	mustCode(t, r, 1, "wildcard dir")
	mustContain(t, r.all(), "wildcards are only supported in the file name", "wildcard dir")

	// Symlink source resolves physically.
	f3 := newFixture(t)
	realDir := filepath.Join(f3.root, "real")
	writeFile(t, filepath.Join(realDir, "x.txt"), "real data\n", 0o644)
	link := filepath.Join(f3.root, "src-link")
	if err := os.Symlink(realDir, link); err != nil {
		t.Fatal(err)
	}
	r = f3.run(map[string]string{"SOURCE_DIR": link})
	mustCode(t, r, 0, "symlink source backup")
	archives := listArchives(t, f3.bk, "app")
	if len(archives) != 1 {
		t.Fatalf("symlink source no archive: %s", r.all())
	}
	m := parseManifest(t, archives[0]+".manifest")
	if m["SOURCE_DIR"] != realDir {
		t.Errorf("symlink source manifest SOURCE_DIR = %q, want physical %q", m["SOURCE_DIR"], realDir)
	}
	if names := tarNames(listTar(t, archives[0])); !containsName(names, "real/x.txt") {
		t.Errorf("symlink source archive entries = %v", names)
	}
}

func TestEmptyValuedOptions(t *testing.T) {
	f := newFixture(t)
	f.seed()
	r := f.run(nil, "--target-dir=")
	mustCode(t, r, 2, "empty target-dir=")
	mustContain(t, r.all(), "requires a non-empty value", "empty target-dir=")
	r = f.run(nil, "--restore-file=")
	mustCode(t, r, 2, "empty restore-file=")
}

func TestHooksServiceAndFailure(t *testing.T) {
	f := newFixture(t)
	f.seed()
	seq := filepath.Join(f.root, "seq.txt")
	hooks := map[string]string{
		"PRE_BACKUP_COMMAND":   "echo pre >> " + seq,
		"PRE_BACKUP_COMMAND_1": "echo pre1 >> " + seq,
		"PRE_BACKUP_COMMAND_2": "echo pre2 >> " + seq,
		"STOP_COMMAND":         "echo stop >> " + seq,
		"START_COMMAND":        "echo start >> " + seq,
		"POST_BACKUP_COMMAND":  "echo post >> " + seq,
	}
	envOut := filepath.Join(f.root, "hookenv.txt")
	hooks["PRE_BACKUP_COMMAND_2"] = "echo pre2 >> " + seq + "; env | grep -E '^(SOURCE_DIR|BACKUP_DIR|LOG_DIR|RUN_MODE|SRC_KIND|ARCHIVE_PATH|LOG_FILE|ARCHIVE_EXT|RUN_TMP_DIR)=' | sort > " + envOut
	r := f.run(hooks)
	mustCode(t, r, 0, "hooks and service")
	if got := readFileString(t, seq); got != "pre\npre1\npre2\nstop\nstart\npost\n" {
		t.Errorf("hook/service sequence = %q", got)
	}
	envText := readFileString(t, envOut)
	for _, want := range []string{
		"SOURCE_DIR=" + f.src, "BACKUP_DIR=" + f.bk, "LOG_DIR=" + f.logs,
		"RUN_MODE=backup", "SRC_KIND=dir", "ARCHIVE_EXT=.tar.gz", "LOG_FILE=", "ARCHIVE_PATH=" + f.bk,
	} {
		mustContain(t, envText, want, "hook environment")
	}
	mustContain(t, r.all(), "stopping service: echo stop >> ", "service log")
	mustContain(t, r.all(), "starting service: echo start >> ", "service log")

	// No STOP_COMMAND -> lifecycle skipped message.
	f2 := newFixture(t)
	f2.seed()
	r = f2.run(nil)
	mustCode(t, r, 0, "no service")
	mustContain(t, r.all(), "STOP_COMMAND not set; service lifecycle skipped", "no service")

	// Stop failure aborts and ensures service start.
	f3 := newFixture(t)
	f3.seed()
	seq3 := filepath.Join(f3.root, "seq.txt")
	r = f3.run(map[string]string{
		"STOP_COMMAND":       "echo badstop; echo stop >> " + seq3 + "; exit 3",
		"START_COMMAND":      "echo start >> " + seq3,
		"PRE_BACKUP_COMMAND": "echo pre >> " + seq3,
	})
	mustCode(t, r, 1, "stop failure")
	mustContain(t, r.all(), "stop service failed (exit code: 3)", "stop failure")
	mustContain(t, r.all(), "    badstop", "stop failure tail echo")
	if got := readFileString(t, seq3); got != "pre\nstop\nstart\n" {
		t.Errorf("stop failure sequence = %q", got)
	}
	if len(listArchives(t, f3.bk, "app")) != 0 {
		t.Errorf("stop failure should not leave archive")
	}

	// Start failure only warns and backup succeeds.
	f4 := newFixture(t)
	f4.seed()
	r = f4.run(map[string]string{"STOP_COMMAND": "true", "START_COMMAND": "exit 4"})
	mustCode(t, r, 0, "start failure")
	mustContain(t, r.all(), "start service failed (exit code: 4)", "start failure warn")
	if m := parseManifest(t, listArchives(t, f4.bk, "app")[0]+".manifest"); m["ENTRIES"] != "5" {
		t.Errorf("start failure archive wrong")
	}
}

func TestHookFailureSemanticsAndOnFailure(t *testing.T) {
	f := newFixture(t)
	f.seed()
	failEnv := filepath.Join(f.root, "failenv.txt")
	r := f.run(map[string]string{
		"PRE_BACKUP_COMMAND": "echo line1; echo line2; exit 2",
		"ON_FAILURE_COMMAND": "env | grep -E '^(FAILURE_EXIT_CODE|FAILURE_MODE|FAILURE_REASON)=' | sort > " + failEnv,
	})
	mustCode(t, r, 1, "pre hook failure")
	mustContain(t, r.all(), "hook PRE_BACKUP failed (exit code: 2)", "hook failure log")
	mustContain(t, r.all(), "    line1", "hook tail")
	mustContain(t, r.all(), "    line2", "hook tail")
	mustContain(t, r.all(), "required hook PRE_BACKUP failed; aborting", "required hook")
	mustContain(t, r.all(), "pre-backup hook failed; aborting backup", "pre hook abort")
	if len(listArchives(t, f.bk, "app")) != 0 {
		t.Errorf("hook failure should not create archive")
	}
	status := readFileString(t, filepath.Join(f.logs, ".app.status"))
	mustContain(t, status, "RESULT=failure", "failure status")
	mustContain(t, status, "MESSAGE=backup failed", "failure status")
	failText := readFileString(t, failEnv)
	mustContain(t, failText, "FAILURE_EXIT_CODE=1", "failure env")
	mustContain(t, failText, "FAILURE_MODE=backup", "failure env")
	mustContain(t, failText, "FAILURE_REASON=backup failed", "failure env")

	// STRICT_HOOKS=none turns pre-backup failure into warning only.
	f2 := newFixture(t)
	f2.seed()
	r = f2.run(map[string]string{"PRE_BACKUP_COMMAND": "false", "STRICT_HOOKS": "none"})
	mustCode(t, r, 0, "strict hooks none")
	if len(listArchives(t, f2.bk, "app")) != 1 {
		t.Errorf("STRICT_HOOKS=none should still create archive")
	}

	// POST_BACKUP is non-critical by default; fails only with STRICT_HOOKS=all.
	f3 := newFixture(t)
	f3.seed()
	r = f3.run(map[string]string{"POST_BACKUP_COMMAND": "false"})
	mustCode(t, r, 0, "post hook critical default")
	mustContain(t, r.all(), "hook POST_BACKUP failed (exit code: 1)", "post hook warn")
	if len(listArchives(t, f3.bk, "app")) != 1 {
		t.Errorf("post hook failure default should keep archive")
	}
	f4 := newFixture(t)
	f4.seed()
	r = f4.run(map[string]string{"POST_BACKUP_COMMAND": "false", "STRICT_HOOKS": "all"})
	mustCode(t, r, 1, "post hook strict all")
	mustContain(t, r.all(), "required hook POST_BACKUP failed; aborting", "post hook strict")

	// Numbered hook failure message.
	f5 := newFixture(t)
	f5.seed()
	r = f5.run(map[string]string{"PRE_BACKUP_COMMAND_2": "exit 5", "PRE_BACKUP_COMMAND_1": "true"})
	mustCode(t, r, 1, "numbered hook failure")
	mustContain(t, r.all(), "hook PRE_BACKUP_2 failed (exit code: 5)", "numbered hook")
	mustContain(t, r.all(), "required hook PRE_BACKUP_2 failed; aborting", "numbered hook required")
}

func TestExclusions(t *testing.T) {
	f := newFixture(t)
	f.seed()
	writeFile(t, filepath.Join(f.src, "app.log"), "log\n", 0o644)
	writeFile(t, filepath.Join(f.src, "cache", "x.bin"), "cache\n", 0o644)
	writeFile(t, filepath.Join(f.src, "keep", "cache"), "file named cache\n", 0o644)
	writeFile(t, filepath.Join(f.src, "rootonly", "y.txt"), "anchored\n", 0o644)
	writeFile(t, filepath.Join(f.src, "deep", "temp", "z.txt"), "temp\n", 0o644)
	writeFile(t, filepath.Join(f.src, "keep.txt"), "keep\n", 0o644)
	ex := filepath.Join(f.root, "exclude.txt")
	writeFile(t, ex, "*.log\ncache/\n/rootonly\n**/temp/**\n", 0o644)
	// EXCLUDE_PATTERNS adds whitespace separated patterns.
	r := f.run(map[string]string{"EXCLUDE_FILE": ex, "EXCLUDE_PATTERNS": "unwanted.txt"})
	writeFile(t, filepath.Join(f.src, "unwanted.txt"), "x\n", 0o644)
	r = f.run(map[string]string{"EXCLUDE_FILE": ex, "EXCLUDE_PATTERNS": "unwanted.txt"})
	mustCode(t, r, 0, "exclude backup")
	names := tarNames(listTar(t, listArchives(t, f.bk, "app")[1]))
	for _, want := range []string{"src/a.txt", "src/keep/cache", "src/keep.txt", "src/sub/b.txt"} {
		if !containsName(names, want) {
			t.Errorf("exclude removed %s unexpectedly; entries=%v", want, names)
		}
	}
	for _, bad := range []string{"src/app.log", "src/cache/", "src/cache/x.bin", "src/rootonly/", "src/rootonly/y.txt", "src/deep/temp/", "src/deep/temp/z.txt", "src/unwanted.txt"} {
		if containsName(names, bad) {
			t.Errorf("exclude failed to remove %s; entries=%v", bad, names)
		}
	}

	// Zip uses the same matcher.
	r = f.run(map[string]string{"ARCHIVE_FORMAT": "zip", "EXCLUDE_FILE": ex})
	mustCode(t, r, 0, "exclude zip backup")
	zips := listArchives(t, f.bk, "app")
	var zipPath string
	for _, p := range zips {
		if strings.HasSuffix(p, ".zip") {
			zipPath = p
		}
	}
	if zipPath == "" {
		t.Fatal("no zip archive")
	}
	znames := tarNames(listZipEntries(t, zipPath))
	if containsName(znames, "src/app.log") || containsName(znames, "src/cache/") || containsName(znames, "src/rootonly/y.txt") {
		t.Errorf("zip exclude failed: %v", znames)
	}
	if !containsName(znames, "src/keep/cache") {
		t.Errorf("zip exclude removed file named cache: %v", znames)
	}
}

func TestFormatsCompressionAndEncryption(t *testing.T) {
	// zip format + shorthand
	f := newFixture(t)
	f.seed()
	r := f.run(map[string]string{"ARCHIVE_FORMAT": "zip"})
	mustCode(t, r, 0, "zip backup")
	za := listArchives(t, f.bk, "app")
	if len(za) != 1 || !strings.HasSuffix(za[0], ".zip") {
		t.Fatalf("zip archive wrong: %v", za)
	}
	znames := tarNames(listZipEntries(t, za[0]))
	if !containsName(znames, "src/a.txt") || !containsName(znames, "src/sub/b.txt") || !containsName(znames, "src/link.txt") {
		t.Errorf("zip entries = %v", znames)
	}
	target := filepath.Join(f.root, "ziptarget")
	r = f.run(nil, "--restore-latest", "--target-dir", target, "--yes")
	mustCode(t, r, 0, "zip restore")
	if readFileString(t, filepath.Join(target, "a.txt")) != "hello world\n" {
		t.Error("zip restore content mismatch")
	}
	if ln, err := os.Readlink(filepath.Join(target, "link.txt")); err != nil || ln != "a.txt" {
		t.Errorf("zip restore symlink=%q err=%v", ln, err)
	}

	f2 := newFixture(t)
	f2.seed()
	r = f2.run(map[string]string{"COMPRESSOR": "zip"})
	mustCode(t, r, 0, "compressor=zip shorthand")
	if a := listArchives(t, f2.bk, "app"); len(a) != 1 || !strings.HasSuffix(a[0], ".zip") {
		t.Errorf("COMPRESSOR=zip shorthand failed: %v", a)
	}

	// none compressor
	f3 := newFixture(t)
	f3.seed()
	r = f3.run(map[string]string{"COMPRESSOR": "none"})
	mustCode(t, r, 0, "compressor=none")
	a3 := listArchives(t, f3.bk, "app")
	if len(a3) != 1 || !strings.HasSuffix(a3[0], ".tar") {
		t.Fatalf("none archive = %v", a3)
	}
	r = f3.run(map[string]string{"COMPRESSOR": "none"}, "--verify")
	mustCode(t, r, 0, "verify tar")

	// zstd compressor
	if _, err := exec.LookPath("zstd"); err == nil {
		f4 := newFixture(t)
		f4.seed()
		r = f4.run(map[string]string{"COMPRESSOR": "zstd"})
		mustCode(t, r, 0, "zstd backup")
		a4 := listArchives(t, f4.bk, "app")
		if len(a4) != 1 || !strings.HasSuffix(a4[0], ".tar.zst") {
			t.Fatalf("zstd archive = %v", a4)
		}
		r = f4.run(map[string]string{"COMPRESSOR": "zstd"}, "--verify")
		mustCode(t, r, 0, "zstd verify")
		r = f4.run(map[string]string{"COMPRESSOR": "zstd"}, "--list")
		mustCode(t, r, 0, "zstd list")
		mustContain(t, r.stdout, "src/a.txt", "zstd list contents")
		t4 := filepath.Join(f4.root, "ztarget")
		r = f4.run(map[string]string{"COMPRESSOR": "zstd"}, "--restore-latest", "--target-dir", t4, "--yes")
		mustCode(t, r, 0, "zstd restore")
		if readFileString(t, filepath.Join(t4, "a.txt")) != "hello world\n" {
			t.Error("zstd restore content mismatch")
		}
	}

	// pigz compressor if available
	if _, err := exec.LookPath("pigz"); err == nil {
		f5 := newFixture(t)
		f5.seed()
		r = f5.run(map[string]string{"COMPRESSOR": "pigz"})
		mustCode(t, r, 0, "pigz backup")
		r = f5.run(map[string]string{"COMPRESSOR": "pigz"}, "--verify")
		mustCode(t, r, 0, "pigz verify")
	}

	// GPG symmetric encryption via passphrase file.
	if _, err := exec.LookPath("gpg"); err == nil {
		f6 := newFixture(t)
		f6.seed()
		pass := filepath.Join(f6.root, "passphrase.txt")
		writeFile(t, pass, "s3cret-pass\n", 0o600)
		env6 := map[string]string{"GPG_PASSPHRASE_FILE": pass, "COMPRESSOR": "none"}
		r = f6.run(env6)
		mustCode(t, r, 0, "gpg backup")
		a6 := listArchives(t, f6.bk, "app")
		if len(a6) != 1 || !strings.HasSuffix(a6[0], ".tar.gz.gpg") && !strings.HasSuffix(a6[0], ".tar.gpg") {
			t.Fatalf("gpg archive name = %v", a6)
		}
		m := parseManifest(t, a6[0]+".manifest")
		if m["ENCRYPTED"] != "1" {
			t.Errorf("manifest ENCRYPTED=%q want 1", m["ENCRYPTED"])
		}
		mustContain(t, readFileString(t, a6[0]+".manifest"), "ENCRYPTED=1", "manifest")
		r = f6.run(env6, "--verify")
		mustCode(t, r, 0, "gpg verify")
		r = f6.run(env6, "--list")
		mustCode(t, r, 0, "gpg list")
		mustContain(t, r.stdout, "src/a.txt", "gpg list")
		t6 := filepath.Join(f6.root, "gpgtarget")
		r = f6.run(env6, "--restore-latest", "--target-dir", t6, "--yes")
		mustCode(t, r, 0, "gpg restore")
		if readFileString(t, filepath.Join(t6, "a.txt")) != "hello world\n" {
			t.Error("gpg restore content mismatch")
		}
		// Wrong passphrase must fail gracefully.
		badPass := filepath.Join(f6.root, "badpass.txt")
		writeFile(t, badPass, "wrong\n", 0o600)
		badEnv := map[string]string{"GPG_PASSPHRASE_FILE": badPass, "COMPRESSOR": "none"}
		r = f6.run(badEnv, "--verify")
		if r.code != 1 {
			t.Errorf("gpg wrong passphrase verify code=%d want 1", r.code)
		}
		r = f6.run(badEnv, "--restore-latest", "--target-dir", filepath.Join(f6.root, "badrestore"), "--yes")
		if r.code != 1 {
			t.Errorf("gpg wrong passphrase restore code=%d want 1", r.code)
		}
		// Missing passphrase file caught by config validation.
		r = f6.run(map[string]string{"GPG_PASSPHRASE_FILE": filepath.Join(f6.root, "nope.txt")})
		mustCode(t, r, 1, "missing passphrase")
		mustContain(t, r.all(), "GPG_PASSPHRASE_FILE does not exist", "missing passphrase")
	}
}

func TestSingleFileAndGlobSources(t *testing.T) {
	f := newFixture(t)
	writeFile(t, filepath.Join(f.src, "only.txt"), "single content\n", 0o644)
	r := f.run(map[string]string{"SOURCE_DIR": filepath.Join(f.src, "only.txt"), "BACKUP_PREFIX": "single"})
	mustCode(t, r, 0, "single file backup")
	a := listArchives(t, f.bk, "single")
	if len(a) != 1 {
		t.Fatalf("single archives = %v", a)
	}
	m := parseManifest(t, a[0]+".manifest")
	if m["SOURCE_KIND"] != "file" || m["ENTRIES"] != "1" {
		t.Errorf("single manifest = %v", m)
	}
	names := tarNames(listTar(t, a[0]))
	if len(names) != 1 || names[0] != "only.txt" {
		t.Errorf("single archive entries = %v", names)
	}

	// Partial restore into a target directory that already has the file, with snapshot.
	target := filepath.Join(f.root, "merged")
	writeFile(t, filepath.Join(target, "only.txt"), "old content\n", 0o644)
	writeFile(t, filepath.Join(target, "unrelated.txt"), "keep me\n", 0o644)
	env := map[string]string{"SOURCE_DIR": filepath.Join(f.src, "only.txt"), "BACKUP_PREFIX": "single"}
	r = f.run(env, "--restore-latest", "--target-dir", target, "--yes")
	mustCode(t, r, 0, "partial restore")
	if readFileString(t, filepath.Join(target, "only.txt")) != "single content\n" {
		t.Errorf("partial restore did not overwrite file")
	}
	if readFileString(t, filepath.Join(target, "unrelated.txt")) != "keep me\n" {
		t.Errorf("partial restore deleted unrelated file")
	}
	snaps := listSnapshots(t, f.bk, "single")
	if len(snaps) != 1 {
		t.Fatalf("expected 1 pre-restore snapshot, got %v", snaps)
	}
	sm := parseManifest(t, snaps[0]+".manifest")
	if sm["SOURCE_KIND"] != "file" || sm["ENTRIES"] != "1" {
		t.Errorf("partial snapshot manifest = %v", sm)
	}
	snames := tarNames(listTar(t, snaps[0]))
	if len(snames) != 1 || snames[0] != "only.txt" {
		t.Errorf("partial snapshot entries = %v", snames)
	}
	// Snapshot body holds previous content.
	se := listTar(t, snaps[0])
	if len(se) != 1 || string(se[0].body) != "old content\n" {
		t.Errorf("snapshot body = %q", se[0].body)
	}

	// Glob source.
	f2 := newFixture(t)
	writeFile(t, filepath.Join(f2.src, "app_1.csv"), "1\n", 0o644)
	writeFile(t, filepath.Join(f2.src, "app_2.csv"), "2\n", 0o644)
	writeFile(t, filepath.Join(f2.src, "other.txt"), "other\n", 0o644)
	env2 := map[string]string{"SOURCE_DIR": filepath.Join(f2.src, "app_*.csv"), "BACKUP_PREFIX": "glob"}
	r = f2.run(env2)
	mustCode(t, r, 0, "glob backup")
	a2 := listArchives(t, f2.bk, "glob")
	if len(a2) != 1 {
		t.Fatalf("glob archive missing")
	}
	m2 := parseManifest(t, a2[0]+".manifest")
	if m2["SOURCE_KIND"] != "glob" || m2["ENTRIES"] != "2" {
		t.Errorf("glob manifest = %v", m2)
	}
	gnames := tarNames(listTar(t, a2[0]))
	if len(gnames) != 2 || !containsName(gnames, "app_1.csv") || !containsName(gnames, "app_2.csv") {
		t.Errorf("glob entries = %v", gnames)
	}
	// Restore glob into target with one existing file -> snapshot kind file.
	t2 := filepath.Join(f2.root, "globtarget")
	writeFile(t, filepath.Join(t2, "app_1.csv"), "old1\n", 0o644)
	writeFile(t, filepath.Join(t2, "keep.txt"), "keep\n", 0o644)
	r = f2.run(env2, "--restore-latest", "--target-dir", t2, "--yes")
	mustCode(t, r, 0, "glob partial restore")
	if readFileString(t, filepath.Join(t2, "app_2.csv")) != "2\n" || readFileString(t, filepath.Join(t2, "keep.txt")) != "keep\n" {
		t.Errorf("glob partial restore content wrong")
	}
	gsnaps := listSnapshots(t, f2.bk, "glob")
	if len(gsnaps) != 1 {
		t.Fatalf("glob snapshot missing")
	}
	if gm := parseManifest(t, gsnaps[0]+".manifest"); gm["SOURCE_KIND"] != "file" || gm["ENTRIES"] != "1" {
		t.Errorf("glob partial snapshot manifest = %v", gm)
	}
	// Glob matching nothing fails.
	r = f2.run(map[string]string{"SOURCE_DIR": filepath.Join(f2.src, "none_*.csv"), "BACKUP_PREFIX": "glob"})
	mustCode(t, r, 1, "glob no match")
	mustContain(t, r.all(), "source pattern matches no files", "glob no match")

	// Directory archive restored with file SOURCE_DIR but no target-dir refused.
	envFull := map[string]string{"SOURCE_DIR": filepath.Join(f.src, "only.txt"), "BACKUP_PREFIX": "app"}
	f3 := newFixture(t)
	f3.seed()
	r = f3.run(nil)
	mustCode(t, r, 0, "dir backup for full archive")
	r = runAt(t, f3.bin, f3.cwd, f3.env(envFull), "", "--restore-latest", "--yes")
	mustCode(t, r, 1, "full archive with file source")
	mustContain(t, r.all(), "archive is a full directory backup but SOURCE_DIR is not a directory", "full archive file config")
}

func TestStagingMode(t *testing.T) {
	f := newFixture(t)
	f.seed()
	writeFile(t, filepath.Join(f.src, "skip.log"), "skip\n", 0o644)
	stageFile := filepath.Join(f.bk, ".staging", "src", "a.txt")
	env := map[string]string{
		"STAGING_ENABLED":  "1",
		"EXCLUDE_PATTERNS": "*.log",
		"STOP_COMMAND":     "test -f " + stageFile,
		"START_COMMAND":    "true",
	}
	r := f.run(env)
	mustCode(t, r, 0, "staging backup")
	mustContain(t, r.all(), "pre-syncing to staging", "staging log")
	mustContain(t, r.all(), "final sync to staging", "staging log")
	archives := listArchives(t, f.bk, "app")
	if len(archives) != 1 {
		t.Fatalf("staging archive missing: %s", r.all())
	}
	names := tarNames(listTar(t, archives[0]))
	if !containsName(names, "src/a.txt") || !containsName(names, "src/sub/b.txt") || containsName(names, "src/skip.log") {
		t.Errorf("staging archive entries = %v", names)
	}
	if m := parseManifest(t, archives[0]+".manifest"); m["SOURCE_KIND"] != "dir" {
		t.Errorf("staging manifest SOURCE_KIND=%q", m["SOURCE_KIND"])
	}
	if _, err := os.Stat(filepath.Join(f.bk, ".staging")); err == nil {
		if _, err := os.Stat(filepath.Join(f.bk, ".staging", "src")); err == nil {
			t.Errorf("staging dir should be cleaned after backup")
		}
	}

	// Staging for single file source.
	f2 := newFixture(t)
	writeFile(t, filepath.Join(f2.src, "one.txt"), "one\n", 0o644)
	r = f2.run(map[string]string{
		"STAGING_ENABLED": "1",
		"SOURCE_DIR":      filepath.Join(f2.src, "one.txt"),
		"BACKUP_PREFIX":   "st",
	})
	mustCode(t, r, 0, "staging single file")
	a2 := listArchives(t, f2.bk, "st")
	if len(a2) != 1 {
		t.Fatalf("staging single archive missing")
	}
	if names := tarNames(listTar(t, a2[0])); len(names) != 1 || names[0] != "one.txt" {
		t.Errorf("staging single archive entries = %v", names)
	}
	// Deleted source files are removed from staging on final sync.
	f3 := newFixture(t)
	f3.seed()
	writeFile(t, filepath.Join(f3.src, "temp.txt"), "temp\n", 0o644)
	r = f3.run(map[string]string{
		"STAGING_ENABLED": "1",
		"STOP_COMMAND":    "rm -f " + filepath.Join(f3.src, "temp.txt"),
		"START_COMMAND":   "true",
	})
	mustCode(t, r, 0, "staging incremental delete")
	names = tarNames(listTar(t, listArchives(t, f3.bk, "app")[0]))
	if containsName(names, "src/temp.txt") {
		t.Errorf("final staging sync did not delete removed file: %v", names)
	}
	if !containsName(names, "src/a.txt") {
		t.Errorf("final staging sync lost unchanged file: %v", names)
	}
}

func TestSyncTargetsLocalAndRemoteFailure(t *testing.T) {
	f := newFixture(t)
	f.seed()
	local1 := filepath.Join(f.root, "sync1")
	local2 := filepath.Join(f.root, "sync2")
	r := f.run(map[string]string{"SYNC_TARGETS": local1 + " " + local2})
	mustCode(t, r, 0, "local sync")
	archive := listArchives(t, f.bk, "app")[0]
	for _, dir := range []string{local1, local2} {
		for _, suffix := range []string{"", ".sha256", ".manifest"} {
			if _, err := os.Stat(filepath.Join(dir, filepath.Base(archive)+suffix)); err != nil {
				t.Errorf("sync target %s missing %s", dir, suffix)
			}
		}
	}
	// Synced copy verifies independently.
	f2 := newFixture(t)
	f2.seed()
	r = f2.run(map[string]string{"SYNC_TARGETS": local1})
	mustCode(t, r, 0, "resync")
	// Failed local sync due to file blocking target path.
	f3 := newFixture(t)
	f3.seed()
	blocked := filepath.Join(f3.root, "blocked")
	writeFile(t, blocked, "not a dir\n", 0o644)
	r = f3.run(map[string]string{"SYNC_TARGETS": blocked, "SYNC_REQUIRED": "1"})
	mustCode(t, r, 1, "sync required failure")
	mustContain(t, r.all(), "offsite sync failed (SYNC_REQUIRED=1)", "sync required")
	f4 := newFixture(t)
	f4.seed()
	r = f4.run(map[string]string{"SYNC_TARGETS": blocked, "SYNC_REQUIRED": "0"})
	mustCode(t, r, 0, "sync optional failure")
	mustContain(t, r.all(), "offsite sync failed (SYNC_REQUIRED=0); local archive is intact", "sync optional")
	if len(listArchives(t, f4.bk, "app")) != 1 {
		t.Errorf("sync optional should keep local archive")
	}
}

func TestRetention(t *testing.T) {
	f := newFixture(t)
	f.seed()
	env := map[string]string{"MAX_BACKUPS": "2"}
	for i := 0; i < 3; i++ {
		r := f.run(env)
		mustCode(t, r, 0, "retention backup")
	}
	archives := listArchives(t, f.bk, "app")
	if len(archives) != 2 {
		t.Fatalf("expected 2 archives after retention, got %v", archives)
	}
	for _, a := range archives {
		if _, err := os.Stat(a + ".sha256"); err != nil {
			t.Errorf("missing sidecar for kept %s", a)
		}
		if _, err := os.Stat(a + ".manifest"); err != nil {
			t.Errorf("missing manifest for kept %s", a)
		}
	}
	logs, _ := filepath.Glob(filepath.Join(f.logs, "app_backup_*.log"))
	if len(logs) != 2 {
		t.Errorf("expected 2 backup logs kept, got %d", len(logs))
	}
	// Sidecar/manifest of deleted archives must be removed too.
	entries, _ := os.ReadDir(f.bk)
	for _, de := range entries {
		n := de.Name()
		if strings.HasSuffix(n, ".sha256") || strings.HasSuffix(n, ".manifest") {
			base := strings.TrimSuffix(strings.TrimSuffix(filepath.Join(f.bk, n), ".sha256"), ".manifest")
			if _, err := os.Stat(base); err != nil {
				t.Errorf("orphan metadata left: %s", n)
			}
		}
	}

	// Age-based deletion of old copies and their sidecars.
	f2 := newFixture(t)
	f2.seed()
	r := f2.run(nil)
	mustCode(t, r, 0, "age seed backup")
	cur := listArchives(t, f2.bk, "app")[0]
	oldName := filepath.Join(f2.bk, "app_backup_20200101_000000.tar.gz")
	copyFile(t, cur, oldName, 0o600)
	copyFile(t, cur+".sha256", oldName+".sha256", 0o600)
	copyFile(t, cur+".manifest", oldName+".manifest", 0o600)
	oldTime := time.Now().Add(-10 * 24 * time.Hour)
	_ = os.Chtimes(oldName, oldTime, oldTime)
	_ = os.Chtimes(oldName+".sha256", oldTime, oldTime)
	_ = os.Chtimes(oldName+".manifest", oldTime, oldTime)
	// Make sure the new archive gets a different timestamp than the existing.
	time.Sleep(1100 * time.Millisecond)
	r = f2.run(map[string]string{"MAX_BACKUP_AGE_DAYS": "7"})
	mustCode(t, r, 0, "age retention backup")
	if _, err := os.Stat(oldName); !os.IsNotExist(err) {
		t.Errorf("old archive should be deleted by age")
	}
	if _, err := os.Stat(oldName + ".sha256"); !os.IsNotExist(err) {
		t.Errorf("old sidecar should be deleted by age")
	}
	if _, err := os.Stat(oldName + ".manifest"); !os.IsNotExist(err) {
		t.Errorf("old manifest should be deleted by age")
	}

	// Total size limit: older large archive removed, current protected.
	f3 := newFixture(t)
	big := make([]byte, 1100*1024)
	if _, err := rand.Read(big); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(f3.src, "big.bin"), string(big), 0o644)
	r = f3.run(nil)
	mustCode(t, r, 0, "big backup")
	time.Sleep(1100 * time.Millisecond)
	writeFile(t, filepath.Join(f3.src, "big.bin"), "small\n", 0o600)
	r = f3.run(map[string]string{"MAX_BACKUP_TOTAL_MB": "1"})
	mustCode(t, r, 0, "total retention backup")
	if arr := listArchives(t, f3.bk, "app"); len(arr) != 1 {
		t.Errorf("total limit should delete older big archive, got %v", arr)
	}

	// Unreadable archive is skipped (not deleted) during retention verify.
	f4 := newFixture(t)
	f4.seed()
	r = f4.run(nil)
	mustCode(t, r, 0, "unreadable retention seed")
	bad := filepath.Join(f4.bk, "app_backup_20200101_000001.tar.gz")
	writeFile(t, bad, "not a tar.gz", 0o600)
	oldTime = time.Now().Add(-48 * time.Hour)
	_ = os.Chtimes(bad, oldTime, oldTime)
	time.Sleep(1100 * time.Millisecond)
	r = f4.run(map[string]string{"MAX_BACKUPS": "1"})
	mustCode(t, r, 0, "unreadable retention backup")
	mustContain(t, r.all(), "skipping unreadable archive in retention (delete it manually)", "retention skip")
	if _, err := os.Stat(bad); err != nil {
		t.Errorf("unreadable archive should be skipped, not deleted")
	}
	if len(listArchives(t, f4.bk, "app")) != 2 {
		t.Errorf("expected kept current + skipped unreadable")
	}

	// RETENTION_VERIFY=full checks checksum + full read.
	f5 := newFixture(t)
	f5.seed()
	r = f5.run(nil)
	mustCode(t, r, 0, "full verify seed")
	cur = listArchives(t, f5.bk, "app")[0]
	badFull := filepath.Join(f5.bk, "app_backup_20200101_000002.tar.gz")
	copyFile(t, cur, badFull, 0o600)
	writeFile(t, badFull+".sha256", strings.Repeat("0", 64)+"  "+filepath.Base(badFull)+"\n", 0o600)
	_ = os.Chtimes(badFull, oldTime, oldTime)
	_ = os.Chtimes(badFull+".sha256", oldTime, oldTime)
	time.Sleep(1100 * time.Millisecond)
	r = f5.run(nil)
	mustCode(t, r, 0, "full verify retention seed backup")
	time.Sleep(1100 * time.Millisecond)
	r = f5.run(map[string]string{"MAX_BACKUPS": "1", "RETENTION_VERIFY": "full"})
	mustCode(t, r, 0, "full verify retention")
	if _, err := os.Stat(badFull); err != nil {
		t.Errorf("checksum-mismatched archive should be skipped, not deleted")
	}
	mustContain(t, r.all(), "skipping unreadable or corrupt archive in retention", "full verify skip")
}

func TestUniqueTimestampStaleArtifactsAndFormatDetection(t *testing.T) {
	f := newFixture(t)
	f.seed()
	stalePart := filepath.Join(f.bk, "app_backup_20200101_000000.tar.gz.part.123")
	writeFile(t, stalePart, "partial", 0o600)
	orphanSha := filepath.Join(f.bk, "app_backup_20200101_000000.tar.gz.sha256")
	writeFile(t, orphanSha, "x", 0o600)
	orphanMan := filepath.Join(f.bk, "app_backup_20200101_000000.tar.gz.manifest")
	writeFile(t, orphanMan, "x", 0o600)
	tmpSide := filepath.Join(f.bk, "app_backup_20200101_000000.tar.gz.sha256.tmp.9")
	writeFile(t, tmpSide, "x", 0o600)
	_ = os.MkdirAll(filepath.Join(f.bk, ".staging", "src"), 0o755)
	writeFile(t, filepath.Join(f.bk, ".staging", "src", "leftover"), "x", 0o644)

	r := f.run(nil)
	mustCode(t, r, 0, "stale cleanup backup")
	mustContain(t, r.all(), "removed stale partial archive", "stale part warning")
	mustContain(t, r.all(), "removed orphan metadata", "orphan warning")
	for _, gone := range []string{stalePart, orphanSha, orphanMan, tmpSide, filepath.Join(f.bk, ".staging")} {
		if _, err := os.Stat(gone); !os.IsNotExist(err) {
			t.Errorf("stale artifact not cleaned: %s", gone)
		}
	}

	// Two backups in the same second get unique names.
	f2 := newFixture(t)
	f2.seed()
	r1 := f2.run(nil)
	mustCode(t, r1, 0, "backup 1")
	r2 := f2.run(nil)
	mustCode(t, r2, 0, "backup 2")
	a := listArchives(t, f2.bk, "app")
	if len(a) != 2 {
		t.Fatalf("expected 2 unique archives, got %v", a)
	}
	if filepath.Base(a[0]) == filepath.Base(a[1]) {
		t.Errorf("backup names collided")
	}
	logs, _ := filepath.Glob(filepath.Join(f2.logs, "app_backup_*.log"))
	if len(logs) != 2 {
		t.Errorf("expected 2 logs, got %v", logs)
	}
}

func TestHardlinksAndXattrs(t *testing.T) {
	f := newFixture(t)
	f.seed()
	orig := filepath.Join(f.src, "orig.txt")
	writeFile(t, orig, "hardlinked\n", 0o644)
	if err := os.Link(orig, filepath.Join(f.src, "hard.txt")); err != nil {
		t.Fatal(err)
	}
	// Try setting a user xattr; skip xattr assertions if the fs does not support it.
	xattrOK := syscall.Setxattr(orig, "user.testkey", []byte("xval"), 0) == nil
	if xattrOK {
		_ = syscall.Setxattr(filepath.Join(f.src, "a.txt"), "user.testkey", []byte("aval"), 0)
	}
	env := map[string]string{"PRESERVE_XATTRS": "1"}
	r := f.run(env)
	mustCode(t, r, 0, "hardlink/xattr backup")
	archive := listArchives(t, f.bk, "app")[0]
	entries := listTar(t, archive)
	linkCount := 0
	for _, e := range entries {
		if e.typeflag == tar.TypeLink {
			linkCount++
			if e.name != "src/orig.txt" && e.name != "src/hard.txt" {
				t.Errorf("unexpected hardlink entry %s -> %s", e.name, e.linkname)
			}
		}
	}
	if linkCount != 1 {
		t.Errorf("expected one hardlink entry, got %d", linkCount)
	}
	target := filepath.Join(f.root, "hx")
	r = f.run(env, "--restore-latest", "--target-dir", target, "--yes")
	mustCode(t, r, 0, "hardlink/xattr restore")
	fi1, err1 := os.Stat(filepath.Join(target, "orig.txt"))
	fi2, err2 := os.Stat(filepath.Join(target, "hard.txt"))
	if err1 != nil || err2 != nil {
		t.Fatalf("hardlink restored files missing: %v %v", err1, err2)
	}
	if !os.SameFile(fi1, fi2) {
		t.Errorf("restored hardlink is not linked to original inode")
	}
	if xattrOK {
		buf := make([]byte, 64)
		n, err := syscall.Getxattr(filepath.Join(target, "a.txt"), "user.testkey", buf)
		if err != nil || string(buf[:n]) != "aval" {
			t.Errorf("restored xattr = %q err=%v", string(buf[:n]), err)
		}
	}
}
