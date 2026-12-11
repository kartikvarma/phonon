package tokens

import (
	"context"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"

	"phonon/internal/store"
	"phonon/internal/symbols"
)

// VecChunk is metadata for one stored embedding chunk.
type VecChunk struct {
	Hash      [32]byte
	FileID    uint32
	SymbolID  uint64
	StartLine uint32
	EndLine   uint32
}

// VectorSource supplies chunk metadata and raw quantized tensors from vectors.bin.
type VectorSource interface {
	Dims() int
	Chunks() []VecChunk
	Gather(hashes [][32]byte, dtype string) (tensor []byte, scales []float32, err error)
}

// ExportOpts controls token ID and latent vector export.
type ExportOpts struct {
	Root      string
	Format    string
	DType     string
	Budget    int
	FocalPct  int
	Prune     bool
	Tokenizer Tokenizer
	Vectors   VectorSource
	Model     string
}

// TokenSpan maps a contiguous slice of emitted token IDs or vector rows back to its source symbol/file.
type TokenSpan struct {
	Tier       int
	SymbolID   uint64
	Path       string
	StartLine  int
	EndLine    int
	StartToken int
	EndToken   int
	ChunkHash  string
}

// TokensResult holds deterministic BPE token IDs or continuous latent vectors and chunk span offsets.
type TokensResult struct {
	Format     string
	Tokenizer  string
	Model      string
	DType      string
	Shape      []uint32
	Budget     int
	TokensUsed int
	Partial    bool
	IDs        []uint32
	Spans      []TokenSpan
	Tensor     []byte
	Scales     []float32
	TensorPath string
}

// TokenExporter turns ranked code chunks into deterministic BPE token sequences or latent tensors.
type TokenExporter struct {
	Tokenizer Tokenizer
}

type exportChunk struct {
	tier      int
	symbolID  uint64
	path      string
	startLine int
	endLine   int
	ids       []uint32
	chunkHash string
}

// Export selects chunks via Packer (for ids) or hybrid RRF + PageRank (for vec),
// enforces budget in rank order across tiers, sorts surviving chunks deterministically
// by (tier, chunkHash), and returns uint32 BPE IDs or [N, D] latent vectors.
func (e *TokenExporter) Export(ctx context.Context, view *store.Snapshot, vecHits []VectorHit, queryStr string, opts ExportOpts) (TokensResult, error) {
	format := opts.Format
	if format == "" {
		format = "ids"
	}
	switch format {
	case "ids":
	case "vec":
		return e.exportVec(ctx, view, vecHits, queryStr, opts)
	default:
		return TokensResult{}, fmt.Errorf("unsupported format: %s", format)
	}

	tok := opts.Tokenizer
	if tok == nil && e != nil {
		tok = e.Tokenizer
	}
	if tok == nil {
		tok = Default()
	}

	budget := normalizeBudget(opts.Budget)

	packer := &Packer{Tokenizer: tok}
	packRes := packer.Pack(ctx, view, vecHits, queryStr, PackOpts{
		Root:           opts.Root,
		Budget:         budget,
		FocalPct:       opts.FocalPct,
		Prune:          opts.Prune,
		Tokenizer:      tok,
		FrameForExport: true,
	})

	var tier1, tier2, tier3 []exportChunk
	total := 0
	for _, item := range packRes.Focal {
		text := formatFocalChunk(item.Path, item.StartLine, item.EndLine, item.Code)
		cids := tok.Encode(text)
		if len(cids) == 0 {
			continue
		}
		tier1 = append(tier1, exportChunk{
			tier:      1,
			symbolID:  item.SymbolID,
			path:      item.Path,
			startLine: item.StartLine,
			endLine:   item.EndLine,
			ids:       cids,
			chunkHash: item.ChunkHash,
		})
		total += len(cids)
	}
	for _, item := range packRes.Neighbors {
		text := formatNeighborChunk(item.Path, item.StartLine, item.Sig)
		cids := tok.Encode(text)
		if len(cids) == 0 {
			continue
		}
		tier2 = append(tier2, exportChunk{
			tier:      2,
			symbolID:  item.SymbolID,
			path:      item.Path,
			startLine: item.StartLine,
			endLine:   item.EndLine,
			ids:       cids,
			chunkHash: item.ChunkHash,
		})
		total += len(cids)
	}
	for _, item := range packRes.Peripheral {
		text := formatPeripheralChunk(item.Path, item.Symbols)
		cids := tok.Encode(text)
		if len(cids) == 0 {
			continue
		}
		tier3 = append(tier3, exportChunk{
			tier:      3,
			symbolID:  0,
			path:      item.Path,
			startLine: 1,
			endLine:   1,
			ids:       cids,
			chunkHash: item.ChunkHash,
		})
		total += len(cids)
	}

	for total > budget && len(tier3) > 0 {
		last := tier3[len(tier3)-1]
		tier3 = tier3[:len(tier3)-1]
		total -= len(last.ids)
	}
	for total > budget && len(tier2) > 0 {
		last := tier2[len(tier2)-1]
		tier2 = tier2[:len(tier2)-1]
		total -= len(last.ids)
	}
	for total > budget && len(tier1) > 1 {
		last := tier1[len(tier1)-1]
		tier1 = tier1[:len(tier1)-1]
		total -= len(last.ids)
	}
	if total > budget && len(tier1) == 1 {
		if budget < len(tier1[0].ids) {
			tier1[0].ids = tier1[0].ids[:budget]
		}
		total = len(tier1[0].ids)
	}

	chunks := make([]exportChunk, 0, len(tier1)+len(tier2)+len(tier3))
	chunks = append(chunks, tier1...)
	chunks = append(chunks, tier2...)
	chunks = append(chunks, tier3...)

	// Sort surviving chunks strictly by (tier, chunkHash, path, startLine, symbolID) for KV-cache stability.
	sort.Slice(chunks, func(i, j int) bool {
		if chunks[i].tier != chunks[j].tier {
			return chunks[i].tier < chunks[j].tier
		}
		if chunks[i].chunkHash != chunks[j].chunkHash {
			return chunks[i].chunkHash < chunks[j].chunkHash
		}
		if chunks[i].path != chunks[j].path {
			return chunks[i].path < chunks[j].path
		}
		if chunks[i].startLine != chunks[j].startLine {
			return chunks[i].startLine < chunks[j].startLine
		}
		return chunks[i].symbolID < chunks[j].symbolID
	})

	ids := make([]uint32, 0, total)
	spans := make([]TokenSpan, 0, len(chunks))
	for _, ch := range chunks {
		if len(ch.ids) == 0 {
			continue
		}
		startTok := len(ids)
		ids = append(ids, ch.ids...)
		spans = append(spans, TokenSpan{
			Tier:       ch.tier,
			SymbolID:   ch.symbolID,
			Path:       ch.path,
			StartLine:  ch.startLine,
			EndLine:    ch.endLine,
			StartToken: startTok,
			EndToken:   len(ids),
			ChunkHash:  ch.chunkHash,
		})
	}

	return TokensResult{
		Format:     format,
		Tokenizer:  tok.Encoding(),
		Budget:     budget,
		TokensUsed: len(ids),
		Partial:    packRes.Partial,
		IDs:        ids,
		Spans:      spans,
	}, nil
}

func normalizeBudget(budget int) int {
	if budget <= 0 {
		return defaultPackBudget
	}
	if budget > maxPackBudget {
		return maxPackBudget
	}
	return budget
}

type vecChunk struct {
	tier      int
	rec       VecChunk
	path      string
	chunkHash string
}

func (e *TokenExporter) exportVec(ctx context.Context, view *store.Snapshot, vecHits []VectorHit, queryStr string, opts ExportOpts) (TokensResult, error) {
	dtype := opts.DType
	if dtype == "" {
		dtype = "fp16"
	}
	if dtype != "fp16" && dtype != "int8" {
		return TokensResult{}, fmt.Errorf("unsupported dtype: %s", dtype)
	}
	budget := normalizeBudget(opts.Budget)
	focalPct := opts.FocalPct
	if focalPct <= 0 || focalPct > 100 {
		focalPct = defaultFocalPct
	}
	var dims int
	var recs []VecChunk
	if opts.Vectors != nil {
		dims = opts.Vectors.Dims()
		recs = opts.Vectors.Chunks()
	}
	if view == nil || len(recs) == 0 || dims <= 0 || strings.TrimSpace(queryStr) == "" {
		return TokensResult{
			Format:  "vec",
			Model:   opts.Model,
			DType:   dtype,
			Shape:   []uint32{0, uint32(dims)},
			Budget:  budget,
			Partial: len(recs) == 0 || dims <= 0 || len(vecHits) == 0,
			Spans:   []TokenSpan{},
		}, nil
	}

	bySym, byFile, fileWindows := indexVectorRecords(recs)

	pathOf := make(map[uint32]string, len(view.Files))
	fileIDs := make([]uint32, 0, len(view.Files))
	for _, f := range view.Files {
		pathOf[f.ID] = f.Path
		fileIDs = append(fileIDs, f.ID)
	}
	byID := make(map[uint64]store.Symbol, len(view.Symbols))
	byFileSyms := make(map[uint32][]store.Symbol, len(view.Files))
	for _, sym := range view.Symbols {
		byID[sym.ID] = sym
		if sym.Kind != "file" {
			byFileSyms[sym.FileID] = append(byFileSyms[sym.FileID], sym)
		}
	}

	lex, _ := LexicalHits(ctx, opts.Root, view, queryStr, LexOpts{MaxFiles: 50, MaxPerFile: 10})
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

	chunksForSymbol := func(sym store.Symbol) []VecChunk {
		if sym.Kind != "file" && len(bySym[sym.ID]) > 0 {
			return bySym[sym.ID]
		}
		wins := fileWindows[sym.FileID]
		if len(wins) == 0 && sym.Kind == "file" {
			return byFile[sym.FileID]
		}
		if sym.StartLine <= 0 || sym.Kind == "file" {
			return wins
		}
		var matched []VecChunk
		for _, r := range wins {
			if int(r.StartLine) <= sym.StartLine && sym.StartLine <= int(r.EndLine) {
				matched = append(matched, r)
			}
		}
		if len(matched) > 0 {
			return matched
		}
		return wins
	}

	seen := map[[32]byte]bool{}
	var selected []vecChunk
	addRecords := func(tier int, recs []VecChunk, limit int) int {
		added := 0
		for _, r := range recs {
			if len(selected) >= budget || (limit >= 0 && added >= limit) {
				break
			}
			if seen[r.Hash] {
				continue
			}
			seen[r.Hash] = true
			selected = append(selected, vecChunk{
				tier:      tier,
				rec:       r,
				path:      pathOf[r.FileID],
				chunkHash: hex.EncodeToString(r.Hash[:]),
			})
			added++
		}
		return added
	}

	t1Cap := max(1, budget*focalPct/100)
	if t1Cap > budget {
		t1Cap = budget
	}
	inTier1 := make(map[uint64]bool)
	tier1Files := make(map[uint32]bool)
	for _, row := range ranked {
		if len(selected) >= t1Cap {
			break
		}
		sym, ok := byID[row.SymbolID]
		if !ok {
			continue
		}
		recs := chunksForSymbol(sym)
		if len(recs) == 0 {
			continue
		}
		inTier1[sym.ID] = true
		tier1Files[sym.FileID] = true
		addRecords(1, recs, t1Cap-len(selected))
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
		for _, sym := range byFileSyms[fid] {
			if !inTier1[sym.ID] {
				neighborIDs[sym.ID] = true
			}
		}
	}
	var neighborSyms []store.Symbol
	for id := range neighborIDs {
		if sym, ok := byID[id]; ok && sym.Kind != "file" && !inTier1[sym.ID] {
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
	for _, sym := range neighborSyms {
		if t2Used >= t2Cap || len(selected) >= budget {
			break
		}
		t2Used += addRecords(2, chunksForSymbol(sym), t2Cap-t2Used)
	}

	sort.Slice(fileIDs, func(i, j int) bool {
		if fileRank[fileIDs[i]] != fileRank[fileIDs[j]] {
			return fileRank[fileIDs[i]] > fileRank[fileIDs[j]]
		}
		return pathOf[fileIDs[i]] < pathOf[fileIDs[j]]
	})
	for _, fid := range fileIDs {
		if len(selected) >= budget {
			break
		}
		addRecords(3, byFile[fid], -1)
	}

	// Sort surviving chunks deterministically by (tier, chunkHash, path, startLine, symbolID).
	sort.Slice(selected, func(i, j int) bool {
		if selected[i].tier != selected[j].tier {
			return selected[i].tier < selected[j].tier
		}
		if selected[i].chunkHash != selected[j].chunkHash {
			return selected[i].chunkHash < selected[j].chunkHash
		}
		if selected[i].path != selected[j].path {
			return selected[i].path < selected[j].path
		}
		if selected[i].rec.StartLine != selected[j].rec.StartLine {
			return selected[i].rec.StartLine < selected[j].rec.StartLine
		}
		return selected[i].rec.SymbolID < selected[j].rec.SymbolID
	})

	hashes := make([][32]byte, len(selected))
	for i, ch := range selected {
		hashes[i] = ch.rec.Hash
	}
	tensor, scales, err := opts.Vectors.Gather(hashes, dtype)
	if err != nil {
		return TokensResult{}, err
	}

	spans := make([]TokenSpan, len(selected))
	for i, ch := range selected {
		spans[i] = TokenSpan{
			Tier:       ch.tier,
			SymbolID:   ch.rec.SymbolID,
			Path:       ch.path,
			StartLine:  int(ch.rec.StartLine),
			EndLine:    int(ch.rec.EndLine),
			StartToken: i,
			EndToken:   i + 1,
			ChunkHash:  ch.chunkHash,
		}
	}
	return TokensResult{
		Format:     "vec",
		Model:      opts.Model,
		DType:      dtype,
		Shape:      []uint32{uint32(len(spans)), uint32(dims)},
		Budget:     budget,
		TokensUsed: len(spans),
		Partial:    partial,
		Spans:      spans,
		Tensor:     tensor,
		Scales:     scales,
	}, nil
}

func indexVectorRecords(recs []VecChunk) (bySym map[uint64][]VecChunk, byFile map[uint32][]VecChunk, fileWindows map[uint32][]VecChunk) {
	bySym = make(map[uint64][]VecChunk)
	byFile = make(map[uint32][]VecChunk)
	fileWindows = make(map[uint32][]VecChunk)
	for _, r := range recs {
		byFile[r.FileID] = append(byFile[r.FileID], r)
		if r.SymbolID != 0 {
			bySym[r.SymbolID] = append(bySym[r.SymbolID], r)
		} else {
			fileWindows[r.FileID] = append(fileWindows[r.FileID], r)
		}
	}
	sortRecs := func(xs []VecChunk) {
		sort.Slice(xs, func(i, j int) bool {
			if xs[i].StartLine != xs[j].StartLine {
				return xs[i].StartLine < xs[j].StartLine
			}
			if xs[i].EndLine != xs[j].EndLine {
				return xs[i].EndLine < xs[j].EndLine
			}
			if xs[i].SymbolID != xs[j].SymbolID {
				return xs[i].SymbolID < xs[j].SymbolID
			}
			return string(xs[i].Hash[:]) < string(xs[j].Hash[:])
		})
	}
	for k := range bySym {
		sortRecs(bySym[k])
	}
	for k := range byFile {
		sortRecs(byFile[k])
	}
	for k := range fileWindows {
		sortRecs(fileWindows[k])
	}
	return bySym, byFile, fileWindows
}
