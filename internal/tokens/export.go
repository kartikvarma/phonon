package tokens

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"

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
	text      string
	chunkHash string
}

// Export selects chunks via Packer, sorts deterministically by (tier, chunkHash)
// for KV-cache prefix stability, and encodes them into uint32 BPE IDs.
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
		Root:      opts.Root,
		Budget:    budget,
		FocalPct:  opts.FocalPct,
		Prune:     opts.Prune,
		Tokenizer: tok,
	})

	chunks := make([]exportChunk, 0, len(packRes.Focal)+len(packRes.Neighbors)+len(packRes.Peripheral))
	for _, item := range packRes.Focal {
		text := fmt.Sprintf("// %s:%d-%d\n%s\n", item.Path, item.StartLine, item.EndLine, item.Code)
		chunks = append(chunks, exportChunk{
			tier:      1,
			symbolID:  item.SymbolID,
			path:      item.Path,
			startLine: item.StartLine,
			endLine:   item.EndLine,
			text:      text,
			chunkHash: exportDigest(1, item.Path, text),
		})
	}
	for _, item := range packRes.Neighbors {
		text := fmt.Sprintf("// %s:%d\n%s\n", item.Path, item.StartLine, item.Sig)
		chunks = append(chunks, exportChunk{
			tier:      2,
			symbolID:  item.SymbolID,
			path:      item.Path,
			startLine: item.StartLine,
			endLine:   item.EndLine,
			text:      text,
			chunkHash: exportDigest(2, item.Path, text),
		})
	}
	for _, item := range packRes.Peripheral {
		text := fmt.Sprintf("// %s: %s\n", item.Path, strings.Join(item.Symbols, "; "))
		chunks = append(chunks, exportChunk{
			tier:      3,
			symbolID:  uint64(item.FileID) << 32,
			path:      item.Path,
			startLine: 1,
			endLine:   1,
			text:      text,
			chunkHash: exportDigest(3, item.Path, text),
		})
	}

	// Sort strictly by (tier, chunkHash, path, startLine, symbolID) for KV-cache stability.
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

	ids := []uint32{}
	spans := []TokenSpan{}
	for _, ch := range chunks {
		chunkIDs := tok.Encode(ch.text)
		if len(chunkIDs) == 0 {
			continue
		}
		if len(ids) == 0 && len(chunkIDs) > budget {
			chunkIDs = chunkIDs[:budget]
		} else if len(ids)+len(chunkIDs) > budget {
			continue
		}
		startTok := len(ids)
		ids = append(ids, chunkIDs...)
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

func exportDigest(tier int, path, text string) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%d\x00%s\x00%s", tier, path, text)))
	return hex.EncodeToString(sum[:])
}
