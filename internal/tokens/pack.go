package tokens

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"
	"unicode"

	"phonon/internal/fuzzy"
	"phonon/internal/index"
	"phonon/internal/search"
	"phonon/internal/store"
	"phonon/internal/symbols"
)

const (
	defaultPackBudget = 2048
	maxPackBudget     = 32768
	defaultFocalPct   = 60
	neighborPct       = 30
	maxFallbackLines  = 40
	maxPeripheralSyms = 8
)

// VectorHit supplies an optional semantic similarity score from vector-store.
type VectorHit struct {
	SymbolID uint64
	FileID   uint32
	Score    float64
}

// PackOpts controls 3-tier context packing.
type PackOpts struct {
	Root      string
	Budget    int
	FocalPct  int
	Prune     bool
	Tokenizer Tokenizer
}

// FocalItem is a Tier 1 symbol with its source body.
type FocalItem struct {
	SymbolID  uint64
	FileID    uint32
	Path      string
	StartLine int
	EndLine   int
	Kind      string
	Name      string
	Tokens    int
	ChunkHash string
	Code      string
}

// NeighborItem is a Tier 2 1-hop caller, callee, or imported declaration signature.
type NeighborItem struct {
	SymbolID  uint64
	FileID    uint32
	Path      string
	StartLine int
	EndLine   int
	Kind      string
	Name      string
	Sig       string
	Tokens    int
	ChunkHash string
}

// PeripheralItem is a Tier 3 file summary listing remaining symbols.
type PeripheralItem struct {
	FileID  uint32
	Path    string
	Symbols []string
	Tokens  int
}

// PackResult is the exact-budgeted 3-tier context selection.
type PackResult struct {
	TokensUsed int
	Budget     int
	Tokenizer  string
	Tier1      int
	Tier2      int
	Tier3      int
	Partial    bool
	Focal      []FocalItem
	Neighbors  []NeighborItem
	Peripheral []PeripheralItem
}

// Packer selects and budgets Tier 1, Tier 2, and Tier 3 symbols for a query.
type Packer struct {
	Tokenizer Tokenizer
}

// Pack ranks symbols from view (and optional vectors) and packs them within opts.Budget.
func (p *Packer) Pack(ctx context.Context, view *store.Snapshot, vectors []VectorHit, queryStr string, opts PackOpts) PackResult {
	tok := opts.Tokenizer
	if tok == nil && p != nil {
		tok = p.Tokenizer
	}
	if tok == nil {
		tok = Default()
	}

	budget := opts.Budget
	if budget <= 0 {
		budget = defaultPackBudget
	}
	if budget > maxPackBudget {
		budget = maxPackBudget
	}
	focalPct := opts.FocalPct
	if focalPct <= 0 || focalPct > 100 {
		focalPct = defaultFocalPct
	}

	partial := len(vectors) == 0
	if view == nil || strings.TrimSpace(queryStr) == "" {
		return PackResult{
			Budget:    budget,
			Tokenizer: tok.Encoding(),
			Partial:   partial,
		}
	}

	pathOf := make(map[uint32]string, len(view.Files))
	fileIDs := make([]uint32, 0, len(view.Files))
	for _, f := range view.Files {
		pathOf[f.ID] = f.Path
		fileIDs = append(fileIDs, f.ID)
	}

	terms := queryTerms(queryStr)
	lexQuery := longestSearchTerm(queryStr, terms)
	lexFileHits := map[uint32]int{}
	lexSymHits := map[uint64]int{}
	if opts.Root != "" && view.Phase != "" && view.Phase != "walking" && lexQuery != "" {
		res, err := search.Search(ctx, opts.Root, view, search.Opts{
			Query:      lexQuery,
			MaxFiles:   50,
			MaxPerFile: 10,
			Symbols:    view.Symbols,
		})
		if err == nil {
			byPath := make(map[string]uint32, len(view.Files))
			for _, f := range view.Files {
				byPath[f.Path] = f.ID
			}
			for _, hit := range res.Hits {
				if fid, ok := byPath[hit.Path]; ok {
					lexFileHits[fid]++
				}
				if hit.SymbolID != 0 {
					lexSymHits[hit.SymbolID]++
				}
			}
		}
	}

	vecSym := make(map[uint64]float64, len(vectors))
	vecFile := make(map[uint32]float64, len(vectors))
	for _, vh := range vectors {
		if vh.SymbolID != 0 && vh.Score > vecSym[vh.SymbolID] {
			vecSym[vh.SymbolID] = vh.Score
		}
		fid := vh.FileID
		if fid == 0 && vh.SymbolID != 0 {
			fid = uint32(vh.SymbolID >> 32)
		}
		if fid != 0 && vh.Score > vecFile[fid] {
			vecFile[fid] = vh.Score
		}
	}

	seeds := make(map[uint32]float64, len(view.Files))
	for fid := range lexFileHits {
		seeds[fid] = 10
	}
	for fid := range vecFile {
		seeds[fid] = 10
	}
	for _, sym := range view.Symbols {
		if sym.Kind == "file" {
			continue
		}
		if matchesAnyTerm(sym.Name, terms) {
			seeds[sym.FileID] = 10
		}
	}
	fileRank := symbols.RankFiles(view, seeds)

	byID := make(map[uint64]store.Symbol, len(view.Symbols))
	byFile := make(map[uint32][]store.Symbol, len(view.Files))
	for _, sym := range view.Symbols {
		byID[sym.ID] = sym
		if sym.Kind != "file" {
			byFile[sym.FileID] = append(byFile[sym.FileID], sym)
		}
	}
	for fid := range byFile {
		list := byFile[fid]
		sort.Slice(list, func(i, j int) bool {
			if list[i].StartLine != list[j].StartLine {
				return list[i].StartLine < list[j].StartLine
			}
			return list[i].ID < list[j].ID
		})
	}

	type scoredSym struct {
		sym   store.Symbol
		path  string
		score float64
	}
	var candidates []scoredSym
	trimmedQuery := strings.TrimSpace(queryStr)
	lowerQuery := strings.ToLower(trimmedQuery)
	for _, sym := range view.Symbols {
		if sym.Kind == "file" {
			continue
		}
		score := fileRank[sym.FileID] * 100
		lowerName := strings.ToLower(sym.Name)
		if sym.Name == trimmedQuery {
			score += 1000
		} else if lowerName == lowerQuery {
			score += 700
		}
		for _, term := range terms {
			if lowerName == term {
				score += 400
			} else if strings.Contains(lowerName, term) {
				score += 200
			}
		}
		if fs, ok := fuzzy.Match(sym.Name, trimmedQuery); ok {
			score += float64(fs)
		}
		if c := lexSymHits[sym.ID]; c > 0 {
			score += 400 + float64(c*20)
		} else if lexFileHits[sym.FileID] > 0 {
			score += 150
		}
		if vs := vecSym[sym.ID]; vs > 0 {
			score += vs * 500
		} else if vs := vecFile[sym.FileID]; vs > 0 {
			score += vs * 200
		}
		candidates = append(candidates, scoredSym{
			sym:   sym,
			path:  pathOf[sym.FileID],
			score: score,
		})
	}

	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].score != candidates[j].score {
			return candidates[i].score > candidates[j].score
		}
		if candidates[i].path != candidates[j].path {
			return candidates[i].path < candidates[j].path
		}
		if candidates[i].sym.StartLine != candidates[j].sym.StartLine {
			return candidates[i].sym.StartLine < candidates[j].sym.StartLine
		}
		return candidates[i].sym.ID < candidates[j].sym.ID
	})

	fileLinesCache := map[string][]string{}
	readLines := func(rel string) []string {
		if lines, ok := fileLinesCache[rel]; ok {
			return lines
		}
		if opts.Root == "" || rel == "" {
			fileLinesCache[rel] = nil
			return nil
		}
		body, err := index.Contents(opts.Root, rel)
		if err != nil {
			fileLinesCache[rel] = nil
			return nil
		}
		lines := strings.Split(strings.ReplaceAll(string(body), "\r\n", "\n"), "\n")
		fileLinesCache[rel] = lines
		return lines
	}

	t1Cap := budget * focalPct / 100
	if t1Cap < 1 {
		t1Cap = 1
	}

	used := 0
	var focal []FocalItem
	inTier1 := make(map[uint64]bool)
	tier1Files := make(map[uint32]bool)

	for _, cand := range candidates {
		code, endLine := extractSymbolCode(cand.sym, cand.path, byFile[cand.sym.FileID], readLines(cand.path), opts.Prune)
		cost := tok.Count(code)
		if cost < 1 {
			cost = 1
		}
		if len(focal) == 0 {
			if cost > budget {
				code = truncateToTokens(tok, code, budget)
				cost = tok.Count(code)
				if cost < 1 {
					cost = 1
				}
			}
			focal = append(focal, FocalItem{
				SymbolID:  cand.sym.ID,
				FileID:    cand.sym.FileID,
				Path:      cand.path,
				StartLine: cand.sym.StartLine,
				EndLine:   endLine,
				Kind:      cand.sym.Kind,
				Name:      cand.sym.Name,
				Tokens:    cost,
				ChunkHash: chunkDigest(cand.path, cand.sym.Kind, cand.sym.Name, code),
				Code:      code,
			})
			used += cost
			inTier1[cand.sym.ID] = true
			tier1Files[cand.sym.FileID] = true
			continue
		}
		if used+cost > t1Cap || used+cost > budget {
			continue
		}
		focal = append(focal, FocalItem{
			SymbolID:  cand.sym.ID,
			FileID:    cand.sym.FileID,
			Path:      cand.path,
			StartLine: cand.sym.StartLine,
			EndLine:   endLine,
			Kind:      cand.sym.Kind,
			Name:      cand.sym.Name,
			Tokens:    cost,
			ChunkHash: chunkDigest(cand.path, cand.sym.Kind, cand.sym.Name, code),
			Code:      code,
		})
		used += cost
		inTier1[cand.sym.ID] = true
		tier1Files[cand.sym.FileID] = true
	}

	// Tier 2: 1-hop callers, callees, and declarations in imported/importing files.
	neighborIDs := map[uint64]bool{}
	neighborFiles := map[uint32]bool{}
	for _, edge := range view.Edges {
		if edge.To == 0 {
			continue
		}
		switch edge.Kind {
		case "calls":
			if inTier1[edge.From] && !inTier1[edge.To] {
				neighborIDs[edge.To] = true
			}
			if inTier1[edge.To] && !inTier1[edge.From] {
				neighborIDs[edge.From] = true
			}
		case "imports":
			fromFile := uint32(edge.From >> 32)
			toFile := uint32(edge.To >> 32)
			if tier1Files[fromFile] && toFile != 0 && !tier1Files[toFile] {
				neighborFiles[toFile] = true
			}
			if tier1Files[toFile] && fromFile != 0 && !tier1Files[fromFile] {
				neighborFiles[fromFile] = true
			}
		}
	}
	for fid := range neighborFiles {
		for _, sym := range byFile[fid] {
			if !inTier1[sym.ID] {
				neighborIDs[sym.ID] = true
			}
		}
	}

	var neighborSyms []store.Symbol
	for id := range neighborIDs {
		if sym, ok := byID[id]; ok && sym.Kind != "file" && sym.Sig != "" && !inTier1[sym.ID] {
			neighborSyms = append(neighborSyms, sym)
		}
	}
	sort.Slice(neighborSyms, func(i, j int) bool {
		ri, rj := fileRank[neighborSyms[i].FileID], fileRank[neighborSyms[j].FileID]
		if ri != rj {
			return ri > rj
		}
		pi, pj := pathOf[neighborSyms[i].FileID], pathOf[neighborSyms[j].FileID]
		if pi != pj {
			return pi < pj
		}
		if neighborSyms[i].StartLine != neighborSyms[j].StartLine {
			return neighborSyms[i].StartLine < neighborSyms[j].StartLine
		}
		return neighborSyms[i].ID < neighborSyms[j].ID
	})

	t2Cap := budget * neighborPct / 100
	t2Used := 0
	var neighbors []NeighborItem
	inTier2 := make(map[uint64]bool)
	for _, sym := range neighborSyms {
		cost := tok.Count(sym.Sig)
		if cost < 1 {
			cost = 1
		}
		if t2Used+cost > t2Cap || used+cost > budget {
			continue
		}
		rel := pathOf[sym.FileID]
		endLine := sym.EndLine
		if endLine < sym.StartLine {
			endLine = sym.StartLine
		}
		neighbors = append(neighbors, NeighborItem{
			SymbolID:  sym.ID,
			FileID:    sym.FileID,
			Path:      rel,
			StartLine: sym.StartLine,
			EndLine:   endLine,
			Kind:      sym.Kind,
			Name:      sym.Name,
			Sig:       sym.Sig,
			Tokens:    cost,
			ChunkHash: chunkDigest(rel, sym.Kind, sym.Name, sym.Sig),
		})
		t2Used += cost
		used += cost
		inTier2[sym.ID] = true
	}

	// Tier 3: remaining high-PageRank files and symbol summaries.
	sort.Slice(fileIDs, func(i, j int) bool {
		if fileRank[fileIDs[i]] != fileRank[fileIDs[j]] {
			return fileRank[fileIDs[i]] > fileRank[fileIDs[j]]
		}
		return pathOf[fileIDs[i]] < pathOf[fileIDs[j]]
	})
	var peripheral []PeripheralItem
	for _, fid := range fileIDs {
		var names []string
		for _, sym := range byFile[fid] {
			if inTier1[sym.ID] || inTier2[sym.ID] {
				continue
			}
			names = append(names, sym.Name)
			if len(names) >= maxPeripheralSyms {
				break
			}
		}
		if len(names) == 0 {
			continue
		}
		rel := pathOf[fid]
		summary := rel + ":" + strings.Join(names, ";")
		cost := tok.Count(summary)
		if cost < 1 {
			cost = 1
		}
		if used+cost > budget {
			continue
		}
		peripheral = append(peripheral, PeripheralItem{
			FileID:  fid,
			Path:    rel,
			Symbols: names,
			Tokens:  cost,
		})
		used += cost
	}

	// Final budget guard: drop Tier 3, then Tier 2, then extra Tier 1, then truncate Tier 1[0].
	sumUsed := func() int {
		total := 0
		for _, item := range focal {
			total += item.Tokens
		}
		for _, item := range neighbors {
			total += item.Tokens
		}
		for _, item := range peripheral {
			total += item.Tokens
		}
		return total
	}
	used = sumUsed()
	for used > budget && len(peripheral) > 0 {
		last := peripheral[len(peripheral)-1]
		peripheral = peripheral[:len(peripheral)-1]
		used -= last.Tokens
	}
	for used > budget && len(neighbors) > 0 {
		last := neighbors[len(neighbors)-1]
		neighbors = neighbors[:len(neighbors)-1]
		used -= last.Tokens
	}
	for used > budget && len(focal) > 1 {
		last := focal[len(focal)-1]
		focal = focal[:len(focal)-1]
		used -= last.Tokens
	}
	if used > budget && len(focal) == 1 {
		code := truncateToTokens(tok, focal[0].Code, budget)
		cost := tok.Count(code)
		if cost < 1 && code != "" {
			cost = 1
		}
		focal[0].Code = code
		focal[0].Tokens = cost
		focal[0].ChunkHash = chunkDigest(focal[0].Path, focal[0].Kind, focal[0].Name, code)
		used = cost
	}

	return PackResult{
		TokensUsed: used,
		Budget:     budget,
		Tokenizer:  tok.Encoding(),
		Tier1:      len(focal),
		Tier2:      len(neighbors),
		Tier3:      len(peripheral),
		Partial:    partial,
		Focal:      focal,
		Neighbors:  neighbors,
		Peripheral: peripheral,
	}
}

func extractSymbolCode(sym store.Symbol, relPath string, fileSyms []store.Symbol, lines []string, prune bool) (string, int) {
	start := sym.StartLine
	if start < 1 {
		start = 1
	}
	end := sym.EndLine
	if !sym.SpanKnown || end < start {
		end = start + maxFallbackLines - 1
		for _, other := range fileSyms {
			if other.StartLine > start && other.StartLine-1 < end {
				end = other.StartLine - 1
			}
		}
	}
	if len(lines) == 0 || start > len(lines) {
		code := sym.Sig
		if prune {
			code = pruneCode(code)
		}
		if code == "" {
			code = sym.Name
		}
		if end < start {
			end = start
		}
		return code, end
	}
	if end > len(lines) {
		end = len(lines)
	}
	if end < start {
		end = start
	}
	code := strings.Join(lines[start-1:end], "\n")
	if prune {
		code = pruneCode(code)
	}
	if strings.TrimSpace(code) == "" {
		code = sym.Sig
	}
	if code == "" {
		code = sym.Name
	}
	return code, end
}

func pruneCode(code string) string {
	rawLines := strings.Split(strings.ReplaceAll(code, "\r\n", "\n"), "\n")
	kept := make([]string, 0, len(rawLines))
	prevBlank := true
	for _, line := range rawLines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			if prevBlank {
				continue
			}
			kept = append(kept, "")
			prevBlank = true
			continue
		}
		if isCommentOnly(trimmed) {
			continue
		}
		kept = append(kept, strings.TrimRight(line, " \t"))
		prevBlank = false
	}
	for len(kept) > 0 && kept[len(kept)-1] == "" {
		kept = kept[:len(kept)-1]
	}
	return strings.Join(kept, "\n")
}

func isCommentOnly(trimmed string) bool {
	if strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, "--") {
		return true
	}
	if strings.HasPrefix(trimmed, "#") {
		// Preserve C/C++ preprocessor directives and shebangs.
		if strings.HasPrefix(trimmed, "#!") ||
			strings.HasPrefix(trimmed, "#include") ||
			strings.HasPrefix(trimmed, "#define") ||
			strings.HasPrefix(trimmed, "#if") ||
			strings.HasPrefix(trimmed, "#elif") ||
			strings.HasPrefix(trimmed, "#else") ||
			strings.HasPrefix(trimmed, "#endif") ||
			strings.HasPrefix(trimmed, "#pragma") {
			return false
		}
		return true
	}
	return strings.HasPrefix(trimmed, "/*") && strings.HasSuffix(trimmed, "*/")
}

func truncateToTokens(tok Tokenizer, text string, maxTokens int) string {
	if maxTokens <= 0 || text == "" {
		return ""
	}
	ids := tok.Encode(text)
	if len(ids) <= maxTokens {
		return text
	}
	ids = ids[:maxTokens]
	s := tok.Decode(ids)
	for len(ids) > 0 && tok.Count(s) > maxTokens {
		ids = ids[:len(ids)-1]
		s = tok.Decode(ids)
	}
	return s
}

func chunkDigest(path, kind, name, body string) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%s\x00%s\x00%s", path, kind, name, body)))
	return hex.EncodeToString(sum[:])
}

func queryTerms(q string) []string {
	parts := strings.FieldsFunc(strings.ToLower(q), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_'
	})
	seen := map[string]bool{}
	var out []string
	for _, p := range parts {
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	return out
}

func longestSearchTerm(raw string, terms []string) string {
	trimmed := strings.TrimSpace(raw)
	if !strings.ContainsAny(trimmed, " \t\n\r") {
		return trimmed
	}
	best := ""
	for _, t := range terms {
		if len(t) >= 3 && len(t) > len(best) {
			best = t
		}
	}
	if best == "" {
		return trimmed
	}
	return best
}

func matchesAnyTerm(name string, terms []string) bool {
	if len(terms) == 0 {
		return false
	}
	lower := strings.ToLower(name)
	for _, t := range terms {
		if lower == t || strings.Contains(lower, t) {
			return true
		}
	}
	return false
}
