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

func splitSlash(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(s, "/")
}

// matchSegs matches pattern segments (where "**" spans zero or more path
// components) using memoized recursion, avoiding exponential backtracking when
// a pattern contains multiple "**" segments.
func matchSegs(psegs, csegs []string) bool {
	// memo cells: 0 = unvisited, 1 = false, 2 = true.
	memo := make([][]int8, len(psegs)+1)
	for i := range memo {
		memo[i] = make([]int8, len(csegs)+1)
	}
	var match func(pi, ci int) bool
	match = func(pi, ci int) bool {
		if memo[pi][ci] != 0 {
			return memo[pi][ci] == 2
		}
		var ok bool
		switch {
		case pi == len(psegs):
			ok = ci == len(csegs)
		case psegs[pi] == "**":
			ok = match(pi+1, ci) || (ci < len(csegs) && match(pi, ci+1))
		case ci < len(csegs) && matchSegment(psegs[pi], csegs[ci]):
			ok = match(pi+1, ci+1)
		}
		if ok {
			memo[pi][ci] = 2
		} else {
			memo[pi][ci] = 1
		}
		return ok
	}
	return match(0, 0)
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
// EXCLUDE_PATTERNS and optional extra (CLI) patterns. Patterns containing
// spaces on the CLI are matched as single patterns rather than split.
func buildExcluder(cfg *Config, extra ...string) (*ExcludeMatcher, error) {
	var lines []string
	if cfg.ExcludeFile != "" {
		data, err := os.ReadFile(cfg.ExcludeFile)
		if err != nil {
			return nil, err
		}
		for _, line := range strings.Split(string(data), "\n") {
			line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
			if line != "" && !strings.HasPrefix(line, "#") {
				lines = append(lines, line)
			}
		}
	}
	if cfg.ExcludePatterns != "" {
		lines = append(lines, strings.Fields(cfg.ExcludePatterns)...)
	}
	for _, pat := range extra {
		pat = strings.TrimSpace(pat)
		if pat != "" {
			lines = append(lines, pat)
		}
	}
	return NewExcludeMatcher(lines), nil
}
