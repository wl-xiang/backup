package backup

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
)

// ---------------------------------------------------------------------------
// Native incremental mirror used for STAGING_ENABLED (replaces rsync)
// ---------------------------------------------------------------------------

type mirrorState struct {
	ctx      context.Context
	app      *App
	spec     SourceSpec
	ex       *ExcludeMatcher
	relBak   string
	relLog   string
	dstRoot  string
	rootName string
	seen     map[string]bool
	dirs     map[string]os.FileInfo
}

func (m *mirrorState) archiveNameFor(rel string) string {
	if m.spec.Kind == "dir" {
		if rel == "" {
			return m.rootName
		}
		return m.rootName + "/" + rel
	}
	return rel
}

func (m *mirrorState) isExcluded(rel string, isDir bool) bool {
	if m.spec.Kind == "dir" {
		if m.relBak != "" && (rel == m.relBak || strings.HasPrefix(rel, m.relBak+"/")) {
			return true
		}
		if m.relLog != "" && (rel == m.relLog || strings.HasPrefix(rel, m.relLog+"/")) {
			return true
		}
	}
	if m.ex != nil && rel != "" && m.ex.Match(m.archiveNameFor(rel), rel, isDir) {
		return true
	}
	return false
}

func (m *mirrorState) syncMeta(srcPath string, info os.FileInfo, dst string) {
	mode := info.Mode()
	if mode&os.ModeSymlink != 0 {
		if st, ok := info.Sys().(*syscall.Stat_t); ok {
			lchownIfRoot(dst, int(st.Uid), int(st.Gid))
		}
		return
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		lchownIfRoot(dst, int(st.Uid), int(st.Gid))
	}
	_ = os.Chmod(dst, fullPermMode(mode))
	if m.app.cfg.PreserveXattrs {
		syncXattrs(srcPath, dst)
	}
	if !info.ModTime().IsZero() {
		_ = os.Chtimes(dst, info.ModTime(), info.ModTime())
	}
}

func (m *mirrorState) syncRegular(src, dst string, info os.FileInfo) error {
	if existing, err := os.Lstat(dst); err == nil {
		if existing.Mode().IsRegular() && existing.Size() == info.Size() && existing.ModTime().Equal(info.ModTime()) {
			// Quick check matches: only refresh metadata if it drifted.
			if fullPermMode(existing.Mode()) != fullPermMode(info.Mode()) {
				_ = os.Chmod(dst, fullPermMode(info.Mode()))
			}
			if m.app.cfg.PreserveXattrs {
				syncXattrs(src, dst)
			}
			return nil
		}
		if err := os.RemoveAll(dst); err != nil {
			return err
		}
	}
	if err := copyFileSimple(src, dst, fullPermMode(info.Mode())); err != nil {
		return err
	}
	m.syncMeta(src, info, dst)
	return nil
}

func (m *mirrorState) syncEntry(srcPath, rel string, info os.FileInfo) error {
	if err := m.ctx.Err(); err != nil {
		return err
	}
	mode := info.Mode()
	dst := filepath.Join(m.dstRoot, filepath.FromSlash(rel))
	if m.isExcluded(rel, info.IsDir()) {
		m.seen[rel] = true // excluded entries are protected from --delete, like rsync
		return nil
	}
	switch {
	case info.IsDir():
		if existing, err := os.Lstat(dst); err == nil && !existing.IsDir() {
			if err := os.RemoveAll(dst); err != nil {
				return err
			}
		}
		if err := os.MkdirAll(dst, 0o700); err != nil {
			return err
		}
		m.seen[rel] = true
		m.dirs[rel] = info
		entries, err := os.ReadDir(srcPath)
		if err != nil {
			return err
		}
		for _, de := range entries {
			if err := m.ctx.Err(); err != nil {
				return err
			}
			childSrc := filepath.Join(srcPath, de.Name())
			childRel := de.Name()
			if rel != "" {
				childRel = rel + "/" + de.Name()
			}
			cinfo, err := os.Lstat(childSrc)
			if err != nil {
				if os.IsNotExist(err) {
					continue
				}
				return err
			}
			if err := m.syncEntry(childSrc, childRel, cinfo); err != nil {
				return err
			}
		}
	case mode&os.ModeSymlink != 0:
		link, err := os.Readlink(srcPath)
		if err != nil {
			return err
		}
		if existing, err := os.Lstat(dst); err == nil {
			if existing.Mode()&os.ModeSymlink != 0 {
				if old, err := os.Readlink(dst); err == nil && old == link {
					m.seen[rel] = true
					if st, ok := info.Sys().(*syscall.Stat_t); ok {
						lchownIfRoot(dst, int(st.Uid), int(st.Gid))
					}
					return nil
				}
			}
			if err := os.RemoveAll(dst); err != nil {
				return err
			}
		}
		if err := os.Symlink(link, dst); err != nil {
			return err
		}
		if st, ok := info.Sys().(*syscall.Stat_t); ok {
			lchownIfRoot(dst, int(st.Uid), int(st.Gid))
		}
		m.seen[rel] = true
	case mode.IsRegular():
		if err := m.syncRegular(srcPath, dst, info); err != nil {
			return err
		}
		m.seen[rel] = true
	default:
		// Sockets/devices/fifos are not mirrored (sockets are skipped by tar too).
	}
	return nil
}

func (m *mirrorState) deleteExtraneous(dst string, rel string) error {
	entries, err := os.ReadDir(dst)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	for _, de := range entries {
		childRel := de.Name()
		if rel != "" {
			childRel = rel + "/" + de.Name()
		}
		childPath := filepath.Join(dst, de.Name())
		info, err := os.Lstat(childPath)
		if err != nil {
			continue
		}
		if m.isExcluded(childRel, info.IsDir()) {
			continue
		}
		if info.IsDir() {
			if err := m.deleteExtraneous(childPath, childRel); err != nil {
				return err
			}
			if !m.seen[childRel] {
				_ = os.Remove(childPath) // only removes if empty
			}
			continue
		}
		if !m.seen[childRel] {
			_ = os.Remove(childPath)
		}
	}
	return nil
}

// mirrorToStaging performs the pre-sync or final incremental sync into
// stagingDir. It is called with the service running (pre-sync) and stopped
// (final sync); unchanged files are skipped using size+mtime quick checks.
func (a *App) mirrorToStaging(spec SourceSpec, ex *ExcludeMatcher, relBackup, relLog string) error {
	st := &mirrorState{
		ctx:      a.ctx,
		app:      a,
		spec:     spec,
		ex:       ex,
		relBak:   relBackup,
		relLog:   relLog,
		dstRoot:  a.stagingDir,
		rootName: filepath.Base(a.cfg.SourceDir),
		seen:     make(map[string]bool),
		dirs:     make(map[string]os.FileInfo),
	}
	st.seen[""] = true
	if err := os.MkdirAll(a.stagingDir, 0o700); err != nil {
		return err
	}
	if spec.Kind == "dir" {
		rootInfo, err := os.Stat(a.cfg.SourceDir)
		if err != nil {
			return err
		}
		entries, err := os.ReadDir(a.cfg.SourceDir)
		if err != nil {
			return err
		}
		for _, de := range entries {
			if err := a.ctx.Err(); err != nil {
				return err
			}
			src := filepath.Join(a.cfg.SourceDir, de.Name())
			info, err := os.Lstat(src)
			if err != nil {
				if os.IsNotExist(err) {
					continue
				}
				return err
			}
			if err := st.syncEntry(src, de.Name(), info); err != nil {
				return err
			}
		}
		if err := st.deleteExtraneous(a.stagingDir, ""); err != nil {
			return err
		}
		// Apply deepest directories first so restrictive parent permissions cannot
		// prevent chmod/utimes/xattr updates on their children.
		rels := make([]string, 0, len(st.dirs))
		for rel := range st.dirs {
			rels = append(rels, rel)
		}
		sort.Slice(rels, func(i, j int) bool {
			di, dj := strings.Count(rels[i], "/"), strings.Count(rels[j], "/")
			if di != dj {
				return di > dj
			}
			return rels[i] > rels[j]
		})
		for _, rel := range rels {
			info := st.dirs[rel]
			dst := filepath.Join(a.stagingDir, filepath.FromSlash(rel))
			src := filepath.Join(a.cfg.SourceDir, filepath.FromSlash(rel))
			st.syncMeta(src, info, dst)
		}
		// Apply source root metadata to the staging directory itself so the
		// archived root entry preserves mode/time/xattrs.
		st.syncMeta(a.cfg.SourceDir, rootInfo, a.stagingDir)
		return nil
	}
	// Flat single-file / glob staging: only matched members are mirrored.
	for _, member := range spec.Members {
		if err := a.ctx.Err(); err != nil {
			return err
		}
		src := filepath.Join(spec.Base, filepath.FromSlash(member))
		info, err := os.Lstat(src)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return err
		}
		if err := st.syncEntry(src, member, info); err != nil {
			return err
		}
	}
	if err := st.deleteExtraneous(a.stagingDir, ""); err != nil {
		return err
	}
	return nil
}

// syncTargets copies the archive, checksum and manifest to every configured
// destination. Local directories are copied natively; remote host:path
// destinations use rsync.
func (a *App) syncTargets(archive string) bool {
	if len(a.cfg.SyncTargets) == 0 {
		return true
	}
	// Copy sidecars before the archive so observers watching a sync destination
	// never see a newly arrived archive without its checksum/manifest.
	var sidecars []string
	for _, side := range []string{".sha256", ".manifest"} {
		if pathExists(archive + side) {
			sidecars = append(sidecars, archive+side)
		}
	}
	files := append(append([]string{}, sidecars...), archive)
	ok := true
	for _, target := range a.cfg.SyncTargets {
		if err := a.ctx.Err(); err != nil {
			return false
		}
		a.log.Infof("syncing archive to: %s", target)
		if isRemoteSyncTarget(target) {
			if _, err := exec.LookPath("rsync"); err != nil {
				a.log.Errorf("sync to %s failed: rsync not found in PATH", target)
				ok = false
				continue
			}
			dest := strings.TrimSuffix(target, "/") + "/"
			// rsync sorts its file list lexicographically (the bare archive path
			// precedes archive+".manifest"/".sha256"), so two separate invocations
			// are required to publish sidecars strictly before the archive.
			groups := [][]string{files}
			if len(sidecars) > 0 {
				groups = [][]string{sidecars, {archive}}
			}
			failed := false
			for _, grp := range groups {
				args := append([]string{"-a", "--partial", "--"}, grp...)
				args = append(args, dest)
				cmd := exec.CommandContext(a.ctx, "rsync", args...)
				cmd.Stdout = loggerWriter{log: a.log}
				cmd.Stderr = loggerWriter{log: a.log}
				if err := cmd.Run(); err != nil {
					failed = true
					break
				}
			}
			if failed {
				a.log.Errorf("sync to %s failed", target)
				ok = false
			}
			continue
		}
		if err := os.MkdirAll(target, 0o700); err != nil {
			a.log.Errorf("cannot create sync target: %s", target)
			ok = false
			continue
		}
		failed := false
		for _, f := range files {
			fi, err := os.Stat(f)
			if err != nil {
				failed = true
				break
			}
			dst := filepath.Join(target, filepath.Base(f))
			if err := copyFileSimple(f, dst, fi.Mode().Perm()); err != nil {
				failed = true
				break
			}
			_ = os.Chmod(dst, fi.Mode().Perm())
			_ = os.Chtimes(dst, fi.ModTime(), fi.ModTime())
		}
		if failed {
			a.log.Errorf("sync to %s failed", target)
			ok = false
		}
	}
	return ok
}
