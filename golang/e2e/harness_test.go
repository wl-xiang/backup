package e2e

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

var testBinary string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "backup-e2e-bin-")
	if err != nil {
		fmt.Fprintln(os.Stderr, "cannot create temp dir:", err)
		os.Exit(1)
	}
	out := filepath.Join(dir, "backup")
	cmd := exec.Command("go", "build", "-o", out, ".")
	cmd.Dir = ".."
	if b, err := cmd.CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "go build failed: %v\n%s\n", err, b)
		os.RemoveAll(dir)
		os.Exit(1)
	}
	testBinary = out
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

type runResult struct {
	stdout string
	stderr string
	code   int
}

func (r runResult) all() string { return r.stdout + r.stderr }

func baseEnv() []string {
	env := []string{"LANG=C", "LC_ALL=C"}
	for _, k := range []string{"PATH", "HOME", "TMPDIR"} {
		if v := os.Getenv(k); v != "" {
			env = append(env, k+"="+v)
		}
	}
	return env
}

func envSlice(extra map[string]string) []string {
	env := baseEnv()
	keys := make([]string, 0, len(extra))
	for k := range extra {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if extra[k] == "\x00DELETE" {
			continue
		}
		env = append(env, k+"="+extra[k])
	}
	return env
}

func runAt(t *testing.T, bin, dir string, env map[string]string, stdin string, args ...string) runResult {
	t.Helper()
	cmd := exec.Command(bin, args...)
	cmd.Dir = dir
	cmd.Env = envSlice(env)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	} else {
		cmd.Stdin = bytes.NewReader(nil)
	}
	var out, errb bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errb
	err := cmd.Run()
	code := 0
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else {
			t.Fatalf("run %s %v failed to start: %v", bin, args, err)
		}
	}
	return runResult{stdout: out.String(), stderr: errb.String(), code: code}
}

type fixture struct {
	t      *testing.T
	root   string
	binDir string
	bin    string
	src    string
	bk     string
	logs   string
	cwd    string
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	root := t.TempDir()
	f := &fixture{
		t:      t,
		root:   root,
		binDir: filepath.Join(root, "bin"),
		src:    filepath.Join(root, "src"),
		bk:     filepath.Join(root, "backups"),
		logs:   filepath.Join(root, "logs"),
		cwd:    filepath.Join(root, "cwd"),
	}
	for _, d := range []string{f.binDir, f.src, f.cwd} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	f.bin = filepath.Join(f.binDir, "backup")
	copyFile(t, testBinary, f.bin, 0o755)
	return f
}

func copyFile(t *testing.T, src, dst string, mode os.FileMode) {
	t.Helper()
	data, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, data, mode); err != nil {
		t.Fatal(err)
	}
}

func writeFile(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) env(extra map[string]string) map[string]string {
	env := map[string]string{
		"SOURCE_DIR":    f.src,
		"BACKUP_DIR":    f.bk,
		"LOG_DIR":       f.logs,
		"BACKUP_PREFIX": "app",
	}
	for k, v := range extra {
		if v == "\x00DELETE" {
			delete(env, k)
		} else {
			env[k] = v
		}
	}
	return env
}

func (f *fixture) run(extra map[string]string, args ...string) runResult {
	return runAt(f.t, f.bin, f.cwd, f.env(extra), "", args...)
}

func (f *fixture) runStdin(stdin string, extra map[string]string, args ...string) runResult {
	return runAt(f.t, f.bin, f.cwd, f.env(extra), stdin, args...)
}

func (f *fixture) seed() {
	writeFile(f.t, filepath.Join(f.src, "a.txt"), "hello world\n", 0o644)
	writeFile(f.t, filepath.Join(f.src, "sub", "b.txt"), "second file\n", 0o600)
	if err := os.Symlink("a.txt", filepath.Join(f.src, "link.txt")); err != nil {
		f.t.Fatal(err)
	}
}

func mustCode(t *testing.T, r runResult, want int, ctx string) {
	t.Helper()
	if r.code != want {
		t.Fatalf("%s: exit code = %d, want %d\nstdout:\n%s\nstderr:\n%s", ctx, r.code, want, r.stdout, r.stderr)
	}
}

func mustContain(t *testing.T, haystack, needle, ctx string) {
	t.Helper()
	if !strings.Contains(haystack, needle) {
		t.Fatalf("%s: expected output to contain %q\noutput:\n%s", ctx, needle, haystack)
	}
}

func mustNotContain(t *testing.T, haystack, needle, ctx string) {
	t.Helper()
	if strings.Contains(haystack, needle) {
		t.Fatalf("%s: expected output NOT to contain %q\noutput:\n%s", ctx, needle, haystack)
	}
}

func parseManifest(t *testing.T, path string) map[string]string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read manifest %s: %v", path, err)
	}
	m := map[string]string{}
	for _, line := range strings.Split(string(data), "\n") {
		if i := strings.IndexByte(line, '='); i > 0 {
			m[line[:i]] = line[i+1:]
		}
	}
	return m
}

func listArchives(t *testing.T, dir, prefix string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, de := range entries {
		n := de.Name()
		if !strings.HasPrefix(n, prefix+"_backup_") || strings.Contains(n, "before_restore") {
			continue
		}
		if strings.HasSuffix(n, ".tar.gz") || strings.HasSuffix(n, ".tgz") || strings.HasSuffix(n, ".zip") ||
			strings.HasSuffix(n, ".tar") || strings.HasSuffix(n, ".tar.zst") ||
			strings.HasSuffix(n, ".tar.gz.gpg") || strings.HasSuffix(n, ".tar.zst.gpg") ||
			strings.HasSuffix(n, ".zip.gpg") || strings.HasSuffix(n, ".tar.gpg") || strings.HasSuffix(n, ".tgz.gpg") {
			out = append(out, filepath.Join(dir, n))
		}
	}
	sort.Strings(out)
	return out
}

func listSnapshots(t *testing.T, dir, prefix string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, de := range entries {
		n := de.Name()
		if strings.HasPrefix(n, prefix+"_backup_before_restore_") && !strings.HasSuffix(n, ".sha256") && !strings.HasSuffix(n, ".manifest") {
			out = append(out, filepath.Join(dir, n))
		}
	}
	sort.Strings(out)
	return out
}

type entryInfo struct {
	name     string
	mode     os.FileMode
	size     int64
	linkname string
	typeflag byte
	body     []byte
}

func listTar(t *testing.T, archive string) []entryInfo {
	t.Helper()
	f, err := os.Open(archive)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var r io.Reader = f
	magic := make([]byte, 2)
	_, _ = io.ReadFull(f, magic)
	_, _ = f.Seek(0, io.SeekStart)
	if magic[0] == 0x1f && magic[1] == 0x8b {
		gz, err := gzip.NewReader(f)
		if err != nil {
			t.Fatal(err)
		}
		defer gz.Close()
		r = gz
	}
	tr := tar.NewReader(r)
	var out []entryInfo
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("read tar %s: %v", archive, err)
		}
		var body []byte
		if h.Typeflag == tar.TypeReg {
			body, _ = io.ReadAll(tr)
		}
		out = append(out, entryInfo{name: h.Name, mode: h.FileInfo().Mode(), size: h.Size, linkname: h.Linkname, typeflag: h.Typeflag, body: body})
	}
	return out
}

func listZipEntries(t *testing.T, archive string) []entryInfo {
	t.Helper()
	zr, err := zip.OpenReader(archive)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	var out []entryInfo
	for _, f := range zr.File {
		var body []byte
		if !f.FileInfo().IsDir() {
			rc, err := f.Open()
			if err == nil {
				body, _ = io.ReadAll(rc)
				rc.Close()
			}
		}
		out = append(out, entryInfo{name: f.Name, mode: f.Mode(), size: int64(f.UncompressedSize64), body: body})
	}
	return out
}

func tarNames(entries []entryInfo) []string {
	var names []string
	for _, e := range entries {
		names = append(names, e.name)
	}
	return names
}

func containsName(names []string, want string) bool {
	for _, n := range names {
		if n == want {
			return true
		}
	}
	return false
}

func readFileString(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(b)
}

func decodeJSON(t *testing.T, s string, v any) {
	t.Helper()
	if err := json.Unmarshal([]byte(s), v); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, s)
	}
}
