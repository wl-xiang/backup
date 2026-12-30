package backup

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// ---------------------------------------------------------------------------
// GPG helpers
// ---------------------------------------------------------------------------

func (a *App) runGPG(args ...string) error {
	cmd := exec.CommandContext(a.ctx, "gpg", args...)
	cmd.Stderr = loggerWriter{log: a.log}
	if err := cmd.Run(); err != nil {
		if a.ctx.Err() != nil {
			return a.ctx.Err()
		}
		return err
	}
	return nil
}

func (a *App) gpgEncryptFile(in, out string) error {
	if a.cfg.GpgRecipient != "" {
		return a.runGPG("--batch", "--yes", "--quiet", "--trust-model", "always",
			"--recipient", a.cfg.GpgRecipient, "--output", out, "--encrypt", in)
	}
	return a.runGPG("--batch", "--yes", "--quiet", "--pinentry-mode", "loopback",
		"--passphrase-file", a.cfg.GpgPassphrase, "--symmetric", "--output", out, in)
}

func (a *App) gpgDecryptFile(in, out string) error {
	f, err := os.OpenFile(out, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	var args []string
	if a.cfg.GpgPassphrase != "" {
		args = []string{"--batch", "--yes", "--quiet", "--pinentry-mode", "loopback",
			"--passphrase-file", a.cfg.GpgPassphrase, "--decrypt", in}
	} else {
		args = []string{"--batch", "--yes", "--quiet", "--decrypt", in}
	}
	cmd := exec.CommandContext(a.ctx, "gpg", args...)
	cmd.Stdout = f
	cmd.Stderr = loggerWriter{log: a.log}
	runErr := cmd.Run()
	closeErr := f.Close()
	if runErr != nil {
		if a.ctx.Err() != nil {
			return a.ctx.Err()
		}
		return runErr
	}
	return closeErr
}

// withPlainArchive decrypts .gpg archives to a temporary file in the run temp
// directory, invokes fn on the plaintext path, then removes the temp file.
func (a *App) withPlainArchive(archive string, fn func(plain string) error) error {
	if !strings.HasSuffix(archive, ".gpg") {
		return fn(archive)
	}
	if _, err := exec.LookPath("gpg"); err != nil {
		return fmt.Errorf("gpg is required to read encrypted archive: %s", archive)
	}
	if a.cfg.GpgRecipient == "" && a.cfg.GpgPassphrase == "" {
		return fmt.Errorf("archive is encrypted but neither GPG_RECIPIENT nor GPG_PASSPHRASE_FILE is configured: %s", archive)
	}
	if err := a.ensureRunTmp(); err != nil || a.runTmpDir == "" {
		return fmt.Errorf("internal error: no temp directory for decryption")
	}
	base := strings.TrimSuffix(filepath.Base(archive), ".gpg")
	if base == "" {
		base = fmt.Sprintf("plain.%d", os.Getpid())
	}
	out := filepath.Join(a.runTmpDir, base)
	a.plainTmp = out
	if err := a.gpgDecryptFile(archive, out); err != nil {
		removeQuiet(out)
		a.plainTmp = ""
		if a.ctx.Err() != nil {
			return a.ctx.Err()
		}
		return fmt.Errorf("failed to decrypt archive: %s", archive)
	}
	defer func() {
		removeQuiet(out)
		a.plainTmp = ""
	}()
	return fn(out)
}

func (a *App) requireDecryptionFor(archive string) error {
	if strings.HasSuffix(archive, ".gpg") {
		if a.cfg.GpgRecipient == "" && a.cfg.GpgPassphrase == "" {
			return fmt.Errorf("archive is encrypted but neither GPG_RECIPIENT nor GPG_PASSPHRASE_FILE is configured: %s", archive)
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// Format and compression detection
// ---------------------------------------------------------------------------

func readMagic(path string) []byte {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	buf := make([]byte, 4)
	n, _ := io.ReadFull(f, buf)
	if n <= 0 {
		return nil
	}
	return buf[:n]
}

func detectCompression(path string, magic []byte) string {
	h := hex.EncodeToString(magic)
	switch {
	case strings.HasPrefix(h, "1f8b"):
		return "gzip"
	case strings.HasPrefix(h, "28b52ffd"):
		return "zstd"
	}
	base := filepath.Base(path)
	switch {
	case strings.Contains(base, ".tar.gz"), strings.Contains(base, ".tgz"):
		return "gzip"
	case strings.Contains(base, ".tar.zst"):
		return "zstd"
	}
	return "none"
}

func detectArchiveFormat(path string) string {
	magic := readMagic(path)
	h := hex.EncodeToString(magic)
	switch {
	case strings.HasPrefix(h, "504b0304"), strings.HasPrefix(h, "504b0506"), strings.HasPrefix(h, "504b0708"):
		return "zip"
	}
	base := filepath.Base(path)
	if strings.HasSuffix(base, ".zip") || strings.Contains(base, ".zip.") {
		return "zip"
	}
	return "tar"
}

// ---------------------------------------------------------------------------
// Tar streaming reader (with transparent gzip / external zstd decoding)
// ---------------------------------------------------------------------------

type tarStream struct {
	ctx      context.Context
	file     *os.File
	dec      io.Reader
	gz       *gzip.Reader
	cmd      *exec.Cmd
	stdout   io.ReadCloser
	tr       *tar.Reader
	finished bool
}

func openTarStream(ctx context.Context, path string, log *Logger) (*tarStream, error) {
	magic := readMagic(path)
	comp := detectCompression(path, magic)
	s := &tarStream{ctx: ctx}
	switch comp {
	case "gzip":
		f, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		gz, err := gzip.NewReader(f)
		if err != nil {
			_ = f.Close()
			return nil, err
		}
		s.file = f
		s.gz = gz
		s.dec = gz
	case "zstd":
		if _, err := exec.LookPath("zstd"); err != nil {
			return nil, fmt.Errorf("zstd is required to read zstd-compressed archive: %s", path)
		}
		cmd := exec.CommandContext(ctx, "zstd", "-dcq", "--", path)
		cmd.Stderr = loggerWriter{log: log}
		out, err := cmd.StdoutPipe()
		if err != nil {
			return nil, err
		}
		if err := cmd.Start(); err != nil {
			return nil, err
		}
		s.cmd = cmd
		s.stdout = out
		s.dec = out
	default:
		f, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		s.file = f
		s.dec = f
	}
	s.tr = tar.NewReader(s.dec)
	return s, nil
}

func (s *tarStream) Next() (*tar.Header, error) {
	return s.tr.Next()
}

func (s *tarStream) Read(p []byte) (int, error) {
	return s.tr.Read(p)
}

// Finish drains any remaining stream (which verifies gzip CRC or zstd exit
// status) and releases resources.
func (s *tarStream) Finish() error {
	if s.finished {
		return nil
	}
	s.finished = true
	var firstErr error
	setErr := func(err error) {
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if s.dec != nil {
		_, err := io.Copy(io.Discard, s.dec)
		setErr(err)
	}
	if s.gz != nil {
		setErr(s.gz.Close())
	}
	if s.stdout != nil {
		setErr(s.stdout.Close())
	}
	if s.cmd != nil {
		setErr(s.cmd.Wait())
	}
	if s.file != nil {
		setErr(s.file.Close())
	}
	return firstErr
}

func (s *tarStream) closeForce() {
	if s.finished {
		return
	}
	s.finished = true
	if s.stdout != nil {
		_ = s.stdout.Close()
	}
	if s.cmd != nil && s.cmd.Process != nil {
		_ = s.cmd.Process.Kill()
		_, _ = s.cmd.Process.Wait()
	}
	if s.gz != nil {
		_ = s.gz.Close()
	}
	if s.file != nil {
		_ = s.file.Close()
	}
}

// ---------------------------------------------------------------------------
// Entry metadata listing
// ---------------------------------------------------------------------------

type archiveEntryInfo struct {
	Name     string
	Mode     fs.FileMode
	Size     int64
	ModTime  time.Time
	Uid      int
	Gid      int
	Linkname string
}

func listTarEntries(ctx context.Context, plain string, log *Logger) ([]archiveEntryInfo, error) {
	ts, err := openTarStream(ctx, plain, log)
	if err != nil {
		return nil, err
	}
	var entries []archiveEntryInfo
	for {
		if err := ctx.Err(); err != nil {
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
		entries = append(entries, archiveEntryInfo{
			Name:     h.Name,
			Mode:     h.FileInfo().Mode(),
			Size:     h.Size,
			ModTime:  h.ModTime,
			Uid:      h.Uid,
			Gid:      h.Gid,
			Linkname: h.Linkname,
		})
	}
	if err := ts.Finish(); err != nil {
		return nil, err
	}
	return entries, nil
}

func readZipSymlink(f *zip.File) (string, error) {
	rc, err := f.Open()
	if err != nil {
		return "", err
	}
	defer rc.Close()
	data, err := io.ReadAll(io.LimitReader(rc, 1<<20))
	if err != nil {
		return "", err
	}
	return string(data), nil
}

func listZipEntries(plain string) ([]archiveEntryInfo, error) {
	zr, err := zip.OpenReader(plain)
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	entries := make([]archiveEntryInfo, 0, len(zr.File))
	for _, f := range zr.File {
		e := archiveEntryInfo{
			Name:    f.Name,
			Mode:    f.Mode(),
			Size:    int64(f.UncompressedSize64),
			ModTime: f.Modified,
		}
		if e.Mode&os.ModeSymlink != 0 {
			link, err := readZipSymlink(f)
			if err != nil {
				return nil, err
			}
			e.Linkname = link
		}
		entries = append(entries, e)
	}
	return entries, nil
}

func listPlainEntries(ctx context.Context, plain string, log *Logger) ([]archiveEntryInfo, error) {
	if detectArchiveFormat(plain) == "zip" {
		return listZipEntries(plain)
	}
	return listTarEntries(ctx, plain, log)
}

func (a *App) listPlainEntries(plain string) ([]archiveEntryInfo, error) {
	return listPlainEntries(a.ctx, plain, a.log)
}

// isArchiveReadable reports whether an archive can be listed without error.
func (a *App) isArchiveReadable(archive string) bool {
	err := a.withPlainArchive(archive, func(plain string) error {
		_, err := a.listPlainEntries(plain)
		return err
	})
	return err == nil
}

func (a *App) verifyFullRead(archive string) bool {
	err := a.withPlainArchive(archive, func(plain string) error {
		if detectArchiveFormat(plain) == "zip" {
			zr, err := zip.OpenReader(plain)
			if err != nil {
				return err
			}
			defer zr.Close()
			buf := make([]byte, 128*1024)
			for _, f := range zr.File {
				rc, err := f.Open()
				if err != nil {
					return err
				}
				_, cerr := copyWithContext(a.ctx, io.Discard, rc, buf)
				closeErr := rc.Close()
				if cerr != nil {
					return cerr
				}
				if closeErr != nil {
					return closeErr
				}
			}
			return nil
		}
		ts, err := openTarStream(a.ctx, plain, a.log)
		if err != nil {
			return err
		}
		buf := make([]byte, 128*1024)
		for {
			_, err := ts.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				ts.closeForce()
				return err
			}
			if _, err := copyWithContext(a.ctx, io.Discard, ts, buf); err != nil {
				ts.closeForce()
				return err
			}
		}
		return ts.Finish()
	})
	return err == nil
}

// ---------------------------------------------------------------------------
// Archive member validation
// ---------------------------------------------------------------------------

func (a *App) validateArchiveMembers(archive string) error {
	return a.withPlainArchive(archive, func(plain string) error {
		if detectArchiveFormat(plain) == "zip" {
			zr, err := zip.OpenReader(plain)
			if err != nil {
				return fmt.Errorf("cannot read archive members: %s", archive)
			}
			defer zr.Close()
			for _, f := range zr.File {
				if isUnsafeMemberName(f.Name) {
					return fmt.Errorf("archive contains unsafe member path: %s", f.Name)
				}
				mode := f.Mode()
				if mode&(os.ModeDevice|os.ModeCharDevice|os.ModeNamedPipe|os.ModeSocket) != 0 {
					return fmt.Errorf("archive contains unsupported member type (device/fifo): %s", archive)
				}
				if mode&os.ModeSymlink != 0 {
					link, err := readZipSymlink(f)
					if err != nil {
						return fmt.Errorf("cannot read archive members: %s", archive)
					}
					if isUnsafeLinkTarget(link) {
						return fmt.Errorf("archive contains unsafe link target: %s", f.Name)
					}
				}
			}
			return nil
		}
		ts, err := openTarStream(a.ctx, plain, a.log)
		if err != nil {
			return fmt.Errorf("cannot read archive members: %s", archive)
		}
		for {
			h, err := ts.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				ts.closeForce()
				return fmt.Errorf("cannot read archive members: %s", archive)
			}
			if isUnsafeMemberName(h.Name) {
				ts.closeForce()
				return fmt.Errorf("archive contains unsafe member path: %s", h.Name)
			}
			switch h.Typeflag {
			case tar.TypeChar, tar.TypeBlock, tar.TypeFifo:
				ts.closeForce()
				return fmt.Errorf("archive contains unsupported member type (device/fifo): %s", archive)
			case tar.TypeSymlink, tar.TypeLink:
				if isUnsafeLinkTarget(h.Linkname) {
					ts.closeForce()
					return fmt.Errorf("archive contains unsafe link target: %s", h.Name)
				}
			}
		}
		if err := ts.Finish(); err != nil {
			return fmt.Errorf("cannot read archive members: %s", archive)
		}
		return nil
	})
}

// estimateExtractBytes returns the sum of uncompressed member sizes.
func (a *App) estimateExtractBytes(archive string) int64 {
	var total int64
	_ = a.withPlainArchive(archive, func(plain string) error {
		entries, err := a.listPlainEntries(plain)
		if err != nil {
			return err
		}
		for _, e := range entries {
			if !e.Mode.IsDir() && e.Size > 0 {
				total += e.Size
			}
		}
		return nil
	})
	return total
}

// ---------------------------------------------------------------------------
// Extraction
// ---------------------------------------------------------------------------

type dirMeta struct {
	path    string
	mode    fs.FileMode
	modTime time.Time
	uid     int
	gid     int
	xattrs  map[string][]byte
}

func applyFileMeta(path string, mode fs.FileMode, modTime time.Time, uid, gid int, xattrs map[string][]byte) {
	lchownIfRoot(path, uid, gid)
	_ = os.Chmod(path, mode)
	if len(xattrs) > 0 {
		setXattrs(path, xattrs)
	}
	if !modTime.IsZero() {
		_ = os.Chtimes(path, modTime, modTime)
	}
}

func targetWithin(dest, name string) (string, error) {
	target := filepath.Join(dest, filepath.FromSlash(name))
	rel, err := filepath.Rel(dest, target)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("unsafe member path: %s", name)
	}
	return target, nil
}

func (a *App) extractTar(plain, dest string) error {
	ts, err := openTarStream(a.ctx, plain, a.log)
	if err != nil {
		return err
	}
	var dirs []dirMeta
	fail := func(err error) error {
		ts.closeForce()
		return err
	}
	for {
		if err := a.ctx.Err(); err != nil {
			return fail(err)
		}
		h, err := ts.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fail(err)
		}
		name := cleanMemberName(h.Name)
		if isUnsafeMemberName(name) {
			return fail(fmt.Errorf("unsafe member path: %s", h.Name))
		}
		if name == "" || name == "." {
			continue
		}
		target, err := targetWithin(dest, name)
		if err != nil {
			return fail(err)
		}
		mode := h.FileInfo().Mode()
		switch h.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o700); err != nil {
				return fail(err)
			}
			dirs = append(dirs, dirMeta{path: target, mode: mode, modTime: h.ModTime, uid: h.Uid, gid: h.Gid, xattrs: xattrsFromHeader(h)})
		case tar.TypeReg, tar.TypeRegA:
			if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
				return fail(err)
			}
			f, err := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
			if err != nil {
				return fail(err)
			}
			_, copyErr := copyWithContext(a.ctx, f, ts, nil)
			closeErr := f.Close()
			if copyErr != nil {
				return fail(copyErr)
			}
			if closeErr != nil {
				return fail(closeErr)
			}
			applyFileMeta(target, mode, h.ModTime, h.Uid, h.Gid, xattrsFromHeader(h))
		case tar.TypeSymlink:
			if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
				return fail(err)
			}
			_ = os.Remove(target)
			if err := os.Symlink(h.Linkname, target); err != nil {
				return fail(err)
			}
			lchownIfRoot(target, h.Uid, h.Gid)
		case tar.TypeLink:
			linkName := cleanMemberName(h.Linkname)
			if isUnsafeMemberName(linkName) {
				return fail(fmt.Errorf("unsafe link target: %s", h.Linkname))
			}
			linkTarget, err := targetWithin(dest, linkName)
			if err != nil {
				return fail(err)
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
				return fail(err)
			}
			_ = os.Remove(target)
			if err := os.Link(linkTarget, target); err != nil {
				return fail(err)
			}
		case tar.TypeChar, tar.TypeBlock, tar.TypeFifo:
			return fail(fmt.Errorf("unsupported member type (device/fifo): %s", h.Name))
		default:
			// Skip unknown extension headers; tar.Reader already consumes them.
		}
	}
	if err := ts.Finish(); err != nil {
		return err
	}
	sort.SliceStable(dirs, func(i, j int) bool { return len(dirs[i].path) > len(dirs[j].path) })
	for _, d := range dirs {
		applyFileMeta(d.path, d.mode, d.modTime, d.uid, d.gid, d.xattrs)
	}
	return nil
}

func (a *App) extractZip(plain, dest string) error {
	zr, err := zip.OpenReader(plain)
	if err != nil {
		return err
	}
	defer zr.Close()
	var dirs []dirMeta
	for _, f := range zr.File {
		if err := a.ctx.Err(); err != nil {
			return err
		}
		rawName := f.Name
		if isUnsafeMemberName(rawName) {
			return fmt.Errorf("unsafe member path: %s", rawName)
		}
		name := cleanMemberName(strings.TrimSuffix(rawName, "/"))
		if name == "" || name == "." {
			continue
		}
		target, err := targetWithin(dest, name)
		if err != nil {
			return err
		}
		mode := f.Mode()
		switch {
		case mode&os.ModeSymlink != 0:
			link, err := readZipSymlink(f)
			if err != nil {
				return err
			}
			if isUnsafeLinkTarget(link) {
				return fmt.Errorf("unsafe link target: %s", rawName)
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
				return err
			}
			_ = os.Remove(target)
			if err := os.Symlink(link, target); err != nil {
				return err
			}
		case f.FileInfo().IsDir() || strings.HasSuffix(rawName, "/"):
			if err := os.MkdirAll(target, 0o700); err != nil {
				return err
			}
			dirs = append(dirs, dirMeta{path: target, mode: mode, modTime: f.Modified})
		case mode&(os.ModeDevice|os.ModeCharDevice|os.ModeNamedPipe|os.ModeSocket) != 0:
			return fmt.Errorf("unsupported member type (device/fifo): %s", rawName)
		default:
			if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
				return err
			}
			rc, err := f.Open()
			if err != nil {
				return err
			}
			out, err := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
			if err != nil {
				_ = rc.Close()
				return err
			}
			_, copyErr := copyWithContext(a.ctx, out, rc, nil)
			closeOut := out.Close()
			closeIn := rc.Close()
			if copyErr != nil {
				return copyErr
			}
			if closeIn != nil {
				return closeIn
			}
			if closeOut != nil {
				return closeOut
			}
			perm := mode
			if perm.Perm() == 0 {
				perm = 0o644
			}
			var mt time.Time
			if !f.Modified.IsZero() {
				mt = f.Modified
			}
			applyFileMeta(target, perm, mt, 0, 0, nil)
		}
	}
	sort.SliceStable(dirs, func(i, j int) bool { return len(dirs[i].path) > len(dirs[j].path) })
	for _, d := range dirs {
		perm := d.mode
		if perm.Perm() == 0 {
			perm = 0o755
		}
		applyFileMeta(d.path, perm, d.modTime, 0, 0, nil)
	}
	return nil
}

func (a *App) extractArchive(archive, dest string) error {
	return a.withPlainArchive(archive, func(plain string) error {
		if detectArchiveFormat(plain) == "zip" {
			return a.extractZip(plain, dest)
		}
		return a.extractTar(plain, dest)
	})
}

// printArchiveListing writes a verbose listing similar to tar -tvf / unzip -Z -l.
func (a *App) printArchiveListing(archive string) error {
	return a.withPlainArchive(archive, func(plain string) error {
		entries, err := a.listPlainEntries(plain)
		if err != nil {
			return err
		}
		for _, e := range entries {
			mode := e.Mode
			if mode.Perm() == 0 && !mode.IsDir() && mode&os.ModeSymlink == 0 {
				mode |= 0o644
			}
			line := fmt.Sprintf("%s %d/%d %10d %s %s", fileModeString(mode), e.Uid, e.Gid, e.Size, e.ModTime.Format("2006-01-02 15:04"), e.Name)
			if e.Linkname != "" {
				if mode&os.ModeSymlink != 0 {
					line += " -> " + e.Linkname
				} else {
					line += " link to " + e.Linkname
				}
			}
			fmt.Fprintln(os.Stdout, line)
		}
		return nil
	})
}
