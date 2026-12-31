package backup

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

func (a *App) configSourceKind() string {
	p := a.cfg.ConfigSourceDir
	if p == "" {
		return "dir"
	}
	if strings.Contains(p, "*") {
		return "glob"
	}
	if fi, err := os.Stat(p); err == nil && fi.Mode().IsRegular() {
		return "file"
	}
	return "dir"
}

func (a *App) guardRestoreTarget(partial bool) {
	target := a.cfg.SourceDir
	if target == "/" {
		a.die("refusing to restore to root directory")
	}
	rel := strings.TrimPrefix(target, "/")
	if !strings.Contains(rel, "/") {
		if !a.cfg.AllowTopLevelRestore {
			a.die("refusing to restore into top-level directory: %s (set ALLOW_TOP_LEVEL_RESTORE=1 to override)", target)
		}
	}
	systemPrefixes := []string{"/etc/", "/usr/", "/var/", "/bin/", "/sbin/", "/lib/", "/lib64/", "/boot/", "/root/", "/proc/", "/sys/", "/dev/"}
	for _, sp := range systemPrefixes {
		if strings.HasPrefix(target, sp) {
			rest := strings.TrimPrefix(target, sp)
			if !strings.Contains(rest, "/") {
				if !a.cfg.AllowSystemDirRestore {
					a.die("refusing to restore into system directory: %s (set ALLOW_SYSTEM_DIR_RESTORE=1 to override)", target)
				}
			}
			break
		}
	}
	if !partial {
		if strings.HasPrefix(a.cfg.BackupDir+"/", target+"/") {
			a.die("refusing to restore into %s: it contains BACKUP_DIR (%s)", target, a.cfg.BackupDir)
		}
		if strings.HasPrefix(a.cfg.LogDir+"/", target+"/") {
			a.die("refusing to restore into %s: it contains LOG_DIR (%s)", target, a.cfg.LogDir)
		}
	}
}

func readPromptLine(r *bufio.Reader) string {
	line, err := r.ReadString('\n')
	if err != nil && line == "" {
		return ""
	}
	return strings.TrimRight(line, "\r\n")
}

func (a *App) rollbackRestore(msg, oldSide string) {
	a.log.Errorf("%s", msg)
	if oldSide != "" && pathExists(oldSide) {
		_ = os.RemoveAll(a.cfg.SourceDir)
		if err := os.Rename(oldSide, a.cfg.SourceDir); err == nil {
			a.log.Infof("previous data restored to %s", a.cfg.SourceDir)
		} else {
			a.log.Errorf("rollback failed; previous data left at: %s", oldSide)
		}
	}
	a.oldSide = ""
	if a.restoreTmp != "" {
		_ = os.RemoveAll(a.restoreTmp)
		a.restoreTmp = ""
	}
	a.exit(1)
}

func (a *App) restorePartialFiles(archive string) {
	cfg := a.cfg
	parent := filepath.Dir(cfg.SourceDir)
	if err := os.MkdirAll(parent, 0o777); err != nil {
		a.die("cannot create parent directory: %s", parent)
	}
	if err := os.MkdirAll(cfg.SourceDir, 0o777); err != nil {
		a.die("cannot create restore target directory: %s", cfg.SourceDir)
	}
	tmp, err := os.MkdirTemp(parent, "."+cfg.Prefix+"_restore.")
	if err != nil {
		a.die("cannot create temp dir in %s", parent)
	}
	a.restoreTmp = tmp
	if err := a.extractArchive(archive, tmp); err != nil {
		if a.ctx.Err() != nil {
			a.exit(1)
		}
		a.log.Errorf("extraction failed. See %s", a.log.path)
		a.exit(1)
	}
	entries, err := os.ReadDir(tmp)
	if err != nil {
		a.log.Errorf("extraction failed. See %s", a.log.path)
		a.exit(1)
	}
	var names []string
	for _, de := range entries {
		if de.IsDir() {
			a.log.Errorf("partial archive contains an unexpected directory entry: %s", de.Name())
			a.exit(1)
		}
		names = append(names, de.Name())
	}
	if len(names) == 0 {
		a.log.Errorf("archive is empty")
		a.exit(1)
	}
	oldDir, err := os.MkdirTemp(parent, "."+cfg.Prefix+"_restore_old.")
	if err != nil {
		a.die("cannot create rollback directory in %s", parent)
	}
	a.partialTarget = cfg.SourceDir
	a.partialOldDir = oldDir
	a.partialPlaced = nil
	a.partialRestoreStarted = true

	for _, name := range names {
		dest := filepath.Join(cfg.SourceDir, name)
		if fi, err := os.Lstat(dest); err == nil && fi.IsDir() {
			a.log.Errorf("refusing to overwrite directory with a file: %s", dest)
			a.exit(1)
		}
		if _, err := os.Lstat(dest); err == nil {
			if err := os.Rename(dest, filepath.Join(oldDir, name)); err != nil {
				a.log.Errorf("failed to move existing file aside: %s", dest)
				a.exit(1)
			}
		}
	}
	for _, name := range names {
		if err := os.Rename(filepath.Join(tmp, name), filepath.Join(cfg.SourceDir, name)); err != nil {
			a.log.Errorf("failed to move restored file into place: %s", name)
			a.exit(1)
		}
		a.partialPlaced = append(a.partialPlaced, name)
	}
	a.partialRestoreDone = true
	_ = os.RemoveAll(oldDir)
	a.partialOldDir = ""
	_ = os.RemoveAll(tmp)
	a.restoreTmp = ""
	syncFS()
}

func (a *App) restoreMode() {
	a.runMode = "restore"
	cfg := a.cfg

	a.requireVars("BACKUP_DIR", "SOURCE_DIR", "BACKUP_PREFIX")
	if errs := cfg.ValidateCommon(); len(errs) > 0 {
		a.logValidationErrors(errs)
	}
	if !isDir(cfg.BackupDir) {
		a.die("backup directory does not exist: %s", cfg.BackupDir)
	}
	if cfg.StopCommand != "" && cfg.StartCommand == "" {
		a.die("STOP_COMMAND is set but START_COMMAND is empty; refusing to stop without start")
	}

	archive := a.selectArchive()
	manifest, _ := readKVFile(archive + ".manifest")
	archiveKind := manifest["SOURCE_KIND"]
	restorePartial := false
	switch archiveKind {
	case "file", "glob":
		restorePartial = true
	default:
		archiveKind = "dir"
	}
	configKind := a.configSourceKind()
	if restorePartial && !a.opts.TargetDirGiven {
		// Partial archives merge into the source parent directory. This must
		// depend on the configured path only, never on whether the backed-up
		// file still exists on disk right now (a missing file used to be
		// restored as a directory named after the file).
		if cfg.ConfigSourceDir == "" {
			a.die("restore target is not configured (set SOURCE_DIR or pass --target-dir)")
		}
		cfg.SourceDir = filepath.Dir(cfg.ConfigSourceDir)
	} else if !restorePartial && !a.opts.TargetDirGiven {
		if configKind == "file" || configKind == "glob" {
			a.die("archive is a full directory backup but SOURCE_DIR is not a directory: %s (use --target-dir DIR)", cfg.ConfigSourceDir)
		}
	}
	a.guardRestoreTarget(restorePartial)

	manageService := true
	if restorePartial {
		if cfg.ConfigSourceDir == "" || cfg.SourceDir != filepath.Dir(cfg.ConfigSourceDir) {
			manageService = false
		}
	} else if cfg.SourceDir != cfg.ConfigSourceDir {
		manageService = false
	}
	if restorePartial {
		a.setSourceState(SourceSpec{Kind: archiveKind, Base: cfg.SourceDir, SourceDir: cfg.SourceDir, MatchCount: 1})
	} else {
		a.setSourceState(SourceSpec{Kind: "dir", Base: filepath.Dir(cfg.SourceDir), Member: filepath.Base(cfg.SourceDir), Members: []string{filepath.Base(cfg.SourceDir)}, SourceDir: cfg.SourceDir, MatchCount: 1})
	}
	if cfg.ManageServiceForTarget {
		manageService = true
	}

	var startEpoch time.Time
	logf := ""
	ts := ""
	if !a.opts.DryRun {
		if err := ensureDir(cfg.LogDir, "log directory"); err != nil {
			a.die("%s", err.Error())
		}
		a.acquireLock()
		startEpoch = time.Now()
		ts = a.uniqueTimestamp()
		logf = filepath.Join(cfg.LogDir, fmt.Sprintf("%s_restore_%s.log", cfg.Prefix, ts))
		if err := a.log.setLogFile(logf); err != nil {
			a.die("cannot create log file: %s", logf)
		}
		a.log.Infof("restore mode started (timestamp: %s)", ts)
	}

	// Scan by directory prefix instead of filepath.Glob so SOURCE_DIR paths
	// containing glob metacharacters ('[', '*', '?') never break detection.
	leftoverParent := filepath.Dir(cfg.SourceDir)
	leftoverPrefix := filepath.Base(cfg.SourceDir) + ".pre_restore."
	if entries, err := os.ReadDir(leftoverParent); err == nil {
		for _, de := range entries {
			if strings.HasPrefix(de.Name(), leftoverPrefix) {
				a.die("found leftover from an interrupted restore: %s (move or remove it manually before restoring)", filepath.Join(leftoverParent, de.Name()))
			}
		}
	}

	a.log.Infof("archive to restore: %s", archive)
	if manifest != nil {
		a.log.Infof("archive source: %s (created %s)", manifest["SOURCE_DIR"], manifest["TIMESTAMP_UTC"])
	}
	if restorePartial {
		a.log.Infof("restore mode   : partial merge (source kind: %s)", archiveKind)
	}
	if err := a.validateArchiveMembers(archive); err != nil {
		a.log.Errorf("%s", err.Error())
		if a.ctx.Err() != nil {
			a.exit(1)
		}
		a.die("archive failed member validation; refusing to restore: %s", archive)
	}
	needBytes := a.estimateExtractBytes(archive)
	a.checkRestoreSpace(needBytes)

	if a.opts.DryRun {
		needKB := (needBytes + 1023) / 1024
		a.log.Infof("dry-run: restore would run")
		a.log.Infof("archive        : %s", archive)
		a.log.Infof("restore target : %s", cfg.SourceDir)
		a.log.Infof("expanded size  : %d KB", needKB)
		ms := 0
		if manageService {
			ms = 1
		}
		a.log.Infof("service manage : %d", ms)
		a.exit(0)
	}

	fmt.Printf("Backup archive : %s\n", archive)
	fmt.Printf("Restore target : %s\n", cfg.SourceDir)
	mode := 0
	if a.opts.AssumeYes {
		mode = 2
		a.log.Infof("--yes given: restoring with a pre-restore safety snapshot")
	} else {
		fmt.Printf("Proceed with restore? [y/yes to confirm, others to cancel]: ")
		reader := bufio.NewReader(os.Stdin)
		answer := readPromptLine(reader)
		lower := strings.ToLower(answer)
		if lower != "y" && lower != "yes" {
			a.log.Infof("restore cancelled by user")
			a.exit(3)
		}
		fmt.Printf("How to handle the existing data folder?\n")
		fmt.Printf("  1) Overwrite existing data directly\n")
		fmt.Printf("  2) Back up current data first, then overwrite\n")
		fmt.Printf("     (saved as: %s_backup_before_restore_%s%s)\n", cfg.Prefix, ts, cfg.ArchiveExt)
		fmt.Printf("  3) Cancel\n")
		fmt.Printf("Enter option [1/2/3]: ")
		option := readPromptLine(reader)
		switch option {
		case "1":
			mode = 1
		case "2":
			mode = 2
		default:
			a.log.Infof("restore cancelled by user")
			a.exit(3)
		}
	}

	if manageService {
		if !a.runHookChain(a.ctx, "PRE_RESTORE", "PRE_RESTORE_COMMAND") {
			if a.ctx.Err() != nil {
				a.exit(1)
			}
			a.log.Errorf("pre-restore hook failed; aborting restore")
			a.exit(1)
		}
		if cfg.StopCommand != "" {
			a.stopService()
		} else {
			a.log.Warnf("STOP_COMMAND not set; restoring without stopping any service")
		}
	} else {
		a.log.Infof("restore target differs from configured SOURCE_DIR; service commands and hooks skipped (set MANAGE_SERVICE_FOR_TARGET=1 to override)")
	}

	if mode == 2 {
		if cfg.MaxPreRestoreSnapshots < 1 {
			a.log.Warnf("MAX_PRE_RESTORE_SNAPSHOTS is 0; skipping the pre-restore snapshot")
		} else if restorePartial {
			var names []string
			_ = a.withPlainArchive(archive, func(plain string) error {
				list, err := a.listPlainEntries(plain)
				if err != nil {
					return err
				}
				seen := map[string]bool{}
				for _, e := range list {
					n := strings.TrimSuffix(e.Name, "/")
					if n == "" || strings.Contains(n, "/") {
						continue
					}
					if !seen[n] {
						seen[n] = true
						names = append(names, n)
					}
				}
				return nil
			})
			var snapMembers []string
			for _, name := range names {
				dest := filepath.Join(cfg.SourceDir, name)
				if fi, err := os.Lstat(dest); err == nil && (fi.Mode().IsRegular() || fi.Mode()&os.ModeSymlink != 0) {
					snapMembers = append(snapMembers, name)
				}
			}
			sort.Strings(snapMembers)
			if len(snapMembers) > 0 {
				pre := filepath.Join(cfg.BackupDir, fmt.Sprintf("%s_backup_before_restore_%s%s", cfg.Prefix, ts, cfg.ArchiveExt))
				a.log.Infof("creating pre-restore backup: %s", pre)
				snapKind := "glob"
				if len(snapMembers) == 1 {
					snapKind = "file"
				}
				src := SourceSpec{
					Kind:       snapKind,
					Base:       cfg.SourceDir,
					Member:     "",
					Members:    snapMembers,
					SourceDir:  cfg.SourceDir,
					MatchCount: len(snapMembers),
				}
				a.createPreRestoreSnapshot(pre, src)
			} else {
				a.log.Infof("no existing target files to include in the pre-restore snapshot")
			}
		} else if pathExists(cfg.SourceDir) {
			pre := filepath.Join(cfg.BackupDir, fmt.Sprintf("%s_backup_before_restore_%s%s", cfg.Prefix, ts, cfg.ArchiveExt))
			a.log.Infof("creating pre-restore backup: %s", pre)
			src := SourceSpec{
				Kind:       "dir",
				Base:       filepath.Dir(cfg.SourceDir),
				Member:     filepath.Base(cfg.SourceDir),
				Members:    []string{filepath.Base(cfg.SourceDir)},
				SourceDir:  cfg.SourceDir,
				MatchCount: 1,
			}
			a.createPreRestoreSnapshot(pre, src)
		} else {
			a.log.Warnf("source dir does not exist, skipping pre-restore backup")
		}
	}

	if restorePartial {
		a.log.Infof("extracting archive (partial merge): %s", archive)
		a.restorePartialFiles(archive)
	} else {
		a.log.Infof("extracting archive: %s", archive)
		parent := filepath.Dir(cfg.SourceDir)
		if err := os.MkdirAll(parent, 0o777); err != nil {
			a.die("cannot create parent directory: %s", parent)
		}
		tmp, err := os.MkdirTemp(parent, "."+cfg.Prefix+"_restore.")
		if err != nil {
			a.die("cannot create temp dir in %s", parent)
		}
		a.restoreTmp = tmp
		if err := a.extractArchive(archive, tmp); err != nil {
			if a.ctx.Err() != nil {
				a.exit(1)
			}
			a.log.Errorf("extraction failed. See %s", a.log.path)
			a.exit(1)
		}
		entries, err := os.ReadDir(tmp)
		if err != nil {
			a.log.Errorf("extraction failed. See %s", a.log.path)
			a.exit(1)
		}
		if len(entries) == 0 {
			a.log.Errorf("archive is empty")
			a.exit(1)
		}
		oldSide := ""
		if pathExists(cfg.SourceDir) {
			oldSide = fmt.Sprintf("%s.pre_restore.%d", cfg.SourceDir, os.Getpid())
			a.oldSide = oldSide
			a.restoreSwapStarted = true
			if err := os.Rename(cfg.SourceDir, oldSide); err != nil {
				a.log.Errorf("failed to move existing data aside: %s. See %s", cfg.SourceDir, a.log.path)
				a.oldSide = ""
				a.restoreSwapStarted = false
				a.exit(1)
			}
		}
		if len(entries) == 1 && entries[0].IsDir() {
			top := filepath.Join(tmp, entries[0].Name())
			if err := os.Rename(top, cfg.SourceDir); err != nil {
				a.rollbackRestore(fmt.Sprintf("failed to move restored data to %s", cfg.SourceDir), oldSide)
			}
		} else {
			if err := os.MkdirAll(cfg.SourceDir, 0o777); err != nil {
				a.rollbackRestore(fmt.Sprintf("cannot create %s", cfg.SourceDir), oldSide)
			}
			for _, de := range entries {
				if err := os.Rename(filepath.Join(tmp, de.Name()), filepath.Join(cfg.SourceDir, de.Name())); err != nil {
					a.rollbackRestore(fmt.Sprintf("failed to move restored entry: %s", de.Name()), oldSide)
				}
			}
		}
		a.restoreSwapDone = true
		_ = os.RemoveAll(tmp)
		a.restoreTmp = ""
		syncFS()
		if oldSide != "" && pathExists(oldSide) {
			if err := os.RemoveAll(oldSide); err != nil {
				a.log.Warnf("could not remove old data: %s", oldSide)
			}
		}
		a.oldSide = ""
	}

	if manageService {
		a.ensureServiceStarted(a.ctx)
		if !a.runHookChain(a.ctx, "POST_RESTORE", "POST_RESTORE_COMMAND") {
			if a.ctx.Err() != nil {
				a.exit(1)
			}
			a.log.Errorf("post-restore hook failed")
			a.exit(1)
		}
	}

	if cfg.MaxPreRestoreSnapshots >= 1 {
		snapMatch := func(name string) bool {
			return strings.HasPrefix(name, cfg.Prefix+"_backup_before_restore_") && supportedArchiveSuffix(name)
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
	restoreLogMatch := func(name string) bool {
		return strings.HasPrefix(name, cfg.Prefix+"_restore_") && strings.HasSuffix(name, ".log")
	}
	a.cleanupOldFiles(cleanupSpec{
		dir:        cfg.LogDir,
		match:      restoreLogMatch,
		keep:       cfg.MaxBackups,
		verify:     false,
		minKeep:    1,
		maxAgeDays: cfg.MaxBackupAgeDays,
		protect:    logf,
	})

	elapsed := int64(time.Since(startEpoch).Seconds())
	a.log.Infof("restore completed successfully in %ds", elapsed)
	a.log.Infof("restored from: %s", archive)
	a.log.Infof("restored to:   %s", cfg.SourceDir)
	a.exit(0)
}

// createPreRestoreSnapshot archives the pre-restore state with NO exclude
// filter so safety snapshots are complete even when EXCLUDE_FILE /
// EXCLUDE_PATTERNS would skip those files. Sidecar write failures abort the
// restore before touching target data.
func (a *App) createPreRestoreSnapshot(pre string, src SourceSpec) {
	stats, err := a.makeArchive(pre, src, nil, "", "")
	if err != nil {
		if a.ctx.Err() != nil {
			a.exit(1)
		}
		a.log.Errorf("pre-restore backup failed. See %s", a.log.path)
		a.exit(1)
	}
	if err := a.writeChecksum(pre); err != nil {
		a.log.Errorf("pre-restore checksum failed: %v", err)
		a.exit(1)
	}
	if err := a.writeManifest(pre, stats.Entries, stats.SizeKB, 0, stats.TarRC, a.cfg.SourceDir, src.Kind); err != nil {
		a.log.Errorf("pre-restore manifest failed: %v", err)
		a.exit(1)
	}
	syncFS()
	a.log.Infof("pre-restore backup created")
}
