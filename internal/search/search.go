// Package search confirms trigram candidates and builds snippets.
package search

import (
	"bytes"
	"context"
	"regexp"
	"regexp/syntax"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"unicode/utf8"

	"phonon/internal/fuzzy"
	"phonon/internal/index"
	"phonon/internal/store"
	"phonon/internal/symbols"
)

const (
	defaultFiles = 200
	maxFiles     = 500
	defaultHits  = 50
	maxHits      = 100
	readCap      = 2000
	maxLine      = 1 << 20
	leadRunes    = 32
	keepRunes    = 16
	maxRunes     = 240
)

// Opts is one content search.
type Opts struct {
	Query         string
	Regex         bool
	CaseSensitive bool
	Word          bool
	Glob          string
	MaxFiles      int
	MaxPerFile    int
	Symbols       []store.Symbol
}

// Hit is one confirmed line.
type Hit struct {
	Path     string
	Line     int
	Pre      string
	Mid      string
	Post     string
	Def      bool
	SymbolID uint64
	Start    int
	Cut      bool
	Runes    int
}

// Result is a ranked search page.
type Result struct {
	Hits      []Hit
	Partial   bool
	Scanned   bool
	Truncated bool
}

// InvalidQuery is a bad regexp or glob. The daemon maps it to invalid_query.
type InvalidQuery struct{ Reason string }

func (e *InvalidQuery) Error() string { return e.Reason }

func foldByte(c byte) byte {
	if c >= 'A' && c <= 'Z' {
		return c + ('a' - 'A')
	}
	return c
}

// Trigrams returns the sorted unique overlapping 3-byte windows of an ASCII-folded copy.
func Trigrams(raw []byte) []uint32 {
	if len(raw) < 3 {
		return nil
	}
	out := make([]uint32, len(raw)-2)
	a := foldByte(raw[0])
	b := foldByte(raw[1])
	for i := 0; i+2 < len(raw); i++ {
		c := foldByte(raw[i+2])
		out[i] = pack(a, b, c)
		a, b = b, c
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func pack(a, b, c byte) uint32 {
	return uint32(a)<<16 | uint32(b)<<8 | uint32(c)
}

func foldBytes(b []byte) {
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + ('a' - 'A')
		}
	}
}

func foldASCIIInto(dst, src []byte) []byte {
	if cap(dst) < len(src) {
		dst = make([]byte, len(src))
	} else {
		dst = dst[:len(src)]
	}
	for i, c := range src {
		dst[i] = foldByte(c)
	}
	return dst
}

func foldASCII(s string) string {
	b := []byte(s)
	foldBytes(b)
	return string(b)
}

// Search confirms opts.Query against view. root is the worktree the paths are relative to.
func Search(ctx context.Context, root string, view *store.Snapshot, opts Opts) (Result, error) {
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	if view == nil || view.Phase == "walking" || view.Phase == "" {
		return Result{}, &InvalidQuery{Reason: "file list is not published"}
	}
	res := Result{Partial: view.Phase == "indexing"}
	if strings.TrimSpace(opts.Query) == "" {
		return res, nil
	}
	if opts.MaxFiles <= 0 {
		opts.MaxFiles = defaultFiles
	}
	if opts.MaxFiles > maxFiles {
		opts.MaxFiles = maxFiles
	}
	if opts.MaxPerFile <= 0 {
		opts.MaxPerFile = defaultHits
	}
	if opts.MaxPerFile > maxHits {
		opts.MaxPerFile = maxHits
	}
	glob, err := CompileGlob(opts.Glob)
	if err != nil {
		return Result{}, err
	}
	var needle []byte
	var re *regexp.Regexp
	var grams []uint32
	scanned := false
	if opts.Regex {
		lit, litErr := requiredLiteral(opts.Query)
		if litErr != nil {
			return Result{}, &InvalidQuery{Reason: litErr.Error()}
		}
		pat := opts.Query
		if opts.Word {
			pat = `\b(?:` + pat + `)\b`
		}
		if !opts.CaseSensitive {
			pat = `(?i)` + pat
		}
		compiled, compErr := regexp.Compile(pat)
		if compErr != nil {
			return Result{}, &InvalidQuery{Reason: compErr.Error()}
		}
		re = compiled
		if len(lit) >= 3 {
			grams = Trigrams([]byte(foldASCII(lit)))
		} else {
			scanned = true
		}
	} else {
		folded := foldASCII(opts.Query)
		if len(folded) < 3 {
			scanned = true
		} else {
			grams = Trigrams([]byte(folded))
		}
		if opts.CaseSensitive {
			needle = []byte(opts.Query)
		} else {
			needle = []byte(folded)
		}
	}
	files, capped := candidates(view, grams, glob, scanned)
	if capped {
		res.Truncated = true
	}
	res.Scanned = scanned
	hits, err := confirmAll(ctx, root, files, opts, needle, re)
	if err != nil {
		return Result{}, err
	}
	rank(hits, opts)
	res.Hits = cut(hits, opts.MaxFiles, opts.MaxPerFile, &res.Truncated)
	return res, nil
}

func candidates(view *store.Snapshot, grams []uint32, glob *regexp.Regexp, scanned bool) ([]store.FileRecord, bool) {
	byID := make(map[uint32]store.FileRecord, len(view.Files))
	for _, file := range view.Files {
		byID[file.ID] = file
	}
	var files []store.FileRecord
	if scanned {
		files = append(files, view.Files...)
	} else {
		ids := intersect(view, grams)
		files = make([]store.FileRecord, 0, len(ids))
		for _, id := range ids {
			file, ok := byID[id]
			if ok {
				files = append(files, file)
			}
		}
		sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	}
	out := files[:0]
	for _, file := range files {
		if file.Hash == nil {
			continue
		}
		if view.Phase == "indexing" && !file.Trigrammed {
			continue
		}
		if glob != nil && !glob.MatchString(file.Path) {
			continue
		}
		out = append(out, file)
	}
	if len(out) > readCap {
		return out[:readCap], true
	}
	return out, false
}

func intersect(view *store.Snapshot, grams []uint32) []uint32 {
	if len(grams) == 0 {
		return nil
	}
	var cur []uint32
	for i, gram := range grams {
		ids := view.PostingIDs(gram)
		if len(ids) == 0 {
			return nil
		}
		if i == 0 {
			cur = append([]uint32(nil), ids...)
			continue
		}
		cur = intersectSorted(cur, ids)
		if len(cur) == 0 {
			return nil
		}
	}
	return cur
}

func intersectSorted(a, b []uint32) []uint32 {
	out := make([]uint32, 0, len(a))
	j := 0
	for _, id := range a {
		for j < len(b) && b[j] < id {
			j++
		}
		if j < len(b) && b[j] == id {
			out = append(out, id)
		}
	}
	return out
}

func confirmAll(ctx context.Context, root string, files []store.FileRecord, opts Opts, needle []byte, re *regexp.Regexp) ([]Hit, error) {
	if len(files) == 0 {
		return nil, nil
	}
	workers := runtime.GOMAXPROCS(0)
	if workers > len(files) {
		workers = len(files)
	}
	if workers < 1 {
		workers = 1
	}
	jobs := make(chan store.FileRecord)
	var wg sync.WaitGroup
	var mu sync.Mutex
	var hits []Hit
	var first error
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var rawBuf, foldBuf []byte
			for file := range jobs {
				if ctx.Err() != nil {
					continue
				}
				var got []Hit
				var err error
				got, rawBuf, foldBuf, err = confirmFile(root, file, opts, needle, re, rawBuf, foldBuf)
				if cap(rawBuf) > maxLine {
					rawBuf = nil
				}
				if cap(foldBuf) > maxLine {
					foldBuf = nil
				}
				mu.Lock()
				if err != nil && first == nil {
					first = err
				}
				hits = append(hits, got...)
				mu.Unlock()
			}
		}()
	}
	sendErr := error(nil)
	for _, file := range files {
		if ctx.Err() != nil {
			sendErr = ctx.Err()
			break
		}
		jobs <- file
	}
	close(jobs)
	wg.Wait()
	if sendErr != nil {
		return nil, sendErr
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return hits, first
}

func confirmFile(root string, file store.FileRecord, opts Opts, needle []byte, re *regexp.Regexp, rawBuf, foldBuf []byte) ([]Hit, []byte, []byte, error) {
	body, err := index.ReadInto(root, file.Path, rawBuf)
	if err != nil {
		return nil, rawBuf, foldBuf, nil
	}
	rawBuf = body
	if len(body) == 0 {
		return nil, rawBuf, foldBuf, nil
	}
	var hay []byte
	if re == nil {
		if opts.CaseSensitive {
			hay = body
		} else {
			foldBuf = foldASCIIInto(foldBuf, body)
			hay = foldBuf
		}
		if len(needle) > 0 && bytes.Index(hay, needle) < 0 {
			return nil, rawBuf, foldBuf, nil
		}
	}
	return confirmBytes(file, body, hay, opts, needle, re), rawBuf, foldBuf, nil
}

func confirmBytes(file store.FileRecord, body, hay []byte, opts Opts, needle []byte, re *regexp.Regexp) []Hit {
	if len(body) == 0 {
		return nil
	}
	if re == nil && len(needle) > 0 && bytes.Index(hay, needle) < 0 {
		return nil
	}
	scan := body
	if scan[len(scan)-1] == '\n' {
		scan = scan[:len(scan)-1]
	}
	var hits []Hit
	off := 0
	for n := 0; ; n++ {
		idx := bytes.IndexByte(scan, '\n')
		var lineBytes []byte
		last := idx < 0
		if last {
			lineBytes = scan
		} else {
			lineBytes = scan[:idx]
			scan = scan[idx+1:]
		}
		if len(lineBytes) <= maxLine {
			var hayLine []byte
			if hay != nil {
				hayLine = hay[off : off+len(lineBytes)]
			}
			var spans [][2]int
			if re != nil {
				if re.Match(lineBytes) {
					spans = matchLineBytes(lineBytes, hayLine, opts, needle, re)
				}
			} else if len(needle) == 0 || bytes.Index(hayLine, needle) >= 0 {
				spans = matchLineBytes(lineBytes, hayLine, opts, needle, re)
			}
			if len(spans) > 0 {
				line := string(lineBytes)
				for _, span := range spans {
					if len(hits) >= opts.MaxPerFile {
						return hits
					}
					pre, mid, post, cut := snippet(line, span[0], span[1])
					hit := Hit{
						Path: file.Path, Line: n + 1, Pre: pre, Mid: mid, Post: post,
						Start: span[0], Cut: cut, Runes: utf8.RuneCountInString(line),
					}
					if !opts.Regex && symbols.DeclLine(file.Path, line, opts.Query) {
						hit.Def = true
					}
					if file.Symbolled {
						hit.SymbolID = symbols.Enclosing(opts.Symbols, file.ID, n+1)
					}
					hits = append(hits, hit)
				}
			}
		}
		if last {
			break
		}
		off += len(lineBytes) + 1
	}
	return hits
}

func matchLineBytes(line, hay []byte, opts Opts, needle []byte, re *regexp.Regexp) [][2]int {
	if re != nil {
		idx := re.FindAllIndex(line, -1)
		out := make([][2]int, 0, len(idx))
		for _, span := range idx {
			out = append(out, [2]int{span[0], span[1]})
		}
		return out
	}
	var out [][2]int
	off := 0
	for {
		rel := bytes.Index(hay[off:], needle)
		if rel < 0 {
			break
		}
		start := off + rel
		end := start + len(needle)
		if !opts.Word || wordBoundedBytes(line, start, end) {
			out = append(out, [2]int{start, end})
			off = end
		} else {
			off = start + 1
		}
		if off > len(hay) {
			break
		}
	}
	return out
}

func wordBoundedBytes(line []byte, start, end int) bool {
	if start > 0 && wordByte(line[start-1]) {
		return false
	}
	if end < len(line) && wordByte(line[end]) {
		return false
	}
	return true
}

func wordByte(b byte) bool {
	return b == '_' || (b >= '0' && b <= '9') || (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z')
}

func basenameHas(path, query string, caseSensitive bool) bool {
	base := path
	if i := strings.LastIndex(path, "/"); i >= 0 {
		base = path[i+1:]
	}
	if !caseSensitive {
		base = foldASCII(base)
		query = foldASCII(query)
	}
	return query != "" && strings.Contains(base, query)
}

func rank(hits []Hit, opts Opts) {
	type key struct {
		hit   Hit
		base  bool
		score int
	}
	keys := make([]key, len(hits))
	for i, hit := range hits {
		k := key{hit: hit}
		if !opts.Regex {
			k.base = basenameHas(hit.Path, opts.Query, opts.CaseSensitive)
			k.score = fuzzy.PathScore(hit.Path, opts.Query)
		}
		keys[i] = k
	}
	sort.SliceStable(keys, func(i, j int) bool {
		if keys[i].hit.Def != keys[j].hit.Def {
			return keys[i].hit.Def
		}
		if !opts.Regex && keys[i].base != keys[j].base {
			return keys[i].base
		}
		if !opts.Regex && keys[i].score != keys[j].score {
			return keys[i].score > keys[j].score
		}
		if keys[i].hit.Path != keys[j].hit.Path {
			return keys[i].hit.Path < keys[j].hit.Path
		}
		if keys[i].hit.Line != keys[j].hit.Line {
			return keys[i].hit.Line < keys[j].hit.Line
		}
		return keys[i].hit.Start < keys[j].hit.Start
	})
	for i := range hits {
		hits[i] = keys[i].hit
	}
}

func cut(hits []Hit, maxFiles, perFile int, truncated *bool) []Hit {
	seen := map[string]int{}
	files := 0
	out := make([]Hit, 0, len(hits))
	for _, hit := range hits {
		n := seen[hit.Path]
		if n == 0 {
			if files == maxFiles {
				*truncated = true
				continue
			}
			files++
		}
		if n >= perFile {
			continue
		}
		seen[hit.Path] = n + 1
		out = append(out, hit)
	}
	return out
}

func snippet(line string, start, end int) (pre, mid, post string, cut bool) {
	if start < 0 {
		start = 0
	}
	if end > len(line) {
		end = len(line)
	}
	if start > len(line) {
		start = len(line)
	}
	start = runeStart(line, start)
	end = runeEnd(line, end)
	pre = strings.TrimLeft(line[:start], " \t")
	mid = line[start:end]
	post = line[end:]
	preRunes := []rune(pre)
	if len(preRunes) > leadRunes {
		pre = "…" + string(preRunes[len(preRunes)-keepRunes:])
		cut = true
	}
	budget := maxRunes - utf8.RuneCountInString(pre)
	midRunes := []rune(mid)
	if len(midRunes) > budget {
		if budget <= 1 {
			mid = "…"
		} else {
			mid = string(midRunes[:budget-1]) + "…"
		}
		return pre, mid, "", true
	}
	mid = string(midRunes)
	budget -= len(midRunes)
	postRunes := []rune(post)
	if budget <= 0 {
		post = ""
		if len(postRunes) > 0 {
			cut = true
		}
	} else if len(postRunes) > budget {
		post = strings.TrimRight(string(postRunes[:budget]), " \t")
		cut = true
	} else {
		post = strings.TrimRight(string(postRunes), " \t")
	}
	return pre, mid, post, cut
}

func runeStart(s string, i int) int {
	for i > 0 && !utf8.RuneStart(s[i]) {
		i--
	}
	return i
}

func runeEnd(s string, i int) int {
	for i < len(s) && !utf8.RuneStart(s[i]) {
		i++
	}
	return i
}

func requiredLiteral(pattern string) (string, error) {
	re, err := syntax.Parse(pattern, syntax.Perl)
	if err != nil {
		return "", err
	}
	best := ""
	for _, run := range requiredRuns(re.Simplify()) {
		if len(run) > len(best) {
			best = run
		}
	}
	return best, nil
}

func requiredRuns(re *syntax.Regexp) []string {
	switch re.Op {
	case syntax.OpLiteral:
		return []string{string(re.Rune)}
	case syntax.OpCapture, syntax.OpPlus:
		if len(re.Sub) == 0 {
			return nil
		}
		return requiredRuns(re.Sub[0])
	case syntax.OpRepeat:
		if re.Min == 0 || len(re.Sub) == 0 {
			return nil
		}
		return requiredRuns(re.Sub[0])
	case syntax.OpStar, syntax.OpQuest:
		return nil
	case syntax.OpConcat:
		var runs []string
		var b strings.Builder
		flush := func() {
			if b.Len() == 0 {
				return
			}
			runs = append(runs, b.String())
			b.Reset()
		}
		for _, sub := range re.Sub {
			if sub.Op == syntax.OpLiteral {
				b.WriteString(string(sub.Rune))
				continue
			}
			flush()
			if !optionalNode(sub) {
				runs = append(runs, requiredRuns(sub)...)
			}
		}
		flush()
		return runs
	case syntax.OpAlternate:
		if len(re.Sub) == 0 {
			return nil
		}
		sets := make([][]string, len(re.Sub))
		for i, sub := range re.Sub {
			sets[i] = requiredRuns(sub)
			if len(sets[i]) == 0 {
				return nil
			}
		}
		shared := sharedLiteral(sets)
		if shared == "" {
			return nil
		}
		return []string{shared}
	default:
		return nil
	}
}

func optionalNode(re *syntax.Regexp) bool {
	switch re.Op {
	case syntax.OpStar, syntax.OpQuest:
		return true
	case syntax.OpRepeat:
		return re.Min == 0
	default:
		return false
	}
}

func sharedLiteral(sets [][]string) string {
	best := ""
	for _, lit := range sets[0] {
		for start := 0; start < len(lit); start++ {
			for end := start + len(best) + 1; end <= len(lit); end++ {
				sub := lit[start:end]
				if len(sub) > len(best) && containsAll(sets[1:], sub) {
					best = sub
				}
			}
		}
	}
	return best
}

func containsAll(sets [][]string, sub string) bool {
	for _, set := range sets {
		found := false
		for _, lit := range set {
			if strings.Contains(lit, sub) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// CompileGlob returns the path matcher search uses. An empty pattern matches everything.
func CompileGlob(pat string) (*regexp.Regexp, error) {
	if pat == "" {
		return nil, nil
	}
	if strings.HasPrefix(pat, "/") || strings.Contains(pat, `\`) {
		return nil, &InvalidQuery{Reason: "glob leaves the root"}
	}
	for _, part := range strings.Split(pat, "/") {
		if part == ".." {
			return nil, &InvalidQuery{Reason: "glob leaves the root"}
		}
	}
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
			if strings.ContainsRune(`.+()|^$[]{}`, rune(pat[i])) {
				b.WriteByte('\\')
			}
			b.WriteByte(pat[i])
		}
		i++
	}
	b.WriteString("$")
	re, err := regexp.Compile(b.String())
	if err != nil {
		return nil, &InvalidQuery{Reason: err.Error()}
	}
	return re, nil
}
