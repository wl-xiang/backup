package e2e

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestCrossFilesystemSidecars(t *testing.T) {
	shm := "/dev/shm"
	if fi, err := os.Stat(shm); err != nil || !fi.IsDir() {
		t.Skipf("%s not available", shm)
	}
	probe, err := os.MkdirTemp(shm, "backup-e2e-probe.")
	if err != nil {
		t.Skipf("%s not writable: %v", shm, err)
	}
	defer os.RemoveAll(probe)

	// Verify the two directories are actually on different filesystems.
	var st1, st2 syscall.Stat_t
	tmpProbe := t.TempDir()
	if syscall.Stat(probe, &st1) != nil || syscall.Stat(tmpProbe, &st2) != nil || st1.Dev == st2.Dev {
		t.Skipf("%s and test tmpdir are on the same filesystem", shm)
	}

	f := newFixture(t)
	f.seed()
	shmLogs, err := os.MkdirTemp(shm, "backup-e2e-logs.")
	if err != nil {
		t.Skipf("cannot create logs dir in %s: %v", shm, err)
	}
	defer os.RemoveAll(shmLogs)

	r := f.run(map[string]string{"LOG_DIR": shmLogs})
	mustCode(t, r, 0, "cross-fs backup")
	archives := listArchives(t, f.bk, "app")
	if len(archives) != 1 {
		t.Fatalf("expected 1 archive, got %v", archives)
	}
	arc := archives[0]
	if _, err := os.Stat(arc + ".sha256"); err != nil {
		t.Errorf("missing sha256 sidecar across filesystems: %v", err)
	}
	if _, err := os.Stat(arc + ".manifest"); err != nil {
		t.Errorf("missing manifest sidecar across filesystems: %v", err)
	}
	mustContain(t, readFileString(t, arc+".sha256"), sha256HexFile(t, arc)+"  "+filepath.Base(arc), "sidecar content")
	m := parseManifest(t, arc+".manifest")
	if m["ENTRIES"] != "5" {
		t.Errorf("manifest ENTRIES = %q, want 5", m["ENTRIES"])
	}
	// Verify should work even when LOG_DIR does not exist and must not create it.
	vLogs := filepath.Join(f.root, "nonexistent-verify-logs")
	rv := f.run(map[string]string{"LOG_DIR": vLogs}, "--verify")
	mustCode(t, rv, 0, "verify without existing LOG_DIR")
	if _, err := os.Stat(vLogs); !os.IsNotExist(err) {
		t.Errorf("read-only --verify created LOG_DIR: %v", err)
	}
	tmps, _ := filepath.Glob(filepath.Join(shmLogs, ".app_tmp.*"))
	if len(tmps) != 0 {
		t.Errorf("leftover run tmp dirs in LOG_DIR: %v", tmps)
	}
}

func TestPartialRestoreTargetWhenSourceMissing(t *testing.T) {
	f := newFixture(t)
	only := filepath.Join(f.src, "only.txt")
	writeFile(t, only, "payload\n", 0o644)
	singleEnv := map[string]string{"SOURCE_DIR": only, "BACKUP_PREFIX": "single"}
	mustCode(t, f.run(singleEnv), 0, "single file seed")
	if err := os.Remove(only); err != nil {
		t.Fatal(err)
	}
	r := f.run(singleEnv, "--restore-latest", "--yes")
	mustCode(t, r, 0, "partial restore when backed-up file missing")
	fi, err := os.Stat(only)
	if err != nil || !fi.Mode().IsRegular() {
		t.Fatalf("expected regular file restored at %s, got fi=%v err=%v", only, fi, err)
	}
	if got := readFileString(t, only); got != "payload\n" {
		t.Errorf("restored content = %q", got)
	}

	// Glob partial restore back to source parent when glob matches nothing on disk now.
	f2 := newFixture(t)
	writeFile(t, filepath.Join(f2.src, "app_1.csv"), "1\n", 0o644)
	writeFile(t, filepath.Join(f2.src, "app_2.csv"), "2\n", 0o644)
	globEnv := map[string]string{"SOURCE_DIR": filepath.Join(f2.src, "app_*.csv"), "BACKUP_PREFIX": "g"}
	mustCode(t, f2.run(globEnv), 0, "glob seed")
	if err := os.Remove(filepath.Join(f2.src, "app_1.csv")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(f2.src, "app_2.csv")); err != nil {
		t.Fatal(err)
	}
	r = f2.run(globEnv, "--restore-latest", "--yes")
	mustCode(t, r, 0, "glob partial restore when sources missing")
	if readFileString(t, filepath.Join(f2.src, "app_1.csv")) != "1\n" || readFileString(t, filepath.Join(f2.src, "app_2.csv")) != "2\n" {
		t.Errorf("glob files not restored to parent directory")
	}

	// --target-dir without SOURCE_DIR in config works for both backup and restore.
	f3 := newFixture(t)
	f3.seed()
	noSrc := map[string]string{"SOURCE_DIR": "\x00DELETE"}
	r = f3.run(noSrc, "--target-dir", f3.src)
	mustCode(t, r, 0, "backup with --target-dir and no SOURCE_DIR")
	if len(listArchives(t, f3.bk, "app")) != 1 {
		t.Fatal("backup with --target-dir produced no archive")
	}
	r = f3.run(noSrc, "--restore-latest", "--target-dir", filepath.Join(f3.root, "alt-out"), "--yes")
	mustCode(t, r, 0, "restore with --target-dir and no SOURCE_DIR")
	if readFileString(t, filepath.Join(f3.root, "alt-out", "a.txt")) != "hello world\n" {
		t.Error("restore --target-dir content mismatch")
	}
	rd := f3.run(map[string]string{"SOURCE_DIR": "\x00DELETE"}, "--target-dir", f3.src, "--doctor")
	mustCode(t, rd, 0, "doctor with --target-dir and no SOURCE_DIR")
}

func TestPreRestoreSnapshotNotFilteredByExcludes(t *testing.T) {
	// Partial restore with EXCLUDE_PATTERNS matching the restored file.
	f := newFixture(t)
	only := filepath.Join(f.src, "only.txt")
	writeFile(t, only, "new-version\n", 0o644)
	env := map[string]string{"SOURCE_DIR": only, "BACKUP_PREFIX": "p"}
	mustCode(t, f.run(env), 0, "partial seed")
	writeFile(t, only, "old-version\n", 0o644)
	r := f.run(map[string]string{"SOURCE_DIR": only, "BACKUP_PREFIX": "p", "EXCLUDE_PATTERNS": "only.txt"}, "--restore-latest", "--yes")
	mustCode(t, r, 0, "partial restore with overlapping EXCLUDE_PATTERNS")
	if got := readFileString(t, only); got != "new-version\n" {
		t.Errorf("restored content = %q, want new-version", got)
	}
	snaps := listSnapshots(t, f.bk, "p")
	if len(snaps) != 1 {
		t.Fatalf("expected 1 pre-restore snapshot, got %v", snaps)
	}
	entries := listTar(t, snaps[0])
	foundOld := false
	for _, e := range entries {
		if e.name == "only.txt" && string(e.body) == "old-version\n" {
			foundOld = true
		}
	}
	if !foundOld {
		t.Errorf("pre-restore snapshot missing previous file content; entries=%v", tarNames(entries))
	}

	// Full restore with EXCLUDE_PATTERNS: safety snapshot must contain every existing file.
	f2 := newFixture(t)
	f2.seed()
	mustCode(t, f2.run(nil), 0, "full seed")
	writeFile(t, filepath.Join(f2.src, "a.txt"), "before-restore-a\n", 0o644)
	writeFile(t, filepath.Join(f2.src, "notes.log"), "before-restore-log\n", 0o644)
	r = f2.run(map[string]string{"EXCLUDE_PATTERNS": "*.txt *.log"}, "--restore-latest", "--yes")
	mustCode(t, r, 0, "full restore with EXCLUDE_PATTERNS")
	snaps = listSnapshots(t, f2.bk, "app")
	if len(snaps) != 1 {
		t.Fatalf("expected 1 snapshot, got %v", snaps)
	}
	se := listTar(t, snaps[0])
	var gotA, gotLog bool
	for _, e := range se {
		if strings.HasSuffix(e.name, "/a.txt") && string(e.body) == "before-restore-a\n" {
			gotA = true
		}
		if strings.HasSuffix(e.name, "/notes.log") && string(e.body) == "before-restore-log\n" {
			gotLog = true
		}
	}
	if !gotA || !gotLog {
		t.Errorf("full safety snapshot filtered by EXCLUDE_PATTERNS (gotA=%v gotLog=%v)", gotA, gotLog)
	}

	// A missing/unreadable EXCLUDE_FILE must not prevent restoring an existing backup.
	f3 := newFixture(t)
	f3.seed()
	mustCode(t, f3.run(nil), 0, "f3 seed")
	restoredTo := filepath.Join(f3.root, "safe-restore")
	r = f3.run(map[string]string{"EXCLUDE_FILE": filepath.Join(f3.root, "gone-exclude-file")}, "--restore-latest", "--target-dir", restoredTo, "--yes")
	mustCode(t, r, 0, "restore must not depend on backup EXCLUDE_FILE")
	// Backup still validates EXCLUDE_FILE existence.
	rb := f3.run(map[string]string{"EXCLUDE_FILE": filepath.Join(f3.root, "gone-exclude-file")})
	mustCode(t, rb, 1, "backup validates EXCLUDE_FILE")
	mustContain(t, rb.all(), "EXCLUDE_FILE does not exist", "backup EXCLUDE_FILE error")
}

func TestListAndVerifyAreReadOnlyAndLockFree(t *testing.T) {
	f := newFixture(t)
	f.seed()
	mustCode(t, f.run(nil), 0, "seed")
	arc := listArchives(t, f.bk, "app")[0]

	// Copy archive outside BACKUP_DIR and remove BACKUP_DIR; --list-file must still work
	// without creating LOG_DIR or BACKUP_DIR.
	external := filepath.Join(f.root, "external.tar.gz")
	copyFile(t, arc, external, 0o600)
	copyFile(t, arc+".manifest", external+".manifest", 0o600)
	copyFile(t, arc+".sha256", external+".sha256", 0o600)
	if err := os.RemoveAll(f.bk); err != nil {
		t.Fatal(err)
	}
	missingLogs := filepath.Join(f.root, "never-created-logs")
	env := map[string]string{"BACKUP_DIR": filepath.Join(f.root, "missing-bk"), "LOG_DIR": missingLogs}
	r := f.run(env, "--list-file", external)
	mustCode(t, r, 0, "--list-file without BACKUP_DIR")
	mustContain(t, r.stdout, "src/a.txt", "list-file contents")
	if _, err := os.Stat(missingLogs); !os.IsNotExist(err) {
		t.Errorf("--list-file created LOG_DIR: %v", err)
	}
	// Verify-file is independent of BACKUP_DIR and LOG_DIR.
	rv := f.run(env, "--verify-file", external)
	mustCode(t, rv, 0, "--verify-file without BACKUP_DIR")
	mustContain(t, rv.stdout, "OK    "+external, "verify-file OK")

	// Hold the backup flock and confirm --list and --verify still work.
	if err := os.MkdirAll(f.bk, 0o755); err != nil {
		t.Fatal(err)
	}
	copyFile(t, external, filepath.Join(f.bk, filepath.Base(arc)), 0o600)
	copyFile(t, external+".manifest", filepath.Join(f.bk, filepath.Base(arc)+".manifest"), 0o600)
	copyFile(t, external+".sha256", filepath.Join(f.bk, filepath.Base(arc)+".sha256"), 0o600)
	lk, err := os.OpenFile(filepath.Join(f.bk, ".app.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer lk.Close()
	if err := syscall.Flock(int(lk.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	defer syscall.Flock(int(lk.Fd()), syscall.LOCK_UN)

	r = f.run(nil, "--list")
	mustCode(t, r, 0, "--list while backup lock held")
	rv = f.run(nil, "--verify")
	mustCode(t, rv, 0, "--verify while backup lock held")
	// --list must not create a flock file when only reading a fresh backup dir.
	otherBk := filepath.Join(f.root, "other-bk")
	copyFile(t, external, filepath.Join(otherBk, filepath.Base(arc)), 0o600)
	r = f.run(map[string]string{"BACKUP_DIR": otherBk}, "--list")
	mustCode(t, r, 0, "--list in dir without lock file")
	if _, err := os.Stat(filepath.Join(otherBk, ".app.lock")); !os.IsNotExist(err) {
		t.Errorf("--list created lock file: %v", err)
	}
}

func TestStatusFreshnessAndMalformedStatus(t *testing.T) {
	f := newFixture(t)
	f.seed()
	mustCode(t, f.run(nil), 0, "seed backup")
	arc := listArchives(t, f.bk, "app")[0]
	sf := filepath.Join(f.logs, ".app.status")

	// 1h1m old must fail MAX_BACKUP_AGE_HOURS=1.
	writeFile(t, sf, fmt.Sprintf("RESULT=success\nMODE=backup\nARCHIVE=%s\nTIMESTAMP_LOCAL=x\nTIMESTAMP_UTC=x\nTIMESTAMP_EPOCH=%d\nMESSAGE=ok\n", arc, time.Now().Unix()-3661), 0o600)
	r := f.run(map[string]string{"MAX_BACKUP_AGE_HOURS": "1"}, "--status")
	mustCode(t, r, 1, "1h1m old backup exceeds 1h limit")
	mustContain(t, r.all(), "last successful backup is", "stale status message")

	// Empty ARCHIVE on RESULT=success is not healthy.
	writeFile(t, sf, fmt.Sprintf("RESULT=success\nMODE=backup\nARCHIVE=\nTIMESTAMP_EPOCH=%d\nMESSAGE=ok\n", time.Now().Unix()), 0o600)
	r = f.run(nil, "--status")
	mustCode(t, r, 1, "success status with empty ARCHIVE")

	// Missing/invalid TIMESTAMP_EPOCH is malformed.
	writeFile(t, sf, fmt.Sprintf("RESULT=success\nMODE=backup\nARCHIVE=%s\nTIMESTAMP_EPOCH=bogus\nMESSAGE=ok\n", arc), 0o600)
	r = f.run(nil, "--status")
	mustCode(t, r, 1, "status with invalid TIMESTAMP_EPOCH")
	r = f.run(nil, "--status", "--json")
	mustCode(t, r, 1, "status invalid epoch JSON")
	var js map[string]any
	decodeJSON(t, r.stdout, &js)
	if js["ok"] != false {
		t.Errorf("invalid epoch JSON ok = %v", js["ok"])
	}

	// Newlines in SOURCE_DIR must not inject fake manifest keys.
	nlDir := filepath.Join(f.root, "src\nENTRIES=999")
	writeFile(t, filepath.Join(nlDir, "x.txt"), "x\n", 0o644)
	r = f.run(map[string]string{"SOURCE_DIR": nlDir, "BACKUP_PREFIX": "nl"})
	mustCode(t, r, 0, "backup with newline in SOURCE_DIR")
	arcNl := listArchives(t, f.bk, "nl")[0]
	mfText := readFileString(t, arcNl+".manifest")
	if n := strings.Count(mfText, "\nENTRIES="); n != 1 {
		t.Errorf("manifest contains injected ENTRIES lines: count=%d\n%s", n, mfText)
	}
	r = f.run(map[string]string{"SOURCE_DIR": nlDir, "BACKUP_PREFIX": "nl"}, "--verify")
	mustCode(t, r, 0, "verify archive from newline SOURCE_DIR")
}

func TestVerifyManifestAndStrictTarSidecar(t *testing.T) {
	f := newFixture(t)
	f.seed()
	mustCode(t, f.run(nil), 0, "seed")
	arc := listArchives(t, f.bk, "app")[0]
	origM := readFileString(t, arc+".manifest")

	// Non-numeric ENTRIES.
	writeFile(t, arc+".manifest", strings.Replace(origM, "ENTRIES=5", "ENTRIES=bogus", 1), 0o600)
	r := f.run(nil, "--verify")
	mustCode(t, r, 1, "verify non-numeric ENTRIES")
	mustContain(t, r.stderr, "FAIL  "+arc+" (manifest mismatch)", "manifest mismatch stderr")

	// Missing ENTRIES line.
	writeFile(t, arc+".manifest", strings.Replace(origM, "ENTRIES=5\n", "", 1), 0o600)
	r = f.run(nil, "--verify")
	mustCode(t, r, 1, "verify missing ENTRIES")
	mustContain(t, r.stderr, "FAIL  "+arc+" (manifest mismatch)", "missing ENTRIES stderr")

	// Leading zeros are numerically equal.
	writeFile(t, arc+".manifest", strings.Replace(origM, "ENTRIES=5", "ENTRIES=05", 1), 0o600)
	mustCode(t, f.run(nil, "--verify"), 0, "verify ENTRIES=05")
	writeFile(t, arc+".manifest", origM, 0o600)

	// STRICT_TAR=1 must enforce sidecar presence on verify and restore.
	if err := os.Remove(arc + ".sha256"); err != nil {
		t.Fatal(err)
	}
	strict := map[string]string{"STRICT_TAR": "1"}
	r = f.run(strict, "--verify")
	mustCode(t, r, 1, "STRICT_TAR verify missing sidecar")
	mustContain(t, r.stderr, "missing checksum sidecar", "strict verify missing sidecar")

	r = f.run(strict, "--restore-file", arc, "--target-dir", filepath.Join(f.root, "s1"), "--yes")
	mustCode(t, r, 1, "STRICT_TAR restore-file missing sidecar")
	mustContain(t, r.all(), "missing checksum sidecar", "strict restore-file missing sidecar")

	r = f.run(strict, "--restore-latest", "--target-dir", filepath.Join(f.root, "s2"), "--yes")
	mustCode(t, r, 1, "STRICT_TAR restore-latest missing sidecar")
	mustContain(t, r.all(), "missing checksum sidecar", "strict restore-latest missing sidecar")

	// Default STRICT_TAR=0 still allows restoring/listing/verifying a readable archive without sidecar.
	mustCode(t, f.run(nil, "--verify"), 0, "verify without sidecar STRICT_TAR=0")
	r = f.run(nil, "--restore-file", arc, "--target-dir", filepath.Join(f.root, "s3"), "--yes")
	mustCode(t, r, 0, "restore-file without sidecar STRICT_TAR=0")
}

func writeTarGz(t *testing.T, path string, writeFn func(tw *tar.Writer)) {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	writeFn(tw)
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	writeFile(t, path, buf.String(), 0o600)
}

func TestArchiveTypeReplacementAndOutOfOrderHardlinks(t *testing.T) {
	// Tar: regular file must replace earlier symlink without modifying the symlink target;
	// symlink must replace an earlier non-empty directory.
	f := newFixture(t)
	f.seed()
	mustCode(t, f.run(nil), 0, "seed")
	tarPath := filepath.Join(f.root, "type-replace.tar.gz")
	writeTarGz(t, tarPath, func(tw *tar.Writer) {
		writeReg := func(name, body string) {
			h := &tar.Header{Name: name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg}
			if err := tw.WriteHeader(h); err != nil {
				t.Fatal(err)
			}
			_, _ = io.WriteString(tw, body)
		}
		writeReg("src/real.txt", "ORIGINAL")
		if err := tw.WriteHeader(&tar.Header{Name: "src/link.txt", Typeflag: tar.TypeSymlink, Linkname: "real.txt", Mode: 0o777}); err != nil {
			t.Fatal(err)
		}
		writeReg("src/link.txt", "NEW")
		if err := tw.WriteHeader(&tar.Header{Name: "src/d/", Typeflag: tar.TypeDir, Mode: 0o755}); err != nil {
			t.Fatal(err)
		}
		writeReg("src/d/inner.txt", "inside")
		if err := tw.WriteHeader(&tar.Header{Name: "src/d", Typeflag: tar.TypeSymlink, Linkname: "real.txt", Mode: 0o777}); err != nil {
			t.Fatal(err)
		}
	})
	target := filepath.Join(f.root, "type-out")
	r := f.run(nil, "--restore-file", tarPath, "--target-dir", target, "--yes")
	mustCode(t, r, 0, "restore tar type replacement")
	if got := readFileString(t, filepath.Join(target, "real.txt")); got != "ORIGINAL" {
		t.Errorf("symlink target clobbered by regular entry: real.txt=%q, want ORIGINAL", got)
	}
	if fi, err := os.Lstat(filepath.Join(target, "link.txt")); err != nil || !fi.Mode().IsRegular() {
		t.Errorf("link.txt should be a regular file after replacement, fi=%v err=%v", fi, err)
	}
	if fi, err := os.Lstat(filepath.Join(target, "d")); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Errorf("d should be a symlink after replacing directory, fi=%v err=%v", fi, err)
	}

	// Zip: regular entry after symlink entry with same name.
	zp := filepath.Join(f.root, "type-replace.zip")
	var zbuf bytes.Buffer
	zw := zip.NewWriter(&zbuf)
	addZ := func(name, body string, mode os.FileMode) {
		h := &zip.FileHeader{Name: name, Method: zip.Store}
		h.SetMode(mode)
		w, err := zw.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte(body))
	}
	addZ("zreal.txt", "ZORIG", 0o644)
	addZ("zlink.txt", "zreal.txt", os.ModeSymlink|0o777)
	addZ("zlink.txt", "ZNEW", 0o644)
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	writeFile(t, zp, zbuf.String(), 0o600)
	ztarget := filepath.Join(f.root, "ztype-out")
	r = f.run(nil, "--restore-file", zp, "--target-dir", ztarget, "--yes")
	mustCode(t, r, 0, "restore zip type replacement")
	if got := readFileString(t, filepath.Join(ztarget, "zreal.txt")); got != "ZORIG" {
		t.Errorf("zip symlink target clobbered: zreal.txt=%q", got)
	}
	if fi, err := os.Lstat(filepath.Join(ztarget, "zlink.txt")); err != nil || !fi.Mode().IsRegular() {
		t.Errorf("zip zlink.txt should be regular file, fi=%v err=%v", fi, err)
	}

	// Out-of-order and chained hardlinks: link entries appear before their targets.
	htar := filepath.Join(f.root, "hard-order.tar.gz")
	writeTarGz(t, htar, func(tw *tar.Writer) {
		if err := tw.WriteHeader(&tar.Header{Name: "src/a2.txt", Typeflag: tar.TypeLink, Linkname: "src/b1.txt", Mode: 0o644}); err != nil {
			t.Fatal(err)
		}
		if err := tw.WriteHeader(&tar.Header{Name: "src/b1.txt", Typeflag: tar.TypeLink, Linkname: "src/c3.txt", Mode: 0o644}); err != nil {
			t.Fatal(err)
		}
		body := "hard chain\n"
		if err := tw.WriteHeader(&tar.Header{Name: "src/c3.txt", Typeflag: tar.TypeReg, Size: int64(len(body)), Mode: 0o644}); err != nil {
			t.Fatal(err)
		}
		_, _ = io.WriteString(tw, body)
	})
	htarget := filepath.Join(f.root, "hard-out")
	r = f.run(nil, "--restore-file", htar, "--target-dir", htarget, "--yes")
	mustCode(t, r, 0, "restore out-of-order chained hardlinks")
	for _, n := range []string{"a2.txt", "b1.txt", "c3.txt"} {
		fi, err := os.Stat(filepath.Join(htarget, n))
		if err != nil || !fi.Mode().IsRegular() {
			t.Fatalf("hardlink %s missing: %v", n, err)
		}
	}
	if readFileString(t, filepath.Join(htarget, "a2.txt")) != "hard chain\n" {
		t.Errorf("hardlink chain content mismatch")
	}
	fi1, _ := os.Stat(filepath.Join(htarget, "a2.txt"))
	fi2, _ := os.Stat(filepath.Join(htarget, "c3.txt"))
	if !os.SameFile(fi1, fi2) {
		t.Errorf("chained hardlinks do not share inode")
	}
}

func TestMkdirLockMissingPIDAndStaleTmpCleanup(t *testing.T) {
	f := newFixture(t)
	f.seed()
	lockDir := filepath.Join(f.bk, ".app_run.lock")
	if err := os.MkdirAll(lockDir, 0o700); err != nil {
		t.Fatal(err)
	}
	// Fresh lock directory with no pid file yet: creator is between Mkdir and writing pid.
	// Must be treated as contended, NOT immediately stolen.
	r := f.run(map[string]string{"LOCK_IMPL": "mkdir"})
	mustCode(t, r, 1, "fresh missing-pid lock dir must not be stolen")
	mustContain(t, r.all(), "another instance", "missing-pid contention message")
	if len(listArchives(t, f.bk, "app")) != 0 {
		t.Errorf("backup ran despite fresh lock dir without pid")
	}
	// A genuinely abandoned lock dir with missing pid (old mtime) is reclaimed.
	old := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(lockDir, old, old); err != nil {
		t.Fatal(err)
	}
	r = f.run(map[string]string{"LOCK_IMPL": "mkdir"})
	mustCode(t, r, 0, "old missing-pid lock dir reclaimed")
	if len(listArchives(t, f.bk, "app")) != 1 {
		t.Errorf("reclaimed lock did not produce archive")
	}
	if _, err := os.Stat(lockDir); !os.IsNotExist(err) {
		t.Errorf("lock dir not released after backup: %v", err)
	}

	// Stale run tmp dirs from SIGKILLed runs (older than 24h) are cleaned by next backup.
	staleTmp := filepath.Join(f.logs, ".app_tmp.12345")
	writeFile(t, filepath.Join(staleTmp, "decrypted.tar"), "secret plaintext", 0o600)
	if err := os.Chtimes(staleTmp, old.Add(-48*time.Hour), old.Add(-48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	// Other prefix tmp dirs must not be touched.
	otherTmp := filepath.Join(f.logs, ".other_tmp.999")
	writeFile(t, filepath.Join(otherTmp, "keep"), "x", 0o600)
	r = f.run(nil)
	mustCode(t, r, 0, "backup after stale tmp setup")
	if _, err := os.Stat(staleTmp); !os.IsNotExist(err) {
		t.Errorf("stale run tmp dir not cleaned: %v", err)
	}
	if _, err := os.Stat(otherTmp); err != nil {
		t.Errorf("other prefix tmp dir should be kept: %v", err)
	}
}

func TestSecondSignalEscalatesToImmediateExit(t *testing.T) {
	f := newFixture(t)
	f.seed()
	marker := filepath.Join(f.root, "ignoring-hook-started")
	// Unique sleep duration so cleanup can find an orphaned process if a run fails.
	sleepArg := fmt.Sprintf("31.%03d", time.Now().UnixNano()%1000)
	t.Cleanup(func() {
		for _, pid := range matchingProcCmdlines("sleep\x00" + sleepArg + "\x00") {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})
	cmd := exec.Command(f.bin)
	cmd.Dir = f.cwd
	cmd.Env = envSlice(f.env(map[string]string{
		"PRE_BACKUP_COMMAND": "touch " + marker + "; trap '' TERM; exec sleep " + sleepArg,
	}))
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waitForFileContains(t, marker, "", 5*time.Second)
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	time.Sleep(400 * time.Millisecond)
	tSecond := time.Now()
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		elapsed := time.Since(tSecond)
		code := 0
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		}
		if code != 143 {
			t.Errorf("exit code after second SIGTERM = %d, want 143", code)
		}
		if elapsed > 2*time.Second {
			t.Errorf("second SIGTERM took %v to terminate process (expected prompt exit)", elapsed)
		}
	case <-time.After(4 * time.Second):
		_ = cmd.Process.Kill()
		<-done
		t.Fatal("process ignored second SIGTERM while hook ignored SIGTERM")
	}
}

func matchingProcCmdlines(exact string) []int {
	procs, err := filepath.Glob("/proc/[0-9]*/cmdline")
	if err != nil {
		return nil
	}
	var pids []int
	for _, p := range procs {
		b, err := os.ReadFile(p)
		if err != nil || string(b) != exact {
			continue
		}
		pid, err := strconv.Atoi(filepath.Base(filepath.Dir(p)))
		if err == nil && pid != os.Getpid() {
			pids = append(pids, pid)
		}
	}
	return pids
}

// ---------------------------------------------------------------------------
// New feature tests
// ---------------------------------------------------------------------------

type listJSONOutput struct {
	Archive  string            `json:"archive"`
	Manifest map[string]string `json:"manifest"`
	Entries  []struct {
		Name     string `json:"name"`
		Mode     string `json:"mode"`
		Type     string `json:"type"`
		Size     int64  `json:"size"`
		ModTime  string `json:"mod_time"`
		Uid      int    `json:"uid"`
		Gid      int    `json:"gid"`
		Linkname string `json:"linkname"`
	} `json:"entries"`
}

type verifyJSONOutput struct {
	OK      bool `json:"ok"`
	Checked int  `json:"checked"`
	Failed  int  `json:"failed"`
	Results []struct {
		Archive string `json:"archive"`
		OK      bool   `json:"ok"`
		Error   string `json:"error"`
	} `json:"results"`
}

func TestVerifyFileAndJSONModes(t *testing.T) {
	f := newFixture(t)
	f.seed()
	mustCode(t, f.run(nil), 0, "seed")
	arc := listArchives(t, f.bk, "app")[0]

	// Copy archive and sidecars outside BACKUP_DIR; prefix differs.
	extDir := filepath.Join(f.root, "external-verification")
	external := filepath.Join(extDir, filepath.Base(arc))
	copyFile(t, arc, external, 0o600)
	copyFile(t, arc+".sha256", external+".sha256", 0o600)
	copyFile(t, arc+".manifest", external+".manifest", 0o600)

	r := f.run(map[string]string{"BACKUP_DIR": filepath.Join(f.root, "nonexistent-bk"), "BACKUP_PREFIX": "other"}, "--verify-file", external)
	mustCode(t, r, 0, "verify-file external OK")
	mustContain(t, r.stdout, "OK    "+external, "verify-file OK output")

	r = f.run(map[string]string{"BACKUP_DIR": filepath.Join(f.root, "nonexistent-bk"), "BACKUP_PREFIX": "other"}, "--verify-file", external, "--json")
	mustCode(t, r, 0, "verify-file JSON OK")
	var vj verifyJSONOutput
	decodeJSON(t, r.stdout, &vj)
	if !vj.OK || vj.Checked != 1 || vj.Failed != 0 || len(vj.Results) != 1 || !vj.Results[0].OK || vj.Results[0].Archive != external {
		t.Errorf("unexpected verify-file JSON: %+v", vj)
	}

	// Corrupt external archive while leaving sidecar: checksum mismatch.
	writeFile(t, external, "corrupted", 0o600)
	r = f.run(nil, "--verify-file", external, "--json")
	mustCode(t, r, 1, "verify-file corrupt JSON")
	vj = verifyJSONOutput{}
	decodeJSON(t, r.stdout, &vj)
	if vj.OK || vj.Failed != 1 || len(vj.Results) != 1 || vj.Results[0].OK {
		t.Errorf("corrupt verify-file JSON = %+v", vj)
	}

	// Missing external file -> clean error.
	r = f.run(nil, "--verify-file", filepath.Join(f.root, "no-such-archive.tar.gz"))
	mustCode(t, r, 1, "verify-file missing")
	mustContain(t, r.all(), "archive not found:", "verify-file missing message")

	// CLI conflicts and validation.
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--verify-file"}, "requires a value"},
		{[]string{"--verify-file="}, "requires a non-empty value"},
		{[]string{"--verify-file", "x", "--verify-all"}, "conflicts"},
		{[]string{"--verify-all", "--verify-file", "x"}, "conflicts"},
		{[]string{"--verify-file", "x", "--verify"}, "conflicts"},
		{[]string{"--verify", "--verify-file", "x"}, "conflicts"},
		{[]string{"--json"}, "--json is only supported"},
		{[]string{"--json", "--restore-latest"}, "--json is only supported"},
	} {
		rc := f.run(nil, tc.args...)
		if rc.code != 2 {
			t.Errorf("args %v: code = %d, want 2\n%s", tc.args, rc.code, rc.all())
		}
		mustContain(t, rc.all(), tc.want, fmt.Sprintf("CLI check %v", tc.args))
	}

	// --list --json
	r = f.run(nil, "--list", "--json")
	mustCode(t, r, 0, "--list --json")
	var lj listJSONOutput
	decodeJSON(t, r.stdout, &lj)
	if lj.Archive != arc {
		t.Errorf("list json archive = %q, want %q", lj.Archive, arc)
	}
	if lj.Manifest["ENTRIES"] != "5" {
		t.Errorf("list json manifest ENTRIES = %q", lj.Manifest["ENTRIES"])
	}
	foundA, foundLink := false, false
	for _, e := range lj.Entries {
		switch e.Name {
		case "src/a.txt":
			foundA = e.Type == "file" && e.Size == int64(len("hello world\n")) && strings.HasPrefix(e.Mode, "-rw")
		case "src/link.txt":
			foundLink = e.Type == "symlink" && e.Linkname == "a.txt"
		}
	}
	if !foundA || !foundLink {
		t.Errorf("list json entries missing expected file/symlink metadata: foundA=%v foundLink=%v", foundA, foundLink)
	}
	r = f.run(nil, "--list-file", arc, "--json")
	mustCode(t, r, 0, "--list-file --json")
	lj = listJSONOutput{}
	decodeJSON(t, r.stdout, &lj)
	if len(lj.Entries) == 0 {
		t.Error("list-file json returned no entries")
	}

	// --verify-all --json emits pure JSON on stdout even when one archive fails.
	time.Sleep(1100 * time.Millisecond)
	mustCode(t, f.run(nil), 0, "second backup")
	all := listArchives(t, f.bk, "app")
	if len(all) != 2 {
		t.Fatalf("expected 2 archives, got %v", all)
	}
	// Corrupt the older one without sidecar so checksum sidecar doesn't mask data error, or keep sidecar for checksum fail.
	writeFile(t, all[0], "corrupted-old", 0o600)
	r = f.run(nil, "--verify-all", "--json")
	mustCode(t, r, 1, "verify-all --json with failure")
	var va verifyJSONOutput
	decodeJSON(t, r.stdout, &va)
	if va.OK || va.Checked != 2 || va.Failed != 1 || len(va.Results) != 2 {
		t.Errorf("verify-all JSON summary wrong: %+v", va)
	}
}

func TestExcludeCLIFlag(t *testing.T) {
	f := newFixture(t)
	f.seed()
	writeFile(t, filepath.Join(f.src, "debug.log"), "log1\n", 0o644)
	writeFile(t, filepath.Join(f.src, "sub", "trace.log"), "log2\n", 0o644)

	r := f.run(map[string]string{"EXCLUDE_PATTERNS": "*.tmp"}, "--exclude", "*.log", "--exclude", "sub/*.txt")
	mustCode(t, r, 0, "backup with --exclude")
	arc := listArchives(t, f.bk, "app")[0]
	names := tarNames(listTar(t, arc))
	for _, bad := range []string{"src/debug.log", "src/sub/trace.log", "src/sub/b.txt"} {
		if containsName(names, bad) {
			t.Errorf("--exclude failed to exclude %s (entries=%v)", bad, names)
		}
	}
	if !containsName(names, "src/a.txt") {
		t.Errorf("--exclude excluded unrelated a.txt: %v", names)
	}

	// Dry-run mentions CLI excludes and does not create archives.
	r = f.run(nil, "--exclude", "*.log", "--dry-run")
	mustCode(t, r, 0, "--exclude --dry-run")
	mustContain(t, r.all(), "*.log", "dry-run CLI exclude")

	// Invalid combinations.
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--exclude"}, "requires a value"},
		{[]string{"--exclude="}, "requires a non-empty value"},
		{[]string{"--exclude", "*.log", "--list"}, "only supported"},
		{[]string{"--exclude", "*.log", "--restore-latest"}, "only supported"},
		{[]string{"--exclude", "*.log", "--verify"}, "only supported"},
	} {
		r := f.run(nil, tc.args...)
		if r.code != 2 {
			t.Errorf("args %v: code=%d want 2\n%s", tc.args, r.code, r.all())
		}
		mustContain(t, r.all(), tc.want, "exclude CLI error")
	}
}

func TestHookTimeoutSeconds(t *testing.T) {
	f := newFixture(t)
	f.seed()

	// Config validation.
	r := f.run(map[string]string{"HOOK_TIMEOUT_SECONDS": "abc"})
	mustCode(t, r, 1, "HOOK_TIMEOUT_SECONDS=abc")
	mustContain(t, r.all(), "HOOK_TIMEOUT_SECONDS", "timeout config error")
	r = f.run(map[string]string{"HOOK_TIMEOUT_SECONDS": "-1"})
	mustCode(t, r, 1, "HOOK_TIMEOUT_SECONDS=-1")

	// Help documents new options.
	r = f.run(nil, "--help")
	mustCode(t, r, 0, "help")
	for _, s := range []string{"HOOK_TIMEOUT_SECONDS", "--verify-file", "--exclude"} {
		mustContain(t, r.stdout, s, "help documents "+s)
	}

	// A critical PRE_BACKUP hook whose TERM trap exits 0 must still fail on timeout (exit code 124 semantics).
	sleepArg := fmt.Sprintf("27.%03d", time.Now().UnixNano()%1000)
	t.Cleanup(func() {
		for _, pid := range matchingProcCmdlines("sleep\x00" + sleepArg + "\x00") {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})
	marker := filepath.Join(f.root, "fail-hook-marker")
	start := time.Now()
	r = f.run(map[string]string{
		"HOOK_TIMEOUT_SECONDS": "1",
		"PRE_BACKUP_COMMAND":   "trap 'exit 0' TERM; sleep " + sleepArg,
		"ON_FAILURE_COMMAND":   "echo \"$FAILURE_MODE\" > " + marker,
	})
	elapsed := time.Since(start)
	mustCode(t, r, 1, "timed-out PRE_BACKUP hook aborts backup even when trap exits 0")
	mustContain(t, r.all(), "timed out after 1s", "timeout log message")
	mustContain(t, r.all(), "exit code: 124", "timeout exit code 124")
	if elapsed > 8*time.Second {
		t.Errorf("timeout took too long: %v", elapsed)
	}
	if len(listArchives(t, f.bk, "app")) != 0 {
		t.Error("timed-out backup produced archive")
	}
	if got := readFileString(t, marker); strings.TrimSpace(got) != "backup" {
		t.Errorf("ON_FAILURE hook did not run after timeout: %q", got)
	}
	mustContain(t, readFileString(t, filepath.Join(f.logs, ".app.status")), "RESULT=failure", "status after timeout")

	// Non-critical POST_BACKUP timeout under STRICT_HOOKS=critical warns but backup succeeds.
	f2 := newFixture(t)
	f2.seed()
	sleepArg2 := fmt.Sprintf("26.%03d", time.Now().UnixNano()%1000)
	t.Cleanup(func() {
		for _, pid := range matchingProcCmdlines("sleep\x00" + sleepArg2 + "\x00") {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})
	r = f2.run(map[string]string{
		"HOOK_TIMEOUT_SECONDS": "1",
		"POST_BACKUP_COMMAND":  "trap 'exit 7' TERM; sleep " + sleepArg2,
	})
	mustCode(t, r, 0, "non-critical POST_BACKUP timeout does not abort under STRICT_HOOKS=critical")
	mustContain(t, r.all(), "timed out after 1s", "POST_BACKUP timeout warning")
	if len(listArchives(t, f2.bk, "app")) != 1 {
		t.Errorf("expected 1 archive after non-critical timeout")
	}

	// STOP_COMMAND timeout triggers failure path and attempts START_COMMAND to recover service.
	f3 := newFixture(t)
	f3.seed()
	seq := filepath.Join(f3.root, "service-seq")
	sleepArg3 := fmt.Sprintf("25.%03d", time.Now().UnixNano()%1000)
	t.Cleanup(func() {
		for _, pid := range matchingProcCmdlines("sleep\x00" + sleepArg3 + "\x00") {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})
	r = f3.run(map[string]string{
		"HOOK_TIMEOUT_SECONDS": "1",
		"STOP_COMMAND":         "echo stop >> " + seq + "; trap 'exit 0' TERM; sleep " + sleepArg3,
		"START_COMMAND":        "echo start >> " + seq,
	})
	mustCode(t, r, 1, "STOP_COMMAND timeout fails backup")
	if got := strings.Fields(readFileString(t, seq)); strings.Join(got, " ") != "stop start" {
		t.Errorf("expected service start attempted after stop timeout, seq=%v", got)
	}
	if len(listArchives(t, f3.bk, "app")) != 0 {
		t.Errorf("STOP_COMMAND timeout should not create archive")
	}
}

func TestEncryptedArchiveDecryptedOncePerRun(t *testing.T) {
	realGPG, err := exec.LookPath("gpg")
	if err != nil {
		t.Skip("gpg not installed")
	}
	f := newFixture(t)
	f.seed()
	wrapDir := filepath.Join(f.root, "gpg-wrap")
	counter := filepath.Join(f.root, "gpg-decrypt-count")
	script := "#!/bin/sh\n" +
		"for a in \"$@\"; do\n" +
		"  if [ \"$a\" = \"--decrypt\" ]; then echo x >> \"$GPG_COUNT_FILE\"; break; fi\n" +
		"done\n" +
		"exec " + realGPG + " \"$@\"\n"
	writeFile(t, filepath.Join(wrapDir, "gpg"), script, 0o755)

	pass := filepath.Join(f.root, "pass.txt")
	writeFile(t, pass, "top-secret-pass\n", 0o600)
	gpgEnv := map[string]string{
		"PATH":                wrapDir + string(os.PathListSeparator) + os.Getenv("PATH"),
		"GPG_COUNT_FILE":      counter,
		"GPG_PASSPHRASE_FILE": pass,
		"COMPRESSOR":          "none",
	}
	mustCode(t, f.run(gpgEnv), 0, "encrypted backup")
	archives := listArchives(t, f.bk, "app")
	if len(archives) != 1 || !strings.HasSuffix(archives[0], ".gpg") {
		t.Fatalf("expected .gpg archive, got %v", archives)
	}
	countDecrypts := func() int {
		if _, err := os.Stat(counter); os.IsNotExist(err) {
			return 0
		}
		return len(strings.Fields(readFileString(t, counter)))
	}
	resetCounter := func() {
		writeFile(t, counter, "", 0o600)
	}

	resetCounter()
	mustCode(t, f.run(gpgEnv, "--verify"), 0, "encrypted verify")
	if n := countDecrypts(); n != 1 {
		t.Errorf("--verify decrypted archive %d times, want 1 (cached plaintext)", n)
	}

	resetCounter()
	target := filepath.Join(f.root, "gpg-dec-target")
	mustCode(t, f.run(gpgEnv, "--restore-latest", "--target-dir", target, "--yes"), 0, "encrypted restore")
	if n := countDecrypts(); n != 1 {
		t.Errorf("--restore-latest decrypted archive %d times, want 1 (cached plaintext)", n)
	}
	if got := readFileString(t, filepath.Join(target, "a.txt")); got != "hello world\n" {
		t.Errorf("restored encrypted content = %q", got)
	}
	// Cached plaintext and run temp dir must be cleaned on exit.
	tmps, _ := filepath.Glob(filepath.Join(f.logs, ".app_tmp.*"))
	if len(tmps) != 0 {
		t.Errorf("run temp directories left behind after encrypted run: %v", tmps)
	}
}

// TestVerifyRejectsZipDataCorruptionWithMatchingSidecar checks a crafted
func TestVerifyRejectsZipDataCorruptionWithMatchingSidecar(t *testing.T) {
	f := newFixture(t)
	f.seed()
	mustCode(t, f.run(map[string]string{"ARCHIVE_FORMAT": "zip"}), 0, "zip seed")
	arc := listArchives(t, f.bk, "app")[0]
	data, err := os.ReadFile(arc)
	if err != nil {
		t.Fatal(err)
	}
	// Flip a byte inside a regular file member's compressed data stream so the
	// deflate/CRC32 check during full read must detect the corruption (flipping
	// bytes in headers or central directory extra fields would not be covered).
	zr, err := zip.OpenReader(arc)
	if err != nil {
		t.Fatal(err)
	}
	var targetF *zip.File
	for _, zf := range zr.File {
		if zf.Mode().IsRegular() && zf.UncompressedSize64 > 0 {
			if targetF == nil || zf.UncompressedSize64 > targetF.UncompressedSize64 {
				targetF = zf
			}
		}
	}
	if targetF == nil {
		_ = zr.Close()
		t.Fatal("no non-empty regular member in test zip")
	}
	off, err := targetF.DataOffset()
	_ = zr.Close()
	if err != nil {
		t.Fatal(err)
	}
	data[off] ^= 0xFF
	writeFile(t, arc, string(data), 0o600)
	writeFile(t, arc+".sha256", sha256HexFile(t, arc)+"  "+filepath.Base(arc)+"\n", 0o600)
	r := f.run(map[string]string{"ARCHIVE_FORMAT": "zip"}, "--verify")
	mustCode(t, r, 1, "zip corruption with matching sidecar must fail verify")
	mustContain(t, r.stderr, "FAIL  "+arc, "zip verify fail line")
	r = f.run(map[string]string{"ARCHIVE_FORMAT": "zip"}, "--verify", "--json")
	mustCode(t, r, 1, "zip corruption verify --json")
	var vj verifyJSONOutput
	decodeJSON(t, r.stdout, &vj)
	if vj.OK || vj.Failed != 1 {
		t.Errorf("verify --json for corrupt zip = %+v", vj)
	}
}
