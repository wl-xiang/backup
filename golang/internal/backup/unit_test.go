package backup

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestTailWriterBoundedPartialLine(t *testing.T) {
	tw := newTailWriter(NewLogger(true), 5)
	// 1MB with no newline: must not be buffered unboundedly in memory.
	chunk := []byte(strings.Repeat("a", 64*1024))
	for i := 0; i < 16; i++ {
		if _, err := tw.Write(chunk); err != nil {
			t.Fatal(err)
		}
	}
	if len(tw.buf) > 64*1024 {
		t.Errorf("partial line buffer grew to %d bytes, want capped at <= 65536", len(tw.buf))
	}
	if _, err := tw.Write([]byte("\nshort line\n")); err != nil {
		t.Fatal(err)
	}
	lines := tw.Lines()
	if len(lines) != 2 {
		t.Fatalf("expected 2 tail lines, got %d", len(lines))
	}
	if lines[1] != "short line" {
		t.Errorf("last line = %q, want short line", lines[1])
	}
}

func TestMatchSegsCorrectness(t *testing.T) {
	cases := []struct {
		pat, str string
		want     bool
	}{
		{"**/*.txt", "a.txt", true},
		{"**/*.txt", "x/y/z.txt", true},
		{"src/**/a.txt", "src/a.txt", true},
		{"src/**/a.txt", "src/x/y/a.txt", true},
		{"src/**/a.txt", "other/a.txt", false},
		{"**/b/**", "x/b/c", true},
		{"**/b/**", "b/", true},
		{"a/**/b/**/c", "a/b/c", true},
		{"a/**/b/**/c", "a/x/b/y/c", true},
		{"a/**/b/**/c", "a/x/c", false},
		{"**", "anything/at/all", true},
		{"", "", true},
		{"", "nonempty", false},
	}
	for _, tc := range cases {
		if got := matchSegs(splitSlash(tc.pat), splitSlash(tc.str)); got != tc.want {
			t.Errorf("matchSegs(%q, %q) = %v, want %v", tc.pat, tc.str, got, tc.want)
		}
	}
}

func BenchmarkMatchSegsManyDoubleStars(b *testing.B) {
	p := splitSlash("**/x/**/y/**/z/**/q/**/r/**/s/**/t/**/u/**/v/**/w")
	s := splitSlash("a/b/c/d/e/f/g/h/i/j/k/l/m/n/o/p/q/r/s/t/u/v")
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = matchSegs(p, s)
	}
}

func TestIsRemoteSyncTarget(t *testing.T) {
	cases := []struct {
		in   string
		want bool
	}{
		{"host:/srv/backups", true},
		{"user@host:/srv/backups", true},
		{"host::module", true},
		{"[::1]:/srv", true},
		{"/mnt/a:b", false},
		{"/mnt/disk:1/dir", false},
		{"./a:b", false},
		{"relative/dir:/p", false},
		{":foo", false},
		{"/plain/local", false},
	}
	for _, tc := range cases {
		if got := isRemoteSyncTarget(tc.in); got != tc.want {
			t.Errorf("isRemoteSyncTarget(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

func TestParseKVAndCleanKVValue(t *testing.T) {
	v := cleanKVValue("dir\nENTRIES=999\r\000x")
	if strings.ContainsAny(v, "\n\r\x00") {
		t.Errorf("cleanKVValue left control chars: %q", v)
	}
	if strings.Contains(v, "\n") || !strings.Contains(v, "ENTRIES=999") {
		t.Errorf("unexpected cleanKVValue content: %q", v)
	}
	m := parseKV([]byte("A=1\r\nB=x=y\nA=2\nbadline\n=empty\n"))
	if len(m) != 2 || m["A"] != "1" || m["B"] != "x=y" {
		t.Errorf("parseKV result = %#v", m)
	}
	if _, ok := readKVFile("/nonexistent/kv/file"); ok {
		t.Errorf("readKVFile should report ok=false on missing file")
	}
}

func TestParseArgsNewOptions(t *testing.T) {
	cases := []struct {
		args    []string
		code    int
		mode    string
		checkFn func(Options) bool
	}{
		{args: []string{"--verify-file", "/a.tar.gz"}, code: 0, mode: "verify", checkFn: func(o Options) bool { return o.VerifyFile == "/a.tar.gz" }},
		{args: []string{"--verify-file=/a.tar.gz"}, code: 0, mode: "verify", checkFn: func(o Options) bool { return o.VerifyFile == "/a.tar.gz" }},
		{args: []string{"--verify-file", "x", "--verify-all"}, code: 2},
		{args: []string{"--verify", "--verify-file", "x"}, code: 2},
		{args: []string{"--verify-file="}, code: 2},
		{args: []string{"--exclude", "*.log", "--exclude=*.tmp"}, code: 0, mode: "backup", checkFn: func(o Options) bool {
			return len(o.Excludes) == 2 && o.Excludes[0] == "*.log" && o.Excludes[1] == "*.tmp"
		}},
		{args: []string{"--exclude", "*.log", "--list"}, code: 2},
		{args: []string{"--json"}, code: 2},
		{args: []string{"--json", "--list"}, code: 0, mode: "list", checkFn: func(o Options) bool { return o.JSON }},
		{args: []string{"--json", "--diff"}, code: 0, mode: "diff"},
		{args: []string{"--diff"}, code: 0, mode: "diff"},
		{args: []string{"--diff-file", "/b.zip"}, code: 0, mode: "diff", checkFn: func(o Options) bool { return o.DiffFile == "/b.zip" }},
		{args: []string{"--diff", "--diff-file", "b.zip"}, code: 2},
		{args: []string{"--diff-file", "b.zip", "--diff"}, code: 2},
		{args: []string{"--diff", "--diff-file", "b.zip"}, code: 2},
		{args: []string{"--diff", "--diff-file=b.zip"}, code: 2},
		{args: []string{"--diff-file=b.zip", "--diff"}, code: 2},
		{args: []string{"--verify", "--verify-all"}, code: 2},
		{args: []string{"--verify-all", "--verify"}, code: 2},
		{args: []string{"--verify-file", "x", "--verify"}, code: 2},
		{args: []string{"--verify-file=x", "--verify-all"}, code: 2},
		{args: []string{"--list", "--list-file=x"}, code: 2},
		{args: []string{"--list-file=x", "--list"}, code: 2},
		{args: []string{"--restore-file=x", "--restore-latest"}, code: 2},
		{args: []string{"--restore-latest", "--restore-file=x"}, code: 2},
		{args: []string{"--fail-on-diff"}, code: 2},
		{args: []string{"--diff", "--fail-on-diff"}, code: 0, mode: "diff", checkFn: func(o Options) bool { return o.FailOnDiff }},
	}
	for _, tc := range cases {
		opts, immediate, code := parseArgs(tc.args, "backup")
		if code != tc.code {
			t.Errorf("parseArgs(%v): code=%d, want %d", tc.args, code, tc.code)
			continue
		}
		if tc.code == 0 {
			if immediate {
				t.Errorf("parseArgs(%v): unexpected immediate return", tc.args)
			}
			if opts.Mode != tc.mode {
				t.Errorf("parseArgs(%v): mode=%q, want %q", tc.args, opts.Mode, tc.mode)
			}
			if tc.checkFn != nil && !tc.checkFn(opts) {
				t.Errorf("parseArgs(%v): checkFn failed on %+v", tc.args, opts)
			}
		}
	}
}

func TestRunShellCommandHookTimeout(t *testing.T) {
	a := &App{
		cfg: &Config{HookTimeoutSeconds: 1, Raw: map[string]string{}},
		log: NewLogger(true),
		ctx: context.Background(),
	}
	start := time.Now()
	rc, _ := a.runShellCommand(context.Background(), "trap 'exit 0' TERM; sleep 30.123", nil)
	elapsed := time.Since(start)
	if rc != 124 {
		t.Errorf("timed-out command rc = %d, want 124", rc)
	}
	if elapsed < 900*time.Millisecond || elapsed > 5*time.Second {
		t.Errorf("timeout elapsed = %v, want ~1s", elapsed)
	}

	// Non-timed-out command preserves its real exit code (no false 124).
	rc2, _ := a.runShellCommand(context.Background(), "exit 7", nil)
	if rc2 != 7 {
		t.Errorf("fast command rc = %d, want 7", rc2)
	}
}

func TestLockMoveAsideOwnershipAndRelease(t *testing.T) {
	base := t.TempDir()
	lockDir := filepath.Join(base, ".app_run.lock")
	self := strconv.Itoa(os.Getpid())

	// Wrong owner pid must never remove or lose the lock directory.
	if err := os.Mkdir(lockDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lockDir, "pid"), []byte(self+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if tryMoveAsideLockDir(lockDir, "999999") {
		t.Errorf("tryMoveAsideLockDir succeeded with mismatched pid")
	}
	if readPIDFile(filepath.Join(lockDir, "pid")) != self {
		t.Errorf("lock dir or pid lost after mismatched removal attempt")
	}

	// Real acquire + release via mkdir lock leaves nothing behind.
	os.RemoveAll(lockDir)
	cfg := &Config{BackupDir: base, Prefix: "app", LockImpl: "mkdir"}
	lk, err := acquireLock(context.Background(), cfg, NewLogger(true))
	if err != nil {
		t.Fatalf("acquireLock: %v", err)
	}
	lk.Release()
	if _, err := os.Lstat(lockDir); !os.IsNotExist(err) {
		t.Errorf("lockDir still exists after Release: %v", err)
	}
	entries, err := os.ReadDir(base)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.Contains(e.Name(), ".removing.") {
			t.Errorf("leftover removal directory: %s", e.Name())
		}
	}
}
