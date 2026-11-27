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
	"phonon/internal/query"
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
	Root           string
	Budget         int
	FocalPct       int
	Prune          bool
	Tokenizer      Tokenizer
	FrameForExport bool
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
	FileID    uint32
	Path      string
	Symbols   []string
	Tokens    int
	ChunkHash string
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
	var focalCosts []int
	inTier1 := make(map[uint64]bool)
	tier1Files := make(map[uint32]bool)

	measureFocal := func(path string, startLine, endLine int, kind, name, code string) (bodyTokens, emittedCost int, hash string) {
		bodyTokens = tok.Count(code)
		if bodyTokens < 1 && code != "" {
			bodyTokens = 1
		}
		framed := formatFocalChunk(path, startLine, endLine, code)
		hash = canonicalChunkHash(framed)
		if opts.FrameForExport {
			emittedCost = len(tok.Encode(framed))
		} else {
			emittedCost = tok.Count(formatFocalTOONRow(path, startLine, kind, name, bodyTokens, code))
		}
		if emittedCost < 1 {
			emittedCost = 1
		}
		return bodyTokens, emittedCost, hash
	}

	for _, cand := range candidates {
		code, endLine := extractSymbolCode(cand.sym, cand.path, byFile[cand.sym.FileID], readLines(cand.path), opts.Prune)
		bodyTokens, cost, hash := measureFocal(cand.path, cand.sym.StartLine, endLine, cand.sym.Kind, cand.sym.Name, code)
		if len(focal) == 0 {
			if cost > budget {
				code, bodyTokens, cost, hash = fitFocalToBudget(tok, cand.path, cand.sym.StartLine, endLine, cand.sym.Kind, cand.sym.Name, code, budget, opts.FrameForExport)
			}
			if cost > budget {
				break
			}
			focal = append(focal, FocalItem{
				SymbolID:  cand.sym.ID,
				FileID:    cand.sym.FileID,
				Path:      cand.path,
				StartLine: cand.sym.StartLine,
				EndLine:   endLine,
				Kind:      cand.sym.Kind,
				Name:      cand.sym.Name,
				Tokens:    bodyTokens,
				ChunkHash: hash,
				Code:      code,
			})
			focalCosts = append(focalCosts, cost)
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
			Tokens:    bodyTokens,
			ChunkHash: hash,
			Code:      code,
		})
		focalCosts = append(focalCosts, cost)
		used += cost
		inTier1[cand.sym.ID] = true
		tier1Files[cand.sym.FileID] = true
	}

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
	var neighborCosts []int
	inTier2 := make(map[uint64]bool)
	for _, sym := range neighborSyms {
		rel := pathOf[sym.FileID]
		endLine := sym.EndLine
		if endLine < sym.StartLine {
			endLine = sym.StartLine
		}
		sigTokens := tok.Count(sym.Sig)
		if sigTokens < 1 {
			sigTokens = 1
		}
		framed := formatNeighborChunk(rel, sym.StartLine, sym.Sig)
		var cost int
		if opts.FrameForExport {
			cost = len(tok.Encode(framed))
		} else {
			cost = tok.Count(formatNeighborTOONRow(rel, sym.StartLine, sym.Kind, sym.Sig))
		}
		if cost < 1 {
			cost = 1
		}
		if t2Used+cost > t2Cap || used+cost > budget {
			continue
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
			Tokens:    sigTokens,
			ChunkHash: canonicalChunkHash(framed),
		})
		neighborCosts = append(neighborCosts, cost)
		t2Used += cost
		used += cost
		inTier2[sym.ID] = true
	}

	sort.Slice(fileIDs, func(i, j int) bool {
		if fileRank[fileIDs[i]] != fileRank[fileIDs[j]] {
			return fileRank[fileIDs[i]] > fileRank[fileIDs[j]]
		}
		return pathOf[fileIDs[i]] < pathOf[fileIDs[j]]
	})
	var peripheral []PeripheralItem
	var periphCosts []int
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
		metaTokens := tok.Count(summary)
		if metaTokens < 1 {
			metaTokens = 1
		}
		framed := formatPeripheralChunk(rel, names)
		var cost int
		if opts.FrameForExport {
			cost = len(tok.Encode(framed))
		} else {
			cost = tok.Count(formatPeripheralTOONRow(rel, names))
		}
		if cost < 1 {
			cost = 1
		}
		if used+cost > budget {
			continue
		}
		peripheral = append(peripheral, PeripheralItem{
			FileID:    fid,
			Path:      rel,
			Symbols:   names,
			Tokens:    metaTokens,
			ChunkHash: canonicalChunkHash(framed),
		})
		periphCosts = append(periphCosts, cost)
		used += cost
	}

	sumSlice := func(xs []int) int {
		total := 0
		for _, x := range xs {
			total += x
		}
		return total
	}
	used = sumSlice(focalCosts) + sumSlice(neighborCosts) + sumSlice(periphCosts)
	for used > budget && len(peripheral) > 0 {
		peripheral = peripheral[:len(peripheral)-1]
		used -= periphCosts[len(periphCosts)-1]
		periphCosts = periphCosts[:len(periphCosts)-1]
	}
	for used > budget && len(neighbors) > 0 {
		neighbors = neighbors[:len(neighbors)-1]
		used -= neighborCosts[len(neighborCosts)-1]
		neighborCosts = neighborCosts[:len(neighborCosts)-1]
	}
	for used > budget && len(focal) > 1 {
		focal = focal[:len(focal)-1]
		used -= focalCosts[len(focalCosts)-1]
		focalCosts = focalCosts[:len(focalCosts)-1]
	}
	if used > budget && len(focal) == 1 {
		f0 := &focal[0]
		code, bodyTokens, cost, hash := fitFocalToBudget(tok, f0.Path, f0.StartLine, f0.EndLine, f0.Kind, f0.Name, f0.Code, budget, opts.FrameForExport)
		if cost > budget {
			focal = nil
			used = 0
		} else {
			f0.Code = code
			f0.Tokens = bodyTokens
			f0.ChunkHash = hash
			used = cost
		}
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

func formatFocalChunk(path string, startLine, endLine int, code string) string {
	return fmt.Sprintf("// %s:%d-%d\n%s\n", path, startLine, endLine, code)
}

func formatNeighborChunk(path string, startLine int, sig string) string {
	return fmt.Sprintf("// %s:%d\n%s\n", path, startLine, sig)
}

func formatPeripheralChunk(path string, symbols []string) string {
	return fmt.Sprintf("// %s: %s\n", path, strings.Join(symbols, "; "))
}

func canonicalChunkHash(framed string) string {
	sum := sha256.Sum256([]byte(framed))
	return hex.EncodeToString(sum[:])
}

func formatFocalTOONRow(path string, line int, kind, name string, bodyTokens int, code string) string {
	return fmt.Sprintf("  %s,%d,%s,%s,%d,%s\n",
		query.EscapeTOON(path), line, query.EscapeTOON(kind), query.EscapeTOON(name), bodyTokens, query.EscapeTOON(code))
}

func formatNeighborTOONRow(path string, line int, kind, sig string) string {
	return fmt.Sprintf("  %s,%d,%s,%s\n",
		query.EscapeTOON(path), line, query.EscapeTOON(kind), query.EscapeTOON(sig))
}

func formatPeripheralTOONRow(path string, symbols []string) string {
	return fmt.Sprintf("  %s,%s\n",
		query.EscapeTOON(path), query.EscapeTOON(strings.Join(symbols, ";")))
}

func fitFocalToBudget(tok Tokenizer, path string, startLine, endLine int, kind, name, code string, budget int, frameForExport bool) (string, int, int, string) {
	measure := func(c string) (int, int, string) {
		bt := tok.Count(c)
		if bt < 1 && c != "" {
			bt = 1
		}
		framed := formatFocalChunk(path, startLine, endLine, c)
		var cost int
		if frameForExport {
			cost = len(tok.Encode(framed))
		} else {
			cost = tok.Count(formatFocalTOONRow(path, startLine, kind, name, bt, c))
		}
		if cost < 1 && c != "" {
			cost = 1
		}
		return bt, cost, canonicalChunkHash(framed)
	}

	bt, cost, hash := measure(code)
	if cost <= budget {
		return code, bt, cost, hash
	}
	_, overhead, _ := measure("")
	targetBody := budget - overhead
	if targetBody < 0 {
		targetBody = 0
	}
	trimmed := truncateToTokens(tok, code, targetBody)
	bt, cost, hash = measure(trimmed)
	for cost > budget && targetBody > 0 {
		targetBody--
		trimmed = truncateToTokens(tok, trimmed, targetBody)
		bt, cost, hash = measure(trimmed)
	}
	return trimmed, bt, cost, hash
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
