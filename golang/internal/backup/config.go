package backup

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

type Meta struct {
	Version   string
	Commit    string
	BuildDate string
}

type Options struct {
	Mode           string // backup, restore, verify, list, status, doctor, diff
	ModeSet        bool
	RestoreFile    string
	RestoreLatest  bool
	VerifyAll      bool
	VerifyFile     string
	DiffFile       string
	FailOnDiff     bool
	ListFile       string
	ListLatest     bool
	TargetDir      string
	TargetDirGiven bool
	Excludes       []string
	AssumeYes      bool
	Quiet          bool
	DryRun         bool
	JSON           bool
}

const hookMax = 10

var hookBases = []string{
	"PRE_BACKUP_COMMAND",
	"POST_BACKUP_COMMAND",
	"PRE_RESTORE_COMMAND",
	"POST_RESTORE_COMMAND",
	"ON_FAILURE_COMMAND",
}

var baseConfigKeys = []string{
	"STOP_COMMAND", "START_COMMAND", "SOURCE_DIR", "BACKUP_DIR", "MAX_BACKUPS", "MIN_BACKUPS", "BACKUP_PREFIX", "LOG_DIR",
	"PRE_BACKUP_COMMAND", "POST_BACKUP_COMMAND", "PRE_RESTORE_COMMAND", "POST_RESTORE_COMMAND", "ON_FAILURE_COMMAND",
	"MAX_PRE_RESTORE_SNAPSHOTS", "STAGING_ENABLED", "STRICT_TAR", "LOCK_IMPL", "LOCK_WAIT",
	"ALLOW_TOP_LEVEL_RESTORE", "ALLOW_SYSTEM_DIR_RESTORE", "ALLOW_BACKUP_INSIDE_SOURCE", "ALLOW_LOW_SPACE", "ALLOW_LOW_SPACE_RESTORE",
	"STRICT_HOOKS", "MAX_BACKUP_AGE_DAYS", "MAX_BACKUP_TOTAL_MB", "RETENTION_VERIFY",
	"EXCLUDE_FILE", "EXCLUDE_PATTERNS", "ONE_FILE_SYSTEM", "PRESERVE_XATTRS",
	"SYNC_TARGETS", "SYNC_REQUIRED", "GPG_RECIPIENT", "GPG_PASSPHRASE_FILE",
	"COMPRESSOR", "ARCHIVE_FORMAT", "MANAGE_SERVICE_FOR_TARGET", "MAX_BACKUP_AGE_HOURS",
	"HOOK_TIMEOUT_SECONDS",
}

const keyMaxBackups = "MAX_BACKUPS"
const (
	keyStopCommand     = "STOP_COMMAND"
	keyStartCommand    = "START_COMMAND"
	keySourceDir       = "SOURCE_DIR"
	keyBackupDir       = "BACKUP_DIR"
	keyLogDir          = "LOG_DIR"
	keyBackupPrefix    = "BACKUP_PREFIX"
	keyArchiveFormat   = "ARCHIVE_FORMAT"
	keyCompressor      = "COMPRESSOR"
	keyStrictHooks     = "STRICT_HOOKS"
	keyRetentionVerify = "RETENTION_VERIFY"
	keyLockImpl        = "LOCK_IMPL"
	keyExcludeFile     = "EXCLUDE_FILE"
	keyExcludePatterns = "EXCLUDE_PATTERNS"
	keyGpgRecipient    = "GPG_RECIPIENT"
	keyGpgPassphrase   = "GPG_PASSPHRASE_FILE"
	keySyncTargets     = "SYNC_TARGETS"
	keyStrictTar       = "STRICT_TAR"
	keyPreserveXattrs  = "PRESERVE_XATTRS"
	keyOneFileSystem   = "ONE_FILE_SYSTEM"
	keyStagingEnabled  = "STAGING_ENABLED"
)

type Config struct {
	Dir string // directory containing the executable; base for .env and relative paths
	Raw map[string]string

	SourceDir       string // effective source (after --target-dir)
	ConfigSourceDir string // configured source before --target-dir
	BackupDir       string
	LogDir          string
	ExcludeFile     string
	GpgPassphrase   string
	Prefix          string

	ArchiveFormat  string
	Compressor     string
	ArchiveBaseExt string
	ArchiveExt     string
	Encrypted      bool

	MaxBackups              int
	MinBackups              int
	MaxPreRestoreSnapshots  int
	MaxBackupAgeDays        int
	MaxBackupTotalMB        int
	LockWait                int
	MaxBackupAgeHours       int
	HookTimeoutSeconds      int
	StagingEnabled          bool
	StrictTar               bool
	AllowTopLevelRestore    bool
	AllowSystemDirRestore   bool
	AllowBackupInsideSource bool
	AllowLowSpace           bool
	AllowLowSpaceRestore    bool
	OneFileSystem           bool
	PreserveXattrs          bool
	SyncRequired            bool
	ManageServiceForTarget  bool

	StrictHooks     string
	RetentionVerify string
	LockImpl        string
	StopCommand     string
	StartCommand    string
	SyncTargets     []string
	ExcludePatterns string
	GpgRecipient    string
}

var errEnvReported = errors.New("env error reported")

// ---------------------------------------------------------------------------
// Allowed variables and defaults
// ---------------------------------------------------------------------------

func allowedKeys() []string {
	keys := make([]string, 0, 256)
	keys = append(keys, baseConfigKeys...)
	for _, base := range hookBases {
		for n := 1; n <= hookMax; n++ {
			keys = append(keys, fmt.Sprintf("%s_%d", base, n))
		}
	}
	keys = append(keys, "STOP_CMD", "START_CMD", "SRC_DIR", "PRE_BACKUP_CMD", "POST_BACKUP_CMD", "COMPRESS_FORMAT")
	return keys
}

var defaultValues = map[string]string{
	"MAX_BACKUPS":                "30",
	"MIN_BACKUPS":                "1",
	"MAX_PRE_RESTORE_SNAPSHOTS":  "3",
	"MAX_BACKUP_AGE_DAYS":        "0",
	"MAX_BACKUP_TOTAL_MB":        "0",
	"RETENTION_VERIFY":           "quick",
	"BACKUP_PREFIX":              "app",
	"LOG_DIR":                    "./logs/",
	"STAGING_ENABLED":            "0",
	"STRICT_TAR":                 "0",
	"LOCK_IMPL":                  "auto",
	"LOCK_WAIT":                  "0",
	"ALLOW_TOP_LEVEL_RESTORE":    "0",
	"ALLOW_SYSTEM_DIR_RESTORE":   "0",
	"ALLOW_BACKUP_INSIDE_SOURCE": "0",
	"ALLOW_LOW_SPACE":            "0",
	"ALLOW_LOW_SPACE_RESTORE":    "0",
	"STRICT_HOOKS":               "critical",
	"COMPRESSOR":                 "gzip",
	"PRESERVE_XATTRS":            "1",
	"ONE_FILE_SYSTEM":            "0",
	"SYNC_TARGETS":               "",
	"SYNC_REQUIRED":              "1",
	"GPG_RECIPIENT":              "",
	"GPG_PASSPHRASE_FILE":        "",
	"EXCLUDE_FILE":               "",
	"EXCLUDE_PATTERNS":           "",
	"MANAGE_SERVICE_FOR_TARGET":  "0",
	"MAX_BACKUP_AGE_HOURS":       "0",
	"HOOK_TIMEOUT_SECONDS":       "0",
}

var aliasPairs = [][2]string{
	{"STOP_COMMAND", "STOP_CMD"},
	{"START_COMMAND", "START_CMD"},
	{"SOURCE_DIR", "SRC_DIR"},
	{"PRE_BACKUP_COMMAND", "PRE_BACKUP_CMD"},
	{"POST_BACKUP_COMMAND", "POST_BACKUP_CMD"},
	{"ARCHIVE_FORMAT", "COMPRESS_FORMAT"},
}

// ---------------------------------------------------------------------------
// .env loading
// ---------------------------------------------------------------------------

func envKeySet() map[string]bool {
	set := make(map[string]bool)
	for _, kv := range os.Environ() {
		if i := strings.IndexByte(kv, '='); i > 0 {
			set[kv[:i]] = true
		}
	}
	return set
}

// loadEnvFile sources dir/.env with /bin/sh in a child process, preserving
// full shell compatibility (quotes, $(...), multi-line values) and extracting
// values with NUL delimiters so newlines survive intact. Only variables that
// are not already present in the process environment are returned.
func loadEnvFile(dir string) (map[string]string, error) {
	path := filepath.Join(dir, ".env")
	fi, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	if perm := fi.Mode().Perm(); perm&0o077 != 0 {
		fmt.Fprintf(os.Stderr, "[%s] [WARN] %s/.env is accessible by group/others (mode %o)\n", tsNow(), dir, perm)
	}
	preset := envKeySet()
	var keys []string
	for _, k := range allowedKeys() {
		if !preset[k] {
			keys = append(keys, k)
		}
	}
	var sb strings.Builder
	sb.WriteString("set -e\n. \"$1\" >/dev/null\n")
	for _, k := range keys {
		sb.WriteString("if [ \"${" + k + "+x}\" = x ]; then printf '%s\\0%s\\0' '" + k + "' \"${" + k + "}\"; fi\n")
	}
	sb.WriteString("printf '# ok\\0'\n")

	cmd := exec.Command("/bin/sh", "-c", sb.String(), "sh", path)
	var out, errb bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errb
	runErr := cmd.Run()
	fail := func(detail string) error {
		fmt.Fprintf(os.Stderr, "[%s] [ERROR] %s\n", tsNow(), detail)
		if errb.Len() > 0 {
			_, _ = os.Stderr.Write(errb.Bytes())
		}
		return errEnvReported
	}
	if runErr != nil {
		return nil, fail(fmt.Sprintf("failed to load %s/.env", dir))
	}
	raw := out.Bytes()
	if !bytes.HasSuffix(raw, []byte("# ok\x00")) && !bytes.Equal(raw, []byte("# ok\x00")) {
		return nil, fail(fmt.Sprintf("failed to load %s/.env (did not complete)", dir))
	}
	raw = bytes.TrimSuffix(raw, []byte("# ok\x00"))
	parts := bytes.Split(raw, []byte{0})
	if len(parts) > 0 && len(parts[len(parts)-1]) == 0 {
		parts = parts[:len(parts)-1]
	}
	if len(parts)%2 != 0 {
		return nil, fail(fmt.Sprintf("failed to load %s/.env (unexpected output)", dir))
	}
	res := make(map[string]string)
	for i := 0; i+1 < len(parts); i += 2 {
		k := string(parts[i])
		v := string(parts[i+1])
		res[k] = v
	}
	return res, nil
}

func executableDir() string {
	exe, err := os.Executable()
	if err == nil {
		if real, err2 := filepath.EvalSymlinks(exe); err2 == nil {
			exe = real
		}
		return filepath.Dir(exe)
	}
	wd, _ := os.Getwd()
	return wd
}

// LoadConfig builds the effective configuration: system env > .env > defaults.
func LoadConfig(dir string, opts Options) (*Config, error) {
	allowed := allowedKeys()
	raw := make(map[string]string, len(allowed))
	for _, k := range allowed {
		raw[k] = ""
	}
	envFileVals, err := loadEnvFile(dir)
	if err != nil {
		if errors.Is(err, errEnvReported) {
			return nil, err
		}
		fmt.Fprintf(os.Stderr, "[%s] [ERROR] failed to load %s/.env\n", tsNow(), dir)
		return nil, errEnvReported
	}
	for k, v := range envFileVals {
		raw[k] = v
	}
	for _, kv := range os.Environ() {
		i := strings.IndexByte(kv, '=')
		if i <= 0 {
			continue
		}
		k := kv[:i]
		if _, ok := raw[k]; ok {
			raw[k] = kv[i+1:]
		}
	}
	// Defaults replace unset or empty values, matching shell's `${VAR:=default}`.
	for k, v := range defaultValues {
		if raw[k] == "" {
			raw[k] = v
		}
	}
	// Backward-compatible aliases: full names win when non-empty.
	for _, pair := range aliasPairs {
		full, short := pair[0], pair[1]
		if raw[full] == "" && raw[short] != "" {
			raw[full] = raw[short]
		}
		delete(raw, short)
	}
	// COMPRESSOR=zip/tgz shorthand when ARCHIVE_FORMAT is unset.
	if raw[keyCompressor] == "zip" {
		if raw[keyArchiveFormat] == "" {
			raw[keyArchiveFormat] = "zip"
		}
		raw[keyCompressor] = "gzip"
	} else if raw[keyCompressor] == "tgz" {
		if raw[keyArchiveFormat] == "" {
			raw[keyArchiveFormat] = "tgz"
		}
		raw[keyCompressor] = "gzip"
	}
	if raw[keyArchiveFormat] == "" {
		raw[keyArchiveFormat] = "tgz"
	}

	c := &Config{Dir: dir, Raw: raw}
	c.finalizePaths(opts)
	return c, nil
}

// canonicalize resolves p against base and collapses '.', '..' and duplicate
// separators lexically; the path need not exist.
func canonicalize(p, base string) string {
	if !filepath.IsAbs(p) {
		p = filepath.Join(base, p)
	}
	return filepath.Clean(p)
}

// resolvePhysical resolves an existing path (or the deepest existing ancestor)
// through symlinks so root guards and nesting checks operate on real paths.
func resolvePhysical(p string) string {
	if p == "" {
		return p
	}
	if _, err := os.Lstat(p); err == nil {
		if real, err := filepath.EvalSymlinks(p); err == nil {
			return filepath.Clean(real)
		}
		return filepath.Clean(p)
	}
	cur := p
	var suffix []string
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		suffix = append([]string{filepath.Base(cur)}, suffix...)
		cur = parent
		if _, err := os.Lstat(cur); err == nil {
			if real, err := filepath.EvalSymlinks(cur); err == nil {
				cur = real
			}
			break
		}
	}
	parts := append([]string{cur}, suffix...)
	return filepath.Clean(filepath.Join(parts...))
}

func (c *Config) finalizePaths(opts Options) {
	if c.Raw[keySourceDir] != "" {
		c.ConfigSourceDir = resolvePhysical(canonicalize(c.Raw[keySourceDir], c.Dir))
	}
	if opts.TargetDirGiven {
		c.SourceDir = resolvePhysical(canonicalize(opts.TargetDir, mustGetwd()))
	} else {
		c.SourceDir = c.ConfigSourceDir
	}
	if c.Raw[keyBackupDir] != "" {
		c.BackupDir = resolvePhysical(canonicalize(c.Raw[keyBackupDir], c.Dir))
	}
	if c.Raw[keyLogDir] != "" {
		c.LogDir = resolvePhysical(canonicalize(c.Raw[keyLogDir], c.Dir))
	}
	if c.Raw[keyExcludeFile] != "" {
		c.ExcludeFile = canonicalize(c.Raw[keyExcludeFile], c.Dir)
	}
	if c.Raw[keyGpgPassphrase] != "" {
		c.GpgPassphrase = canonicalize(c.Raw[keyGpgPassphrase], c.Dir)
	}
	c.Prefix = c.Raw[keyBackupPrefix]
	c.ArchiveFormat = c.Raw[keyArchiveFormat]
	c.Compressor = c.Raw[keyCompressor]
	c.StrictHooks = c.Raw[keyStrictHooks]
	c.RetentionVerify = c.Raw[keyRetentionVerify]
	c.LockImpl = c.Raw[keyLockImpl]
	c.StopCommand = c.Raw[keyStopCommand]
	c.StartCommand = c.Raw[keyStartCommand]
	c.SyncTargets = strings.Fields(c.Raw[keySyncTargets])
	c.ExcludePatterns = c.Raw[keyExcludePatterns]
	c.GpgRecipient = c.Raw[keyGpgRecipient]
	c.Encrypted = c.GpgRecipient != "" || c.GpgPassphrase != ""
	c.ArchiveBaseExt, c.ArchiveExt = archiveExtension(c.ArchiveFormat, c.Compressor, c.Encrypted)
}

func archiveExtension(format, compressor string, encrypted bool) (string, string) {
	base := ".tar.gz"
	switch format {
	case "zip":
		base = ".zip"
	case "tgz":
		switch compressor {
		case "gzip", "pigz":
			base = ".tar.gz"
		case "zstd":
			base = ".tar.zst"
		case "none":
			base = ".tar"
		}
	}
	ext := base
	if encrypted {
		ext += ".gpg"
	}
	return base, ext
}

func mustGetwd() string {
	wd, err := os.Getwd()
	if err != nil {
		return "."
	}
	return wd
}

// ---------------------------------------------------------------------------
// Validation
// ---------------------------------------------------------------------------

func parseUint(s string) (int, bool) {
	if s == "" {
		return 0, false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, false
		}
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0, false
	}
	return n, true
}

func isUint(s string) bool {
	_, ok := parseUint(s)
	return ok
}

func checkPrefix(prefix string) error {
	if prefix == "" || strings.Contains(prefix, "/") {
		return fmt.Errorf("BACKUP_PREFIX must be a non-empty name without slashes (got: %s)", prefix)
	}
	if strings.Contains(prefix, "\n") {
		return fmt.Errorf("BACKUP_PREFIX must not contain newlines")
	}
	if strings.ContainsAny(prefix, "[]*?\\") || strings.ContainsAny(prefix, " \t\r\n\v\f") {
		return fmt.Errorf("BACKUP_PREFIX must not contain glob characters, backslashes or whitespace (got: %s)", prefix)
	}
	return nil
}

// ValidateCommon checks every configuration value and returns all problems at
// once (the Go version aggregates errors instead of stopping at the first).
func (c *Config) ValidateCommon() []string {
	var errs []string
	add := func(format string, args ...any) { errs = append(errs, fmt.Sprintf(format, args...)) }
	if err := checkPrefix(c.Prefix); err != nil {
		add("%s", err.Error())
	}
	uintField := func(name string, positive bool) int {
		v, ok := parseUint(c.Raw[name])
		if !ok {
			if positive {
				add("%s must be a positive integer (got: %s)", name, c.Raw[name])
			} else {
				add("%s must be a non-negative integer (got: %s)", name, c.Raw[name])
			}
			return 0
		}
		if positive && v < 1 {
			add("%s must be >= 1", name)
		}
		return v
	}
	c.MaxBackups = uintField("MAX_BACKUPS", true)
	c.MinBackups = uintField("MIN_BACKUPS", true)
	c.MaxPreRestoreSnapshots = uintField("MAX_PRE_RESTORE_SNAPSHOTS", false)
	c.MaxBackupAgeDays = uintField("MAX_BACKUP_AGE_DAYS", false)
	c.MaxBackupTotalMB = uintField("MAX_BACKUP_TOTAL_MB", false)
	c.LockWait = uintField("LOCK_WAIT", false)
	c.MaxBackupAgeHours = uintField("MAX_BACKUP_AGE_HOURS", false)
	c.HookTimeoutSeconds = uintField("HOOK_TIMEOUT_SECONDS", false)

	switch c.StrictHooks {
	case "critical", "all", "none":
	default:
		add("STRICT_HOOKS must be critical, all or none (got: %s)", c.StrictHooks)
	}
	switch c.RetentionVerify {
	case "quick", "full":
	default:
		add("RETENTION_VERIFY must be quick or full (got: %s)", c.RetentionVerify)
	}
	switch c.ArchiveFormat {
	case "tgz", "zip":
	default:
		add("ARCHIVE_FORMAT must be tgz or zip (got: %s)", c.ArchiveFormat)
	}
	switch c.Compressor {
	case "gzip", "pigz", "zstd", "none":
	default:
		add("COMPRESSOR must be gzip, pigz, zstd or none (got: %s)", c.Compressor)
	}
	boolFields := []string{
		"STAGING_ENABLED", "STRICT_TAR", "ALLOW_TOP_LEVEL_RESTORE", "ALLOW_SYSTEM_DIR_RESTORE",
		"ALLOW_BACKUP_INSIDE_SOURCE", "ALLOW_LOW_SPACE", "ALLOW_LOW_SPACE_RESTORE",
		"ONE_FILE_SYSTEM", "PRESERVE_XATTRS", "SYNC_REQUIRED", "MANAGE_SERVICE_FOR_TARGET",
	}
	for _, name := range boolFields {
		v := c.Raw[name]
		if v != "0" && v != "1" {
			add("%s must be 0 or 1 (got: %s)", name, v)
		}
	}
	c.StagingEnabled = c.Raw["STAGING_ENABLED"] == "1"
	c.StrictTar = c.Raw[keyStrictTar] == "1"
	c.AllowTopLevelRestore = c.Raw["ALLOW_TOP_LEVEL_RESTORE"] == "1"
	c.AllowSystemDirRestore = c.Raw["ALLOW_SYSTEM_DIR_RESTORE"] == "1"
	c.AllowBackupInsideSource = c.Raw["ALLOW_BACKUP_INSIDE_SOURCE"] == "1"
	c.AllowLowSpace = c.Raw["ALLOW_LOW_SPACE"] == "1"
	c.AllowLowSpaceRestore = c.Raw["ALLOW_LOW_SPACE_RESTORE"] == "1"
	c.OneFileSystem = c.Raw["ONE_FILE_SYSTEM"] == "1"
	c.PreserveXattrs = c.Raw[keyPreserveXattrs] == "1"
	c.SyncRequired = c.Raw["SYNC_REQUIRED"] == "1"
	c.ManageServiceForTarget = c.Raw["MANAGE_SERVICE_FOR_TARGET"] == "1"

	switch c.LockImpl {
	case "auto", "flock", "mkdir":
	default:
		add("LOCK_IMPL must be auto, flock or mkdir (got: %s)", c.LockImpl)
	}
	// EXCLUDE_FILE existence is validated in backup mode: restore and
	// pre-restore safety snapshots never apply backup exclude rules.
	if c.Encrypted {
		if _, err := exec.LookPath("gpg"); err != nil {
			add("GPG encryption requires gpg in PATH")
		}
		if c.GpgPassphrase != "" {
			if fi, err := os.Stat(c.GpgPassphrase); err != nil || fi.IsDir() {
				add("GPG_PASSPHRASE_FILE does not exist: %s", c.GpgPassphrase)
			}
		}
	}
	if c.ArchiveFormat == "tgz" {
		if c.Compressor == "pigz" {
			if _, err := exec.LookPath("pigz"); err != nil {
				add("COMPRESSOR=pigz requires pigz in PATH")
			}
		}
		if c.Compressor == "zstd" {
			if _, err := exec.LookPath("zstd"); err != nil {
				add("COMPRESSOR=zstd requires zstd in PATH")
			}
		}
	}
	if len(c.SyncTargets) > 0 {
		for _, t := range c.SyncTargets {
			if isRemoteSyncTarget(t) {
				if _, err := exec.LookPath("rsync"); err != nil {
					add("SYNC_TARGETS requires rsync in PATH")
				}
				break
			}
		}
	}
	return errs
}

// ValidateForStatus checks only the options used by --status.
func (c *Config) ValidateForStatus() []string {
	var errs []string
	if err := checkPrefix(c.Prefix); err != nil {
		errs = append(errs, err.Error())
	}
	if v, ok := parseUint(c.Raw["MAX_BACKUP_AGE_HOURS"]); !ok {
		errs = append(errs, fmt.Sprintf("MAX_BACKUP_AGE_HOURS must be a non-negative integer (got: %s)", c.Raw["MAX_BACKUP_AGE_HOURS"]))
	} else {
		c.MaxBackupAgeHours = v
	}
	return errs
}

// HookCommands returns the hook chain for base (unnumbered followed by _1.._10).
func (c *Config) HookCommands(base string) [][2]string {
	var out [][2]string
	if v := c.Raw[base]; v != "" {
		out = append(out, [2]string{base, v})
	}
	for n := 1; n <= hookMax; n++ {
		name := fmt.Sprintf("%s_%d", base, n)
		if v := c.Raw[name]; v != "" {
			out = append(out, [2]string{name, v})
		}
	}
	return out
}

func hasHook(c *Config, base string) bool {
	return len(c.HookCommands(base)) > 0
}

// isRemoteSyncTarget reports whether a SYNC_TARGETS entry is an rsync remote
// target such as host:path, user@host:path or host::module. A colon after the
// first '/' belongs to a local directory name, matching rsync's own rule.
func isRemoteSyncTarget(t string) bool {
	colon := strings.IndexByte(t, ':')
	if colon <= 0 {
		return false
	}
	slash := strings.IndexByte(t, '/')
	return slash < 0 || colon < slash
}
