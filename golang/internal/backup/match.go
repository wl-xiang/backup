package backup

import (
	"os"
	"path"
	"strings"
)

type excludePattern struct {
	raw      string
	segs     []string
	anchored bool
	hasSlash bool
	dirOnly  bool
}

// ExcludeMatcher implements unified exclude semantics for tar, zip and the
// native staging mirror:
//   - a pattern without '/' matches any path component (like tar/rsync bare names)
//   - a pattern with '/' matches the path relative to the archive root OR the
//     source root (so both "data/cache/x" and "cache/x" work for directory backups)
//   - a leading '/' anchors the pattern to the archive root
//   - a trailing '/' matches directories only
//   - '*' and '?' match within one component, '**' matches zero or more components
type ExcludeMatcher struct {
	patterns []excludePattern
}

func NewExcludeMatcher(lines []string) *ExcludeMatcher {
	m := &ExcludeMatcher{}
	for _, line := range lines {
		line = strings.TrimSuffix(line, "\r")
		if line == "" {
			continue
		}
		p := excludePattern{raw: line}
		pat := strings.ReplaceAll(line, "\\", "/")
		if strings.HasSuffix(pat, "/") {
			p.dirOnly = true
			pat = strings.TrimRight(pat, "/")
		}
		if strings.HasPrefix(pat, "/") {
			p.anchored = true
			pat = strings.TrimLeft(pat, "/")
		}
		if pat == "" {
			continue
		}
		p.hasSlash = strings.Contains(pat, "/")
		for _, s := range strings.Split(pat, "/") {
			if s != "" {
				p.segs = append(p.segs, s)
			}
		}
		if len(p.segs) == 0 {
			continue
		}
		if !p.hasSlash {
			p.raw = p.segs[0]
		}
		m.patterns = append(m.patterns, p)
	}
	return m
}

func matchSegment(pat, name string) bool {
	ok, err := path.Match(pat, name)
	if err != nil {
		return pat == name
	}
	return ok
}

func matchSegs(psegs, csegs []string) bool {
	if len(psegs) == 0 {
		return len(csegs) == 0
	}
	if psegs[0] == "**" {
		if matchSegs(psegs[1:], csegs) {
			return true
		}
		if len(csegs) > 0 {
			return matchSegs(psegs, csegs[1:])
		}
		return false
	}
	if len(csegs) == 0 {
		return false
	}
	if !matchSegment(psegs[0], csegs[0]) {
		return false
	}
	return matchSegs(psegs[1:], csegs[1:])
}

func (p excludePattern) matches(cand string, isRootCandidate bool) bool {
	comps := splitPathComponents(cand)
	if len(comps) == 0 {
		return false
	}
	if p.anchored && !isRootCandidate {
		return false
	}
	if !p.hasSlash {
		if p.anchored {
			return matchSegment(p.raw, comps[0])
		}
		for _, c := range comps {
			if matchSegment(p.raw, c) {
				return true
			}
		}
		return false
	}
	return matchSegs(p.segs, comps)
}

func (m *ExcludeMatcher) Match(memberPath, relPath string, isDir bool) bool {
	if m == nil || len(m.patterns) == 0 {
		return false
	}
	memberPath = strings.TrimPrefix(strings.ReplaceAll(memberPath, "\\", "/"), "./")
	relPath = strings.TrimPrefix(strings.ReplaceAll(relPath, "\\", "/"), "./")
	for _, p := range m.patterns {
		if p.dirOnly && !isDir {
			continue
		}
		if p.matches(memberPath, true) {
			return true
		}
		if relPath != "" && relPath != memberPath && p.matches(relPath, true) {
			return true
		}
	}
	return false
}

// buildExcluder reads EXCLUDE_FILE lines plus whitespace-separated
// EXCLUDE_PATTERNS, matching the shell configuration surface.
func buildExcluder(cfg *Config) (*ExcludeMatcher, error) {
	var lines []string
	if cfg.ExcludeFile != "" {
		data, err := os.ReadFile(cfg.ExcludeFile)
		if err != nil {
			return nil, err
		}
		for _, line := range strings.Split(string(data), "\n") {
			if line != "" {
				lines = append(lines, line)
			}
		}
	}
	if cfg.ExcludePatterns != "" {
		lines = append(lines, strings.Fields(cfg.ExcludePatterns)...)
	}
	return NewExcludeMatcher(lines), nil
}
