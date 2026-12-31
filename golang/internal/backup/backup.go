package backup

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// requireVars checks effective (already resolved) configuration values so
// command-line overrides such as --target-dir satisfy SOURCE_DIR.
func (a *App) requireVars(names ...string) {
	values := map[string]string{
		"SOURCE_DIR":    a.cfg.SourceDir,
		"BACKUP_DIR":    a.cfg.BackupDir,
		"LOG_DIR":       a.cfg.LogDir,
		"BACKUP_PREFIX": a.cfg.Prefix,
	}
	var missing []string
	for _, name := range names {
		v, known := values[name]
		if known {
			if v == "" {
				missing = append(missing, name)
			}
		} else if a.cfg.Raw[name] == "" {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		a.die("missing required config: %s", strings.Join(missing, " "))
	}
}

func (a *App) logValidationErrors(errs []string) {
	for _, e := range errs {
		a.log.Errorf("%s", e)
	}
	a.exit(1)
}

func (a *App) backupMode() {
	a.runMode = "backup"
	cfg := a.cfg

	a.requireVars("SOURCE_DIR", "BACKUP_DIR")
	if cfg.StopCommand != "" && cfg.StartCommand == "" {
		a.die("STOP_COMMAND is set but START_COMMAND is empty; refusing to stop without start")
	}
	if errs := cfg.ValidateCommon(); len(errs) > 0 {
		a.logValidationErrors(errs)
	}
	if cfg.ExcludeFile != "" {
		if fi, err := os.Stat(cfg.ExcludeFile); err != nil || fi.IsDir() {
			a.logValidationErrors([]string{fmt.Sprintf("EXCLUDE_FILE does not exist: %s", cfg.ExcludeFile)})
		}
	}

	spec, err := resolveSource(cfg.SourceDir)
	if err != nil {
		a.die("%s", err.Error())
	}
	a.setSourceState(spec)
	relBackup, relLog := a.checkNesting(spec)

	if a.opts.DryRun {
		a.log.Infof("dry-run: backup would run")
		a.log.Infof("source      : %s", cfg.SourceDir)
		a.log.Infof("source kind : %s (%d file(s))", spec.Kind, spec.MatchCount)
		a.log.Infof("archive     : %s", filepath.Join(cfg.BackupDir, fmt.Sprintf("%s_backup_%s%s", cfg.Prefix, time.Now().Format("20060102_150405"), cfg.ArchiveExt)))
		a.log.Infof("format      : %s", cfg.ArchiveFormat)
		a.log.Infof("compressor  : %s (extension: %s)", cfg.Compressor, cfg.ArchiveExt)
		if cfg.ExcludeFile != "" {
			a.log.Infof("exclude file: %s", cfg.ExcludeFile)
		}
		if cfg.ExcludePatterns != "" {
			a.log.Infof("exclude pats: %s", cfg.ExcludePatterns)
		}
		if len(a.opts.Excludes) > 0 {
			a.log.Infof("cli excludes: %s", strings.Join(a.opts.Excludes, ", "))
		}
		if cfg.Raw["SYNC_TARGETS"] != "" {
			a.log.Infof("sync targets: %s", cfg.Raw["SYNC_TARGETS"])
		}
		stop := cfg.StopCommand
		if stop == "" {
			stop = "<none>"
		}
		start := cfg.StartCommand
		if start == "" {
			start = "<none>"
		}
		a.log.Infof("service stop: %s", stop)
		a.log.Infof("service start: %s", start)
		a.log.Infof("retention   : keep %d archives (min %d), age %dd, total %dMB", cfg.MaxBackups, cfg.MinBackups, cfg.MaxBackupAgeDays, cfg.MaxBackupTotalMB)
		a.exit(0)
	}

	if err := ensureDir(cfg.BackupDir, "backup directory"); err != nil {
		a.die("%s", err.Error())
	}
	if err := ensureDir(cfg.LogDir, "log directory"); err != nil {
		a.die("%s", err.Error())
	}
	a.setupRunTmp()
	ex, err := buildExcluder(cfg, a.opts.Excludes...)
	if err != nil {
		a.die("cannot read EXCLUDE_FILE: %s", cfg.ExcludeFile)
	}
	a.acquireLock()
	a.cleanupStaleArtifacts()
	startTime := time.Now()
	ts := a.uniqueTimestamp()
	file := filepath.Join(cfg.BackupDir, fmt.Sprintf("%s_backup_%s%s", cfg.Prefix, ts, cfg.ArchiveExt))
	a.archivePath = file
	logf := filepath.Join(cfg.LogDir, fmt.Sprintf("%s_backup_%s.log", cfg.Prefix, ts))
	if err := a.log.setLogFile(logf); err != nil {
		a.die("cannot create log file: %s", logf)
	}
	a.log.Infof("backup run started (timestamp: %s)", ts)
	a.log.Infof("source      : %s", cfg.SourceDir)
	a.log.Infof("source kind : %s (%d file(s))", spec.Kind, spec.MatchCount)
	a.log.Infof("archive     : %s", file)
	a.log.Infof("format      : %s", cfg.ArchiveFormat)
	a.log.Infof("log         : %s", logf)
	if cfg.StopCommand == "" {
		a.log.Infof("STOP_COMMAND not set; service lifecycle skipped")
	}
	a.checkFreeSpace(spec)

	if !a.runHookChain(a.ctx, "PRE_BACKUP", "PRE_BACKUP_COMMAND") {
		if a.ctx.Err() != nil {
			a.exit(1)
		}
		a.log.Errorf("pre-backup hook failed; aborting backup")
		a.log.Errorf("backup failed")
		a.exit(1)
	}

	if cfg.StagingEnabled {
		stageName := filepath.Base(cfg.SourceDir)
		if spec.Kind != "dir" {
			stageName = filepath.Base(spec.Base)
			if stageName == "" || stageName == "/" || stageName == "." {
				stageName = "root"
			}
		}
		a.stagingDir = filepath.Join(cfg.BackupDir, ".staging", stageName)
		if err := os.MkdirAll(a.stagingDir, 0o700); err != nil {
			a.die("cannot create staging directory: %s", a.stagingDir)
		}
		a.log.Infof("pre-syncing to staging (service still running): %s", a.stagingDir)
		if err := a.mirrorToStaging(spec, ex, relBackup, relLog); err != nil {
			if a.ctx.Err() != nil {
				a.exit(1)
			}
			a.die("staging pre-sync failed: %v", err)
		}
	}

	if cfg.StopCommand != "" {
		a.stopService()
	}

	archiveSpec := spec
	archiveEx := ex
	arcRelBackup, arcRelLog := relBackup, relLog
	if cfg.StagingEnabled {
		a.log.Infof("final sync to staging (service stopped)")
		if err := a.mirrorToStaging(spec, ex, relBackup, relLog); err != nil {
			if a.ctx.Err() != nil {
				a.exit(1)
			}
			a.log.Errorf("staging final sync failed: %v", err)
			a.log.Errorf("backup failed")
			a.exit(1)
		}
		a.ensureServiceStarted(a.ctx)
		if spec.Kind == "dir" {
			archiveSpec = SourceSpec{
				Kind:       "dir",
				Base:       filepath.Dir(a.stagingDir),
				Member:     filepath.Base(a.stagingDir),
				SourceDir:  a.stagingDir,
				Members:    []string{filepath.Base(a.stagingDir)},
				MatchCount: 1,
			}
		} else {
			archiveSpec = SourceSpec{
				Kind:       spec.Kind,
				Base:       a.stagingDir,
				Member:     spec.Member,
				Pattern:    spec.Pattern,
				SourceDir:  spec.SourceDir,
				Members:    spec.Members,
				MatchCount: spec.MatchCount,
			}
		}
		archiveEx = NewExcludeMatcher(nil)
		arcRelBackup, arcRelLog = "", ""
	}

	a.log.Infof("creating archive from: %s", archiveSpec.Base)
	arcStart := time.Now()
	stats, err := a.makeArchive(file, archiveSpec, archiveEx, arcRelBackup, arcRelLog)
	if err != nil {
		if a.ctx.Err() != nil {
			a.exit(1)
		}
		a.log.Errorf("backup failed")
		a.exit(1)
	}
	arcElapsed := int64(time.Since(arcStart).Seconds())
	if err := a.writeChecksum(file); err != nil {
		a.log.Errorf("%v", err)
		a.die("could not write checksum sidecar: %s.sha256", file)
	}
	if err := a.writeManifest(file, stats.Entries, stats.SizeKB, arcElapsed, stats.TarRC, cfg.SourceDir, spec.Kind); err != nil {
		a.log.Errorf("%v", err)
		a.die("could not write manifest sidecar: %s.manifest", file)
	}
	syncFS()
	a.log.Infof("archive created and verified successfully (%d entries, %d KB)", stats.Entries, stats.SizeKB)

	// Start the service as soon as the data is safely captured.
	a.ensureServiceStarted(a.ctx)

	if len(cfg.SyncTargets) > 0 {
		if !a.syncTargets(file) {
			if cfg.SyncRequired {
				a.log.Errorf("offsite sync failed (SYNC_REQUIRED=1)")
				a.exit(1)
			}
			a.log.Warnf("offsite sync failed (SYNC_REQUIRED=0); local archive is intact")
		}
	}

	if !a.runHookChain(a.ctx, "POST_BACKUP", "POST_BACKUP_COMMAND") {
		if a.ctx.Err() != nil {
			a.exit(1)
		}
		a.log.Errorf("post-backup hook failed")
		a.exit(1)
	}

	if a.ctx.Err() != nil {
		a.exit(1)
	}
	a.runBackupRetention(file, logf)

	elapsed := int64(time.Since(startTime).Seconds())
	a.log.Infof("backup completed successfully in %ds: %s", elapsed, file)
	a.writeStatus("success", file, fmt.Sprintf("backup completed in %ds", elapsed))
	a.statusWritten = true
	a.exit(0)
}

func (a *App) runBackupRetention(file, logf string) {
	cfg := a.cfg
	prefix := cfg.Prefix
	a.log.Infof("retention: keeping newest %d archives/logs", cfg.MaxBackups)
	backupMatch := func(name string) bool {
		return strings.HasPrefix(name, prefix+"_backup_") && !strings.Contains(name, "before_restore") && supportedArchiveSuffix(name)
	}
	a.cleanupOldFiles(cleanupSpec{
		dir:        cfg.BackupDir,
		match:      backupMatch,
		keep:       cfg.MaxBackups,
		verify:     true,
		minKeep:    cfg.MinBackups,
		maxAgeDays: cfg.MaxBackupAgeDays,
		maxTotalKB: int64(cfg.MaxBackupTotalMB) * 1024,
		protect:    file,
	})
	logMatch := func(name string) bool {
		return strings.HasPrefix(name, prefix+"_backup_") && strings.HasSuffix(name, ".log")
	}
	a.cleanupOldFiles(cleanupSpec{
		dir:        cfg.LogDir,
		match:      logMatch,
		keep:       cfg.MaxBackups,
		verify:     false,
		minKeep:    1,
		maxAgeDays: cfg.MaxBackupAgeDays,
		protect:    logf,
	})
	if cfg.MaxPreRestoreSnapshots >= 1 {
		snapMatch := func(name string) bool {
			return strings.HasPrefix(name, prefix+"_backup_before_restore_") && supportedArchiveSuffix(name)
		}
		a.cleanupOldFiles(cleanupSpec{
			dir:        cfg.BackupDir,
			match:      snapMatch,
			keep:       cfg.MaxPreRestoreSnapshots,
			verify:     true,
			minKeep:    0,
			maxAgeDays: cfg.MaxBackupAgeDays,
		})
	}
}
