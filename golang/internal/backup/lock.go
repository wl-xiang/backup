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

type Lock struct {
	kind     string // flock, mkdir
	file     *os.File
	lockDir  string
	lockFile string
	released bool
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
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil {
		return 0
	}
	return n
}

// acquireLock mirrors the shell lock protocol: a real kernel flock on
// BACKUP_DIR/.<prefix>.lock when available (auto/flock), with an atomic
// mkdir lock directory fallback (LOCK_IMPL=mkdir or flock unavailable).
func acquireLock(ctx context.Context, cfg *Config, log *Logger) (*Lock, error) {
	lockDir := filepath.Join(cfg.BackupDir, "."+cfg.Prefix+"_run.lock")
	lockFile := filepath.Join(cfg.BackupDir, "."+cfg.Prefix+".lock")
	waited := 0
	if cfg.LockImpl != "mkdir" {
		f, err := os.OpenFile(lockFile, os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			if cfg.LockImpl == "flock" {
				return nil, fmt.Errorf("LOCK_IMPL=flock requested but flock is not usable on %s (exit code 1)", cfg.BackupDir)
			}
			log.Warnf("flock is not supported on %s (exit code 1); falling back to a mkdir lock", cfg.BackupDir)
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
					if cfg.LockWait > 0 && waited < cfg.LockWait {
						select {
						case <-ctx.Done():
							_ = f.Close()
							return nil, ctx.Err()
						case <-time.After(time.Second):
						}
						waited++
						continue
					}
					_ = f.Close()
					return nil, fmt.Errorf("another instance is already running (lock: %s)", lockFile)
				}
				// Unsupported filesystem or other flock failure.
				if cfg.LockImpl == "flock" {
					_ = f.Close()
					return nil, fmt.Errorf("LOCK_IMPL=flock requested but flock is not usable on %s (exit code 1)", cfg.BackupDir)
				}
				log.Warnf("flock is not supported on %s (exit code 1); falling back to a mkdir lock", cfg.BackupDir)
				_ = f.Close()
				break
			}
			if acquired {
				_ = f.Truncate(0)
				_, _ = f.WriteAt([]byte(fmt.Sprintf("%d\n", os.Getpid())), 0)
				if pathExists(lockDir) {
					opid := readPIDFile(filepath.Join(lockDir, "pid"))
					if opid != "" && opid != strconv.Itoa(os.Getpid()) && pidAlive(parsePID(opid)) {
						_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
						_ = f.Close()
						return nil, fmt.Errorf("another instance is already running (pid %s, lock: %s)", opid, lockDir)
					}
					log.Warnf("removing stale lock: %s", lockDir)
					_ = os.RemoveAll(lockDir)
				}
				return &Lock{kind: "flock", file: f, lockDir: lockDir, lockFile: lockFile}, nil
			}
		}
	}

	// mkdir fallback
	self := strconv.Itoa(os.Getpid())
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := os.Mkdir(lockDir, 0o700); err == nil {
			_ = os.WriteFile(filepath.Join(lockDir, "pid"), []byte(self+"\n"), 0o600)
			return &Lock{kind: "mkdir", lockDir: lockDir, lockFile: lockFile}, nil
		} else if !os.IsExist(err) {
			return nil, fmt.Errorf("cannot acquire lock: %s", lockDir)
		}
		opid := readPIDFile(filepath.Join(lockDir, "pid"))
		if opid != "" && opid != self && pidAlive(parsePID(opid)) {
			if cfg.LockWait > 0 && waited < cfg.LockWait {
				select {
				case <-ctx.Done():
					return nil, ctx.Err()
				case <-time.After(time.Second):
				}
				waited++
				continue
			}
			return nil, fmt.Errorf("another instance is already running (pid %s, lock: %s)", opid, lockDir)
		}
		pidShown := opid
		if pidShown == "" {
			pidShown = "unknown"
		}
		log.Warnf("removing stale lock (owner pid %s is not running): %s", pidShown, lockDir)
		stale := fmt.Sprintf("%s.stale.%d", lockDir, os.Getpid())
		if err := os.Rename(lockDir, stale); err == nil {
			movedPID := readPIDFile(filepath.Join(stale, "pid"))
			if movedPID == opid {
				_ = os.RemoveAll(stale)
			} else {
				_ = os.Rename(stale, lockDir)
				if movedPID == "" {
					movedPID = "unknown"
				}
				return nil, fmt.Errorf("another instance is already running (pid %s, lock: %s)", movedPID, lockDir)
			}
		}
		if err := os.Mkdir(lockDir, 0o700); err == nil {
			_ = os.WriteFile(filepath.Join(lockDir, "pid"), []byte(self+"\n"), 0o600)
			return &Lock{kind: "mkdir", lockDir: lockDir, lockFile: lockFile}, nil
		}
		if cfg.LockWait > 0 && waited < cfg.LockWait {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(time.Second):
			}
			waited++
			continue
		}
		return nil, fmt.Errorf("cannot acquire lock: %s", lockDir)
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
		if l.lockDir != "" && isDir(l.lockDir) {
			pid := readPIDFile(filepath.Join(l.lockDir, "pid"))
			if pid == strconv.Itoa(os.Getpid()) {
				_ = os.RemoveAll(l.lockDir)
			}
		}
	}
}
