package e2e

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestRestoreInteractiveModesAndSnapshot(t *testing.T) {
	f := newFixture(t)
	f.seed()
	r := f.run(nil)
	mustCode(t, r, 0, "seed backup")
	// Modify source so the restore changes something.
	writeFile(t, filepath.Join(f.src, "a.txt"), "modified after backup\n", 0o644)
	writeFile(t, filepath.Join(f.src, "newfile.txt"), "new after backup\n", 0o644)

	r = f.runStdin("y\n2\n", nil, "--restore-latest")
	mustCode(t, r, 0, "interactive restore mode 2")
	if readFileString(t, filepath.Join(f.src, "a.txt")) != "hello world\n" {
		t.Errorf("source a.txt not restored")
	}
	if _, err := os.Stat(filepath.Join(f.src, "newfile.txt")); !os.IsNotExist(err) {
		t.Errorf("full directory restore should replace target (newfile removed)")
	}
	mustContain(t, r.all(), "STOP_COMMAND not set; restoring without stopping any service", "restore service warning")
	mustContain(t, r.all(), "creating pre-restore backup:", "snapshot log")
	mustContain(t, r.all(), "pre-restore backup created", "snapshot log")
	snaps := listSnapshots(t, f.bk, "app")
	if len(snaps) != 1 {
		t.Fatalf("expected 1 snapshot, got %v", snaps)
	}
	sm := parseManifest(t, snaps[0]+".manifest")
	if sm["SOURCE_KIND"] != "dir" || sm["ENTRIES"] != "5" { // src/ + a.txt + modified newfile + link + sub/ + b.txt = 6? see below
		// entries: src/, a.txt, link.txt, newfile.txt, sub/, sub/b.txt = 6
		if sm["SOURCE_KIND"] != "dir" {
			t.Errorf("snapshot SOURCE_KIND = %q", sm["SOURCE_KIND"])
		}
	}
	if sm["ENTRIES"] != "6" {
		t.Errorf("snapshot ENTRIES = %q, want 6", sm["ENTRIES"])
	}
	se := listTar(t, snaps[0])
	foundModified := false
	for _, e := range se {
		if e.name == "src/a.txt" && string(e.body) == "modified after backup\n" {
			foundModified = true
		}
		if e.name == "src/newfile.txt" && string(e.body) == "new after backup\n" {
			foundModified = true
		}
	}
	if !foundModified {
		t.Errorf("snapshot does not contain pre-restore data")
	}
	if _, err := os.Stat(snaps[0] + ".sha256"); err != nil {
		t.Errorf("snapshot missing sidecar")
	}
	if _, err := os.Stat(snaps[0] + ".manifest"); err != nil {
		t.Errorf("snapshot missing manifest")
	}
	left, _ := filepath.Glob(f.src + ".pre_restore.*")
	if len(left) != 0 {
		t.Errorf("leftover pre_restore after restore: %v", left)
	}
	mustContain(t, r.all(), "restore completed successfully", "restore log")

	// Cancel via prompt answer.
	for _, stdin := range []string{"n\n", "", "y\n3\n", "yes\nno\n"} {
		r = f.runStdin(stdin, nil, "--restore-latest")
		mustCode(t, r, 3, "restore cancel stdin="+stdin)
		mustContain(t, r.all(), "restore cancelled by user", "cancel log")
	}

	// Mode 1 interactive: overwrite directly, no snapshot.
	f2 := newFixture(t)
	f2.seed()
	r = f2.run(nil)
	mustCode(t, r, 0, "mode1 seed")
	writeFile(t, filepath.Join(f2.src, "a.txt"), "changed\n", 0o644)
	r = f2.runStdin("yes\n1\n", nil, "--restore-latest")
	mustCode(t, r, 0, "interactive mode 1")
	if readFileString(t, filepath.Join(f2.src, "a.txt")) != "hello world\n" {
		t.Errorf("mode1 restore failed")
	}
	if snaps := listSnapshots(t, f2.bk, "app"); len(snaps) != 0 {
		t.Errorf("mode1 should not create snapshot, got %v", snaps)
	}
}

func TestRestoreHooksServiceAndSnapshotDisabled(t *testing.T) {
	f := newFixture(t)
	f.seed()
	r := f.run(nil)
	mustCode(t, r, 0, "seed")
	seq := filepath.Join(f.root, "seq.txt")
	env := map[string]string{
		"PRE_RESTORE_COMMAND":  "echo pre_restore >> " + seq,
		"STOP_COMMAND":         "echo stop >> " + seq,
		"START_COMMAND":        "echo start >> " + seq,
		"POST_RESTORE_COMMAND": "echo post_restore >> " + seq,
	}
	writeFile(t, filepath.Join(f.src, "a.txt"), "changed\n", 0o644)
	r = f.runStdin("y\n2\n", env, "--restore-latest")
	mustCode(t, r, 0, "restore hooks/services")
	if got := readFileString(t, seq); got != "pre_restore\nstop\nstart\npost_restore\n" {
		t.Errorf("restore sequence = %q", got)
	}
	mustContain(t, r.all(), "restore completed successfully", "restore log")

	// MAX_PRE_RESTORE_SNAPSHOTS=0 disables snapshot with warning.
	f2 := newFixture(t)
	f2.seed()
	mustCode(t, f2.run(nil), 0, "seed")
	r = f2.run(map[string]string{"MAX_PRE_RESTORE_SNAPSHOTS": "0"}, "--restore-latest", "--yes")
	mustCode(t, r, 0, "snapshot disabled restore")
	mustContain(t, r.all(), "MAX_PRE_RESTORE_SNAPSHOTS is 0; skipping the pre-restore snapshot", "snapshot disabled")
	if snaps := listSnapshots(t, f2.bk, "app"); len(snaps) != 0 {
		t.Errorf("snapshot disabled but got %v", snaps)
	}

	// POST_RESTORE failure aborts.
	f3 := newFixture(t)
	f3.seed()
	mustCode(t, f3.run(nil), 0, "seed")
	r = f3.run(map[string]string{"POST_RESTORE_COMMAND": "exit 2"}, "--restore-latest", "--yes")
	mustCode(t, r, 1, "post_restore failure")
	mustContain(t, r.all(), "required hook POST_RESTORE failed; aborting", "post_restore failure")
	mustContain(t, r.all(), "post-restore hook failed", "post_restore failure")

	// PRE_RESTORE failure aborts before modifying source.
	f4 := newFixture(t)
	f4.seed()
	mustCode(t, f4.run(nil), 0, "seed")
	writeFile(t, filepath.Join(f4.src, "a.txt"), "keep me\n", 0o644)
	r = f4.run(map[string]string{"PRE_RESTORE_COMMAND": "exit 7"}, "--restore-latest", "--yes")
	mustCode(t, r, 1, "pre_restore failure")
	mustContain(t, r.all(), "required hook PRE_RESTORE failed; aborting", "pre_restore failure")
	mustContain(t, r.all(), "pre-restore hook failed; aborting restore", "pre_restore failure")
	if readFileString(t, filepath.Join(f4.src, "a.txt")) != "keep me\n" {
		t.Errorf("pre_restore failure modified source")
	}

	// Target differs: service/hooks skipped by default.
	f5 := newFixture(t)
	f5.seed()
	mustCode(t, f5.run(nil), 0, "seed")
	seq5 := filepath.Join(f5.root, "seq.txt")
	env5 := map[string]string{
		"PRE_RESTORE_COMMAND":  "echo pre_restore >> " + seq5,
		"STOP_COMMAND":         "echo stop >> " + seq5,
		"START_COMMAND":        "echo start >> " + seq5,
		"POST_RESTORE_COMMAND": "echo post_restore >> " + seq5,
	}
	target := filepath.Join(f5.root, "other")
	r = f5.run(env5, "--restore-latest", "--target-dir", target, "--yes")
	mustCode(t, r, 0, "restore alternate target")
	mustContain(t, r.all(), "restore target differs from configured SOURCE_DIR; service commands and hooks skipped", "manage skipped")
	if _, err := os.Stat(seq5); !os.IsNotExist(err) {
		t.Errorf("hooks/services ran despite alternate target")
	}
	mustContain(t, readFileString(t, filepath.Join(f5.logs, ".app.status")), "RESULT=success", "status unchanged")

	// MANAGE_SERVICE_FOR_TARGET=1 forces hooks/service for alternate target.
	seq5b := filepath.Join(f5.root, "seq2.txt")
	env5["MANAGE_SERVICE_FOR_TARGET"] = "1"
	env5["PRE_RESTORE_COMMAND"] = "echo pre_restore >> " + seq5b
	env5["STOP_COMMAND"] = "echo stop >> " + seq5b
	env5["START_COMMAND"] = "echo start >> " + seq5b
	env5["POST_RESTORE_COMMAND"] = "echo post_restore >> " + seq5b
	target2 := filepath.Join(f5.root, "other2")
	r = f5.run(env5, "--restore-latest", "--target-dir", target2, "--yes")
	mustCode(t, r, 0, "restore alternate target managed")
	if got := readFileString(t, seq5b); got != "pre_restore\nstop\nstart\npost_restore\n" {
		t.Errorf("managed alternate target sequence = %q", got)
	}
}

func TestRestoreGuardsLeftoverAndDryRun(t *testing.T) {
	f := newFixture(t)
	f.seed()
	mustCode(t, f.run(nil), 0, "seed backup")

	// Root.
	r := f.run(nil, "--restore-latest", "--target-dir", "/", "--yes")
	mustCode(t, r, 1, "restore to root")
	mustContain(t, r.all(), "refusing to restore to root directory", "root guard")

	// Top-level directory.
	r = f.run(nil, "--restore-latest", "--target-dir", "/tmp", "--yes")
	mustCode(t, r, 1, "restore to top-level")
	mustContain(t, r.all(), "refusing to restore into top-level directory: /tmp", "top-level guard")
	r = f.run(map[string]string{"ALLOW_TOP_LEVEL_RESTORE": "1"}, "--restore-latest", "--target-dir", "/opt", "--dry-run")
	mustCode(t, r, 0, "top-level allowed dry-run")
	mustContain(t, r.all(), "dry-run: restore would run", "top-level dry-run")

	// System directory direct child.
	r = f.run(nil, "--restore-latest", "--target-dir", "/etc/nginx-backup-test", "--yes")
	mustCode(t, r, 1, "system dir guard")
	mustContain(t, r.all(), "refusing to restore into system directory: /etc/nginx-backup-test", "system guard")
	r = f.run(map[string]string{"ALLOW_SYSTEM_DIR_RESTORE": "1"}, "--restore-latest", "--target-dir", "/etc/nginx-backup-test", "--dry-run")
	mustCode(t, r, 0, "system dir allowed dry-run")
	r = f.run(nil, "--restore-latest", "--target-dir", "/etc/nginx/conf.d-backup-test", "--dry-run")
	mustCode(t, r, 0, "system subdir allowed dry-run")

	// Target contains BACKUP_DIR.
	r = f.run(nil, "--restore-latest", "--target-dir", f.root, "--yes")
	mustCode(t, r, 1, "contains backup dir")
	mustContain(t, r.all(), "refusing to restore into "+f.root+": it contains BACKUP_DIR", "backup dir guard")

	// Leftover from interrupted restore blocks.
	leftover := f.src + ".pre_restore.999"
	writeFile(t, leftover, "x", 0o600)
	r = f.run(nil, "--restore-latest", "--yes")
	mustCode(t, r, 1, "leftover guard")
	mustContain(t, r.all(), "found leftover from an interrupted restore: "+leftover, "leftover guard")
	_ = os.Remove(leftover)

	// Dry-run restore does not modify source or write logs.
	prevLogs, _ := filepath.Glob(filepath.Join(f.logs, "app_restore_*.log"))
	writeFile(t, filepath.Join(f.src, "a.txt"), "changed\n", 0o644)
	r = f.run(nil, "--restore-latest", "--dry-run", "--yes")
	mustCode(t, r, 0, "dry-run restore")
	mustContain(t, r.stdout, "dry-run: restore would run", "dry-run restore")
	mustContain(t, r.stdout, "expanded size  :", "dry-run restore")
	mustContain(t, r.stdout, "service manage : 1", "dry-run restore")
	if readFileString(t, filepath.Join(f.src, "a.txt")) != "changed\n" {
		t.Errorf("dry-run restore modified source")
	}
	if logs, _ := filepath.Glob(filepath.Join(f.logs, "app_restore_*.log")); len(logs) != len(prevLogs) {
		t.Errorf("dry-run restore wrote log: %v (before %v)", logs, prevLogs)
	}
	if snaps := listSnapshots(t, f.bk, "app"); len(snaps) != 0 {
		t.Errorf("dry-run restore created snapshot: %v", snaps)
	}

	// Partial archive is allowed to restore into a directory containing backups.
	f2 := newFixture(t)
	writeFile(t, filepath.Join(f2.src, "only.txt"), "data\n", 0o644)
	env2 := map[string]string{"SOURCE_DIR": filepath.Join(f2.src, "only.txt"), "BACKUP_PREFIX": "p"}
	mustCode(t, f2.run(env2), 0, "partial seed")
	r = f2.run(env2, "--restore-latest", "--target-dir", f2.root, "--dry-run")
	mustCode(t, r, 0, "partial guard skips nesting")
	mustContain(t, r.all(), "dry-run: restore would run", "partial dry-run")
}

func TestRestoreArchiveSelectionAndCorruption(t *testing.T) {
	f := newFixture(t)
	f.seed()
	mustCode(t, f.run(nil), 0, "backup A")
	archivesA := listArchives(t, f.bk, "app")
	if len(archivesA) != 1 {
		t.Fatal("no archive A")
	}
	aPath := archivesA[0]
	time.Sleep(1100 * time.Millisecond)
	writeFile(t, filepath.Join(f.src, "a.txt"), "version B\n", 0o644)
	mustCode(t, f.run(nil), 0, "backup B")
	archivesB := listArchives(t, f.bk, "app")
	if len(archivesB) != 2 {
		t.Fatal("no archive B")
	}
	var bPath string
	for _, p := range archivesB {
		if p != aPath {
			bPath = p
		}
	}

	// Corrupt B without updating sidecar: restore-latest should skip it and use A.
	writeFile(t, bPath, "corrupted", 0o600)
	target := filepath.Join(f.root, "t1")
	r := f.run(nil, "--restore-latest", "--target-dir", target, "--yes")
	mustCode(t, r, 0, "fallback on checksum mismatch")
	mustContain(t, r.all(), "skipping archive with checksum mismatch: "+bPath, "fallback warning")
	if readFileString(t, filepath.Join(target, "a.txt")) != "hello world\n" {
		t.Errorf("fallback did not restore older archive content")
	}

	// --restore-file refuses the corrupted archive due to checksum mismatch.
	t2 := filepath.Join(f.root, "t2")
	r = f.run(nil, "--restore-file", bPath, "--target-dir", t2, "--yes")
	mustCode(t, r, 1, "restore-file checksum mismatch")
	mustContain(t, r.all(), "checksum mismatch for restore archive: "+bPath, "restore-file checksum")
	if _, err := os.Stat(t2); err == nil {
		t.Errorf("corrupted restore-file created target")
	}

	// Corrupt archive without sidecar: fallback on unreadable warning.
	_ = os.Remove(bPath + ".sha256")
	r = f.run(nil, "--restore-latest", "--target-dir", filepath.Join(f.root, "t3"), "--yes")
	mustCode(t, r, 0, "fallback on unreadable")
	mustContain(t, r.all(), "skipping unreadable archive: "+bPath, "unreadable warn")
	// --restore-file on unreadable archive without sidecar.
	r = f.run(nil, "--restore-file", bPath, "--target-dir", filepath.Join(f.root, "t4"), "--yes")
	mustCode(t, r, 1, "restore-file unreadable")
	mustContain(t, r.all(), "backup archive is corrupt or unreadable: "+bPath, "restore-file unreadable")
	// Nonexistent restore-file.
	r = f.run(nil, "--restore-file", filepath.Join(f.root, "nope.tar.gz"), "--yes")
	mustCode(t, r, 1, "restore-file missing")
	mustContain(t, r.all(), "restore archive not found:", "restore-file missing")

	// No readable archive at all.
	_ = os.Remove(aPath)
	r = f.run(nil, "--restore-latest", "--yes")
	mustCode(t, r, 1, "no readable archive")
	mustContain(t, r.all(), "no readable backup archive found in "+f.bk+" (prefix: app)", "no archive")

	// Relative --restore-file resolves against cwd.
	f2 := newFixture(t)
	f2.seed()
	mustCode(t, f2.run(nil), 0, "rel restore seed")
	arch := listArchives(t, f2.bk, "app")[0]
	copyFile(t, arch, filepath.Join(f2.cwd, "rel.tar.gz"), 0o600)
	copyFile(t, arch+".sha256", filepath.Join(f2.cwd, "rel.tar.gz.sha256"), 0o600)
	copyFile(t, arch+".manifest", filepath.Join(f2.cwd, "rel.tar.gz.manifest"), 0o600)
	r = f2.run(nil, "--restore-file", "rel.tar.gz", "--target-dir", "relout", "--yes")
	mustCode(t, r, 0, "relative restore-file")
	if readFileString(t, filepath.Join(f2.cwd, "relout", "a.txt")) != "hello world\n" {
		t.Errorf("relative restore-file content wrong")
	}

	// --list-file relative and missing.
	r = f2.run(nil, "--list-file", "rel.tar.gz")
	mustCode(t, r, 0, "list-file relative")
	mustContain(t, r.stdout, "--- manifest ---", "list-file")
	mustContain(t, r.stdout, "--- contents ---", "list-file")
	r = f2.run(nil, "--list-file", "missing.tar.gz")
	mustCode(t, r, 1, "list-file missing")
	mustContain(t, r.all(), "archive not found:", "list-file missing")
	// --list without manifest still prints contents.
	_ = os.Remove(arch + ".manifest")
	r = f2.run(nil, "--list")
	mustCode(t, r, 0, "list without manifest")
	mustNotContain(t, r.stdout, "--- manifest ---", "list without manifest")
	mustContain(t, r.stdout, "src/a.txt", "list contents")
}

func TestRestorePartialFailureKeepsTarget(t *testing.T) {
	f := newFixture(t)
	writeFile(t, filepath.Join(f.src, "only.txt"), "new data\n", 0o644)
	env := map[string]string{"SOURCE_DIR": filepath.Join(f.src, "only.txt"), "BACKUP_PREFIX": "p"}
	mustCode(t, f.run(env), 0, "partial backup")
	target := filepath.Join(f.root, "merge")
	// A directory with the file's name blocks the merge.
	writeFile(t, filepath.Join(target, "only.txt", "inside.txt"), "dir data\n", 0o644)
	writeFile(t, filepath.Join(target, "other.txt"), "keep\n", 0o644)
	r := f.run(env, "--restore-latest", "--target-dir", target, "--yes")
	mustCode(t, r, 1, "partial conflict")
	mustContain(t, r.all(), "refusing to overwrite directory with a file:", "partial conflict")
	if readFileString(t, filepath.Join(target, "only.txt", "inside.txt")) != "dir data\n" {
		t.Errorf("partial failure damaged existing directory")
	}
	if readFileString(t, filepath.Join(target, "other.txt")) != "keep\n" {
		t.Errorf("partial failure damaged unrelated file")
	}
	leftovers, _ := filepath.Glob(filepath.Join(f.root, ".p_restore*"))
	if len(leftovers) != 0 {
		t.Errorf("partial failure left temp dirs: %v", leftovers)
	}
	// Remove blocker and retry succeeds.
	if err := os.RemoveAll(filepath.Join(target, "only.txt")); err != nil {
		t.Fatal(err)
	}
	r = f.run(env, "--restore-latest", "--target-dir", target, "--yes")
	mustCode(t, r, 0, "partial retry")
	if readFileString(t, filepath.Join(target, "only.txt")) != "new data\n" {
		t.Errorf("partial retry content wrong")
	}
}

func TestRestoreSnapshotRetentionAndLogRetention(t *testing.T) {
	f := newFixture(t)
	f.seed()
	env := map[string]string{"MAX_PRE_RESTORE_SNAPSHOTS": "1", "MAX_BACKUPS": "2"}
	mustCode(t, f.run(env), 0, "seed")
	for i := 0; i < 3; i++ {
		time.Sleep(1100 * time.Millisecond)
		r := f.run(env, "--restore-latest", "--yes")
		mustCode(t, r, 0, "restore snapshot cycle")
	}
	snaps := listSnapshots(t, f.bk, "app")
	if len(snaps) != 1 {
		t.Errorf("snapshot retention expected 1 snapshot, got %v", snaps)
	}
	restoreLogs, _ := filepath.Glob(filepath.Join(f.logs, "app_restore_*.log"))
	if len(restoreLogs) != 2 {
		t.Errorf("restore log retention expected 2 logs, got %d", len(restoreLogs))
	}
	// Backup logs retention is separate and should still keep the newest MAX_BACKUPS.
	backupLogs, _ := filepath.Glob(filepath.Join(f.logs, "app_backup_*.log"))
	if len(backupLogs) != 1 {
		t.Errorf("backup logs expected 1, got %d", len(backupLogs))
	}
}

func TestUnsafeArchivesRejected(t *testing.T) {
	f := newFixture(t)
	f.seed()
	mustCode(t, f.run(nil), 0, "seed backup")
	valid := listArchives(t, f.bk, "app")[0]

	makeZip := func(name string, files []struct {
		name, body string
		mode       os.FileMode
	}) string {
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		for _, fl := range files {
			h := &zip.FileHeader{Name: fl.name, Method: zip.Store}
			mode := fl.mode
			if mode == 0 {
				mode = 0o644
			}
			h.SetMode(mode)
			w, err := zw.CreateHeader(h)
			if err != nil {
				t.Fatal(err)
			}
			w.Write([]byte(fl.body))
		}
		zw.Close()
		p := filepath.Join(f.root, name)
		writeFile(t, p, buf.String(), 0o600)
		return p
	}
	makeTar := func(name string, hdr *tar.Header, body string) string {
		var buf bytes.Buffer
		gz := gzip.NewWriter(&buf)
		tw := tar.NewWriter(gz)
		h := *hdr
		h.Size = int64(len(body))
		if h.Mode == 0 {
			h.Mode = 0o644
		}
		if err := tw.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		if body != "" {
			tw.Write([]byte(body))
		}
		tw.Close()
		gz.Close()
		p := filepath.Join(f.root, name)
		writeFile(t, p, buf.String(), 0o600)
		return p
	}

	// zip unsafe member path
	badZip := makeZip("badpath.zip", []struct {
		name, body string
		mode       os.FileMode
	}{{"../evil.txt", "evil", 0o644}})
	r := f.run(nil, "--restore-file", badZip, "--target-dir", filepath.Join(f.root, "u1"), "--yes")
	mustCode(t, r, 1, "zip unsafe path")
	mustContain(t, r.all(), "archive contains unsafe member path: ../evil.txt", "zip unsafe path")
	mustContain(t, r.all(), "archive failed member validation; refusing to restore", "zip unsafe path")
	if _, err := os.Stat(filepath.Join(f.root, "evil.txt")); err == nil {
		t.Errorf("unsafe zip wrote outside target")
	}

	// zip unsafe symlink target
	badLinkZip := makeZip("badlink.zip", []struct {
		name, body string
		mode       os.FileMode
	}{{"ln", "../evil", os.ModeSymlink | 0o777}})
	r = f.run(nil, "--restore-file", badLinkZip, "--target-dir", filepath.Join(f.root, "u2"), "--yes")
	mustCode(t, r, 1, "zip unsafe link")
	mustContain(t, r.all(), "archive contains unsafe link target: ln", "zip unsafe link")

	// tar unsafe member path
	badTar := makeTar("badpath.tar.gz", &tar.Header{Name: "../evil.txt", Typeflag: tar.TypeReg}, "evil")
	r = f.run(nil, "--restore-file", badTar, "--target-dir", filepath.Join(f.root, "u3"), "--yes")
	mustCode(t, r, 1, "tar unsafe path")
	mustContain(t, r.all(), "archive contains unsafe member path: ../evil.txt", "tar unsafe path")

	// tar unsafe link target
	badTarLink := makeTar("badlink.tar.gz", &tar.Header{Name: "ln", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd"}, "")
	r = f.run(nil, "--restore-file", badTarLink, "--target-dir", filepath.Join(f.root, "u4"), "--yes")
	mustCode(t, r, 1, "tar unsafe link")
	mustContain(t, r.all(), "archive contains unsafe link target: ln", "tar unsafe link")

	// tar fifo/device unsupported
	badTarFifo := makeTar("badfifo.tar.gz", &tar.Header{Name: "fifo", Typeflag: tar.TypeFifo}, "")
	r = f.run(nil, "--restore-file", badTarFifo, "--target-dir", filepath.Join(f.root, "u5"), "--yes")
	mustCode(t, r, 1, "tar fifo")
	mustContain(t, r.all(), "archive contains unsupported member type (device/fifo)", "tar fifo")

	// Sanity: valid archive still restores.
	r = f.run(nil, "--restore-file", valid, "--target-dir", filepath.Join(f.root, "u6"), "--yes")
	mustCode(t, r, 0, "valid archive restore")
	if readFileString(t, filepath.Join(f.root, "u6", "a.txt")) != "hello world\n" {
		t.Errorf("valid restore after unsafe tests failed")
	}
}
