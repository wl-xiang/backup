package backup

import (
	"archive/tar"
	"archive/zip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

// diff.go implements --diff / --diff-file: a read-only comparison between an
// archive and its would-be restore target. It answers "if I restored this
// archive right now, which files would be created, updated or deleted?" using
// the exact placement rules of restoreMode / restorePartialFiles, and never
// takes the backup lock or creates log/lock files.

type archiveContentEntry struct {
	Name     string // cleaned slash-separated member name (no trailing slash)
	Kind     string // file, dir, symlink, hardlink, other
	Size     int64
	Linkname string
	SHA256   string // hex sha256 of content for regular files (resolved for hardlinks)
}

type diffChangeJSON struct {
	Action string `json:"action"` // create, update, delete
	Path   string `json:"path"`   // slash-relative to target directory
}

type diffSummaryJSON struct {
	Create    int `json:"create"`
	Update    int `json:"update"`
	Delete    int `json:"delete"`
	Unchanged int `json:"unchanged"`
}

type diffReportJSON struct {
	OK        bool             `json:"ok"`
	Identical bool             `json:"identical"`
	Archive   string           `json:"archive"`
	Target    string           `json:"target"`
	Mode      string           `json:"mode"` // replace, partial-merge
	Summary   diffSummaryJSON  `json:"summary"`
	Changes   []diffChangeJSON `json:"changes"`
}

func normalizeDiffMemberName(raw string) string {
	s := strings.ReplaceAll(raw, "\\", "/")
	s = strings.TrimSuffix(s, "/")
	s = path.Clean(cleanMemberName(s))
	if s == "" || s == "." || s == "/" || isUnsafeMemberName(s) {
		return ""
	}
	return s
}

func hardlinkKeyName(raw string) string {
	return normalizeDiffMemberName(raw)
}

// readArchiveContents streams a plaintext archive once, hashing regular file
// bodies (which also verifies zip CRC32 and tar gzip CRC via ts.Finish) and
// resolving hardlink content hashes.
func (a *App) readArchiveContents(plain string) ([]archiveContentEntry, error) {
	var out []archiveContentEntry
	buf := make([]byte, 128*1024)
	if detectArchiveFormat(plain) == "zip" {
		zr, err := zip.OpenReader(plain)
		if err != nil {
			return nil, err
		}
		defer zr.Close()
		for _, f := range zr.File {
			if err := a.ctx.Err(); err != nil {
				return nil, err
			}
			name := normalizeDiffMemberName(f.Name)
			if name == "" {
				if isUnsafeMemberName(f.Name) {
					return nil, fmt.Errorf("unsafe member path: %s", f.Name)
				}
				continue
			}
			mode := f.Mode()
			if mode&(os.ModeDevice|os.ModeCharDevice|os.ModeNamedPipe|os.ModeSocket) != 0 {
				return nil, fmt.Errorf("unsupported member type (device/fifo): %s", f.Name)
			}
			e := archiveContentEntry{
				Name: name,
				Kind: zipEntryKind(mode),
				Size: int64(f.UncompressedSize64),
			}
			switch e.Kind {
			case "symlink":
				link, err := readZipSymlink(f)
				if err != nil {
					return nil, err
				}
				if isUnsafeLinkTarget(link) {
					return nil, fmt.Errorf("unsafe link target: %s", f.Name)
				}
				e.Linkname = link
			case "file":
				rc, err := f.Open()
				if err != nil {
					return nil, err
				}
				h := sha256.New()
				_, cerr := copyWithContext(a.ctx, h, rc, buf)
				closeErr := rc.Close()
				if cerr != nil {
					return nil, cerr
				}
				if closeErr != nil {
					return nil, closeErr
				}
				e.SHA256 = hex.EncodeToString(h.Sum(nil))
			}
			out = append(out, e)
		}
		return resolveHardlinkHashes(out), nil
	}

	ts, err := openTarStream(a.ctx, plain, a.log)
	if err != nil {
		return nil, err
	}
	for {
		if err := a.ctx.Err(); err != nil {
			ts.closeForce()
			return nil, err
		}
		h, err := ts.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			ts.closeForce()
			return nil, err
		}
		if isUnsafeMemberName(h.Name) {
			ts.closeForce()
			return nil, fmt.Errorf("unsafe member path: %s", h.Name)
		}
		name := normalizeDiffMemberName(h.Name)
		if name == "" {
			continue
		}
		kind := tarEntryKind(h.Typeflag)
		if kind == "other" {
			// Skip tar metadata / unknown extension headers just like extractTar.
			continue
		}
		switch h.Typeflag {
		case tar.TypeChar, tar.TypeBlock, tar.TypeFifo:
			ts.closeForce()
			return nil, fmt.Errorf("unsupported member type (device/fifo): %s", h.Name)
		}
		e := archiveContentEntry{
			Name:     name,
			Kind:     kind,
			Size:     h.Size,
			Linkname: h.Linkname,
		}
		switch kind {
		case "symlink":
			if h.Linkname == "" || isUnsafeLinkTarget(h.Linkname) {
				ts.closeForce()
				return nil, fmt.Errorf("unsafe link target: %s", h.Linkname)
			}
		case "hardlink":
			ln := hardlinkKeyName(h.Linkname)
			if ln == "" || isUnsafeLinkTarget(h.Linkname) {
				ts.closeForce()
				return nil, fmt.Errorf("unsafe link target: %s", h.Linkname)
			}
			e.Linkname = ln
		case "file":
			hsh := sha256.New()
			if _, err := copyWithContext(a.ctx, hsh, ts, buf); err != nil {
				ts.closeForce()
				return nil, err
			}
			e.SHA256 = hex.EncodeToString(hsh.Sum(nil))
		}
		out = append(out, e)
	}
	if err := ts.Finish(); err != nil {
		return nil, err
	}
	return resolveHardlinkHashes(out), nil
}

func resolveHardlinkHashes(entries []archiveContentEntry) []archiveContentEntry {
	byName := make(map[string]int, len(entries))
	for i := range entries {
		if _, ok := byName[entries[i].Name]; !ok {
			byName[entries[i].Name] = i
		}
	}
	for pass := 0; pass < len(entries)+1; pass++ {
		changed := false
		for i := range entries {
			if entries[i].Kind != "hardlink" || entries[i].SHA256 != "" {
				continue
			}
			if j, ok := byName[entries[i].Linkname]; ok {
				// Only copy concrete file/symlink-free content or already resolved hash.
				if entries[j].Kind == "file" || entries[j].SHA256 != "" {
					entries[i].SHA256 = entries[j].SHA256
					entries[i].Size = entries[j].Size
					changed = true
				}
			}
		}
		if !changed {
			break
		}
	}
	return entries
}

func hashEqualsDisk(diskPath string, size int64, expectedHex string) bool {
	fi, err := os.Lstat(diskPath)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() != size || expectedHex == "" {
		return false
	}
	got, err := sha256File(diskPath)
	return err == nil && got == expectedHex
}

// computeRestoreDiff compares archive entries mapped to targetDir against the
// current filesystem and returns create/update/delete/unchanged file actions.
func (a *App) computeRestoreDiff(targetDir string, entries []archiveContentEntry, partial bool) (diffSummaryJSON, []diffChangeJSON, error) {
	summary := diffSummaryJSON{}
	changes := make([]diffChangeJSON, 0)

	// Mirror restoreMode's mapping of extracted top-level entries to cfg.SourceDir.
	type topInfo struct {
		count int
		isDir bool
	}
	tops := map[string]*topInfo{}
	for _, e := range entries {
		top := e.Name
		if i := strings.IndexByte(top, '/'); i >= 0 {
			top = top[:i]
		}
		ti, ok := tops[top]
		if !ok {
			ti = &topInfo{}
			tops[top] = ti
		}
		ti.count++
		if !strings.Contains(e.Name, "/") && e.Kind == "dir" {
			ti.isDir = true
		}
	}
	stripTop := false
	topName := ""
	if !partial {
		if len(tops) == 1 {
			for k, ti := range tops {
				if ti.isDir {
					stripTop = true
					topName = k
				}
			}
		}
	}

	seen := make(map[string]bool, len(entries))
	for _, e := range entries {
		rel := e.Name
		if partial {
			// Partial archives contain flat top-level entries moved into target.
			if strings.Contains(e.Name, "/") {
				top := strings.SplitN(e.Name, "/", 2)[0]
				return summary, nil, fmt.Errorf("partial archive contains an unexpected directory entry: %s", top)
			}
			if e.Kind == "dir" {
				return summary, nil, fmt.Errorf("partial archive contains an unexpected directory entry: %s", e.Name)
			}
		} else if stripTop {
			if rel == topName {
				continue
			}
			rel = strings.TrimPrefix(rel, topName+"/")
			if rel == "" {
				continue
			}
		}
		if e.Kind == "dir" || e.Kind == "other" {
			continue
		}
		seen[rel] = true
		p := filepath.Join(targetDir, filepath.FromSlash(rel))
		fi, err := os.Lstat(p)
		switch {
		case os.IsNotExist(err):
			summary.Create++
			changes = append(changes, diffChangeJSON{Action: "create", Path: rel})
			continue
		case err != nil:
			return summary, nil, err
		}
		same := false
		switch e.Kind {
		case "symlink":
			if fi.Mode()&os.ModeSymlink != 0 {
				if cur, err := os.Readlink(p); err == nil && cur == e.Linkname {
					same = true
				}
			}
		case "file", "hardlink":
			if e.Kind == "hardlink" && e.SHA256 == "" {
				same = false
			} else {
				same = hashEqualsDisk(p, e.Size, e.SHA256)
			}
		}
		if same {
			summary.Unchanged++
		} else {
			summary.Update++
			changes = append(changes, diffChangeJSON{Action: "update", Path: rel})
		}
	}

	// Full restores replace the entire target directory via rename, so any
	// pre-existing file/symlink not present in the archive is removed. Partial
	// merges only overwrite named files and leave everything else untouched.
	if !partial {
		if fi, err := os.Lstat(targetDir); err == nil && fi.IsDir() {
			err := filepath.WalkDir(targetDir, func(p string, d fs.DirEntry, walkErr error) error {
				if walkErr != nil {
					return walkErr
				}
				if d.IsDir() {
					return nil
				}
				rel, err := filepath.Rel(targetDir, p)
				if err != nil {
					return err
				}
				relSlash := filepath.ToSlash(rel)
				if !seen[relSlash] {
					summary.Delete++
					changes = append(changes, diffChangeJSON{Action: "delete", Path: relSlash})
				}
				return nil
			})
			if err != nil {
				return summary, nil, err
			}
		}
	}

	actionRank := map[string]int{"create": 0, "update": 1, "delete": 2}
	sort.Slice(changes, func(i, j int) bool {
		if actionRank[changes[i].Action] != actionRank[changes[j].Action] {
			return actionRank[changes[i].Action] < actionRank[changes[j].Action]
		}
		return changes[i].Path < changes[j].Path
	})
	return summary, changes, nil
}

func (a *App) diffMode() {
	cfg := a.cfg
	if errs := cfg.ValidateCommon(); len(errs) > 0 {
		a.logValidationErrors(errs)
	}

	var f string
	if a.opts.DiffFile != "" {
		lf := a.opts.DiffFile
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
		a.requireVars("BACKUP_DIR", "BACKUP_PREFIX")
		if !isDir(cfg.BackupDir) {
			a.die("backup directory does not exist: %s", cfg.BackupDir)
		}
		all := a.listArchiveFiles()
		if len(all) == 0 {
			a.die("no backup archive found in %s (prefix: %s)", cfg.BackupDir, cfg.Prefix)
		}
		f = all[0]
	}

	manifest, _ := readKVFile(f + ".manifest")
	archiveKind := manifest["SOURCE_KIND"]
	partial := archiveKind == "file" || archiveKind == "glob"

	var target string
	if a.opts.TargetDirGiven {
		target = cfg.SourceDir
	} else if partial {
		if cfg.ConfigSourceDir != "" {
			target = filepath.Dir(cfg.ConfigSourceDir)
		}
	} else {
		if cfg.ConfigSourceDir != "" {
			target = cfg.ConfigSourceDir
		} else if sd := manifest["SOURCE_DIR"]; sd != "" {
			target = sd
		}
	}
	if target == "" {
		a.die("cannot determine diff target (set SOURCE_DIR or pass --target-dir DIR)")
	}
	target = filepath.Clean(target)
	if target == "/" {
		a.die("refusing to diff against root directory")
	}

	var entries []archiveContentEntry
	err := a.withPlainArchive(f, func(plain string) error {
		var err error
		entries, err = a.readArchiveContents(plain)
		return err
	})
	if err != nil {
		if a.ctx.Err() != nil {
			a.exit(1)
		}
		a.log.Errorf("cannot read archive members for diff: %s (%v)", f, err)
		a.exit(1)
	}
	summary, changes, err := a.computeRestoreDiff(target, entries, partial)
	if err != nil {
		a.log.Errorf("diff failed: %v", err)
		a.exit(1)
	}
	modeStr := "replace"
	if partial {
		modeStr = "partial-merge"
	}
	identical := summary.Create == 0 && summary.Update == 0 && summary.Delete == 0
	report := diffReportJSON{
		OK:        true,
		Identical: identical,
		Archive:   f,
		Target:    target,
		Mode:      modeStr,
		Summary:   summary,
		Changes:   changes,
	}
	if a.opts.JSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(report)
	} else {
		fmt.Printf("archive: %s\n", f)
		fmt.Printf("target: %s\n", target)
		fmt.Printf("mode: %s\n", modeStr)
		fmt.Println("--- changes ---")
		for _, ch := range changes {
			fmt.Printf("%-8s  %s\n", ch.Action, ch.Path)
		}
		fmt.Println("--- summary ---")
		fmt.Printf("create: %d, update: %d, delete: %d, unchanged: %d\n", summary.Create, summary.Update, summary.Delete, summary.Unchanged)
		if identical {
			fmt.Println("result: identical")
		} else {
			fmt.Println("result: differences found")
		}
	}
	if !identical && a.opts.FailOnDiff {
		a.exit(1)
	}
	a.exit(0)
}
