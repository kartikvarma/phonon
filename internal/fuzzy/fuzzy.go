// Package fuzzy ranks paths by subsequence. It is not edit distance.
package fuzzy

import (
	"container/heap"
	"runtime"
	"sort"
	"strings"
	"sync"

	"context-engine/internal/store"
)

const (
	defaultLimit = 50
	maxLimit     = 200
	parallelAt   = 4096
)

// Hit is one ranked path. Positions are byte offsets into Path.
type Hit struct {
	Kind       string
	Path       string
	Name       string
	Line       int
	SymbolKind string
	Positions  []int
	Score      int
}

type term struct {
	orig string
	fold string
}

// Match scores query as a subsequence of text, using the same rules as a path
// whose basename is the whole text. ok is false when query is not a subsequence.
func Match(text, query string) (int, bool) {
	if strings.TrimSpace(query) == "" {
		return 0, false
	}
	lower := foldASCII(text)
	file := store.FileRecord{Path: text, Lower: lower, NameStart: 0}
	hit, ok := matchFile(file, splitTerms(query))
	if !ok {
		return 0, false
	}
	return hit.Score, true
}

// PathScore is the subsequence score of query against path.
// A query that is not a subsequence still receives the basename and length terms.
func PathScore(path, query string) int {
	if strings.TrimSpace(query) == "" {
		return 0
	}
	lower := foldASCII(path)
	nameStart := strings.LastIndex(path, "/") + 1
	file := store.FileRecord{Path: path, Lower: lower, NameStart: nameStart}
	term := term{orig: query, fold: foldASCII(query)}
	pos := choose(file, term, lower, alignEarly(term.fold, lower), alignLate(term.fold, lower))
	return score(file, lower, term, pos)
}

// Find ranks files for query. scope "symbol" returns nothing until symbol
// records exist. An empty query returns the first paths in path order.
// limit below 1 uses 50. limit above 200 uses 200.
func Find(files []store.FileRecord, query, scope string, limit int) []Hit {
	if limit < 1 {
		limit = defaultLimit
	}
	if limit > maxLimit {
		limit = maxLimit
	}
	if scope == "symbol" {
		return nil
	}
	terms := splitTerms(query)
	if len(terms) == 0 {
		return firstPaths(files, limit)
	}
	if len(files) >= parallelAt {
		return parallel(files, terms, limit)
	}
	return scan(files, terms, limit)
}

func splitTerms(query string) []term {
	fields := strings.Fields(query)
	out := make([]term, 0, len(fields))
	for _, field := range fields {
		out = append(out, term{orig: field, fold: foldASCII(field)})
	}
	return out
}

func firstPaths(files []store.FileRecord, limit int) []Hit {
	paths := make([]string, len(files))
	for i, file := range files {
		paths[i] = file.Path
	}
	sort.Strings(paths)
	if len(paths) > limit {
		paths = paths[:limit]
	}
	if len(paths) == 0 {
		return nil
	}
	hits := make([]Hit, len(paths))
	for i, path := range paths {
		hits[i] = Hit{Kind: "path", Path: path}
	}
	return hits
}

func parallel(files []store.FileRecord, terms []term, limit int) []Hit {
	workers := runtime.NumCPU()
	if workers < 1 {
		workers = 1
	}
	if workers > len(files) {
		workers = len(files)
	}
	chunks := make([][]Hit, workers)
	var wg sync.WaitGroup
	size := (len(files) + workers - 1) / workers
	for i := 0; i < workers; i++ {
		start := i * size
		if start >= len(files) {
			break
		}
		end := start + size
		if end > len(files) {
			end = len(files)
		}
		wg.Add(1)
		go func(i, start, end int) {
			defer wg.Done()
			chunks[i] = scan(files[start:end], terms, limit)
		}(i, start, end)
	}
	wg.Wait()
	var merged []Hit
	for _, chunk := range chunks {
		merged = append(merged, chunk...)
	}
	sortHits(merged)
	if len(merged) > limit {
		merged = merged[:limit]
	}
	if len(merged) == 0 {
		return nil
	}
	return merged
}

func scan(files []store.FileRecord, terms []term, limit int) []Hit {
	h := &hitHeap{}
	for _, file := range files {
		hit, ok := matchFile(file, terms)
		if !ok {
			continue
		}
		if h.Len() < limit {
			heap.Push(h, hit)
			continue
		}
		if worse((*h)[0], hit) {
			heap.Pop(h)
			heap.Push(h, hit)
		}
	}
	if h.Len() == 0 {
		return nil
	}
	out := make([]Hit, h.Len())
	for i := len(out) - 1; i >= 0; i-- {
		out[i] = heap.Pop(h).(Hit)
	}
	return out
}

func matchFile(file store.FileRecord, terms []term) (Hit, bool) {
	lower := file.Lower
	if len(lower) != len(file.Path) {
		lower = foldASCII(file.Path)
	}
	total := 0
	var positions []int
	for _, term := range terms {
		early := alignEarly(term.fold, lower)
		late := alignLate(term.fold, lower)
		pos := choose(file, term, lower, early, late)
		if pos == nil {
			return Hit{}, false
		}
		total += score(file, lower, term, pos)
		positions = append(positions, pos...)
	}
	return Hit{Kind: "path", Path: file.Path, Positions: positions, Score: total}, true
}

func choose(file store.FileRecord, term term, lower string, early, late []int) []int {
	if early == nil {
		return late
	}
	if late == nil {
		return early
	}
	es := score(file, lower, term, early)
	ls := score(file, lower, term, late)
	if ls > es {
		return late
	}
	if es > ls {
		return early
	}
	if after(late, file.NameStart) > after(early, file.NameStart) {
		return late
	}
	if after(early, file.NameStart) > after(late, file.NameStart) {
		return early
	}
	return late
}

func after(pos []int, nameStart int) int {
	n := 0
	for _, p := range pos {
		if p >= nameStart {
			n++
		}
	}
	return n
}

func score(file store.FileRecord, lower string, term term, pos []int) int {
	total := 0
	prev := -1
	for i, p := range pos {
		if prev >= 0 {
			if p == prev+1 {
				total += 12
			} else {
				gap := p - prev
				if gap > 12 {
					gap = 12
				}
				total -= gap
			}
		}
		if p >= file.NameStart {
			total += 14
		}
		if p == 0 || (p > 0 && boundary(file.Path[p-1])) {
			total += 16
		}
		if camel(file.Path, p) {
			total += 14
		}
		if i < len(term.orig) && file.Path[p] == term.orig[i] {
			total += 4
		}
		prev = p
	}
	base := lower[file.NameStart:]
	if strings.Contains(base, term.fold) {
		total += 40
		if strings.HasPrefix(base, term.fold) {
			total += 20
		}
	}
	total -= len(file.Path) / 8
	total -= 2 * strings.Count(file.Path, "/")
	return total
}

func alignEarly(term, target string) []int {
	tb := []byte(term)
	fb := []byte(target)
	if len(tb) == 0 || len(fb) == 0 {
		return nil
	}
	end := -1
	last := tb[len(tb)-1]
	for i := 0; i < len(fb); i++ {
		if fb[i] == last && subsequence(tb[:len(tb)-1], fb[:i]) {
			end = i
			break
		}
	}
	if end < 0 {
		return nil
	}
	pos := make([]int, len(tb))
	pos[len(tb)-1] = end
	prev := end
	for k := len(tb) - 2; k >= 0; k-- {
		found := -1
		for i := prev - 1; i >= 0; i-- {
			if fb[i] == tb[k] {
				found = i
				break
			}
		}
		if found < 0 {
			return nil
		}
		pos[k] = found
		prev = found
	}
	return pos
}

func alignLate(term, target string) []int {
	tb := []byte(term)
	fb := []byte(target)
	if len(tb) == 0 || len(fb) == 0 {
		return nil
	}
	start := -1
	for i := len(fb) - 1; i >= 0; i-- {
		if fb[i] == tb[0] && subsequence(tb[1:], fb[i+1:]) {
			start = i
			break
		}
	}
	if start < 0 {
		return nil
	}
	pos := make([]int, len(tb))
	pos[0] = start
	prev := start
	for k := 1; k < len(tb); k++ {
		found := -1
		for i := prev + 1; i < len(fb); i++ {
			if fb[i] == tb[k] {
				found = i
				break
			}
		}
		if found < 0 {
			return nil
		}
		pos[k] = found
		prev = found
	}
	return pos
}

func subsequence(term, target []byte) bool {
	i := 0
	for _, c := range target {
		if i < len(term) && c == term[i] {
			i++
		}
	}
	return i == len(term)
}

func boundary(b byte) bool {
	switch b {
	case '/', '_', '-', '.', ' ', '@':
		return true
	default:
		return false
	}
}

func camel(path string, p int) bool {
	if p <= 0 || path[p] < 'A' || path[p] > 'Z' {
		return false
	}
	prev := path[p-1]
	return prev >= 'a' && prev <= 'z'
}

func foldASCII(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + ('a' - 'A')
		}
	}
	return string(b)
}

func worse(a, b Hit) bool {
	if a.Score != b.Score {
		return a.Score < b.Score
	}
	if a.Path != b.Path {
		return a.Path > b.Path
	}
	return a.Line > b.Line
}

func sortHits(hits []Hit) {
	sort.Slice(hits, func(i, j int) bool { return worse(hits[j], hits[i]) })
}

type hitHeap []Hit

func (h hitHeap) Len() int { return len(h) }

func (h hitHeap) Less(i, j int) bool { return worse(h[i], h[j]) }

func (h hitHeap) Swap(i, j int) { h[i], h[j] = h[j], h[i] }

func (h *hitHeap) Push(x any) { *h = append(*h, x.(Hit)) }

func (h *hitHeap) Pop() any {
	old := *h
	n := len(old)
	item := old[n-1]
	*h = old[:n-1]
	return item
}
