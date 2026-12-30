package backup

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func (a *App) checkManifestEntries(file string) bool {
	if !pathExists(file + ".manifest") {
		return true
	}
	expected := manifestValue(file+".manifest", "ENTRIES")
	if !isUint(expected) {
		return true
	}
	var count int
	err := a.withPlainArchive(file, func(plain string) error {
		entries, err := a.listPlainEntries(plain)
		if err != nil {
			return err
		}
		count = len(entries)
		return nil
	})
	if err != nil {
		a.log.Errorf("manifest check failed: cannot list archive: %s", file)
		return false
	}
	if strconv.Itoa(count) != expected {
		a.log.Errorf("manifest entry count mismatch for %s (manifest: %s, archive: %d)", file, expected, count)
		return false
	}
	return true
}

func (a *App) verifyMode() {
	cfg := a.cfg
	a.requireVars("BACKUP_DIR", "BACKUP_PREFIX")
	if errs := cfg.ValidateCommon(); len(errs) > 0 {
		a.logValidationErrors(errs)
	}
	if !isDir(cfg.BackupDir) {
		a.die("backup directory does not exist: %s", cfg.BackupDir)
	}
	if err := ensureDir(cfg.LogDir, "log directory"); err != nil {
		a.die("%s", err.Error())
	}
	a.setupRunTmp()
	a.acquireLock()

	files := a.listArchiveFiles()
	if len(files) == 0 {
		a.die("no backup archive found in %s (prefix: %s)", cfg.BackupDir, cfg.Prefix)
	}
	failed := false
	for _, f := range files {
		if a.ctx.Err() != nil {
			a.exit(1)
		}
		ok := true
		why := ""
		if pathExists(f + ".sha256") {
			if !a.checkChecksum(f, true) {
				ok = false
				why = "checksum mismatch"
			}
		}
		if ok && !a.verifyFullRead(f) {
			ok = false
			why = "data error during full read"
		}
		if ok && !a.checkManifestEntries(f) {
			ok = false
			why = "manifest mismatch"
		}
		if ok {
			fmt.Printf("OK    %s\n", f)
		} else {
			fmt.Fprintf(os.Stderr, "FAIL  %s (%s)\n", f, why)
			failed = true
		}
		if !a.opts.VerifyAll {
			break
		}
	}
	if failed {
		a.exit(1)
	}
	a.exit(0)
}

func (a *App) listMode() {
	cfg := a.cfg
	a.requireVars("BACKUP_DIR", "BACKUP_PREFIX")
	if errs := cfg.ValidateCommon(); len(errs) > 0 {
		a.logValidationErrors(errs)
	}
	if !isDir(cfg.BackupDir) {
		a.die("backup directory does not exist: %s", cfg.BackupDir)
	}
	if err := ensureDir(cfg.LogDir, "log directory"); err != nil {
		a.die("%s", err.Error())
	}
	a.setupRunTmp()
	a.acquireLock()

	var f string
	if a.opts.ListFile != "" {
		lf := a.opts.ListFile
		if !filepath.IsAbs(lf) {
			lf = filepath.Join(mustGetwd(), lf)
		}
		if !isRegularFile(lf) {
			a.die("archive not found: %s", lf)
		}
		f = lf
	} else {
		f = a.selectArchive()
	}
	if pathExists(f + ".manifest") {
		fmt.Println("--- manifest ---")
		if data, err := os.ReadFile(f + ".manifest"); err == nil {
			fmt.Print(string(data))
		}
		fmt.Println("--- contents ---")
	}
	if err := a.printArchiveListing(f); err != nil {
		if a.ctx.Err() != nil {
			a.exit(1)
		}
		a.die("cannot list archive: %s", f)
	}
	a.exit(0)
}

func (a *App) statusMode() {
	cfg := a.cfg
	a.requireVars("LOG_DIR", "BACKUP_PREFIX")
	if errs := cfg.ValidateForStatus(); len(errs) > 0 {
		a.logValidationErrors(errs)
	}
	sf := filepath.Join(cfg.LogDir, "."+cfg.Prefix+".status")
	if !isRegularFile(sf) {
		a.die("no status file found: %s (run a backup first)", sf)
	}
	data, err := os.ReadFile(sf)
	if err != nil {
		a.die("no status file found: %s (run a backup first)", sf)
	}
	if !a.opts.JSON {
		fmt.Print(string(data))
		if len(data) > 0 && data[len(data)-1] != '\n' {
			fmt.Println()
		}
	}
	result := manifestValue(sf, "RESULT")
	archive := manifestValue(sf, "ARCHIVE")
	epochStr := manifestValue(sf, "TIMESTAMP_EPOCH")
	epoch, ok := parseUint(epochStr)
	if !ok {
		epoch = 0
	}
	ageHours := int((time.Now().Unix() - int64(epoch)) / 3600)
	failMsg := ""
	if result != "success" {
		r := result
		if r == "" {
			r = "unknown"
		}
		failMsg = fmt.Sprintf("last backup did not succeed (RESULT=%s)", r)
	} else if archive != "" {
		if fi, err := os.Stat(archive); err != nil || !fi.Mode().IsRegular() {
			failMsg = fmt.Sprintf("last backup archive is missing: %s", archive)
		} else if cfg.MaxBackupAgeHours > 0 && ageHours > cfg.MaxBackupAgeHours {
			failMsg = fmt.Sprintf("last successful backup is %dh old (limit: %dh)", ageHours, cfg.MaxBackupAgeHours)
		}
	} else if cfg.MaxBackupAgeHours > 0 && ageHours > cfg.MaxBackupAgeHours {
		failMsg = fmt.Sprintf("last successful backup is %dh old (limit: %dh)", ageHours, cfg.MaxBackupAgeHours)
	}
	if a.opts.JSON {
		payload := map[string]any{
			"ok":              failMsg == "",
			"result":          result,
			"mode":            manifestValue(sf, "MODE"),
			"archive":         archive,
			"timestamp_local": manifestValue(sf, "TIMESTAMP_LOCAL"),
			"timestamp_utc":   manifestValue(sf, "TIMESTAMP_UTC"),
			"timestamp_epoch": epoch,
			"message":         manifestValue(sf, "MESSAGE"),
			"age_hours":       ageHours,
			"max_age_hours":   cfg.MaxBackupAgeHours,
		}
		if failMsg != "" {
			payload["error"] = failMsg
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(payload)
		if failMsg != "" {
			a.log.Errorf("%s", failMsg)
			a.exit(1)
		}
		a.exit(0)
	}
	if failMsg != "" {
		a.log.Errorf("%s", failMsg)
		a.exit(1)
	}
	a.exit(0)
}

// ---------------------------------------------------------------------------
// --doctor: configuration health check (diagnostic aid)
// ---------------------------------------------------------------------------

type doctorCheck struct {
	Name    string `json:"name"`
	Status  string `json:"status"` // OK, WARN, ERROR
	Message string `json:"message"`
}

type doctorReport struct {
	OK        bool              `json:"ok"`
	Version   string            `json:"version"`
	Commit    string            `json:"commit"`
	BuildDate string            `json:"build_date"`
	ConfigDir string            `json:"config_dir"`
	Checks    []doctorCheck     `json:"checks"`
	Config    map[string]string `json:"config"`
}

func (a *App) doctorMode() {
	a.failureHookRan = true
	cfg := a.cfg
	report := doctorReport{
		Version:   a.meta.Version,
		Commit:    a.meta.Commit,
		BuildDate: a.meta.BuildDate,
		ConfigDir: cfg.Dir,
		Config: map[string]string{
			"SOURCE_DIR":                cfg.SourceDir,
			"CONFIG_SOURCE_DIR":         cfg.ConfigSourceDir,
			"BACKUP_DIR":                cfg.BackupDir,
			"LOG_DIR":                   cfg.LogDir,
			"BACKUP_PREFIX":             cfg.Prefix,
			"ARCHIVE_FORMAT":            cfg.ArchiveFormat,
			"COMPRESSOR":                cfg.Compressor,
			"ARCHIVE_EXT":               cfg.ArchiveExt,
			"STAGING_ENABLED":           boolStr(cfg.StagingEnabled),
			"ENCRYPTED":                 boolStr(cfg.Encrypted),
			"STRICT_HOOKS":              cfg.StrictHooks,
			"RETENTION_VERIFY":          cfg.RetentionVerify,
			"LOCK_IMPL":                 cfg.LockImpl,
			"MAX_BACKUPS":               strconv.Itoa(cfg.MaxBackups),
			"MIN_BACKUPS":               strconv.Itoa(cfg.MinBackups),
			"MAX_PRE_RESTORE_SNAPSHOTS": strconv.Itoa(cfg.MaxPreRestoreSnapshots),
			"MAX_BACKUP_AGE_DAYS":       strconv.Itoa(cfg.MaxBackupAgeDays),
			"MAX_BACKUP_TOTAL_MB":       strconv.Itoa(cfg.MaxBackupTotalMB),
			"MAX_BACKUP_AGE_HOURS":      strconv.Itoa(cfg.MaxBackupAgeHours),
			"SYNC_TARGETS":              strings.Join(cfg.SyncTargets, " "),
		},
	}
	add := func(name, status, msg string) {
		report.Checks = append(report.Checks, doctorCheck{Name: name, Status: status, Message: msg})
	}
	hasError := false
	// 1. Common config validation
	errs := cfg.ValidateCommon()
	if len(errs) > 0 {
		hasError = true
		for _, e := range errs {
			add("config", "ERROR", e)
		}
	} else {
		add("config", "OK", "all configuration values are valid")
	}
	// 2. Required vars
	var missing []string
	for _, key := range []string{"SOURCE_DIR", "BACKUP_DIR"} {
		if cfg.Raw[key] == "" {
			missing = append(missing, key)
		}
	}
	if len(missing) > 0 {
		hasError = true
		add("required", "ERROR", "missing required config: "+strings.Join(missing, " "))
	} else {
		add("required", "OK", "SOURCE_DIR and BACKUP_DIR are set")
	}
	if cfg.StopCommand != "" && cfg.StartCommand == "" {
		hasError = true
		add("service", "ERROR", "STOP_COMMAND is set but START_COMMAND is empty; refusing to stop without start")
	} else if cfg.StopCommand != "" {
		add("service", "OK", "service stop/start commands configured")
	} else {
		add("service", "OK", "service lifecycle disabled (STOP_COMMAND not set)")
	}
	// 3. Source
	var spec SourceSpec
	if cfg.SourceDir != "" {
		s, err := resolveSource(cfg.SourceDir)
		if err != nil {
			hasError = true
			add("source", "ERROR", err.Error())
		} else {
			spec = s
			add("source", "OK", fmt.Sprintf("kind=%s members=%d path=%s", spec.Kind, spec.MatchCount, cfg.SourceDir))
		}
	} else {
		add("source", "SKIP", "SOURCE_DIR is not set")
	}
	// 4. Nesting
	if spec.Kind == "dir" && cfg.SourceDir != "/" && cfg.BackupDir != "" && cfg.LogDir != "" {
		inB := strings.HasPrefix(cfg.BackupDir, cfg.SourceDir+"/")
		inL := strings.HasPrefix(cfg.LogDir, cfg.SourceDir+"/")
		if cfg.BackupDir == "/" || cfg.LogDir == "/" || cfg.BackupDir == cfg.SourceDir || cfg.LogDir == cfg.SourceDir {
			hasError = true
			add("nesting", "ERROR", "BACKUP_DIR/LOG_DIR must not be / or equal to SOURCE_DIR")
		} else if (inB || inL) && !cfg.AllowBackupInsideSource {
			hasError = true
			add("nesting", "ERROR", "BACKUP_DIR/LOG_DIR is inside SOURCE_DIR and would be archived on every run (set ALLOW_BACKUP_INSIDE_SOURCE=1 to exclude it instead)")
		} else if inB || inL {
			add("nesting", "WARN", "BACKUP_DIR/LOG_DIR is inside SOURCE_DIR; it will be excluded from the archive")
		} else {
			add("nesting", "OK", "BACKUP_DIR and LOG_DIR are outside SOURCE_DIR")
		}
	}
	// 5. Directories writable
	checkDir := func(name, label string) {
		if label == "" {
			return
		}
		if fi, err := os.Stat(label); err == nil {
			if !fi.IsDir() {
				hasError = true
				add(name, "ERROR", fmt.Sprintf("%s is not a directory: %s", name, label))
				return
			}
			if err := syscall.Access(label, 2); err != nil {
				hasError = true
				add(name, "ERROR", fmt.Sprintf("%s is not writable: %s", name, label))
				return
			}
			add(name, "OK", label+" (exists, writable)")
			return
		}
		parent := existingParent(label)
		if err := syscall.Access(parent, 2); err != nil {
			hasError = true
			add(name, "ERROR", fmt.Sprintf("%s cannot be created: %s (parent %s not writable)", name, label, parent))
			return
		}
		add(name, "OK", fmt.Sprintf("%s (will be created; parent %s writable)", label, parent))
	}
	if cfg.BackupDir != "" {
		checkDir("backup_dir", cfg.BackupDir)
	}
	if cfg.LogDir != "" {
		checkDir("log_dir", cfg.LogDir)
	}
	// 6. Free space estimate
	if spec.Kind != "" && cfg.BackupDir != "" {
		needBytes := a.sourceSizeBytes(spec)
		if cfg.StagingEnabled {
			needBytes *= 2
		}
		if avail, err := freeBytes(existingParent(cfg.BackupDir)); err == nil {
			needKB := (needBytes + 1023) / 1024
			availKB := avail / 1024
			if avail < needBytes {
				status := "ERROR"
				if cfg.AllowLowSpace {
					status = "WARN"
				}
				add("space", status, fmt.Sprintf("available %d KB, estimated need %d KB on %s", availKB, needKB, existingParent(cfg.BackupDir)))
				if status == "ERROR" {
					hasError = true
				}
			} else {
				add("space", "OK", fmt.Sprintf("available %d KB, estimated need %d KB", availKB, needKB))
			}
		}
	}
	// 7. Exclude file
	if cfg.ExcludeFile != "" {
		if _, err := buildExcluder(cfg); err != nil {
			hasError = true
			add("exclude", "ERROR", "cannot read EXCLUDE_FILE: "+cfg.ExcludeFile)
		} else {
			add("exclude", "OK", cfg.ExcludeFile)
		}
	}
	// 8. External tools
	tools := []struct {
		name string
		need bool
	}{
		{"gpg", cfg.Encrypted},
		{"pigz", cfg.ArchiveFormat == "tgz" && cfg.Compressor == "pigz"},
		{"zstd", cfg.ArchiveFormat == "tgz" && cfg.Compressor == "zstd"},
	}
	for _, t := range tools {
		if !t.need {
			continue
		}
		if p, err := exec.LookPath(t.name); err == nil {
			add("tool:"+t.name, "OK", p)
		} else {
			hasError = true
			add("tool:"+t.name, "ERROR", t.name+" not found in PATH")
		}
	}
	needsRsync := false
	for _, t := range cfg.SyncTargets {
		if strings.Contains(t, ":") {
			needsRsync = true
		}
	}
	if needsRsync {
		if p, err := exec.LookPath("rsync"); err == nil {
			add("tool:rsync", "OK", p)
		} else {
			hasError = true
			add("tool:rsync", "ERROR", "rsync not found in PATH (required for remote SYNC_TARGETS)")
		}
	}
	// 9. Latest backup / status
	if cfg.BackupDir != "" && isDir(cfg.BackupDir) {
		files := a.listArchiveFiles()
		if len(files) == 0 {
			add("archive", "WARN", fmt.Sprintf("no backup archive found in %s (prefix: %s)", cfg.BackupDir, cfg.Prefix))
		} else {
			latest := files[0]
			fi, _ := os.Stat(latest)
			msg := latest
			if fi != nil {
				msg = fmt.Sprintf("%s (%d KB, %s)", latest, fi.Size()/1024, fi.ModTime().Format("2006-01-02 15:04:05"))
			}
			add("archive", "OK", msg)
			if !a.isArchiveReadable(latest) {
				add("archive_readable", "WARN", "latest archive could not be listed: "+latest)
			}
		}
	}
	if cfg.LogDir != "" {
		sf := filepath.Join(cfg.LogDir, "."+cfg.Prefix+".status")
		if isRegularFile(sf) {
			result := manifestValue(sf, "RESULT")
			if result == "success" {
				add("status", "OK", "last backup succeeded at "+manifestValue(sf, "TIMESTAMP_LOCAL"))
			} else {
				add("status", "WARN", fmt.Sprintf("last backup RESULT=%s (%s)", result, manifestValue(sf, "MESSAGE")))
			}
		} else {
			add("status", "SKIP", "no status file yet")
		}
	}
	report.OK = !hasError
	if a.opts.JSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(report)
	} else {
		fmt.Printf("backup doctor (%s, commit %s, built %s)\n", report.Version, report.Commit, report.BuildDate)
		fmt.Printf("config dir: %s\n\n", report.ConfigDir)
		for _, c := range report.Checks {
			fmt.Printf("[%-5s] %-16s %s\n", c.Status, c.Name, c.Message)
		}
		fmt.Println()
		if report.OK {
			fmt.Println("result: OK")
		} else {
			fmt.Println("result: PROBLEMS FOUND")
		}
	}
	if !report.OK {
		a.exit(1)
	}
	a.exit(0)
}

func boolStr(b bool) string {
	if b {
		return "1"
	}
	return "0"
}
