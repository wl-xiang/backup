package e2e

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestSyncLocalTargetWithColonSkipsRsync(t *testing.T) {
	f := newFixture(t)
	f.seed()
	target := filepath.Join(f.root, "offsite:disk1") // local path containing ':'
	marker := filepath.Join(f.root, "rsync-was-called")

	fakeBin := filepath.Join(f.root, "fake-bin")
	if err := os.MkdirAll(fakeBin, 0o755); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\necho called >> " + shellQuoteSh(marker) + "\nexit 99\n"
	writeFile(t, filepath.Join(fakeBin, "rsync"), script, 0o755)

	env := map[string]string{
		"SYNC_TARGETS":  target,
		"SYNC_REQUIRED": "1",
		"PATH":          fakeBin + string(os.PathListSeparator) + os.Getenv("PATH"),
	}
	r := f.run(env)
	mustCode(t, r, 0, "backup with local colon sync target")
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Errorf("local colon target unexpectedly invoked rsync: %v", err)
	}
	arcs := listArchives(t, f.bk, "app")
	if len(arcs) != 1 {
		t.Fatalf("expected 1 archive, got %v", arcs)
	}
	base := filepath.Base(arcs[0])
	for _, name := range []string{base, base + ".sha256", base + ".manifest"} {
		if _, err := os.Stat(filepath.Join(target, name)); err != nil {
			t.Errorf("sync target missing %s: %v", name, err)
		}
	}
	if _, err := exec.LookPath("rsync"); err != nil {
		t.Log("note: system rsync absent; local colon target still verified natively")
	}
}

func TestSyncRemoteSidecarsPublishedBeforeArchive(t *testing.T) {
	f := newFixture(t)
	f.seed()

	fakeBin := filepath.Join(f.root, "fake-bin-remote")
	if err := os.MkdirAll(fakeBin, 0o755); err != nil {
		t.Fatal(err)
	}
	logFile := filepath.Join(f.root, "rsync-args.log")
	script := `#!/bin/sh
for a in "$@"; do
  printf '%s\n' "$a" >> "$FAKE_RSYNC_LOG"
done
printf '%s\n' '---' >> "$FAKE_RSYNC_LOG"
exit 0
`
	writeFile(t, filepath.Join(fakeBin, "rsync"), script, 0o755)

	env := map[string]string{
		"SYNC_TARGETS":   "nas.example:/srv/backups",
		"SYNC_REQUIRED":  "1",
		"FAKE_RSYNC_LOG": logFile,
		"PATH":           fakeBin + string(os.PathListSeparator) + os.Getenv("PATH"),
	}
	mustCode(t, f.run(env), 0, "remote sync backup")

	raw, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatal(err)
	}
	blocks := strings.Split(strings.TrimSpace(string(raw)), "---")
	var invocations [][]string
	for _, b := range blocks {
		b = strings.TrimSpace(b)
		if b == "" {
			continue
		}
		invocations = append(invocations, strings.Split(b, "\n"))
	}
	if len(invocations) != 2 {
		t.Fatalf("expected 2 rsync invocations (sidecars, then archive), got %d: %q", len(invocations), invocations)
	}
	arcs := listArchives(t, f.bk, "app")
	arc := arcs[0]
	want1 := []string{"-a", "--partial", "--", arc + ".sha256", arc + ".manifest", "nas.example:/srv/backups/"}
	if strings.Join(invocations[0], "|") != strings.Join(want1, "|") {
		t.Errorf("first rsync invocation = %q, want %q", invocations[0], want1)
	}
	want2 := []string{"-a", "--partial", "--", arc, "nas.example:/srv/backups/"}
	if strings.Join(invocations[1], "|") != strings.Join(want2, "|") {
		t.Errorf("second rsync invocation = %q, want %q", invocations[1], want2)
	}

	// When sidecar upload fails, archive must NOT be published and backup fails
	// when SYNC_REQUIRED=1.
	failLog := filepath.Join(f.root, "rsync-fail-args.log")
	failScript := `#!/bin/sh
for a in "$@"; do
  printf '%s\n' "$a" >> "$FAKE_RSYNC_LOG"
done
printf '%s\n' '---' >> "$FAKE_RSYNC_LOG"
for a in "$@"; do
  case "$a" in
    *.sha256|*.manifest) exit 5 ;;
  esac
done
exit 0
`
	writeFile(t, filepath.Join(fakeBin, "rsync"), failScript, 0o755)

	env2 := map[string]string{
		"SYNC_TARGETS":   "nas.example:/srv/backups",
		"SYNC_REQUIRED":  "1",
		"FAKE_RSYNC_LOG": failLog,
		"PATH":           fakeBin + string(os.PathListSeparator) + os.Getenv("PATH"),
	}
	r := f.run(env2)
	mustCode(t, r, 1, "backup fails when required sidecar sync fails")
	raw2, err := os.ReadFile(failLog)
	if err != nil {
		t.Fatal(err)
	}
	blocks2 := strings.Split(strings.TrimSpace(string(raw2)), "---")
	nonEmpty := 0
	for _, b := range blocks2 {
		b = strings.TrimSpace(b)
		if b == "" {
			continue
		}
		nonEmpty++
		for _, line := range strings.Split(b, "\n") {
			if line == arc {
				t.Errorf("archive was uploaded despite sidecar sync failure: %q", b)
			}
		}
	}
	if nonEmpty != 1 {
		t.Errorf("expected exactly 1 rsync attempt (sidecars only), got %d", nonEmpty)
	}
}

func shellQuoteSh(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
}
