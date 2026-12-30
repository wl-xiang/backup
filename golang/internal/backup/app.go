package backup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

type exitSignal struct {
	code int
}

type App struct {
	meta Meta
	opts Options
	cfg  *Config
	log  *Logger
	ctx  context.Context

	runMode        string
	runTmpDir      string
	lock           *Lock
	archivePath    string
	statusWritten  bool
	failureHookRan bool
	startAttempted bool
	stopAttempted  bool

	backupTmp  string
	plainTmp   string
	restoreTmp string
	oldSide    string
	stagingDir string

	restoreSwapStarted bool
	restoreSwapDone    bool

	partialRestoreStarted bool
	partialRestoreDone    bool
	partialTarget         string
	partialOldDir         string
	partialPlaced         []string

	excluder *ExcludeMatcher

	srcKind          string
	srcBase          string
	srcMember        string
	srcPattern       string
	srcMembers       []string
	sourceMatchCount int

	failureEnv map[string]string
}

func NewApp(meta Meta, cfg *Config, opts *Options, ctx context.Context, log *Logger) *App {
	return &App{meta: meta, cfg: cfg, opts: *opts, log: log, ctx: ctx, failureEnv: map[string]string{}}
}

func (a *App) exit(code int) {
	panic(exitSignal{code: code})
}

func (a *App) die(format string, args ...any) {
	a.log.Errorf(format, args...)
	a.exit(1)
}

func (a *App) dieCode(code int, format string, args ...any) {
	a.log.Errorf(format, args...)
	a.exit(code)
}

func (a *App) setupRunTmp() {
	if err := a.ensureRunTmp(); err != nil {
		a.die("%s", err.Error())
	}
}

func (a *App) ensureRunTmp() error {
	if a.runTmpDir != "" && isDir(a.runTmpDir) {
		return nil
	}
	if a.cfg.LogDir != "" && isDir(a.cfg.LogDir) {
		if dir, err := os.MkdirTemp(a.cfg.LogDir, "."+a.cfg.Prefix+"_tmp."); err == nil {
			a.runTmpDir = dir
			return nil
		}
	}
	dir, err := os.MkdirTemp("", "."+a.cfg.Prefix+"_tmp.")
	if err != nil {
		return fmt.Errorf("cannot create temp directory")
	}
	a.runTmpDir = dir
	return nil
}

func (a *App) buildExcluder() *ExcludeMatcher {
	ex, err := buildExcluder(a.cfg)
	if err != nil {
		a.die("cannot read EXCLUDE_FILE: %s", a.cfg.ExcludeFile)
	}
	a.excluder = ex
	return ex
}

func (a *App) setSourceState(spec SourceSpec) {
	a.srcKind = spec.Kind
	a.srcBase = spec.Base
	a.srcMember = spec.Member
	a.srcPattern = spec.Pattern
	a.srcMembers = spec.Members
	a.sourceMatchCount = spec.MatchCount
}

// ---------------------------------------------------------------------------
// Lock and cleanup
// ---------------------------------------------------------------------------

func (a *App) acquireLock() {
	lock, err := acquireLock(a.ctx, a.cfg, a.log)
	if err != nil {
		if a.ctx.Err() != nil {
			a.exit(1)
		}
		a.die("%s", err.Error())
	}
	a.lock = lock
}

func (a *App) rollbackPartial() {
	if !a.partialRestoreStarted {
		return
	}
	if !a.partialRestoreDone {
		if a.partialOldDir != "" && isDir(a.partialOldDir) {
			for _, name := range a.partialPlaced {
				if name == "" || strings.Contains(name, "/") {
					continue
				}
				if !pathExists(filepath.Join(a.partialOldDir, name)) {
					_ = os.Remove(filepath.Join(a.partialTarget, name))
				}
			}
			entries, _ := os.ReadDir(a.partialOldDir)
			for _, de := range entries {
				name := de.Name()
				target := filepath.Join(a.partialTarget, name)
				_ = os.RemoveAll(target)
				if err := os.Rename(filepath.Join(a.partialOldDir, name), target); err != nil {
					a.log.Errorf("rollback failed for: %s", target)
				}
			}
			_ = os.RemoveAll(a.partialOldDir)
			a.log.Warnf("partial restore interrupted; previous files restored in %s", a.partialTarget)
		}
	} else if a.partialOldDir != "" {
		_ = os.RemoveAll(a.partialOldDir)
	}
}

func (a *App) cleanup(exitCode int) {
	cleanupCtx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()

	removeQuiet(a.backupTmp)
	removeQuiet(a.plainTmp)
	if a.restoreTmp != "" {
		_ = os.RemoveAll(a.restoreTmp)
	}
	if a.stagingDir != "" {
		_ = os.RemoveAll(a.stagingDir)
		_ = os.Remove(filepath.Dir(a.stagingDir))
	}
	a.rollbackPartial()
	if a.oldSide != "" && pathExists(a.oldSide) {
		if a.restoreSwapStarted && !a.restoreSwapDone {
			_ = os.RemoveAll(a.cfg.SourceDir)
			if err := os.Rename(a.oldSide, a.cfg.SourceDir); err == nil {
				a.log.Warnf("restore interrupted; previous data moved back to %s", a.cfg.SourceDir)
				a.oldSide = ""
			} else {
				a.log.Errorf("restore interrupted; previous data left at: %s (move it back manually)", a.oldSide)
			}
		} else if !pathExists(a.cfg.SourceDir) {
			if err := os.Rename(a.oldSide, a.cfg.SourceDir); err == nil {
				a.log.Warnf("restore interrupted; previous data moved back to %s", a.cfg.SourceDir)
				a.oldSide = ""
			} else {
				a.log.Errorf("restore interrupted; previous data left at: %s (move it back manually)", a.oldSide)
			}
		} else {
			a.log.Errorf("restore interrupted; previous data left at: %s (move it back manually)", a.oldSide)
		}
	}
	if exitCode != 0 && a.runMode == "backup" && !a.statusWritten && a.cfg != nil && a.cfg.Prefix != "" && isDir(a.cfg.LogDir) {
		msg := a.log.LastError()
		if msg == "" {
			msg = "backup failed"
		}
		a.writeStatus("failure", a.archivePath, msg)
	}
	a.ensureServiceStarted(cleanupCtx)
	if exitCode != 0 && exitCode != 3 && !a.failureHookRan {
		a.failureHookRan = true
		a.failureEnv = map[string]string{
			"FAILURE_EXIT_CODE": strconv.Itoa(exitCode),
			"FAILURE_MODE":      a.runMode,
			"FAILURE_REASON":    a.log.LastError(),
		}
		if hasHook(a.cfg, "ON_FAILURE_COMMAND") {
			a.runHookChain(cleanupCtx, "ON_FAILURE", "ON_FAILURE_COMMAND")
		}
	}
	if a.runTmpDir != "" {
		_ = os.RemoveAll(a.runTmpDir)
	}
	if a.lock != nil {
		a.lock.Release()
	}
	a.log.close()
}

// ---------------------------------------------------------------------------
// Checksums, manifest and status
// ---------------------------------------------------------------------------

func sha256File(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	buf := make([]byte, 256*1024)
	if _, err := io.CopyBuffer(h, f, buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func (a *App) tmpDir() string {
	if a.runTmpDir != "" {
		return a.runTmpDir
	}
	if t := os.Getenv("TMPDIR"); t != "" {
		return t
	}
	return "/tmp"
}

func (a *App) writeChecksum(file string) {
	hash, err := sha256File(file)
	if err != nil || hash == "" {
		a.log.Warnf("could not compute checksum for %s", file)
		return
	}
	tmp := filepath.Join(a.tmpDir(), fmt.Sprintf("checksum.%d.tmp", os.Getpid()))
	content := fmt.Sprintf("%s  %s\n", hash, filepath.Base(file))
	if err := os.WriteFile(tmp, []byte(content), 0o600); err != nil {
		a.log.Warnf("could not write %s.sha256", file)
		return
	}
	if err := os.Rename(tmp, file+".sha256"); err != nil {
		_ = os.Remove(tmp)
		a.log.Warnf("could not write %s.sha256", file)
	}
}

func (a *App) checkChecksum(file string, quiet bool) bool {
	side := file + ".sha256"
	if !pathExists(side) {
		if a.cfg.StrictTar {
			a.log.Errorf("missing checksum sidecar: %s (STRICT_TAR=1)", side)
			return false
		}
		if !quiet {
			a.log.Infof("no checksum sidecar for %s; skipping checksum check", filepath.Base(file))
		}
		return true
	}
	data, err := os.ReadFile(side)
	if err != nil {
		a.log.Errorf("checksum mismatch for %s", file)
		return false
	}
	expected := strings.TrimSpace(strings.SplitN(string(data), "\n", 2)[0])
	if i := strings.IndexAny(expected, " \t"); i >= 0 {
		expected = expected[:i]
	}
	actual, err := sha256File(file)
	if err != nil || actual == "" || actual != expected {
		a.log.Errorf("checksum mismatch for %s", file)
		return false
	}
	return true
}

func manifestValue(path, key string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSuffix(line, "\r")
		if strings.HasPrefix(line, key+"=") {
			return strings.TrimPrefix(line, key+"=")
		}
	}
	return ""
}

func (a *App) writeManifest(file string, entries int, sizeKB int64, duration int64, tarRC int, sourceDir, sourceKind string) {
	if file == "" {
		return
	}
	enc := 0
	if a.cfg.Encrypted {
		enc = 1
	}
	now := time.Now()
	host, err := os.Hostname()
	if err != nil || host == "" {
		host = "unknown"
	}
	content := fmt.Sprintf(`FORMAT=1
HOSTNAME=%s
SOURCE_DIR=%s
SOURCE_KIND=%s
ARCHIVE=%s
TIMESTAMP_LOCAL=%s
TIMESTAMP_UTC=%s
TIMESTAMP_EPOCH=%d
ENTRIES=%d
ARCHIVE_KB=%d
DURATION_SECONDS=%d
TAR_RC=%d
ARCHIVE_FORMAT=%s
COMPRESSOR=%s
ENCRYPTED=%d
`, host, sourceDir, sourceKind, filepath.Base(file), now.Format("20060102_150405"),
		now.UTC().Format("2006-01-02T15:04:05Z"), now.Unix(), entries, sizeKB, duration, tarRC,
		a.cfg.ArchiveFormat, a.cfg.Compressor, enc)
	tmp := filepath.Join(a.tmpDir(), fmt.Sprintf("manifest.%d.tmp", os.Getpid()))
	if err := os.WriteFile(tmp, []byte(content), 0o600); err != nil {
		a.log.Warnf("could not write manifest for %s", file)
		return
	}
	if err := os.Rename(tmp, file+".manifest"); err != nil {
		_ = os.Remove(tmp)
		a.log.Warnf("could not write manifest for %s", file)
	}
}

func (a *App) statusFile() string {
	return filepath.Join(a.cfg.LogDir, "."+a.cfg.Prefix+".status")
}

func (a *App) writeStatus(result, archive, msg string) {
	if a.cfg.LogDir == "" || !isDir(a.cfg.LogDir) || a.cfg.Prefix == "" {
		return
	}
	sf := a.statusFile()
	msg = strings.ReplaceAll(msg, "\n", " ")
	now := time.Now()
	content := fmt.Sprintf(`RESULT=%s
MODE=backup
ARCHIVE=%s
TIMESTAMP_LOCAL=%s
TIMESTAMP_UTC=%s
TIMESTAMP_EPOCH=%d
MESSAGE=%s
`, result, archive, now.Format("20060102_150405"), now.UTC().Format("2006-01-02T15:04:05Z"), now.Unix(), msg)
	tmp := fmt.Sprintf("%s.tmp.%d", sf, os.Getpid())
	if err := os.WriteFile(tmp, []byte(content), 0o600); err != nil {
		a.log.Warnf("could not write status file: %s", sf)
		return
	}
	if err := os.Rename(tmp, sf); err != nil {
		_ = os.Remove(tmp)
		a.log.Warnf("could not write status file: %s", sf)
	}
}

// ---------------------------------------------------------------------------
// Nesting, source size and disk space
// ---------------------------------------------------------------------------

func (a *App) checkNesting(spec SourceSpec) (string, string) {
	relBackup, relLog := "", ""
	if a.cfg.BackupDir == "/" {
		a.die("BACKUP_DIR must not be /")
	}
	if a.cfg.LogDir == "/" {
		a.die("LOG_DIR must not be /")
	}
	if spec.Kind != "dir" {
		return "", ""
	}
	if a.cfg.SourceDir == "/" {
		a.die("refusing to back up root directory: /")
	}
	if a.cfg.BackupDir == a.cfg.SourceDir {
		a.die("BACKUP_DIR must not be the same directory as SOURCE_DIR")
	}
	if a.cfg.LogDir == a.cfg.SourceDir {
		a.die("LOG_DIR must not be the same directory as SOURCE_DIR")
	}
	if strings.HasPrefix(a.cfg.BackupDir, a.cfg.SourceDir+"/") {
		relBackup = strings.TrimPrefix(a.cfg.BackupDir, a.cfg.SourceDir+"/")
	}
	if strings.HasPrefix(a.cfg.LogDir, a.cfg.SourceDir+"/") {
		relLog = strings.TrimPrefix(a.cfg.LogDir, a.cfg.SourceDir+"/")
	}
	if (relBackup != "" || relLog != "") && !a.cfg.AllowBackupInsideSource {
		a.die("BACKUP_DIR/LOG_DIR is inside SOURCE_DIR and would be archived on every run (set ALLOW_BACKUP_INSIDE_SOURCE=1 to exclude it instead)")
	}
	return relBackup, relLog
}

func (a *App) sourceSizeBytes(spec SourceSpec) int64 {
	switch spec.Kind {
	case "dir", "file":
		return diskUsageBytes(spec.SourceDir)
	case "glob":
		var total int64
		for _, m := range spec.Members {
			total += diskUsageBytes(filepath.Join(spec.Base, filepath.FromSlash(m)))
		}
		return total
	}
	return 0
}

func (a *App) checkFreeSpace(spec SourceSpec) {
	needBytes := a.sourceSizeBytes(spec)
	needKB := (needBytes + 1023) / 1024
	availBytes, err := freeBytes(a.cfg.BackupDir)
	if err != nil {
		return
	}
	availKB := availBytes / 1024
	extraKB := int64(0)
	if a.cfg.StagingEnabled {
		extraKB = needKB
	}
	if availBytes < (needKB+extraKB)*1024 {
		if a.cfg.AllowLowSpace {
			extraMsg := ""
			if extraKB > 0 {
				extraMsg = fmt.Sprintf(" + %d KB for the staging copy", extraKB)
			}
			a.log.Warnf("free space on %s is %d KB; source is %d KB%s - the run may fail with 'no space left'", a.cfg.BackupDir, availKB, needKB, extraMsg)
		} else {
			a.die("insufficient free space on %s: available %d KB, needed %d KB (set ALLOW_LOW_SPACE=1 to continue anyway)", a.cfg.BackupDir, availKB, needKB+extraKB)
		}
	}
}

func (a *App) checkRestoreSpace(archive string) {
	needBytes := a.estimateExtractBytes(archive)
	if needBytes <= 0 {
		return
	}
	parent := existingParent(filepath.Dir(a.cfg.SourceDir))
	availBytes, err := freeBytes(parent)
	if err != nil {
		return
	}
	if availBytes < needBytes {
		needKB := (needBytes + 1023) / 1024
		availKB := availBytes / 1024
		if a.cfg.AllowLowSpaceRestore {
			a.log.Warnf("restore target filesystem (%s) has %d KB free; archive expands to about %d KB", parent, availKB, needKB)
		} else {
			a.die("insufficient space on restore target filesystem (%s): available %d KB, needed about %d KB (set ALLOW_LOW_SPACE_RESTORE=1 to continue anyway)", parent, availKB, needKB)
		}
	}
}

// ---------------------------------------------------------------------------
// Archive discovery and selection
// ---------------------------------------------------------------------------

func (a *App) uniqueTimestamp() string {
	base := time.Now().Format("20060102_150405")
	ts := base
	for n := 2; ; n++ {
		c1 := filepath.Join(a.cfg.BackupDir, fmt.Sprintf("%s_backup_%s%s", a.cfg.Prefix, ts, a.cfg.ArchiveExt))
		c2 := filepath.Join(a.cfg.LogDir, fmt.Sprintf("%s_backup_%s.log", a.cfg.Prefix, ts))
		c3 := filepath.Join(a.cfg.BackupDir, fmt.Sprintf("%s_backup_before_restore_%s%s", a.cfg.Prefix, ts, a.cfg.ArchiveExt))
		c4 := filepath.Join(a.cfg.LogDir, fmt.Sprintf("%s_restore_%s.log", a.cfg.Prefix, ts))
		if !pathExists(c1) && !pathExists(c2) && !pathExists(c3) && !pathExists(c4) {
			return ts
		}
		ts = fmt.Sprintf("%s_%02d", base, n)
	}
}

func supportedArchiveSuffix(name string) bool {
	suffixes := []string{
		".tar.gz", ".tar.zst", ".tar", ".tgz", ".zip",
		".tar.gz.gpg", ".tar.zst.gpg", ".tar.gpg", ".tgz.gpg", ".zip.gpg",
	}
	for _, s := range suffixes {
		if strings.HasSuffix(name, s) {
			return true
		}
	}
	return false
}

func (a *App) listArchiveFiles() []string {
	entries, err := os.ReadDir(a.cfg.BackupDir)
	if err != nil {
		return nil
	}
	type item struct {
		path  string
		mtime int64
		name  string
	}
	var items []item
	prefix := a.cfg.Prefix + "_backup_"
	for _, de := range entries {
		name := de.Name()
		if de.IsDir() || !strings.HasPrefix(name, prefix) || !supportedArchiveSuffix(name) || strings.Contains(name, "before_restore") {
			continue
		}
		p := filepath.Join(a.cfg.BackupDir, name)
		fi, err := os.Stat(p)
		if err != nil || !fi.Mode().IsRegular() {
			continue
		}
		items = append(items, item{path: p, mtime: fi.ModTime().Unix(), name: name})
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].mtime != items[j].mtime {
			return items[i].mtime > items[j].mtime
		}
		return items[i].name > items[j].name
	})
	out := make([]string, len(items))
	for i, it := range items {
		out[i] = it.path
	}
	return out
}

func (a *App) selectArchive() string {
	if a.opts.RestoreFile != "" {
		file := a.opts.RestoreFile
		if !filepath.IsAbs(file) {
			file = filepath.Join(mustGetwd(), file)
		}
		fi, err := os.Stat(file)
		if err != nil || !fi.Mode().IsRegular() {
			a.die("restore archive not found: %s", file)
		}
		if err := a.requireDecryptionFor(file); err != nil {
			a.die("%s", err.Error())
		}
		if pathExists(file + ".sha256") {
			if !a.checkChecksum(file, true) {
				a.die("checksum mismatch for restore archive: %s", file)
			}
		} else if !a.isArchiveReadable(file) {
			a.die("backup archive is corrupt or unreadable: %s", file)
		}
		return file
	}
	for _, f := range a.listArchiveFiles() {
		if err := a.ctx.Err(); err != nil {
			a.exit(1)
		}
		if pathExists(f + ".sha256") {
			if a.checkChecksum(f, true) {
				if err := a.requireDecryptionFor(f); err != nil {
					a.die("%s", err.Error())
				}
				return f
			}
			a.log.Warnf("skipping archive with checksum mismatch: %s", f)
		} else {
			if a.isArchiveReadable(f) {
				if err := a.requireDecryptionFor(f); err != nil {
					a.die("%s", err.Error())
				}
				return f
			}
			a.log.Warnf("skipping unreadable archive: %s", f)
		}
	}
	a.die("no readable backup archive found in %s (prefix: %s)", a.cfg.BackupDir, a.cfg.Prefix)
	return ""
}

// ---------------------------------------------------------------------------
// Retention and stale artifact cleanup
// ---------------------------------------------------------------------------

type cleanupSpec struct {
	dir        string
	match      func(name string) bool
	keep       int
	verify     bool
	minKeep    int
	maxAgeDays int
	maxTotalKB int64
	protect    string
}

func (a *App) deleteArchiveFiles(f string) {
	err := os.Remove(f)
	_ = os.Remove(f + ".sha256")
	_ = os.Remove(f + ".manifest")
	if err != nil && !os.IsNotExist(err) {
		a.log.Warnf("failed to delete: %s", f)
	}
}

func (a *App) cleanupOldFiles(sp cleanupSpec) {
	entries, err := os.ReadDir(sp.dir)
	if err != nil {
		return
	}
	type item struct {
		path  string
		mtime int64
		name  string
	}
	var items []item
	for _, de := range entries {
		if de.IsDir() {
			continue
		}
		name := de.Name()
		if !sp.match(name) {
			continue
		}
		p := filepath.Join(sp.dir, name)
		fi, err := os.Stat(p)
		if err != nil || !fi.Mode().IsRegular() {
			continue
		}
		items = append(items, item{path: p, mtime: fi.ModTime().Unix(), name: name})
	}
	if len(items) == 0 {
		return
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].mtime != items[j].mtime {
			return items[i].mtime > items[j].mtime
		}
		return items[i].name > items[j].name
	})
	now := time.Now().Unix()
	kept := 0
	var totalKB int64
	for _, it := range items {
		if err := a.ctx.Err(); err != nil {
			return
		}
		f := it.path
		if sp.verify {
			if a.cfg.RetentionVerify == "full" {
				if !a.checkChecksum(f, true) || !a.isArchiveReadable(f) {
					a.log.Warnf("skipping unreadable or corrupt archive in retention (delete it manually): %s", f)
					continue
				}
			} else if !pathExists(f+".sha256") && !a.isArchiveReadable(f) {
				a.log.Warnf("skipping unreadable archive in retention (delete it manually): %s", f)
				continue
			}
		}
		sizeKB := fileSizeKB(f)
		if sp.protect != "" && f == sp.protect {
			kept++
			totalKB += sizeKB
			continue
		}
		if kept < sp.minKeep {
			kept++
			totalKB += sizeKB
			continue
		}
		if sp.maxAgeDays > 0 && now-it.mtime > int64(sp.maxAgeDays)*86400 {
			a.deleteArchiveFiles(f)
			continue
		}
		if kept >= sp.keep {
			a.deleteArchiveFiles(f)
			continue
		}
		if sp.maxTotalKB > 0 && totalKB+sizeKB > sp.maxTotalKB {
			a.deleteArchiveFiles(f)
			continue
		}
		kept++
		totalKB += sizeKB
	}
}

func (a *App) cleanupStaleArtifacts() {
	entries, err := os.ReadDir(a.cfg.BackupDir)
	if err == nil {
		for _, de := range entries {
			if de.IsDir() {
				continue
			}
			name := de.Name()
			full := filepath.Join(a.cfg.BackupDir, name)
			if strings.HasPrefix(name, a.cfg.Prefix+"_backup_") && strings.Contains(name, ".part.") {
				if os.Remove(full) == nil {
					a.log.Warnf("removed stale partial archive: %s", full)
				}
				continue
			}
			if strings.Contains(name, ".sha256.tmp.") || strings.Contains(name, ".manifest.tmp.") {
				_ = os.Remove(full)
				continue
			}
			if strings.HasSuffix(name, ".sha256") || strings.HasSuffix(name, ".manifest") {
				archive := strings.TrimSuffix(strings.TrimSuffix(full, ".sha256"), ".manifest")
				if !pathExists(archive) {
					if os.Remove(full) == nil {
						a.log.Warnf("removed orphan metadata: %s", full)
					}
				}
			}
		}
	}
	if !a.cfg.StagingEnabled {
		_ = os.RemoveAll(filepath.Join(a.cfg.BackupDir, ".staging"))
	}
	if entries, err := os.ReadDir(a.cfg.LogDir); err == nil {
		for _, de := range entries {
			name := de.Name()
			if strings.HasPrefix(name, "."+a.cfg.Prefix+"_restore_entries.") || strings.HasPrefix(name, ".verify.") {
				_ = os.RemoveAll(filepath.Join(a.cfg.LogDir, name))
			}
		}
	}
}
