// Package ignore matches .gitignore rules without invoking git.
package ignore

import (
	"path"
	"regexp"
	"strings"
)

// Set is the ordered ignore rules that apply in one directory.
// A later rule wins, including a negation.
type Set struct {
	rules []rule
}

type rule struct {
	base    string
	negate  bool
	dirOnly bool
	anyName bool
	re      *regexp.Regexp
}

// Empty is a set that ignores nothing.
func Empty() *Set {
	return &Set{}
}

// WithFile returns a copy of s with the rules from a .gitignore body appended.
// dir is the slash-separated directory that contains the file, relative to the
// walk root. An empty dir is the root.
func (s *Set) WithFile(dir, body string) *Set {
	next := &Set{}
	if s != nil {
		next.rules = append(next.rules, s.rules...)
	}
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimRight(line, "\r")
		parsed, ok := parseRule(dir, line)
		if ok {
			next.rules = append(next.rules, parsed)
		}
	}
	return next
}

// Match reports whether rel is ignored. rel is a slash-separated path relative
// to the walk root. isDir is true when rel names a directory.
func (s *Set) Match(rel string, isDir bool) bool {
	if s == nil {
		return false
	}
	ignored := false
	for _, rule := range s.rules {
		if rule.matches(rel, isDir) {
			ignored = !rule.negate
		}
	}
	return ignored
}

func parseRule(dir, line string) (rule, bool) {
	text := strings.TrimSpace(line)
	if text == "" || text[0] == '#' {
		return rule{}, false
	}
	negate := false
	if text[0] == '!' {
		negate = true
		text = text[1:]
		if text == "" {
			return rule{}, false
		}
	}
	dirOnly := strings.HasSuffix(text, "/")
	text = strings.TrimRight(text, "/")
	if text == "" {
		return rule{}, false
	}
	anyName := !strings.Contains(text, "/")
	if strings.HasPrefix(text, "/") {
		anyName = false
		text = strings.TrimPrefix(text, "/")
	}
	if text == "" {
		return rule{}, false
	}
	re, err := compileGlob(text)
	if err != nil {
		return rule{}, false
	}
	return rule{
		base:    dir,
		negate:  negate,
		dirOnly: dirOnly,
		anyName: anyName,
		re:      re,
	}, true
}

func (r rule) matches(rel string, isDir bool) bool {
	if r.dirOnly && !isDir {
		return false
	}
	sub, ok := under(r.base, rel)
	if !ok || sub == "" {
		return false
	}
	target := sub
	if r.anyName {
		target = path.Base(sub)
	}
	return r.re.MatchString(target)
}

func under(base, rel string) (string, bool) {
	if base == "" {
		return rel, true
	}
	if rel == base {
		return "", true
	}
	prefix := base + "/"
	if strings.HasPrefix(rel, prefix) {
		return rel[len(prefix):], true
	}
	return "", false
}

func compileGlob(pat string) (*regexp.Regexp, error) {
	var b strings.Builder
	b.WriteString("^")
	for i := 0; i < len(pat); {
		if strings.HasPrefix(pat[i:], "**/") {
			b.WriteString("(?:.*/)?")
			i += 3
			continue
		}
		if pat[i:] == "**" {
			b.WriteString(".*")
			i += 2
			continue
		}
		switch pat[i] {
		case '*':
			b.WriteString("[^/]*")
		case '?':
			b.WriteString("[^/]")
		default:
			if strings.ContainsRune(`.+()|^$[]{}\\`, rune(pat[i])) {
				b.WriteByte('\\')
			}
			b.WriteByte(pat[i])
		}
		i++
	}
	b.WriteString("$")
	return regexp.Compile(b.String())
}
