package tokens

import (
	"sort"
	"strings"

	"phonon/internal/store"
	"phonon/internal/symbols"
)

const rrfK = 60

// RankInput is one row of a vector or lexical ranking.
type RankInput struct {
	SymbolID uint64
	FileID   uint32
}

// RankedSymbol is a symbol that fused or matched the query by name.
type RankedSymbol struct {
	SymbolID uint64
	FileID   uint32
	RRF      float64
	PageRank float64
}

// Rank fuses vecHits and lexHits with reciprocal rank fusion, then orders
// symbols by Personalized PageRank of their file.
func Rank(view *store.Snapshot, vecHits, lexHits []RankInput, query string) []RankedSymbol {
	if view == nil {
		return nil
	}
	rrf := map[uint64]float64{}
	add := func(hits []RankInput) {
		seen := map[uint64]bool{}
		rank := 0
		for _, hit := range hits {
			if hit.SymbolID == 0 || seen[hit.SymbolID] {
				continue
			}
			seen[hit.SymbolID] = true
			rank++
			rrf[hit.SymbolID] += 1 / (rrfK + float64(rank))
		}
	}
	add(vecHits)
	add(lexHits)

	terms := map[string]bool{}
	for _, term := range strings.Fields(query) {
		terms[term] = true
	}
	seeds := map[uint32]float64{}
	byID := make(map[uint64]store.Symbol, len(view.Symbols))
	for _, sym := range view.Symbols {
		byID[sym.ID] = sym
		if sym.Kind != "file" && terms[sym.Name] {
			seeds[sym.FileID] = 10
		}
	}
	for id := range rrf {
		if sym, ok := byID[id]; ok && sym.Kind != "file" {
			seeds[sym.FileID] = 10
		}
	}
	fileRank := symbols.RankFiles(view, seeds)
	pathOf := make(map[uint32]string, len(view.Files))
	for _, file := range view.Files {
		pathOf[file.ID] = file.Path
	}

	var out []RankedSymbol
	for _, sym := range view.Symbols {
		if sym.Kind == "file" {
			continue
		}
		score, fused := rrf[sym.ID]
		if !fused && !terms[sym.Name] {
			continue
		}
		out = append(out, RankedSymbol{
			SymbolID: sym.ID,
			FileID:   sym.FileID,
			RRF:      score,
			PageRank: fileRank[sym.FileID],
		})
	}
	if len(out) == 0 {
		return nil
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.PageRank != b.PageRank {
			return a.PageRank > b.PageRank
		}
		if a.RRF != b.RRF {
			return a.RRF > b.RRF
		}
		if pathOf[a.FileID] != pathOf[b.FileID] {
			return pathOf[a.FileID] < pathOf[b.FileID]
		}
		sa, sb := byID[a.SymbolID], byID[b.SymbolID]
		if sa.StartLine != sb.StartLine {
			return sa.StartLine < sb.StartLine
		}
		return a.SymbolID < b.SymbolID
	})
	return out
}
