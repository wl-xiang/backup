package backup

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

func (a *App) buildHookEnv(extra map[string]string) []string {
	envMap := make(map[string]string)
	for _, kv := range os.Environ() {
		if i := strings.IndexByte(kv, '='); i > 0 {
			envMap[kv[:i]] = kv[i+1:]
		}
	}
	// Export effective configuration values (resolved paths override raw ones).
	for k, v := range a.cfg.Raw {
		envMap[k] = v
	}
	set := func(k, v string) { envMap[k] = v }
	set("SOURCE_DIR", a.cfg.SourceDir)
	set("BACKUP_DIR", a.cfg.BackupDir)
	set("LOG_DIR", a.cfg.LogDir)
	set("EXCLUDE_FILE", a.cfg.ExcludeFile)
	set("GPG_PASSPHRASE_FILE", a.cfg.GpgPassphrase)
	set("ARCHIVE_FORMAT", a.cfg.ArchiveFormat)
	set("COMPRESSOR", a.cfg.Compressor)
	set("ARCHIVE_EXT", a.cfg.ArchiveExt)
	set("BACKUP_PREFIX", a.cfg.Prefix)
	if a.runMode != "" {
		set("RUN_MODE", a.runMode)
	}
	if a.log != nil && a.log.path != "" {
		set("LOG_FILE", a.log.path)
	}
	if a.runTmpDir != "" {
		set("RUN_TMP_DIR", a.runTmpDir)
	}
	if a.archivePath != "" {
		set("ARCHIVE_PATH", a.archivePath)
	}
	if a.srcKind != "" {
		set("SRC_KIND", a.srcKind)
		set("SRC_BASE", a.srcBase)
		set("SRC_MEMBER", a.srcMember)
		set("SRC_PATTERN", a.srcPattern)
	}
	for k, v := range a.failureEnv {
		set(k, v)
	}
	for k, v := range extra {
		set(k, v)
	}
	out := make([]string, 0, len(envMap))
	for k, v := range envMap {
		out = append(out, k+"="+v)
	}
	return out
}

func echoTail(lines []string) {
	for _, line := range lines {
		fmt.Fprintf(os.Stderr, "    %s\n", line)
	}
}

// runShellCommand executes CMD via /bin/sh -c in its own process group,
// streams combined output to the run log, and returns (exit code, tail lines).
// When ctx is cancelled the whole process group receives TERM, then KILL.
func (a *App) runShellCommand(ctx context.Context, cmdStr string, extraEnv map[string]string) (int, []string) {
	cmd := exec.Command("/bin/sh", "-c", cmdStr)
	cmd.Env = a.buildHookEnv(extraEnv)
	cmd.Stdin = os.Stdin
	tw := newTailWriter(a.log, 20)
	cmd.Stdout = tw
	cmd.Stderr = tw
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		a.log.rawWrite([]byte(fmt.Sprintf("%v\n", err)))
		return 1, tw.Lines()
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	var waitErr error
	select {
	case waitErr = <-done:
	case <-ctx.Done():
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
		select {
		case waitErr = <-done:
		case <-time.After(5 * time.Second):
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			waitErr = <-done
		}
	}
	rc := 0
	if waitErr != nil {
		if ee, ok := waitErr.(*exec.ExitError); ok {
			if ws, ok := ee.Sys().(syscall.WaitStatus); ok {
				if ws.Signaled() {
					rc = 128 + int(ws.Signal())
				} else {
					rc = ws.ExitStatus()
				}
			} else {
				rc = ee.ExitCode()
			}
		} else {
			rc = 1
		}
	}
	if rc < 0 {
		rc = 1
	}
	return rc, tw.Lines()
}

func (a *App) runHook(ctx context.Context, name, cmdStr string) int {
	a.log.Infof("running hook %s: %s", name, cmdStr)
	rc, lines := a.runShellCommand(ctx, cmdStr, nil)
	if ctx.Err() != nil {
		return rc
	}
	if rc != 0 {
		a.log.Warnf("hook %s failed (exit code: %d)", name, rc)
		echoTail(lines)
	}
	return rc
}

func hookRequired(label, strict string) bool {
	if label == "ON_FAILURE" {
		return false
	}
	switch strict {
	case "all":
		return true
	case "none":
		return false
	default: // critical
		switch label {
		case "PRE_BACKUP", "PRE_RESTORE", "POST_RESTORE":
			return true
		}
		return false
	}
}

// runHookChain executes the unnumbered hook followed by _1.._10. Only the
// unnumbered base is passed as base; label is PRE_BACKUP etc.
func (a *App) runHookChain(ctx context.Context, label, base string) bool {
	required := hookRequired(label, a.cfg.StrictHooks)
	if v := a.cfg.Raw[base]; v != "" {
		rc := a.runHook(ctx, label, v)
		if ctx.Err() != nil {
			return false
		}
		if rc != 0 && required {
			a.log.Errorf("required hook %s failed; aborting", label)
			return false
		}
	}
	for n := 1; n <= hookMax; n++ {
		key := fmt.Sprintf("%s_%d", base, n)
		v := a.cfg.Raw[key]
		if v == "" {
			continue
		}
		name := fmt.Sprintf("%s_%d", label, n)
		rc := a.runHook(ctx, name, v)
		if ctx.Err() != nil {
			return false
		}
		if rc != 0 && required {
			a.log.Errorf("required hook %s failed; aborting", name)
			return false
		}
	}
	return true
}

func (a *App) ensureServiceStarted(ctx context.Context) {
	if a.startAttempted || !a.stopAttempted || a.cfg.StartCommand == "" {
		return
	}
	a.startAttempted = true
	a.log.Infof("starting service: %s", a.cfg.StartCommand)
	rc, lines := a.runShellCommand(ctx, a.cfg.StartCommand, nil)
	if ctx.Err() != nil {
		return
	}
	if rc != 0 {
		echoTail(lines)
		a.log.Warnf("start service failed (exit code: %d)", rc)
	}
}

func (a *App) stopService() {
	a.log.Infof("stopping service: %s", a.cfg.StopCommand)
	a.stopAttempted = true
	rc, lines := a.runShellCommand(a.ctx, a.cfg.StopCommand, nil)
	if rc == 0 {
		return
	}
	if a.ctx.Err() != nil {
		a.exit(1)
	}
	echoTail(lines)
	a.log.Errorf("stop service failed (exit code: %d)", rc)
	a.ensureServiceStarted(a.ctx)
	a.exit(1)
}
