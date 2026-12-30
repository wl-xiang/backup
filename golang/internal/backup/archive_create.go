package backup

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
)

var errLogged = errors.New("error already logged")

type ArchiveStats struct {
	Entries int
	SizeKB  int64
	TarRC   int
}

type SourceSpec struct {
	Kind       string // dir, file, glob
	Base       string
	Member     string
	Pattern    string
	Members    []string
	SourceDir  string
	MatchCount int
}

// resolveSource validates SOURCE_DIR and builds the member list used for
// archiving. Wildcards are only supported in the final path component.
func resolveSource(sourceDir string) (SourceSpec, error) {
	var spec SourceSpec
	if strings.Contains(sourceDir, "*") {
		dir := filepath.Dir(sourceDir)
		pat := filepath.Base(sourceDir)
		if strings.Contains(dir, "*") {
			return spec, fmt.Errorf("wildcards are only supported in the file name: %s", sourceDir)
		}
		if !isDir(dir) {
			return spec, fmt.Errorf("source directory does not exist: %s", dir)
		}
		spec.Kind = "glob"
		spec.Base = resolvePhysical(dir)
		spec.Pattern = pat
		spec.SourceDir = strings.TrimSuffix(spec.Base, "/") + "/" + pat
		matches, err := filepath.Glob(filepath.Join(spec.Base, pat))
		if err != nil {
			return spec, fmt.Errorf("invalid source pattern: %s", sourceDir)
		}
		for _, m := range matches {
			fi, err := os.Stat(m)
			if err != nil || !fi.Mode().IsRegular() {
				continue
			}
			spec.Members = append(spec.Members, filepath.Base(m))
		}
		sort.Strings(spec.Members)
		if len(spec.Members) == 0 {
			return spec, fmt.Errorf("source pattern matches no files: %s", spec.SourceDir)
		}
		spec.MatchCount = len(spec.Members)
		return spec, nil
	}
	if isDir(sourceDir) {
		spec.Kind = "dir"
		spec.Base = filepath.Dir(sourceDir)
		spec.Member = filepath.Base(sourceDir)
		spec.SourceDir = sourceDir
		spec.Members = []string{spec.Member}
		spec.MatchCount = 1
		return spec, nil
	}
	if fi, err := os.Stat(sourceDir); err == nil && fi.Mode().IsRegular() {
		spec.Kind = "file"
		spec.Base = filepath.Dir(sourceDir)
		spec.Member = filepath.Base(sourceDir)
		spec.SourceDir = sourceDir
		spec.Members = []string{spec.Member}
		spec.MatchCount = 1
		return spec, nil
	}
	if pathExists(sourceDir) {
		return spec, fmt.Errorf("source is not a regular file or directory: %s", sourceDir)
	}
	return spec, fmt.Errorf("source does not exist: %s", sourceDir)
}

type archiveWarnings struct {
	benign    []string
	nonBenign []string
}

func (w *archiveWarnings) addBenign(format string, args ...any) {
	w.benign = append(w.benign, fmt.Sprintf(format, args...))
}

func (w *archiveWarnings) addNonBenign(format string, args ...any) {
	w.nonBenign = append(w.nonBenign, fmt.Sprintf(format, args...))
}

type archiveEntry struct {
	abs      string
	name     string
	rel      string
	info     os.FileInfo
	isDir    bool
	linkname string
}

func walkArchiveSource(ctx context.Context, src SourceSpec, ex *ExcludeMatcher, relBackup, relLog string, warn *archiveWarnings, oneFileSystem bool, emit func(archiveEntry) error) error {
	var rootDev uint64
	var walk func(abs, name, rel string, info os.FileInfo) error
	walk = func(abs, name, rel string, info os.FileInfo) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		isDir := info.IsDir()
		if src.Kind == "dir" && rel != "" {
			if relBackup != "" && (rel == relBackup || strings.HasPrefix(rel, relBackup+"/")) {
				return nil
			}
			if relLog != "" && (rel == relLog || strings.HasPrefix(rel, relLog+"/")) {
				return nil
			}
		}
		if ex != nil && ex.Match(name, rel, isDir) {
			return nil
		}
		mode := info.Mode()
		switch {
		case isDir:
			if err := emit(archiveEntry{abs: abs, name: name, rel: rel, info: info, isDir: true}); err != nil {
				return err
			}
			entries, err := os.ReadDir(abs)
			if err != nil {
				return fmt.Errorf("cannot read directory %s: %w", abs, err)
			}
			sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
			for _, de := range entries {
				if err := ctx.Err(); err != nil {
					return err
				}
				childAbs := filepath.Join(abs, de.Name())
				cinfo, err := os.Lstat(childAbs)
				if err != nil {
					if os.IsNotExist(err) {
						warn.addBenign("file removed before we read it: %s", childAbs)
						continue
					}
					return fmt.Errorf("cannot stat %s: %w", childAbs, err)
				}
				if oneFileSystem && cinfo.IsDir() && rootDev != 0 {
					if st, ok := cinfo.Sys().(*syscall.Stat_t); ok && st.Dev != rootDev {
						warn.addBenign("file is on a different filesystem; not dumped: %s", childAbs)
						continue
					}
				}
				childName := name + "/" + de.Name()
				childRel := de.Name()
				if rel != "" {
					childRel = rel + "/" + de.Name()
				}
				if err := walk(childAbs, childName, childRel, cinfo); err != nil {
					return err
				}
			}
		case mode&os.ModeSymlink != 0:
			link, err := os.Readlink(abs)
			if err != nil {
				return fmt.Errorf("cannot read symlink %s: %w", abs, err)
			}
			if err := emit(archiveEntry{abs: abs, name: name, rel: rel, info: info, linkname: link}); err != nil {
				return err
			}
		case mode.IsRegular():
			if err := emit(archiveEntry{abs: abs, name: name, rel: rel, info: info}); err != nil {
				return err
			}
		case mode&os.ModeSocket != 0:
			warn.addBenign("socket ignored: %s", name)
		case mode&os.ModeNamedPipe != 0 || mode&os.ModeDevice != 0 || mode&os.ModeCharDevice != 0:
			if err := emit(archiveEntry{abs: abs, name: name, rel: rel, info: info}); err != nil {
				return err
			}
		default:
			warn.addBenign("unsupported file type ignored: %s", name)
		}
		return nil
	}
	for _, m := range src.Members {
		abs := filepath.Join(src.Base, filepath.FromSlash(m))
		info, err := os.Lstat(abs)
		if err != nil {
			if os.IsNotExist(err) {
				warn.addBenign("file removed before we read it: %s", abs)
				continue
			}
			return fmt.Errorf("cannot stat %s: %w", abs, err)
		}
		if rootDev == 0 {
			if st, ok := info.Sys().(*syscall.Stat_t); ok {
				rootDev = st.Dev
			}
		}
		rel := ""
		if src.Kind != "dir" {
			rel = m
		}
		if err := walk(abs, m, rel, info); err != nil {
			return err
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// Tar writing
// ---------------------------------------------------------------------------

type hardLinkKey struct {
	dev uint64
	ino uint64
}

type tarSink struct {
	ctx       context.Context
	cfg       *Config
	log       *Logger
	warn      *archiveWarnings
	tw        *tar.Writer
	entries   int
	hardlinks map[hardLinkKey]string
	buf       []byte
}

func xattrsFromHeader(h *tar.Header) map[string][]byte {
	if len(h.PAXRecords) == 0 {
		return nil
	}
	var out map[string][]byte
	for k, v := range h.PAXRecords {
		if strings.HasPrefix(k, xattrPrefix) {
			if out == nil {
				out = make(map[string][]byte)
			}
			out[strings.TrimPrefix(k, xattrPrefix)] = []byte(v)
		}
	}
	return out
}

func (s *tarSink) emit(e archiveEntry) error {
	if err := s.ctx.Err(); err != nil {
		return err
	}
	mode := e.info.Mode()
	linkForHeader := ""
	if mode&os.ModeSymlink != 0 {
		linkForHeader = e.linkname
	}
	hdr, err := tar.FileInfoHeader(e.info, linkForHeader)
	if err != nil {
		return fmt.Errorf("cannot build tar header for %s: %w", e.abs, err)
	}
	hdr.Name = filepath.ToSlash(e.name)
	if e.isDir {
		hdr.Name += "/"
	}
	if s.cfg.PreserveXattrs && mode&os.ModeSymlink == 0 && !mode.IsRegular() && !e.isDir && mode&os.ModeNamedPipe == 0 && mode&os.ModeDevice == 0 && mode&os.ModeCharDevice == 0 {
		// Unsupported special type for tar metadata; skip xattrs.
	}
	if s.cfg.PreserveXattrs && mode&os.ModeSymlink == 0 {
		if attrs := listXattrs(e.abs); len(attrs) > 0 {
			if hdr.PAXRecords == nil {
				hdr.PAXRecords = make(map[string]string)
			}
			for k, v := range attrs {
				hdr.PAXRecords[xattrPrefix+k] = string(v)
			}
		}
	}
	writeData := mode.IsRegular()
	if writeData {
		if st, ok := e.info.Sys().(*syscall.Stat_t); ok && st.Nlink > 1 {
			key := hardLinkKey{dev: st.Dev, ino: st.Ino}
			if prev, ok := s.hardlinks[key]; ok {
				hdr.Typeflag = tar.TypeLink
				hdr.Linkname = prev
				hdr.Size = 0
				writeData = false
			} else {
				s.hardlinks[key] = hdr.Name
			}
		}
	}
	if err := s.tw.WriteHeader(hdr); err != nil {
		return err
	}
	s.entries++
	if !writeData {
		return nil
	}
	f, err := os.Open(e.abs)
	if err != nil {
		if os.IsNotExist(err) {
			// Shrink/grow race: pad zeros for the declared size and record warning.
			s.warn.addBenign("file removed before we read it: %s", e.abs)
			return s.padZeros(hdr.Size)
		}
		return fmt.Errorf("cannot open %s: %w", e.abs, err)
	}
	want := hdr.Size
	written, copyErr := copyNContext(s.ctx, s.tw, f, want, s.buf)
	if copyErr != nil {
		_ = f.Close()
		return copyErr
	}
	if written < want {
		s.warn.addBenign("file changed as we read it: %s", e.abs)
		if err := s.padZeros(want - written); err != nil {
			_ = f.Close()
			return err
		}
	}
	_ = f.Close()
	if written == want {
		if after, err := os.Stat(e.abs); err == nil {
			if after.Size() != e.info.Size() || !after.ModTime().Equal(e.info.ModTime()) {
				s.warn.addBenign("file changed as we read it: %s", e.abs)
			}
		}
	}
	return nil
}

func (s *tarSink) padZeros(n int64) error {
	if n <= 0 {
		return nil
	}
	zeros := make([]byte, 32*1024)
	for n > 0 {
		chunk := int64(len(zeros))
		if n < chunk {
			chunk = n
		}
		if _, err := s.tw.Write(zeros[:chunk]); err != nil {
			return err
		}
		n -= chunk
	}
	return nil
}

func copyNContext(ctx context.Context, dst io.Writer, src io.Reader, n int64, buf []byte) (int64, error) {
	if buf == nil {
		buf = make([]byte, 128*1024)
	}
	var written int64
	for written < n {
		if err := ctx.Err(); err != nil {
			return written, err
		}
		chunk := int64(len(buf))
		if n-written < chunk {
			chunk = n - written
		}
		r, rerr := src.Read(buf[:chunk])
		if r > 0 {
			w, werr := dst.Write(buf[:r])
			written += int64(w)
			if werr != nil {
				return written, werr
			}
			if w != r {
				return written, io.ErrShortWrite
			}
		}
		if rerr == io.EOF {
			return written, nil
		}
		if rerr != nil {
			return written, rerr
		}
	}
	return written, nil
}

// ---------------------------------------------------------------------------
// Zip writing
// ---------------------------------------------------------------------------

type zipSink struct {
	ctx     context.Context
	cfg     *Config
	log     *Logger
	warn    *archiveWarnings
	zw      *zip.Writer
	entries int
	buf     []byte
}

func (s *zipSink) emit(e archiveEntry) error {
	if err := s.ctx.Err(); err != nil {
		return err
	}
	mode := e.info.Mode()
	switch {
	case e.isDir:
		fh := &zip.FileHeader{Name: filepath.ToSlash(e.name) + "/"}
		fh.SetMode(mode)
		fh.Method = zip.Store
		fh.Modified = e.info.ModTime()
		if _, err := s.zw.CreateHeader(fh); err != nil {
			return err
		}
		s.entries++
		return nil
	case mode&os.ModeSymlink != 0:
		fh := &zip.FileHeader{Name: filepath.ToSlash(e.name)}
		fh.SetMode(mode)
		fh.Method = zip.Store
		fh.Modified = e.info.ModTime()
		w, err := s.zw.CreateHeader(fh)
		if err != nil {
			return err
		}
		if _, err := w.Write([]byte(e.linkname)); err != nil {
			return err
		}
		s.entries++
		return nil
	case mode.IsRegular():
		fh := &zip.FileHeader{Name: filepath.ToSlash(e.name)}
		fh.SetMode(mode)
		fh.Method = zip.Deflate
		fh.Modified = e.info.ModTime()
		w, err := s.zw.CreateHeader(fh)
		if err != nil {
			return err
		}
		f, err := os.Open(e.abs)
		if err != nil {
			if os.IsNotExist(err) {
				s.warn.addBenign("file removed before we read it: %s", e.abs)
				_, werr := w.Write(make([]byte, e.info.Size()))
				if werr != nil {
					return werr
				}
				s.entries++
				return nil
			}
			return fmt.Errorf("cannot open %s: %w", e.abs, err)
		}
		written, copyErr := copyNContext(s.ctx, w, f, e.info.Size(), s.buf)
		_ = f.Close()
		if copyErr != nil {
			return copyErr
		}
		if written < e.info.Size() {
			s.warn.addBenign("file changed as we read it: %s", e.abs)
			if _, err := w.Write(make([]byte, e.info.Size()-written)); err != nil {
				return err
			}
		}
		if written == e.info.Size() {
			if after, err := os.Stat(e.abs); err == nil {
				if after.Size() != e.info.Size() || !after.ModTime().Equal(e.info.ModTime()) {
					s.warn.addBenign("file changed as we read it: %s", e.abs)
				}
			}
		}
		s.entries++
		return nil
	default:
		s.warn.addBenign("unsupported file type ignored: %s", e.name)
		return nil
	}
}

// ---------------------------------------------------------------------------
// Compression pipeline
// ---------------------------------------------------------------------------

type loggerWriter struct {
	log *Logger
}

func (w loggerWriter) Write(p []byte) (int, error) {
	w.log.rawWrite(p)
	return len(p), nil
}

type tarWritePipeline struct {
	ctx  context.Context
	file *os.File
	tw   *tar.Writer
	gz   *gzip.Writer
	cmd  *exec.Cmd
	pipe io.WriteCloser
	done bool
}

func gzipLevelFromEnv() int {
	s := strings.TrimSpace(os.Getenv("GZIP"))
	if s == "" {
		return gzip.DefaultCompression
	}
	for _, f := range strings.Fields(s) {
		if f == "--fast" {
			return gzip.BestSpeed
		}
		if f == "--best" {
			return gzip.BestCompression
		}
		if len(f) == 2 && f[0] == '-' && f[1] >= '1' && f[1] <= '9' {
			n := int(f[1] - '0')
			return n
		}
	}
	return gzip.DefaultCompression
}

func newTarWritePipeline(ctx context.Context, path, compressor string, log *Logger) (*tarWritePipeline, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	p := &tarWritePipeline{ctx: ctx, file: f}
	switch compressor {
	case "none":
		p.tw = tar.NewWriter(f)
	case "pigz", "zstd", "":
		if compressor == "" {
			compressor = "gzip"
		}
		if compressor == "gzip" {
			gz, err := gzip.NewWriterLevel(f, gzipLevelFromEnv())
			if err != nil {
				_ = f.Close()
				return nil, err
			}
			p.gz = gz
			p.tw = tar.NewWriter(gz)
			break
		}
		bin := compressor
		args := []string{"-c"}
		if compressor == "zstd" {
			args = []string{"-q", "-c"}
		}
		cmd := exec.CommandContext(ctx, bin, args...)
		cmd.Stdout = f
		cmd.Stderr = loggerWriter{log: log}
		pipe, err := cmd.StdinPipe()
		if err != nil {
			_ = f.Close()
			return nil, err
		}
		if err := cmd.Start(); err != nil {
			_ = pipe.Close()
			_ = f.Close()
			return nil, fmt.Errorf("%s is required for COMPRESSOR=%s: %w", bin, compressor, err)
		}
		p.cmd = cmd
		p.pipe = pipe
		p.tw = tar.NewWriter(pipe)
	default:
		gz, err := gzip.NewWriterLevel(f, gzipLevelFromEnv())
		if err != nil {
			_ = f.Close()
			return nil, err
		}
		p.gz = gz
		p.tw = tar.NewWriter(gz)
	}
	return p, nil
}

func (p *tarWritePipeline) Close() error {
	if p.done {
		return nil
	}
	p.done = true
	var firstErr error
	setErr := func(err error) {
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if p.tw != nil {
		setErr(p.tw.Close())
	}
	if p.gz != nil {
		setErr(p.gz.Close())
	}
	if p.pipe != nil {
		setErr(p.pipe.Close())
	}
	if p.cmd != nil {
		setErr(p.cmd.Wait())
	}
	if p.file != nil {
		setErr(p.file.Sync())
		setErr(p.file.Close())
	}
	return firstErr
}

func (p *tarWritePipeline) Abort() {
	if p.done {
		return
	}
	p.done = true
	if p.pipe != nil {
		_ = p.pipe.Close()
	}
	if p.cmd != nil && p.cmd.Process != nil {
		_ = p.cmd.Process.Kill()
		_, _ = p.cmd.Process.Wait()
	}
	if p.gz != nil {
		_ = p.gz.Close()
	}
	if p.file != nil {
		_ = p.file.Close()
	}
}

func createTarArchive(ctx context.Context, out string, src SourceSpec, cfg *Config, ex *ExcludeMatcher, relBackup, relLog string, warn *archiveWarnings, log *Logger) (int, error) {
	pipe, err := newTarWritePipeline(ctx, out, cfg.Compressor, log)
	if err != nil {
		return 0, err
	}
	sink := &tarSink{ctx: ctx, cfg: cfg, log: log, warn: warn, tw: pipe.tw, hardlinks: make(map[hardLinkKey]string)}
	walkErr := walkArchiveSource(ctx, src, ex, relBackup, relLog, warn, cfg.OneFileSystem, sink.emit)
	if walkErr != nil {
		pipe.Abort()
		return sink.entries, walkErr
	}
	if err := pipe.Close(); err != nil {
		return sink.entries, err
	}
	return sink.entries, nil
}

func createZipArchive(ctx context.Context, out string, src SourceSpec, cfg *Config, ex *ExcludeMatcher, relBackup, relLog string, warn *archiveWarnings, log *Logger) (int, error) {
	f, err := os.OpenFile(out, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return 0, err
	}
	zw := zip.NewWriter(f)
	sink := &zipSink{ctx: ctx, cfg: cfg, log: log, warn: warn, zw: zw}
	walkErr := walkArchiveSource(ctx, src, ex, relBackup, relLog, warn, cfg.OneFileSystem, sink.emit)
	if walkErr != nil {
		_ = zw.Close()
		_ = f.Close()
		return sink.entries, walkErr
	}
	if err := zw.Close(); err != nil {
		_ = f.Close()
		return sink.entries, err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return sink.entries, err
	}
	if err := f.Close(); err != nil {
		return sink.entries, err
	}
	return sink.entries, nil
}

// makeArchive atomically creates, verifies and finalizes an archive. All
// failure details are logged here; callers treat errLogged as "already reported".
func (a *App) makeArchive(out string, src SourceSpec, ex *ExcludeMatcher, relBackup, relLog string) (ArchiveStats, error) {
	var stats ArchiveStats
	if len(src.Members) == 0 {
		a.log.Errorf("no source files to archive")
		return stats, errLogged
	}
	part := fmt.Sprintf("%s.part.%d", out, os.Getpid())
	plain := ""
	toolOut := part
	if a.cfg.Encrypted {
		plain = fmt.Sprintf("%s.plain.%d", out, os.Getpid())
		toolOut = plain
		a.plainTmp = plain
	} else {
		a.plainTmp = ""
	}
	a.backupTmp = part
	cleanupTemps := func() {
		removeQuiet(toolOut)
		removeQuiet(part)
		a.plainTmp = ""
		a.backupTmp = ""
	}
	warn := &archiveWarnings{}
	var entries int
	var err error
	if a.cfg.ArchiveFormat == "zip" {
		entries, err = createZipArchive(a.ctx, toolOut, src, a.cfg, ex, relBackup, relLog, warn, a.log)
		if err != nil {
			if a.ctx.Err() != nil {
				cleanupTemps()
				return stats, errLogged
			}
			a.log.Errorf("zip archive failed: %v. See %s", err, a.log.path)
			cleanupTemps()
			return stats, errLogged
		}
	} else {
		entries, err = createTarArchive(a.ctx, toolOut, src, a.cfg, ex, relBackup, relLog, warn, a.log)
		if err != nil {
			if a.ctx.Err() != nil {
				cleanupTemps()
				return stats, errLogged
			}
			a.log.Errorf("tar archive failed: %v. See %s", err, a.log.path)
			cleanupTemps()
			return stats, errLogged
		}
	}
	if entries == 0 {
		a.log.Errorf("no source files to archive")
		cleanupTemps()
		return stats, errLogged
	}
	if !pathExists(toolOut) {
		a.log.Errorf("archive was not created: %s", out)
		cleanupTemps()
		return stats, errLogged
	}
	listed, listErr := a.listPlainEntries(toolOut)
	if listErr != nil || len(listed) == 0 {
		if a.ctx.Err() != nil {
			cleanupTemps()
			return stats, errLogged
		}
		a.log.Errorf("archive failed integrity check: %s", toolOut)
		cleanupTemps()
		return stats, errLogged
	}
	tarRC := 0
	if len(warn.benign) > 0 || len(warn.nonBenign) > 0 {
		tarRC = 1
	}
	if a.cfg.ArchiveFormat != "zip" {
		if len(warn.nonBenign) > 0 {
			if a.cfg.StrictTar {
				a.log.Errorf("tar exited with code 1 and reported %d non-trivial message(s); discarding archive (STRICT_TAR=1). See %s", len(warn.nonBenign), a.log.path)
				cleanupTemps()
				return stats, errLogged
			}
			a.log.Warnf("tar exited with code 1 and reported %d non-trivial message(s); archive verified OK and is kept (set STRICT_TAR=1 to discard it). See %s", len(warn.nonBenign), a.log.path)
		} else if len(warn.benign) > 0 {
			a.log.Warnf("tar exited with code 1 (non-fatal warnings only); archive verified OK and is kept")
		}
	}
	if a.cfg.Encrypted {
		if err := a.gpgEncryptFile(plain, part); err != nil {
			if a.ctx.Err() != nil {
				cleanupTemps()
				return stats, errLogged
			}
			a.log.Errorf("failed to encrypt archive: %s", out)
			cleanupTemps()
			return stats, errLogged
		}
		removeQuiet(plain)
		a.plainTmp = ""
	}
	if err := os.Rename(part, out); err != nil {
		a.log.Errorf("cannot finalize archive: %s", out)
		removeQuiet(part)
		removeQuiet(plain)
		a.backupTmp = ""
		a.plainTmp = ""
		return stats, errLogged
	}
	a.backupTmp = ""
	a.plainTmp = ""
	return ArchiveStats{Entries: len(listed), SizeKB: fileSizeKB(out), TarRC: tarRC}, nil
}
