// Package exclude implements qBittorrent's "excluded file names" list: one
// pattern per line, matched case-insensitively against a file's name and
// against every directory component of its path. Plain lines are shell-style
// wildcards (*, ?, [...]); lines starting with "regex:" are regular expressions,
// the syntax Cleanuparr's blocklists use for advanced entries.
package exclude

import (
	"path"
	"regexp"
	"strings"
)

// ConfigKey is the config_store key holding the raw pattern list.
const ConfigKey = "qbit_excluded_file_names"

// Matcher matches file paths against a pattern list.
type Matcher struct {
	globs   []string
	regexes []*regexp.Regexp
}

// Parse builds a Matcher from a newline separated list. Empty lines and lines
// starting with '#' are ignored, as are invalid patterns.
func Parse(raw string) *Matcher {
	m := &Matcher{}
	for _, line := range strings.FieldsFunc(raw, func(r rune) bool { return r == '\n' || r == '\r' }) {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if rest, ok := strings.CutPrefix(line, "regex:"); ok {
			re, err := regexp.Compile("(?i)" + strings.TrimSpace(rest))
			if err == nil {
				m.regexes = append(m.regexes, re)
			}
			continue
		}
		glob := strings.ToLower(line)
		if _, err := path.Match(glob, ""); err != nil {
			continue
		}
		m.globs = append(m.globs, glob)
	}
	return m
}

// Empty reports whether the matcher has no usable patterns.
func (m *Matcher) Empty() bool {
	return m == nil || (len(m.globs) == 0 && len(m.regexes) == 0)
}

// Len returns the number of usable patterns.
func (m *Matcher) Len() int {
	if m == nil {
		return 0
	}
	return len(m.globs) + len(m.regexes)
}

// Match reports whether a file (relative path, '/' or '\' separated) is excluded.
func (m *Matcher) Match(relPath string) bool {
	if m.Empty() {
		return false
	}
	normalized := strings.Trim(strings.ReplaceAll(relPath, "\\", "/"), "/")
	if normalized == "" {
		return false
	}
	lower := strings.ToLower(normalized)
	for _, component := range strings.Split(lower, "/") {
		for _, g := range m.globs {
			if ok, _ := path.Match(g, component); ok {
				return true
			}
		}
	}
	base := path.Base(normalized)
	for _, re := range m.regexes {
		if re.MatchString(base) || re.MatchString(normalized) {
			return true
		}
	}
	return false
}
