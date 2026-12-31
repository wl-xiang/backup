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

func (a *App) checkManifestEntries(file string, count int) bool {
	mf := file + ".manifest"
	if !pathExists(mf) {
		return true
	}
	m, ok := readKVFile(mf)
	if !ok {
		a.log.Errorf("cannot read manifest sidecar: %s", mf)
		return false
	}
	expected := m["ENTRIES"]
	want, ok := parseUint(expected)
	if !ok {
		a.log.Errorf("manifest has invalid ENTRIES for %s: %q", file, expected)
		return false
	}
	if want != count {
		a.log.Errorf("manifest entry count mismatch for %s (manifest: %s, archive: %d)", file, expected, count)
		return false
	}
	return true
}

// verifyOne performs full verification of one archive: checksum sidecar
// (required under STRICT_TAR=1, verified when present), a full stream read
// (verifying gzip CRC / zstd status or zip CRC32 per member) and manifest
// ENTRIES consistency against the count observed during that single full read.
func (a *App) verifyOne(f string) (bool, string) {
	if pathExists(f + ".sha256") {
		if !a.checkChecksum(f, true) {
			return false, "checksum mismatch"
		}
	} else if a.cfg.StrictTar {
		a.log.Errorf("missing checksum sidecar: %s (STRICT_TAR=1)", f+".sha256")
		return false, "missing checksum sidecar"
	}
	count, ok := a.verifyFullReadAndCount(f)
	if !ok {
		return false, "data error during full read"
	}
	if !a.checkManifestEntries(f, count) {
		return false, "manifest mismatch"
	}
	return true, ""
}

type verifyItemJSON struct {
	Archive string `json:"archive"`
	OK      bool   `json:"ok"`
	Error   string `json:"error"`
}

type verifyReportJSON struct {
	OK      bool             `json:"ok"`
	Checked int              `json:"checked"`
	Failed  int              `json:"failed"`
	Results []verifyItemJSON `json:"results"`
}

// verifyMode and listMode are strictly read-only: they never take the backup
// lock (a long backup must not block verification/listing of existing
// archives, and readers must not delay backups) and never create LOG_DIR or
// lock files. Decrypted plaintext, when needed for .gpg archives, lives only
// in runTmpDir and is removed by cleanup.
func (a *App) verifyMode() {
	cfg := a.cfg
	if errs := cfg.ValidateCommon(); len(errs) > 0 {
		a.logValidationErrors(errs)
	}

	var files []string
	if a.opts.VerifyFile != "" {
		lf := a.opts.VerifyFile
		if !filepath.IsAbs(lf) {
			lf = filepath.Join(mustGetwd(), lf)
		}
		lf = filepath.Clean(lf)
		if !isRegularFile(lf) {
			a.die("archive not found: %s", lf)
		}
		if err := a.requireDecryptionFor(lf); err != nil {
			a.die("%s", err.Error())
		}
		files = []string{lf}
	} else {
		a.requireVars("BACKUP_DIR", "BACKUP_PREFIX")
		if !isDir(cfg.BackupDir) {
			a.die("backup directory does not exist: %s", cfg.BackupDir)
		}
		all := a.listArchiveFiles()
		if len(all) == 0 {
			a.die("no backup archive found in %s (prefix: %s)", cfg.BackupDir, cfg.Prefix)
		}
		if a.opts.VerifyAll {
			files = all
		} else {
			files = all[:1]
		}
	}

	report := verifyReportJSON{OK: true, Results: make([]verifyItemJSON, 0, len(files))}
	for _, f := range files {
		if a.ctx.Err() != nil {
			a.exit(1)
		}
		if !isRegularFile(f) {
			// Without the backup lock a concurrent retention pass may remove
			// an archive mid-run; that is not corruption.
			a.log.Warnf("skipping archive removed during verification: %s", f)
			continue
		}
		ok, why := a.verifyOne(f)
		report.Checked++
		report.Results = append(report.Results, verifyItemJSON{Archive: f, OK: ok, Error: why})
		if ok {
			if !a.opts.JSON {
				fmt.Printf("OK    %s\n", f)
			}
		} else {
			report.Failed++
			if !a.opts.JSON {
				fmt.Fprintf(os.Stderr, "FAIL  %s (%s)\n", f, why)
			}
		}
	}
	report.OK = report.Failed == 0
	if a.opts.JSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(report)
	}
	if !report.OK {
		a.exit(1)
	}
	a.exit(0)
}

type listJSONEntry struct {
	Name     string `json:"name"`
	Mode     string `json:"mode"`
	Type     string `json:"type"`
	Size     int64  `json:"size"`
	ModTime  string `json:"mod_time"`
	Uid      int    `json:"uid"`
	Gid      int    `json:"gid"`
	Linkname string `json:"linkname"`
}

type listReportJSON struct {
	Archive  string            `json:"archive"`
	Manifest map[string]string `json:"manifest"`
	Entries  []listJSONEntry   `json:"entries"`
}

func (a *App) listMode() {
	cfg := a.cfg
	if errs := cfg.ValidateCommon(); len(errs) > 0 {
		a.logValidationErrors(errs)
	}
	if a.opts.ListFile == "" {
		a.requireVars("BACKUP_DIR", "BACKUP_PREFIX")
		if !isDir(cfg.BackupDir) {
			a.die("backup directory does not exist: %s", cfg.BackupDir)
		}
	}

	var f string
	if a.opts.ListFile != "" {
		lf := a.opts.ListFile
		if !filepath.IsAbs(lf) {
			lf = filepath.Join(mustGetwd(), lf)
		}
		lf = filepath.Clean(lf)
		if !isRegularFile(lf) {
			a.die("archive not found: %s", lf)
		}
		if err := a.requireDecryptionFor(lf); err != nil {
			a.die("%s", err.Error())
		}
		f = lf
	} else {
		f = a.selectArchive()
	}

	if a.opts.JSON {
		mf, ok := readKVFile(f + ".manifest")
		if !ok || mf == nil {
			mf = map[string]string{}
		}
		var entries []archiveEntryInfo
		err := a.withPlainArchive(f, func(plain string) error {
			var err error
			entries, err = a.listPlainEntries(plain)
			return err
		})
		if err != nil {
			if a.ctx.Err() != nil {
				a.exit(1)
			}
			a.die("cannot list archive: %s", f)
		}
		out := make([]listJSONEntry, 0, len(entries))
		for _, e := range entries {
			mode := e.Mode
			if mode.Perm() == 0 && !mode.IsDir() && mode&os.ModeSymlink == 0 {
				mode |= 0o644
			}
			kind := e.Kind
			if kind == "" {
				kind = zipEntryKind(mode)
			}
			out = append(out, listJSONEntry{
				Name:     e.Name,
				Mode:     fileModeString(mode),
				Type:     kind,
				Size:     e.Size,
				ModTime:  e.ModTime.Format("2006-01-02 15:04:05"),
				Uid:      e.Uid,
				Gid:      e.Gid,
				Linkname: e.Linkname,
			})
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(listReportJSON{Archive: f, Manifest: mf, Entries: out})
		a.exit(0)
	}

	if pathExists(f + ".manifest") {
		fmt.Println("--- manifest ---")
		if data, err := os.ReadFile(f + ".manifest"); err == nil {
			fmt.Print(string(data))
			if len(data) > 0 && data[len(data)-1] != '\n' {
				fmt.Println()
			}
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

func parseStatusEpoch(s string) (int64, bool) {
	if s == "" {
		return 0, false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, false
		}
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0, false
	}
	return n, true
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
	m := parseKV(data)
	result := m["RESULT"]
	archive := m["ARCHIVE"]
	epoch, epochOK := parseStatusEpoch(m["TIMESTAMP_EPOCH"])
	ageSec := int64(0)
	if epochOK {
		ageSec = time.Now().Unix() - epoch
		if ageSec < 0 {
			ageSec = 0
		}
	}
	ageHours := int(ageSec / 3600)

	// Freshness must compare seconds, not integer-truncated hours: a backup
	// 1h01m old exceeds a 1h limit even though floor(hours) == 1.
	failMsg := ""
	switch {
	case result != "success":
		r := result
		if r == "" {
			r = "unknown"
		}
		failMsg = fmt.Sprintf("last backup did not succeed (RESULT=%s)", r)
	case archive == "":
		failMsg = "status file has empty ARCHIVE for a successful backup"
	default:
		if fi, err := os.Stat(archive); err != nil || !fi.Mode().IsRegular() {
			failMsg = fmt.Sprintf("last backup archive is missing: %s", archive)
		} else if !epochOK {
			failMsg = fmt.Sprintf("status file has invalid TIMESTAMP_EPOCH: %s", m["TIMESTAMP_EPOCH"])
		} else if cfg.MaxBackupAgeHours > 0 && ageSec > int64(cfg.MaxBackupAgeHours)*3600 {
			failMsg = fmt.Sprintf("last successful backup is %dh old (limit: %dh)", ageHours, cfg.MaxBackupAgeHours)
		}
	}

	if a.opts.JSON {
		payload := map[string]any{
			"ok":              failMsg == "",
			"result":          result,
			"mode":            m["MODE"],
			"archive":         archive,
			"timestamp_local": m["TIMESTAMP_LOCAL"],
			"timestamp_utc":   m["TIMESTAMP_UTC"],
			"timestamp_epoch": epoch,
			"message":         m["MESSAGE"],
			"age_hours":       ageHours,
			"max_age_hours":   cfg.MaxBackupAgeHours,
		}
		if failMsg != "" {
			payload["error"] = failMsg
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(payload)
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
			"HOOK_TIMEOUT_SECONDS":      strconv.Itoa(cfg.HookTimeoutSeconds),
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
	// 2. Required vars (effective values, so --target-dir satisfies SOURCE_DIR)
	var missing []string
	if cfg.SourceDir == "" {
		missing = append(missing, "SOURCE_DIR")
	}
	if cfg.BackupDir == "" {
		missing = append(missing, "BACKUP_DIR")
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
	// 7. Exclude rules
	if cfg.ExcludeFile != "" || len(a.opts.Excludes) > 0 {
		if _, err := buildExcluder(cfg, a.opts.Excludes...); err != nil {
			hasError = true
			add("exclude", "ERROR", "cannot read EXCLUDE_FILE: "+cfg.ExcludeFile)
		} else {
			msg := "built-in exclude rules OK"
			if cfg.ExcludeFile != "" {
				msg = cfg.ExcludeFile
			}
			add("exclude", "OK", msg)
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
		if isRemoteSyncTarget(t) {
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
			st, _ := readKVFile(sf)
			result := st["RESULT"]
			if result == "success" {
				add("status", "OK", "last backup succeeded at "+st["TIMESTAMP_LOCAL"])
			} else {
				add("status", "WARN", fmt.Sprintf("last backup RESULT=%s (%s)", result, st["MESSAGE"]))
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
