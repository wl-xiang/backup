package backup

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

func pathExists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

func isDir(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.IsDir()
}

func isRegularFile(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.Mode().IsRegular()
}

func ensureDir(p, what string) error {
	if p == "" {
		return nil
	}
	if err := os.MkdirAll(p, 0o777); err != nil {
		return fmt.Errorf("cannot create %s: %s", what, p)
	}
	return nil
}

func removeQuiet(p string) {
	if p != "" {
		_ = os.Remove(p)
	}
}

func syncFS() {
	syscall.Sync()
}

func diskUsageBytes(path string) int64 {
	var total int64
	err := filepath.WalkDir(path, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		total += fileAllocBytes(info)
		return nil
	})
	if err != nil {
		return 0
	}
	return total
}

func fileAllocBytes(info fs.FileInfo) int64 {
	if st, ok := info.Sys().(*syscall.Stat_t); ok && st.Blocks > 0 {
		return st.Blocks * 512
	}
	if info.IsDir() {
		return 4096
	}
	return info.Size()
}

func fileSizeKB(path string) int64 {
	fi, err := os.Stat(path)
	if err != nil {
		return 0
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && st.Blocks > 0 {
		return (st.Blocks * 512) / 1024
	}
	size := fi.Size()
	if size == 0 {
		return 0
	}
	return (size + 1023) / 1024
}

func freeBytes(path string) (int64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, err
	}
	return int64(st.Bavail) * int64(st.Bsize), nil
}

func existingParent(p string) string {
	for p != "" {
		if fi, err := os.Stat(p); err == nil && fi.IsDir() {
			return p
		}
		parent := filepath.Dir(p)
		if parent == p {
			break
		}
		p = parent
	}
	return "/"
}

func lchownIfRoot(path string, uid, gid int) {
	if os.Geteuid() == 0 {
		_ = os.Lchown(path, uid, gid)
	}
}

// ---------------------------------------------------------------------------
// Extended attributes (Linux). ACLs are stored as system.posix_acl_* xattrs
// and are therefore preserved through the same mechanism as GNU tar's
// --xattrs / --acls when running on filesystems that expose them.
// ---------------------------------------------------------------------------

const xattrPrefix = "SCHILY.xattr."

func listXattrs(path string) map[string][]byte {
	out := make(map[string][]byte)
	sz, err := syscall.Listxattr(path, nil)
	if err != nil || sz <= 0 {
		return out
	}
	buf := make([]byte, sz)
	sz, err = syscall.Listxattr(path, buf)
	if err != nil || sz <= 0 {
		return out
	}
	for _, name := range strings.Split(string(buf[:sz]), "\x00") {
		if name == "" {
			continue
		}
		// Some namespaces cannot be read without privileges; skip silently.
		vsz, err := syscall.Getxattr(path, name, nil)
		if err != nil || vsz < 0 {
			continue
		}
		if vsz == 0 {
			out[name] = []byte{}
			continue
		}
		val := make([]byte, vsz)
		vsz, err = syscall.Getxattr(path, name, val)
		if err != nil {
			continue
		}
		out[name] = val[:vsz]
	}
	return out
}

func setXattrs(path string, attrs map[string][]byte) {
	for name, val := range attrs {
		if err := syscall.Setxattr(path, name, val, 0); err != nil {
			// Permission/namespace restrictions are not fatal for extraction.
			continue
		}
	}
}

// fullPermMode extracts the permission and special bits settable via chmod
// (setuid, setgid, sticky plus standard rwx bits), excluding file-type bits.
func fullPermMode(mode os.FileMode) os.FileMode {
	return mode & (os.ModePerm | os.ModeSetuid | os.ModeSetgid | os.ModeSticky)
}

// syncXattrs copies user.* xattrs from src to dst and removes user.* xattrs on
// dst that are no longer present on src (so deleting an ACL/xattr propagates).
func syncXattrs(src, dst string) {
	srcAttrs := listXattrs(src)
	dstAttrs := listXattrs(dst)
	for name := range dstAttrs {
		if strings.HasPrefix(name, "user.") {
			if _, ok := srcAttrs[name]; !ok {
				_ = syscall.Removexattr(dst, name)
			}
		}
	}
	setXattrs(dst, srcAttrs)
}

// ---------------------------------------------------------------------------
// Context-aware copy
// ---------------------------------------------------------------------------

func copyWithContext(ctx context.Context, dst io.Writer, src io.Reader, buf []byte) (int64, error) {
	if buf == nil {
		buf = make([]byte, 128*1024)
	}
	var total int64
	for {
		if ctx != nil {
			select {
			case <-ctx.Done():
				return total, ctx.Err()
			default:
			}
		}
		n, rerr := src.Read(buf)
		if n > 0 {
			if _, werr := dst.Write(buf[:n]); werr != nil {
				return total, werr
			}
			total += int64(n)
		}
		if rerr == io.EOF {
			return total, nil
		}
		if rerr != nil {
			return total, rerr
		}
	}
}

// copyFileData mirrors src to dst content with optional quick-skip metadata
// checks used by the native staging mirror.
func atomicWriteFile(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp.")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}
	if _, err := tmp.Write(data); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

func copyFileSimple(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp, err := os.CreateTemp(filepath.Dir(dst), "."+filepath.Base(dst)+".tmp.")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := io.Copy(tmp, in); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if fi, err := os.Stat(src); err == nil {
		_ = os.Chtimes(tmpName, time.Now(), fi.ModTime())
	}
	if err := os.Rename(tmpName, dst); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

// splitPathComponents returns non-empty path components.
func splitPathComponents(p string) []string {
	p = strings.ReplaceAll(p, "\\", "/")
	parts := strings.Split(p, "/")
	out := parts[:0]
	for _, s := range parts {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

func isUnsafeMemberName(name string) bool {
	if strings.HasPrefix(name, "/") {
		return true
	}
	for _, part := range strings.Split(strings.ReplaceAll(name, "\\", "/"), "/") {
		if part == ".." {
			return true
		}
	}
	return false
}

func isUnsafeLinkTarget(target string) bool {
	if target == "" {
		return false
	}
	if strings.HasPrefix(target, "/") {
		return true
	}
	for _, part := range strings.Split(strings.ReplaceAll(target, "\\", "/"), "/") {
		if part == ".." {
			return true
		}
	}
	return false
}

func cleanMemberName(name string) string {
	name = strings.ReplaceAll(name, "\\", "/")
	for strings.HasPrefix(name, "./") {
		name = name[2:]
	}
	name = strings.TrimPrefix(name, "/")
	return name
}

// fileModeString formats a Unix-style mode string for --list output.
func fileModeString(mode fs.FileMode) string {
	var b [10]byte
	switch {
	case mode&os.ModeDir != 0:
		b[0] = 'd'
	case mode&os.ModeSymlink != 0:
		b[0] = 'l'
	case mode&os.ModeNamedPipe != 0:
		b[0] = 'p'
	case mode&os.ModeSocket != 0:
		b[0] = 's'
	case mode&os.ModeCharDevice != 0:
		b[0] = 'c'
	case mode&os.ModeDevice != 0:
		b[0] = 'b'
	default:
		b[0] = '-'
	}
	perms := []byte("rwxrwxrwx")
	for i := 0; i < 9; i++ {
		if mode.Perm()&(1<<uint(8-i)) == 0 {
			perms[i] = '-'
		}
	}
	if mode&os.ModeSetuid != 0 {
		if perms[2] == 'x' {
			perms[2] = 's'
		} else {
			perms[2] = 'S'
		}
	}
	if mode&os.ModeSetgid != 0 {
		if perms[5] == 'x' {
			perms[5] = 's'
		} else {
			perms[5] = 'S'
		}
	}
	if mode&os.ModeSticky != 0 {
		if perms[8] == 'x' {
			perms[8] = 't'
		} else {
			perms[8] = 'T'
		}
	}
	copy(b[1:], perms)
	return string(b[:])
}
