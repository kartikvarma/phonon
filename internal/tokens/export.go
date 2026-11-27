package tokens

import (
	"context"
	"fmt"
	"sort"

	"phonon/internal/store"
)

// ExportOpts controls token ID export.
type ExportOpts struct {
	Root      string
	Format    string
	DType     string
	Budget    int
	FocalPct  int
	Prune     bool
	Tokenizer Tokenizer
}

// TokenSpan maps a contiguous slice of emitted token IDs back to its source symbol/file.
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

// TokensResult holds deterministic BPE token IDs and chunk span offsets.
type TokensResult struct {
	Format     string
	Tokenizer  string
	Budget     int
	TokensUsed int
	Partial    bool
	IDs        []uint32
	Spans      []TokenSpan
}

// TokenExporter turns ranked code chunks into deterministic BPE token sequences.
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

// Export selects chunks via Packer, enforces budget in rank order across tiers,
// sorts surviving chunks deterministically by (tier, chunkHash) for KV-cache
// prefix stability, and encodes them into uint32 BPE IDs.
func (e *TokenExporter) Export(ctx context.Context, view *store.Snapshot, vectors []VectorHit, queryStr string, opts ExportOpts) (TokensResult, error) {
	format := opts.Format
	if format == "" {
		format = "ids"
	}
	switch format {
	case "ids":
	case "vec":
		return TokensResult{}, fmt.Errorf("format vec requires vector-store (not yet available)")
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

	budget := opts.Budget
	if budget <= 0 {
		budget = defaultPackBudget
	}
	if budget > maxPackBudget {
		budget = maxPackBudget
	}

	packer := &Packer{Tokenizer: tok}
	packRes := packer.Pack(ctx, view, vectors, queryStr, PackOpts{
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
