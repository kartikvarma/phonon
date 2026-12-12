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

	ranked, fileRank, partial := rankCandidates(ctx, opts.Root, view, vectors, queryStr)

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
		sym  store.Symbol
		path string
	}
	var candidates []scoredSym
	for _, row := range ranked {
		sym, ok := byID[row.SymbolID]
		if !ok {
			continue
		}
		candidates = append(candidates, scoredSym{sym: sym, path: pathOf[sym.FileID]})
	}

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

	neighborSyms := neighborSymbols(view, byID, byFile, pathOf, fileRank, inTier1, tier1Files, true)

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

func rankCandidates(ctx context.Context, root string, view *store.Snapshot, vecHits []VectorHit, queryStr string) ([]RankedSymbol, map[uint32]float64, bool) {
	lex, _ := LexicalHits(ctx, root, view, queryStr, LexOpts{MaxFiles: 50, MaxPerFile: 10})
	vecInputs := make([]RankInput, 0, len(vecHits))
	appliedID := map[uint64]bool{}
	for _, hit := range vecHits {
		id := hit.SymbolID
		if id == 0 {
			id = symbols.ID(hit.FileID, 0)
		}
		if id != 0 {
			appliedID[id] = true
		}
		vecInputs = append(vecInputs, RankInput{SymbolID: hit.SymbolID, FileID: hit.FileID})
	}
	ranked, fileRank := rankWithFiles(view, vecInputs, lex.Hits, queryStr)
	partial := true
	for _, row := range ranked {
		if appliedID[row.SymbolID] {
			partial = false
			break
		}
	}
	return ranked, fileRank, partial
}

func neighborSymbols(view *store.Snapshot, byID map[uint64]store.Symbol, byFile map[uint32][]store.Symbol, pathOf map[uint32]string, fileRank map[uint32]float64, inTier1 map[uint64]bool, tier1Files map[uint32]bool, requireSig bool) []store.Symbol {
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
	var out []store.Symbol
	for id := range neighborIDs {
		sym, ok := byID[id]
		if !ok || sym.Kind == "file" || inTier1[sym.ID] {
			continue
		}
		if requireSig && sym.Sig == "" {
			continue
		}
		out = append(out, sym)
	}
	sort.Slice(out, func(i, j int) bool {
		ri, rj := fileRank[out[i].FileID], fileRank[out[j].FileID]
		if ri != rj {
			return ri > rj
		}
		pi, pj := pathOf[out[i].FileID], pathOf[out[j].FileID]
		if pi != pj {
			return pi < pj
		}
		if out[i].StartLine != out[j].StartLine {
			return out[i].StartLine < out[j].StartLine
		}
		return out[i].ID < out[j].ID
	})
	return out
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
		if sym.Kind != "file" {
			for _, other := range fileSyms {
				if other.StartLine > start && other.StartLine-1 < end {
					end = other.StartLine - 1
				}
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

// LexOpts narrows the lexical half of a hybrid query.
type LexOpts struct {
	Regex         bool
	CaseSensitive bool
	Word          bool
	Glob          string
	MaxFiles      int
	MaxPerFile    int
}

// Lexical is the symbol list behind pack and semantic search.
type Lexical struct {
	Hits      []RankInput
	Partial   bool
	Scanned   bool
	Truncated bool
}

// LexicalHits returns trigram hits for the longest term, then fuzzy name matches.
// A regex query skips the fuzzy pass. Case and word queries keep it, but only
// for names that obey those flags.
func LexicalHits(ctx context.Context, root string, view *store.Snapshot, queryStr string, opt LexOpts) (Lexical, error) {
	var out Lexical
	if view == nil {
		return out, nil
	}
	seen := map[uint64]bool{}
	searchQuery := strings.TrimSpace(queryStr)
	if !opt.Regex {
		searchQuery = longestSearchTerm(queryStr, queryTerms(queryStr))
	}
	if root != "" && view.Phase != "" && view.Phase != "walking" && searchQuery != "" {
		res, err := search.Search(ctx, root, view, search.Opts{
			Query:         searchQuery,
			Regex:         opt.Regex,
			CaseSensitive: opt.CaseSensitive,
			Word:          opt.Word,
			Glob:          opt.Glob,
			MaxFiles:      opt.MaxFiles,
			MaxPerFile:    opt.MaxPerFile,
			Symbols:       view.Symbols,
		})
		if err != nil {
			return Lexical{}, err
		}
		out.Partial = res.Partial
		out.Scanned = res.Scanned
		out.Truncated = res.Truncated
		byPath := make(map[string]uint32, len(view.Files))
		for _, file := range view.Files {
			byPath[file.Path] = file.ID
		}
		for _, hit := range res.Hits {
			if hit.SymbolID == 0 || seen[hit.SymbolID] {
				continue
			}
			seen[hit.SymbolID] = true
			out.Hits = append(out.Hits, RankInput{SymbolID: hit.SymbolID, FileID: byPath[hit.Path]})
		}
	}
	if opt.Regex {
		return out, nil
	}
	glob, err := search.CompileGlob(opt.Glob)
	if err != nil {
		return Lexical{}, err
	}
	type extra struct {
		sym   store.Symbol
		score int
		path  string
	}
	pathOf := make(map[uint32]string, len(view.Files))
	for _, file := range view.Files {
		pathOf[file.ID] = file.Path
	}
	trimmed := strings.TrimSpace(queryStr)
	var rows []extra
	for _, sym := range view.Symbols {
		if sym.Kind == "file" || seen[sym.ID] {
			continue
		}
		path := pathOf[sym.FileID]
		if glob != nil && !glob.MatchString(path) {
			continue
		}
		score, ok := fuzzy.Match(sym.Name, trimmed)
		if !ok || !lexicalNameOK(sym.Name, trimmed, opt) {
			continue
		}
		rows = append(rows, extra{sym, score, path})
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].score != rows[j].score {
			return rows[i].score > rows[j].score
		}
		if rows[i].path != rows[j].path {
			return rows[i].path < rows[j].path
		}
		if rows[i].sym.StartLine != rows[j].sym.StartLine {
			return rows[i].sym.StartLine < rows[j].sym.StartLine
		}
		return rows[i].sym.ID < rows[j].sym.ID
	})
	for _, row := range rows {
		out.Hits = append(out.Hits, RankInput{SymbolID: row.sym.ID, FileID: row.sym.FileID})
	}
	return out, nil
}

func lexicalNameOK(name, query string, opt LexOpts) bool {
	if opt.CaseSensitive && !caseSubseq(name, query) {
		return false
	}
	if opt.Word && !wholeWord(name, query, opt.CaseSensitive) {
		return false
	}
	return true
}

func caseSubseq(name, query string) bool {
	i := 0
	saw := false
	for _, r := range query {
		if unicode.IsSpace(r) {
			continue
		}
		saw = true
		rel := strings.IndexRune(name[i:], r)
		if rel < 0 {
			return false
		}
		i += rel + len(string(r))
	}
	return saw
}

func wholeWord(name, query string, caseSensitive bool) bool {
	if !caseSensitive {
		name = strings.ToLower(name)
		query = strings.ToLower(query)
	}
	ok := false
	for _, term := range strings.Fields(query) {
		ok = true
		if !boundedTerm(name, term) {
			return false
		}
	}
	return ok
}

func boundedTerm(name, term string) bool {
	if term == "" {
		return false
	}
	for i := 0; i+len(term) <= len(name); {
		rel := strings.Index(name[i:], term)
		if rel < 0 {
			return false
		}
		start := i + rel
		end := start + len(term)
		if (start == 0 || !nameByte(name[start-1])) && (end == len(name) || !nameByte(name[end])) {
			return true
		}
		i = start + 1
	}
	return false
}

func nameByte(b byte) bool {
	return b == '_' || (b >= '0' && b <= '9') || (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z')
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
