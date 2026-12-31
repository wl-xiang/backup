package e2e

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

type diffJSON struct {
	OK        bool   `json:"ok"`
	Identical bool   `json:"identical"`
	Archive   string `json:"archive"`
	Target    string `json:"target"`
	Mode      string `json:"mode"`
	Summary   struct {
		Create    int `json:"create"`
		Update    int `json:"update"`
		Delete    int `json:"delete"`
		Unchanged int `json:"unchanged"`
	} `json:"summary"`
	Changes []struct {
		Action string `json:"action"`
		Path   string `json:"path"`
	} `json:"changes"`
}

func parseDiffJSON(t *testing.T, out string) diffJSON {
	t.Helper()
	var d diffJSON
	decodeJSON(t, out, &d)
	return d
}

func TestDiffDirectoryRestorePlanAndReadOnly(t *testing.T) {
	f := newFixture(t)
	f.seed()
	mustCode(t, f.run(nil), 0, "seed backup")
	arc := listArchives(t, f.bk, "app")[0]

	// Freshly backed-up SOURCE_DIR is identical to the latest archive.
	r := f.run(nil, "--diff", "--fail-on-diff")
	mustCode(t, r, 0, "diff identical against SOURCE_DIR")
	mustContain(t, r.stdout, "result: identical", "diff identical text")
	mustContain(t, r.stdout, "create: 0, update: 0, delete: 0, unchanged: 3", "diff summary identical")

	// Build a comparison directory matching the flattened single-top-dir layout:
	// archive entries map to a.txt, sub/b.txt, link.txt under target.
	cmpDir := filepath.Join(f.root, "cmp-target")
	writeFile(t, filepath.Join(cmpDir, "a.txt"), "hello world\n", 0o644)
	writeFile(t, filepath.Join(cmpDir, "obsolete.txt"), "old\n", 0o644)
	writeFile(t, filepath.Join(cmpDir, "subdir", "unused.log"), "log\n", 0o644)
	if err := os.Symlink("wrong-target", filepath.Join(cmpDir, "link.txt")); err != nil {
		t.Fatal(err)
	}
	// Missing: sub/b.txt. Expected: create=1 (sub/b.txt), update=1 (link.txt),
	// delete=2 (obsolete.txt, subdir/unused.log), unchanged=1 (a.txt).

	// Lock must not be needed even when an external holder locks .app.lock.
	lk, err := os.OpenFile(filepath.Join(f.bk, ".app.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(lk.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		lk.Close()
		t.Fatal(err)
	}

	missingLogs := filepath.Join(f.root, "diff-never-logs")
	env := map[string]string{"LOG_DIR": missingLogs}
	r = f.run(env, "--diff", "--target-dir", cmpDir)
	mustCode(t, r, 0, "diff with differences exits 0 by default")
	mustContain(t, r.stdout, "mode: replace", "diff mode replace")
	mustContain(t, r.stdout, "create    sub/b.txt", "diff create entry")
	mustContain(t, r.stdout, "update    link.txt", "diff update entry")
	mustContain(t, r.stdout, "delete    obsolete.txt", "diff delete entry")
	mustContain(t, r.stdout, "delete    subdir/unused.log", "diff nested delete entry")
	mustContain(t, r.stdout, "create: 1, update: 1, delete: 2, unchanged: 1", "diff summary numbers")
	mustContain(t, r.stdout, "result: differences found", "diff result text")
	if err := syscall.Flock(int(lk.Fd()), syscall.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	lk.Close()
	if _, err := os.Stat(missingLogs); !os.IsNotExist(err) {
		t.Errorf("--diff created LOG_DIR: %v", err)
	}

	// Read-only verification: cmpDir must be completely untouched by --diff.
	if got := readFileString(t, filepath.Join(cmpDir, "obsolete.txt")); got != "old\n" {
		t.Errorf("--diff modified target files (obsolete.txt=%q)", got)
	}
	if _, err := os.Stat(filepath.Join(cmpDir, "sub", "b.txt")); !os.IsNotExist(err) {
		t.Errorf("--diff created sub/b.txt in target: %v", err)
	}
	if cur, err := os.Readlink(filepath.Join(cmpDir, "link.txt")); err != nil || cur != "wrong-target" {
		t.Errorf("--diff changed symlink: cur=%q err=%v", cur, err)
	}

	// --fail-on-diff escalates differences to exit 1 while still printing report.
	r = f.run(nil, "--diff", "--target-dir", cmpDir, "--fail-on-diff")
	mustCode(t, r, 1, "--fail-on-diff with differences")
	mustContain(t, r.stdout, "result: differences found", "fail-on-diff still prints report")

	// JSON output: pure JSON on stdout, non-null changes, deterministic order.
	r = f.run(nil, "--diff", "--target-dir", cmpDir, "--json")
	mustCode(t, r, 0, "--diff --json")
	d := parseDiffJSON(t, r.stdout)
	if !d.OK || d.Identical || d.Archive != arc || d.Mode != "replace" {
		t.Errorf("unexpected diff JSON header: %+v", d)
	}
	if d.Summary.Create != 1 || d.Summary.Update != 1 || d.Summary.Delete != 2 || d.Summary.Unchanged != 1 || len(d.Changes) != 4 {
		t.Errorf("unexpected diff JSON summary/changes: %+v", d)
	}
	tjFi, err1 := os.Stat(d.Target)
	cjFi, err2 := os.Stat(cmpDir)
	if err1 != nil || err2 != nil || !os.SameFile(tjFi, cjFi) {
		t.Errorf("diff JSON target = %q, want %q", d.Target, cmpDir)
	}
	wantOrder := [][2]string{
		{"create", "sub/b.txt"},
		{"update", "link.txt"},
		{"delete", "obsolete.txt"},
		{"delete", "subdir/unused.log"},
	}
	for i, want := range wantOrder {
		if d.Changes[i].Action != want[0] || d.Changes[i].Path != want[1] {
			t.Errorf("changes[%d] = %+v, want %v", i, d.Changes[i], want)
		}
	}

	// --diff-file works with nonexistent BACKUP_DIR.
	extDir := filepath.Join(f.root, "diff-ext")
	external := filepath.Join(extDir, filepath.Base(arc))
	copyFile(t, arc, external, 0o600)
	r = f.run(map[string]string{"BACKUP_DIR": filepath.Join(f.root, "no-such-bk")}, "--diff-file", external, "--target-dir", cmpDir, "--json")
	mustCode(t, r, 0, "--diff-file independent of BACKUP_DIR")
	d = parseDiffJSON(t, r.stdout)
	if d.Archive != external || d.Summary.Create != 1 {
		t.Errorf("diff-file JSON mismatch: %+v", d)
	}

	// After an actual restore into a clean directory, --diff must report identical
	// and emit `"changes": []` (non-null slice).
	restored := filepath.Join(f.root, "diff-restored")
	mustCode(t, f.run(nil, "--restore-latest", "--target-dir", restored, "--yes"), 0, "restore to compare")
	r = f.run(nil, "--diff", "--target-dir", restored, "--fail-on-diff", "--json")
	mustCode(t, r, 0, "diff after restore must be identical")
	d = parseDiffJSON(t, r.stdout)
	if !d.Identical || d.Summary.Unchanged != 3 || d.Changes == nil || len(d.Changes) != 0 {
		t.Errorf("diff after restore JSON = %+v", d)
	}
	if !strings.Contains(r.stdout, `"changes": []`) {
		t.Errorf("expected non-null empty changes array in JSON: %s", r.stdout)
	}
}

func TestDiffPartialMergeAndCorruptionAndCLI(t *testing.T) {
	// Partial single-file backup: sibling files in parent dir are NOT marked delete.
	f := newFixture(t)
	f.seed()
	only := filepath.Join(f.src, "only.txt")
	writeFile(t, only, "new-version\n", 0o644)
	writeFile(t, filepath.Join(f.src, "sibling.txt"), "keep me\n", 0o644)
	singleEnv := map[string]string{"SOURCE_DIR": only, "BACKUP_PREFIX": "single"}
	mustCode(t, f.run(singleEnv), 0, "single file backup")

	writeFile(t, only, "old-version\n", 0o644)
	r := f.run(singleEnv, "--diff")
	mustCode(t, r, 0, "partial diff")
	mustContain(t, r.stdout, "mode: partial-merge", "partial diff mode")
	mustContain(t, r.stdout, "update    only.txt", "partial diff update")
	mustContain(t, r.stdout, "create: 0, update: 1, delete: 0, unchanged: 0", "partial diff preserves siblings")
	if strings.Contains(r.stdout, "sibling.txt") {
		t.Errorf("partial diff listed untouched sibling as changed: %s", r.stdout)
	}

	// Delete only.txt -> create action predicted.
	if err := os.Remove(only); err != nil {
		t.Fatal(err)
	}
	r = f.run(singleEnv, "--diff", "--json")
	mustCode(t, r, 0, "partial diff missing target file")
	d := parseDiffJSON(t, r.stdout)
	if d.Mode != "partial-merge" || d.Summary.Create != 1 || d.Summary.Delete != 0 || len(d.Changes) != 1 || d.Changes[0].Path != "only.txt" {
		t.Errorf("partial diff create JSON wrong: %+v", d)
	}

	// CLI validation errors (exit 2) and runtime errors (exit 1).
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--diff", "--diff-file", "x"}, "conflicts"},
		{[]string{"--diff-file", "x", "--diff"}, "conflicts"},
		{[]string{"--diff-file"}, "requires a value"},
		{[]string{"--diff-file="}, "requires a non-empty value"},
		{[]string{"--fail-on-diff"}, "only supported"},
	} {
		r := f.run(nil, tc.args...)
		if r.code != 2 {
			t.Errorf("args %v: code=%d want 2\n%s", tc.args, r.code, r.all())
		}
		mustContain(t, r.all(), tc.want, "diff CLI error")
	}
	r = f.run(map[string]string{"BACKUP_DIR": filepath.Join(f.root, "absent-bk")}, "--diff")
	mustCode(t, r, 1, "diff missing BACKUP_DIR")
	mustContain(t, r.all(), "backup directory does not exist", "diff missing BACKUP_DIR msg")
	r = f.run(nil, "--diff-file", filepath.Join(f.root, "missing-archive.tar.gz"))
	mustCode(t, r, 1, "diff-file missing archive")
	mustContain(t, r.all(), "archive not found:", "diff-file missing message")

	// Unsafe archive member rejected without touching outside target.
	badTar := filepath.Join(f.root, "unsafe-diff.tar.gz")
	bf, err := os.Create(badTar)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(bf)
	tw := tar.NewWriter(gz)
	body := []byte("evil")
	if err := tw.WriteHeader(&tar.Header{Name: "../evil-outside.txt", Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(body); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	if err := bf.Close(); err != nil {
		t.Fatal(err)
	}
	safeTarget := filepath.Join(f.root, "safe-diff-target")
	r = f.run(nil, "--diff-file", badTar, "--target-dir", safeTarget)
	mustCode(t, r, 1, "unsafe member in diff rejected")
	mustContain(t, r.all(), "unsafe member", "unsafe member error message")
	if _, err := os.Stat(filepath.Join(f.root, "evil-outside.txt")); !os.IsNotExist(err) {
		t.Errorf("unsafe member escaped target directory: %v", err)
	}

	// Zip corruption is caught by --diff because bodies are streamed (CRC32 verified).
	fz := newFixture(t)
	fz.seed()
	zipEnv := map[string]string{"ARCHIVE_FORMAT": "zip"}
	mustCode(t, fz.run(zipEnv), 0, "seed zip backup")
	zFiles := listArchives(t, fz.bk, "app")
	if len(zFiles) != 1 {
		t.Fatalf("expected 1 zip archive, got %v", zFiles)
	}
	zr, err := zip.OpenReader(zFiles[0])
	if err != nil {
		t.Fatal(err)
	}
	var targetF *zip.File
	var bestSize uint64
	var dataOff int64
	for _, zf := range zr.File {
		if zf.Mode().IsRegular() && zf.UncompressedSize64 > bestSize {
			off, err := zf.DataOffset()
			if err != nil {
				t.Fatal(err)
			}
			bestSize = zf.UncompressedSize64
			targetF = zf
			dataOff = off
		}
	}
	zr.Close()
	if targetF == nil {
		t.Fatal("no regular file found in zip")
	}
	zfOpen, err := os.OpenFile(zFiles[0], os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	one := []byte{0}
	if _, err := zfOpen.ReadAt(one, dataOff); err != nil {
		t.Fatal(err)
	}
	one[0] ^= 0xFF
	if _, err := zfOpen.WriteAt(one, dataOff); err != nil {
		t.Fatal(err)
	}
	zfOpen.Close()

	// --diff verifies member CRCs directly (independent of sidecars).
	r = fz.run(zipEnv, "--diff")
	mustCode(t, r, 1, "--diff detects zip CRC corruption")
	mustContain(t, r.all(), "cannot read archive members for diff", "zip diff CRC failure message")
}

func TestDiffEncryptedArchive(t *testing.T) {
	if _, err := exec.LookPath("gpg"); err != nil {
		t.Skip("gpg not installed")
	}
	f := newFixture(t)
	f.seed()
	passFile := filepath.Join(f.root, "diff-pass.txt")
	writeFile(t, passFile, "diff-secret-pass\n", 0o600)
	env := map[string]string{"GPG_PASSPHRASE_FILE": passFile}
	mustCode(t, f.run(env), 0, "encrypted backup for diff")

	r := f.run(env, "--diff", "--fail-on-diff", "--json")
	mustCode(t, r, 0, "encrypted diff identical")
	d := parseDiffJSON(t, r.stdout)
	if !d.Identical || d.Summary.Unchanged != 3 || d.Summary.Create != 0 {
		t.Errorf("encrypted diff JSON unexpected: %+v", d)
	}
}
