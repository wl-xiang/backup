package e2e

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func sha256HexFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func TestVerifyModes(t *testing.T) {
	f := newFixture(t)
	f.seed()
	mustCode(t, f.run(nil), 0, "backup")
	archive := listArchives(t, f.bk, "app")[0]

	r := f.run(nil, "--verify")
	mustCode(t, r, 0, "verify ok")
	if !strings.Contains(r.stdout, "OK    "+archive) {
		t.Errorf("verify stdout = %q", r.stdout)
	}

	// Manifest mismatch.
	origManifest := readFileString(t, archive+".manifest")
	mf := strings.Replace(origManifest, "ENTRIES=5", "ENTRIES=999", 1)
	writeFile(t, archive+".manifest", mf, 0o600)
	r = f.run(nil, "--verify")
	mustCode(t, r, 1, "verify manifest mismatch")
	mustContain(t, r.stderr, "FAIL  "+archive+" (manifest mismatch)", "manifest mismatch")
	writeFile(t, archive+".manifest", origManifest, 0o600)

	// Checksum mismatch.
	origSha := readFileString(t, archive+".sha256")
	writeFile(t, archive+".sha256", strings.Repeat("0", 64)+"  "+filepath.Base(archive)+"\n", 0o600)
	r = f.run(nil, "--verify")
	mustCode(t, r, 1, "verify checksum mismatch")
	mustContain(t, r.stderr, "FAIL  "+archive+" (checksum mismatch)", "checksum mismatch")
	writeFile(t, archive+".sha256", origSha, 0o600)

	// Data error during full read: truncate archive but keep a matching checksum sidecar.
	origData, _ := os.ReadFile(archive)
	writeFile(t, archive, string(origData[:len(origData)/2]), 0o600)
	writeFile(t, archive+".sha256", sha256HexFile(t, archive)+"  "+filepath.Base(archive)+"\n", 0o600)
	r = f.run(nil, "--verify")
	if r.code != 1 {
		t.Fatalf("verify trunc verify code=%d want 1 (%s)", r.code, r.all())
	}
	mustContain(t, r.stderr, "FAIL  "+archive+" (data error during full read)", "full read failure")
	// restore-latest selects it because the checksum matches, then member
	// validation fails and refuses to restore.
	r = f.run(nil, "--restore-latest", "--target-dir", filepath.Join(f.root, "x"), "--yes")
	mustCode(t, r, 1, "corrupt archive restore")
	mustContain(t, r.all(), "cannot read archive members: "+archive, "corrupt archive member read")
	mustContain(t, r.all(), "archive failed member validation; refusing to restore: "+archive, "corrupt archive validation")

	// verify-all across multiple archives: newest OK, older corrupt.
	f2 := newFixture(t)
	f2.seed()
	mustCode(t, f2.run(nil), 0, "backup 1")
	time.Sleep(1100 * time.Millisecond)
	mustCode(t, f2.run(nil), 0, "backup 2")
	arr := listArchives(t, f2.bk, "app")
	if len(arr) != 2 {
		t.Fatalf("expected 2 archives, got %v", arr)
	}
	newest, older := arr[1], arr[0]
	writeFile(t, older, "corrupt", 0o600)
	_ = os.Remove(older + ".sha256")
	_ = os.Remove(older + ".manifest")
	r = f2.run(nil, "--verify-all")
	mustCode(t, r, 1, "verify-all with failure")
	mustContain(t, r.stdout, "OK    "+newest, "verify-all newest ok")
	mustContain(t, r.stderr, "FAIL  "+older+" (data error during full read)", "verify-all older fail")
	// Default verify only checks newest.
	r = f2.run(nil, "--verify")
	mustCode(t, r, 0, "verify newest only")

	// Missing backup dir and empty dir.
	f3 := newFixture(t)
	r = f3.run(nil, "--verify")
	mustCode(t, r, 1, "verify missing backup dir")
	mustContain(t, r.all(), "backup directory does not exist", "verify missing backup dir")
	_ = os.MkdirAll(f3.bk, 0o755)
	r = f3.run(nil, "--verify")
	mustCode(t, r, 1, "verify empty backup dir")
	mustContain(t, r.all(), "no backup archive found in "+f3.bk+" (prefix: app)", "verify empty")
}

func TestListMode(t *testing.T) {
	f := newFixture(t)
	f.seed()
	mustCode(t, f.run(nil), 0, "backup")
	r := f.run(nil, "--list")
	mustCode(t, r, 0, "list")
	mustContain(t, r.stdout, "--- manifest ---", "list")
	mustContain(t, r.stdout, "FORMAT=1", "list")
	mustContain(t, r.stdout, "--- contents ---", "list")
	mustContain(t, r.stdout, "src/a.txt", "list")
	mustContain(t, r.stdout, "src/link.txt -> a.txt", "list")
	f2 := newFixture(t)
	r = f2.run(nil, "--list")
	mustCode(t, r, 1, "list missing dir")
	mustContain(t, r.all(), "backup directory does not exist", "list missing")
}

func TestStatusMode(t *testing.T) {
	f := newFixture(t)
	f.seed()
	// Missing status file.
	r := f.run(nil, "--status")
	mustCode(t, r, 1, "status missing")
	mustContain(t, r.all(), "no status file found: "+filepath.Join(f.logs, ".app.status")+" (run a backup first)", "status missing")

	// Success status.
	mustCode(t, f.run(nil), 0, "backup")
	r = f.run(nil, "--status")
	mustCode(t, r, 0, "status success")
	mustContain(t, r.stdout, "RESULT=success", "status success")
	mustContain(t, r.stdout, "MODE=backup", "status success")
	// JSON status.
	r = f.run(nil, "--status", "--json")
	mustCode(t, r, 0, "status json")
	var js map[string]any
	decodeJSON(t, r.stdout, &js)
	if js["ok"] != true || js["result"] != "success" {
		t.Errorf("status json = %v", js)
	}
	if !strings.HasPrefix(js["archive"].(string), f.bk) {
		t.Errorf("status json archive = %v", js["archive"])
	}

	// Stale status via MAX_BACKUP_AGE_HOURS.
	r = f.run(map[string]string{"MAX_BACKUP_AGE_HOURS": "5"}, "--status", "--json")
	mustCode(t, r, 0, "fresh status json")
	// Rewrite epoch to 10 hours ago.
	sf := filepath.Join(f.logs, ".app.status")
	content := readFileString(t, sf)
	oldEpoch := time.Now().Add(-10 * time.Hour).Unix()
	lines := strings.Split(content, "\n")
	for i, l := range lines {
		if strings.HasPrefix(l, "TIMESTAMP_EPOCH=") {
			lines[i] = "TIMESTAMP_EPOCH=" + strconv.FormatInt(oldEpoch, 10)
		}
	}
	writeFile(t, sf, strings.Join(lines, "\n"), 0o600)
	r = f.run(map[string]string{"MAX_BACKUP_AGE_HOURS": "5"}, "--status")
	mustCode(t, r, 1, "status stale")
	mustContain(t, r.all(), "last successful backup is 10h old (limit: 5h)", "status stale")
	r = f.run(map[string]string{"MAX_BACKUP_AGE_HOURS": "20"}, "--status")
	mustCode(t, r, 0, "status within limit")
	r = f.run(map[string]string{"MAX_BACKUP_AGE_HOURS": "abc"}, "--status")
	mustCode(t, r, 1, "status bad age config")
	mustContain(t, r.all(), "MAX_BACKUP_AGE_HOURS must be a non-negative integer", "status bad age config")

	// Archive missing.
	mustCode(t, f.run(nil), 0, "backup2")
	st := readFileString(t, sf)
	var archive string
	for _, line := range strings.Split(st, "\n") {
		if strings.HasPrefix(line, "ARCHIVE=") {
			archive = strings.TrimPrefix(line, "ARCHIVE=")
		}
	}
	_ = os.Remove(archive)
	r = f.run(nil, "--status")
	mustCode(t, r, 1, "status archive missing")
	mustContain(t, r.all(), "last backup archive is missing: "+archive, "status archive missing")

	// Failure status.
	f2 := newFixture(t)
	f2.seed()
	r = f2.run(map[string]string{"PRE_BACKUP_COMMAND": "false"})
	mustCode(t, r, 1, "failed backup")
	r = f2.run(nil, "--status")
	mustCode(t, r, 1, "status failure")
	mustContain(t, r.stdout, "RESULT=failure", "status failure")
	mustContain(t, r.all(), "last backup did not succeed (RESULT=failure)", "status failure")
	r = f2.run(nil, "--status", "--json")
	mustCode(t, r, 1, "status failure json")
	var jf map[string]any
	decodeJSON(t, r.stdout, &jf)
	if jf["ok"] != false || jf["result"] != "failure" {
		t.Errorf("status failure json = %v", jf)
	}
}

func TestDoctorMode(t *testing.T) {
	f := newFixture(t)
	f.seed()
	r := f.run(nil, "--doctor")
	mustCode(t, r, 0, "doctor ok")
	mustContain(t, r.stdout, "[OK", "doctor ok")
	mustContain(t, r.stdout, "result: OK", "doctor ok")
	r = f.run(nil, "--doctor", "--json")
	mustCode(t, r, 0, "doctor json")
	var rep struct {
		OK     bool              `json:"ok"`
		Checks []json.RawMessage `json:"checks"`
		Config map[string]string `json:"config"`
	}
	decodeJSON(t, r.stdout, &rep)
	if !rep.OK || len(rep.Checks) == 0 {
		t.Errorf("doctor json = %+v", rep)
	}
	if rep.Config["SOURCE_DIR"] != f.src || rep.Config["BACKUP_DIR"] != f.bk {
		t.Errorf("doctor config = %v", rep.Config)
	}

	// Bad config reports problems and doesn't run ON_FAILURE.
	f2 := newFixture(t)
	f2.seed()
	marker := filepath.Join(f2.root, "failure-hook-ran")
	r = f2.run(map[string]string{
		"MAX_BACKUPS":        "bogus",
		"ON_FAILURE_COMMAND": "touch " + marker,
	}, "--doctor")
	mustCode(t, r, 1, "doctor problems")
	mustContain(t, r.stdout, "result: PROBLEMS FOUND", "doctor problems")
	if _, err := os.Stat(marker); err == nil {
		t.Errorf("doctor must not trigger ON_FAILURE hook")
	}
	r = f2.run(map[string]string{"SOURCE_DIR": filepath.Join(f2.src, "missing-dir")}, "--doctor")
	mustCode(t, r, 1, "doctor missing source")
	mustContain(t, r.stdout, "[ERROR]", "doctor missing source")

	// Doctor includes latest backup and status info after a backup.
	mustCode(t, f.run(nil), 0, "backup")
	r = f.run(nil, "--doctor")
	mustCode(t, r, 0, "doctor after backup")
	mustContain(t, r.stdout, "archive", "doctor archive check")
	mustContain(t, r.stdout, "status", "doctor status check")
}

func TestFlockLockBehavior(t *testing.T) {
	f := newFixture(t)
	f.seed()
	if err := os.MkdirAll(f.bk, 0o755); err != nil {
		t.Fatal(err)
	}
	lockPath := filepath.Join(f.bk, ".app.lock")
	lf, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(lf.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	r := f.run(nil)
	mustCode(t, r, 1, "lock conflict")
	mustContain(t, r.all(), "another instance is already running (lock: "+lockPath+")", "lock conflict")

	start := time.Now()
	r = f.run(map[string]string{"LOCK_WAIT": "1"})
	mustCode(t, r, 1, "lock wait timeout")
	if time.Since(start) < 900*time.Millisecond {
		t.Errorf("LOCK_WAIT=1 returned too quickly: %v", time.Since(start))
	}
	_ = syscall.Flock(int(lf.Fd()), syscall.LOCK_UN)
	_ = lf.Close()
	r = f.run(nil)
	mustCode(t, r, 0, "backup after lock release")
	if len(listArchives(t, f.bk, "app")) != 1 {
		t.Errorf("backup after lock release no archive")
	}
}

func TestLockWaitConcurrentBackup(t *testing.T) {
	f := newFixture(t)
	f.seed()
	marker := filepath.Join(f.root, "first-started")
	env := map[string]string{
		"PRE_BACKUP_COMMAND": "touch " + marker + "; sleep 2",
	}
	cmd := exec.Command(f.bin)
	cmd.Dir = f.cwd
	cmd.Env = envSlice(f.env(env))
	var out1 strings.Builder
	cmd.Stdout = &out1
	cmd.Stderr = &out1
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(marker); err == nil {
			break
		}
		if time.Now().After(deadline) {
			_ = cmd.Process.Kill()
			t.Fatalf("first backup did not start; output=%s", out1.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
	start := time.Now()
	r := f.run(map[string]string{"LOCK_WAIT": "6"})
	mustCode(t, r, 0, "second backup waits for lock")
	if time.Since(start) < 500*time.Millisecond {
		t.Errorf("second backup did not wait for lock: %v", time.Since(start))
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("first backup failed: %v\n%s", err, out1.String())
	}
	if arr := listArchives(t, f.bk, "app"); len(arr) != 2 {
		t.Errorf("expected 2 archives after concurrent wait, got %v", arr)
	}
}

func TestMkdirLockStaleAndLive(t *testing.T) {
	f := newFixture(t)
	f.seed()
	lockDir := filepath.Join(f.bk, ".app_run.lock")
	writeFile(t, filepath.Join(lockDir, "pid"), "999999\n", 0o600)
	r := f.run(map[string]string{"LOCK_IMPL": "mkdir"})
	mustCode(t, r, 0, "mkdir stale lock")
	mustContain(t, r.all(), "removing stale lock (owner pid 999999 is not running)", "stale lock warning")
	if _, err := os.Stat(lockDir); !os.IsNotExist(err) {
		t.Errorf("mkdir lock dir not cleaned after release")
	}
	// Live pid in lock dir blocks.
	writeFile(t, filepath.Join(lockDir, "pid"), strconv.Itoa(os.Getpid())+"\n", 0o600)
	r = f.run(map[string]string{"LOCK_IMPL": "mkdir"})
	mustCode(t, r, 1, "mkdir live lock")
	mustContain(t, r.all(), "another instance is already running (pid "+strconv.Itoa(os.Getpid()), "live lock")
	_ = os.RemoveAll(lockDir)
	// Auto/flock mode also respects a live mkdir lock directory.
	writeFile(t, filepath.Join(lockDir, "pid"), strconv.Itoa(os.Getpid())+"\n", 0o600)
	r = f.run(nil)
	mustCode(t, r, 1, "flock stale mkdir live lock")
	mustContain(t, r.all(), "another instance is already running (pid "+strconv.Itoa(os.Getpid()), "flock live mkdir lock")
	_ = os.RemoveAll(lockDir)
}

func waitForFileContains(t *testing.T, path, needle string, within time.Duration) {
	t.Helper()
	deadline := time.Now().Add(within)
	for {
		if data, err := os.ReadFile(path); err == nil && strings.Contains(string(data), needle) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %q in %s", needle, path)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestSignalInterruptDuringPreHook(t *testing.T) {
	f := newFixture(t)
	f.seed()
	marker := filepath.Join(f.root, "hook-started")
	failEnv := filepath.Join(f.root, "failenv.txt")
	seq := filepath.Join(f.root, "seq.txt")
	env := map[string]string{
		"PRE_BACKUP_COMMAND": "touch " + marker + "; sleep 30",
		"STOP_COMMAND":       "echo stopped >> " + seq,
		"START_COMMAND":      "echo started >> " + seq,
		"ON_FAILURE_COMMAND": "env | grep -E '^FAILURE_' | sort > " + failEnv,
	}
	cmd := exec.Command(f.bin)
	cmd.Dir = f.cwd
	cmd.Env = envSlice(f.env(env))
	var out strings.Builder
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waitForFileContains(t, marker, "", 5*time.Second)
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	err := cmd.Wait()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	if code != 143 {
		t.Fatalf("SIGTERM exit code = %d, want 143\n%s", code, out.String())
	}
	if len(listArchives(t, f.bk, "app")) != 0 {
		t.Errorf("interrupted backup left archive")
	}
	if _, err := os.Stat(seq); err == nil && strings.Contains(readFileString(t, seq), "stopped") {
		t.Errorf("service stop ran before interrupt")
	}
	// Status records failure and lock/temp files are clean.
	status := readFileString(t, filepath.Join(f.logs, ".app.status"))
	mustContain(t, status, "RESULT=failure", "signal status")
	failText := readFileString(t, failEnv)
	mustContain(t, failText, "FAILURE_EXIT_CODE=143", "signal failure env")
	mustContain(t, failText, "FAILURE_MODE=backup", "signal failure env")
	parts, _ := filepath.Glob(filepath.Join(f.bk, "*.part.*"))
	if len(parts) != 0 {
		t.Errorf("interrupted backup left part files: %v", parts)
	}
	tmps, _ := filepath.Glob(filepath.Join(f.logs, ".app_tmp.*"))
	if len(tmps) != 0 {
		t.Errorf("interrupted backup left run tmp dirs: %v", tmps)
	}
	// Lock released: a normal backup succeeds immediately afterwards.
	r := f.run(nil)
	mustCode(t, r, 0, "backup after SIGTERM")

	// SIGINT code 130 during pre-hook.
	marker2 := filepath.Join(f.root, "hook2-started")
	env2 := map[string]string{"PRE_BACKUP_COMMAND": "touch " + marker2 + "; sleep 30"}
	cmd = exec.Command(f.bin)
	cmd.Dir = f.cwd
	cmd.Env = envSlice(f.env(env2))
	_ = cmd.Start()
	waitForFileContains(t, marker2, "", 5*time.Second)
	_ = cmd.Process.Signal(syscall.SIGINT)
	err = cmd.Wait()
	code = -1
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	}
	if code != 130 {
		t.Errorf("SIGINT exit code = %d, want 130", code)
	}
}

func TestSignalDuringStopCommandRestartsService(t *testing.T) {
	f := newFixture(t)
	f.seed()
	seq := filepath.Join(f.root, "seq.txt")
	env := map[string]string{
		"STOP_COMMAND":  "echo stopping >> " + seq + "; sleep 30",
		"START_COMMAND": "echo started >> " + seq,
	}
	cmd := exec.Command(f.bin)
	cmd.Dir = f.cwd
	cmd.Env = envSlice(f.env(env))
	var out strings.Builder
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waitForFileContains(t, seq, "stopping", 5*time.Second)
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	err := cmd.Wait()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	if code != 143 {
		t.Fatalf("exit code = %d, want 143\n%s", code, out.String())
	}
	waitForFileContains(t, seq, "started", 5*time.Second)
	if len(listArchives(t, f.bk, "app")) != 0 {
		t.Errorf("interrupted stop should not create archive")
	}
	if parts, _ := filepath.Glob(filepath.Join(f.bk, "*.part.*")); len(parts) != 0 {
		t.Errorf("left part files: %v", parts)
	}
}

func TestShellInteroperability(t *testing.T) {
	shellScript, err := filepath.Abs(filepath.Join("..", "..", "shell", "backup.sh"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(shellScript); err != nil {
		t.Skipf("shell script not present at %s", shellScript)
	}
	// Go backup -> shell restore.
	f := newFixture(t)
	f.seed()
	mustCode(t, f.run(nil), 0, "go backup")
	goArchive := listArchives(t, f.bk, "app")[0]
	target := filepath.Join(f.root, "shell-restored")
	shellEnv := map[string]string{
		"SOURCE_DIR": target, "BACKUP_DIR": f.bk, "LOG_DIR": f.logs, "BACKUP_PREFIX": "app",
	}
	r := runAt(t, "/bin/sh", f.cwd, shellEnv, "", shellScript, "--restore-file", goArchive, "--target-dir", target, "--yes")
	mustCode(t, r, 0, "shell restore of go archive")
	if readFileString(t, filepath.Join(target, "a.txt")) != "hello world\n" {
		t.Errorf("shell restore content wrong: %s", r.all())
	}
	if ln, err := os.Readlink(filepath.Join(target, "link.txt")); err != nil || ln != "a.txt" {
		t.Errorf("shell restore symlink=%q err=%v", ln, err)
	}

	// Shell backup -> Go verify/list/restore.
	f2 := newFixture(t)
	f2.seed()
	shEnv := map[string]string{
		"SOURCE_DIR": f2.src, "BACKUP_DIR": f2.bk, "LOG_DIR": f2.logs, "BACKUP_PREFIX": "sh",
	}
	r = runAt(t, "/bin/sh", f2.cwd, shEnv, "", shellScript)
	mustCode(t, r, 0, "shell backup")
	shArchives := listArchives(t, f2.bk, "sh")
	if len(shArchives) != 1 {
		t.Fatalf("shell archive missing: %s", r.all())
	}
	r = f2.run(map[string]string{"BACKUP_PREFIX": "sh"}, "--verify")
	mustCode(t, r, 0, "go verify shell archive")
	mustContain(t, r.stdout, "OK    "+shArchives[0], "go verify shell archive")
	r = f2.run(map[string]string{"BACKUP_PREFIX": "sh"}, "--list")
	mustCode(t, r, 0, "go list shell archive")
	mustContain(t, r.stdout, "src/a.txt", "go list shell archive")
	t2 := filepath.Join(f2.root, "go-restored")
	r = f2.run(map[string]string{"BACKUP_PREFIX": "sh"}, "--restore-latest", "--target-dir", t2, "--yes")
	mustCode(t, r, 0, "go restore shell archive")
	if readFileString(t, filepath.Join(t2, "a.txt")) != "hello world\n" {
		t.Errorf("go restore of shell archive content wrong")
	}

	// Zip interop if shell can create zip (requires zip/unzip binaries).
	if _, err := exec.LookPath("zip"); err == nil {
		f3 := newFixture(t)
		f3.seed()
		env3 := map[string]string{"ARCHIVE_FORMAT": "zip", "BACKUP_PREFIX": "z"}
		mustCode(t, f3.run(env3), 0, "go zip backup")
		z := listArchives(t, f3.bk, "z")[0]
		t3 := filepath.Join(f3.root, "shell-zip-restored")
		shEnv3 := map[string]string{"SOURCE_DIR": t3, "BACKUP_DIR": f3.bk, "LOG_DIR": f3.logs, "BACKUP_PREFIX": "z"}
		r = runAt(t, "/bin/sh", f3.cwd, shEnv3, "", shellScript, "--restore-file", z, "--target-dir", t3, "--yes")
		mustCode(t, r, 0, "shell restore go zip")
		if readFileString(t, filepath.Join(t3, "a.txt")) != "hello world\n" {
			t.Errorf("shell zip restore content wrong")
		}
		// Shell zip -> Go verify/restore.
		f4 := newFixture(t)
		f4.seed()
		shEnv4 := map[string]string{"SOURCE_DIR": f4.src, "BACKUP_DIR": f4.bk, "LOG_DIR": f4.logs, "BACKUP_PREFIX": "sz", "ARCHIVE_FORMAT": "zip"}
		r = runAt(t, "/bin/sh", f4.cwd, shEnv4, "", shellScript)
		mustCode(t, r, 0, "shell zip backup")
		szs := listArchives(t, f4.bk, "sz")
		if len(szs) != 1 {
			t.Fatalf("shell zip missing: %s", r.all())
		}
		r = f4.run(map[string]string{"BACKUP_PREFIX": "sz", "ARCHIVE_FORMAT": "zip"}, "--verify")
		mustCode(t, r, 0, "go verify shell zip")
		r = f4.run(map[string]string{"BACKUP_PREFIX": "sz", "ARCHIVE_FORMAT": "zip"}, "--restore-latest", "--target-dir", filepath.Join(f4.root, "gozip"), "--yes")
		mustCode(t, r, 0, "go restore shell zip")
		if readFileString(t, filepath.Join(f4.root, "gozip", "a.txt")) != "hello world\n" {
			t.Errorf("go restore shell zip content wrong")
		}
	}
}
