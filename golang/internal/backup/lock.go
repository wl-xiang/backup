package backup

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// lockPIDGrace protects a freshly created mkdir lock directory from being
// stolen in the brief window before its owner finishes writing the pid file.
const lockPIDGrace = 30 * time.Second

type Lock struct {
	kind     string // flock, mkdir
	file     *os.File
	lockDir  string
	released bool
}

// tryMoveAsideLockDir atomically renames lockDir to a private sibling name,
// verifies the owner pid inside did not change, and removes only that directory.
// This avoids TOCTOU races (bare RemoveAll) and never leaves a window where a
// live lock directory exists without its pid file during Release.
func tryMoveAsideLockDir(lockDir, expectedPID string) bool {
	aside := fmt.Sprintf("%s.removing.%d.%d", lockDir, os.Getpid(), time.Now().UnixNano())
	if err := os.Rename(lockDir, aside); err != nil {
		return false
	}
	if readPIDFile(filepath.Join(aside, "pid")) != expectedPID {
		// Owner changed between inspection and rename: restore if nobody else
		// has already claimed the lock path in the meantime.
		_ = os.Rename(aside, lockDir)
		return false
	}
	_ = os.Remove(filepath.Join(aside, "pid"))
	// os.Remove removes an empty directory (rmdir); it never recursively deletes
	// unexpected files that might have been placed inside concurrently.
	if err := os.Remove(aside); err != nil {
		_ = os.RemoveAll(aside)
	}
	return true
}

func pidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	if err == nil || errors.Is(err, syscall.EPERM) {
		return true
	}
	return false
}

func readPIDFile(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

func parsePID(s string) int {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0
		}
	}
	n, err := strconv.Atoi(s)
	if err != nil || n <= 0 {
		return 0
	}
	return n
}

// inspectMkdirLock returns the recorded owner pid string, whether that pid is
// currently alive, and whether the lock directory is still within the startup
// grace period without a readable numeric pid.
func inspectMkdirLock(lockDir string) (pidStr string, alive bool, startupGrace bool) {
	raw := readPIDFile(filepath.Join(lockDir, "pid"))
	if p := parsePID(raw); p > 0 {
		return raw, pidAlive(p), false
	}
	fi, err := os.Stat(lockDir)
	grace := true
	if err == nil {
		grace = time.Since(fi.ModTime()) < lockPIDGrace
	}
	return strings.TrimSpace(raw), false, grace
}

// acquireLock mirrors the shell lock protocol: a real kernel flock on
// BACKUP_DIR/.<prefix>.lock when available (auto/flock), with an atomic
// mkdir lock directory fallback (LOCK_IMPL=mkdir or flock unavailable).
func acquireLock(ctx context.Context, cfg *Config, log *Logger) (*Lock, error) {
	lockDir := filepath.Join(cfg.BackupDir, "."+cfg.Prefix+"_run.lock")
	lockFile := filepath.Join(cfg.BackupDir, "."+cfg.Prefix+".lock")
	self := strconv.Itoa(os.Getpid())

	var deadline time.Time
	if cfg.LockWait > 0 {
		deadline = time.Now().Add(time.Duration(cfg.LockWait) * time.Second)
	}
	sleepBeforeRetry := func() bool {
		if cfg.LockWait <= 0 {
			return false
		}
		rem := time.Until(deadline)
		if rem <= 0 {
			return false
		}
		d := time.Second
		if rem < d {
			d = rem
		}
		t := time.NewTimer(d)
		defer t.Stop()
		select {
		case <-ctx.Done():
			return false
		case <-t.C:
			return true
		}
	}
	makeOwnedLockDir := func() (*Lock, error) {
		if err := os.Mkdir(lockDir, 0o700); err != nil {
			return nil, err
		}
		if err := atomicWriteFile(filepath.Join(lockDir, "pid"), []byte(self+"\n"), 0o600); err != nil {
			_ = os.Remove(lockDir)
			return nil, fmt.Errorf("cannot write lock pid file in %s: %v", lockDir, err)
		}
		return &Lock{kind: "mkdir", lockDir: lockDir}, nil
	}

	if cfg.LockImpl != "mkdir" {
		f, err := os.OpenFile(lockFile, os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			if cfg.LockImpl == "flock" {
				return nil, fmt.Errorf("LOCK_IMPL=flock requested but flock is not usable on %s: %v", cfg.BackupDir, err)
			}
			log.Warnf("flock is not supported on %s (%v); falling back to a mkdir lock", cfg.BackupDir, err)
		} else {
			acquired := false
			for {
				if err := ctx.Err(); err != nil {
					_ = f.Close()
					return nil, err
				}
				err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
				if err == nil {
					acquired = true
					break
				}
				if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
					if sleepBeforeRetry() {
						continue
					}
					_ = f.Close()
					if err := ctx.Err(); err != nil {
						return nil, err
					}
					return nil, fmt.Errorf("another instance is already running (lock: %s)", lockFile)
				}
				// Unsupported filesystem or other flock failure.
				if cfg.LockImpl == "flock" {
					_ = f.Close()
					return nil, fmt.Errorf("LOCK_IMPL=flock requested but flock is not usable on %s: %v", cfg.BackupDir, err)
				}
				log.Warnf("flock is not supported on %s (%v); falling back to a mkdir lock", cfg.BackupDir, err)
				_ = f.Close()
				break
			}
			if acquired {
				_ = f.Truncate(0)
				_, _ = f.WriteAt([]byte(self+"\n"), 0)
				if isDir(lockDir) {
					opid, alive, grace := inspectMkdirLock(lockDir)
					switch {
					case opid != "" && opid != self && alive:
						_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
						_ = f.Close()
						return nil, fmt.Errorf("another instance is already running (pid %s, lock: %s)", opid, lockDir)
					case grace:
						// A concurrent mkdir-mode holder is mid-startup; do not steal its directory.
						_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
						_ = f.Close()
						return nil, fmt.Errorf("another instance is starting (lock: %s)", lockDir)
					}
					log.Warnf("removing stale lock: %s", lockDir)
					if !tryMoveAsideLockDir(lockDir, opid) {
						_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
						_ = f.Close()
						return nil, fmt.Errorf("cannot acquire lock: stale lock directory changed concurrently: %s", lockDir)
					}
				}
				return &Lock{kind: "flock", file: f, lockDir: lockDir}, nil
			}
		}
	}

	// mkdir lock loop
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		lk, err := makeOwnedLockDir()
		if err == nil {
			return lk, nil
		}
		if !os.IsExist(err) {
			if strings.HasPrefix(err.Error(), "cannot write lock pid file") {
				return nil, err
			}
			return nil, fmt.Errorf("cannot acquire lock: %s", lockDir)
		}

		opid, alive, grace := inspectMkdirLock(lockDir)
		if opid != "" && opid != self && alive {
			if sleepBeforeRetry() {
				continue
			}
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			return nil, fmt.Errorf("another instance is already running (pid %s, lock: %s)", opid, lockDir)
		}
		if grace {
			// No pid yet (creator between Mkdir and writing pid, or non-numeric
			// content): respect the grace window rather than stealing.
			if sleepBeforeRetry() {
				continue
			}
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			return nil, fmt.Errorf("another instance is starting (lock: %s)", lockDir)
		}

		pidShown := opid
		if pidShown == "" {
			pidShown = "unknown"
		}
		log.Warnf("removing stale lock (owner pid %s is not running): %s", pidShown, lockDir)
		_ = tryMoveAsideLockDir(lockDir, opid)
		lk, err = makeOwnedLockDir()
		if err == nil {
			return lk, nil
		}
		if !os.IsExist(err) {
			return nil, fmt.Errorf("cannot acquire lock: %s", lockDir)
		}
		if !sleepBeforeRetry() {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			return nil, fmt.Errorf("cannot acquire lock: %s", lockDir)
		}
	}
}

func (l *Lock) Release() {
	if l == nil || l.released {
		return
	}
	l.released = true
	switch l.kind {
	case "flock":
		if l.file != nil {
			_ = syscall.Flock(int(l.file.Fd()), syscall.LOCK_UN)
			_ = l.file.Close()
		}
	case "mkdir":
		if l.lockDir != "" {
			tryMoveAsideLockDir(l.lockDir, strconv.Itoa(os.Getpid()))
		}
	}
}
