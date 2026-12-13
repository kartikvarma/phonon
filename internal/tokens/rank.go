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
// symbols by match strength and Personalized PageRank of their file.
func Rank(view *store.Snapshot, vecHits, lexHits []RankInput, query string) []RankedSymbol {
	ranked, _ := rankWithFiles(view, vecHits, lexHits, query)
	return ranked
}

// rankWithFiles is Rank plus the PageRank map it already computed.
func rankWithFiles(view *store.Snapshot, vecHits, lexHits []RankInput, query string) ([]RankedSymbol, map[uint32]float64) {
	if view == nil {
		return nil, map[uint32]float64{}
	}
	byID := make(map[uint64]store.Symbol, len(view.Symbols))
	for _, sym := range view.Symbols {
		byID[sym.ID] = sym
	}
	rrf := map[uint64]float64{}
	add := func(hits []RankInput) {
		seen := map[uint64]bool{}
		rank := 0
		for _, hit := range hits {
			id := hit.SymbolID
			window := id == 0
			if window {
				if hit.FileID == 0 {
					continue
				}
				id = symbols.ID(hit.FileID, 0)
			}
			sym, ok := byID[id]
			if !ok || seen[id] {
				continue
			}
			if sym.Kind == "file" && !window {
				continue
			}
			seen[id] = true
			rank++
			rrf[id] += 1 / (rrfK + float64(rank))
		}
	}
	add(vecHits)
	add(lexHits)

	terms := map[string]bool{}
	for _, term := range strings.Fields(query) {
		terms[term] = true
	}
	strengthOf := func(sym store.Symbol) float64 {
		if score := rrf[sym.ID]; score > 0 {
			return score
		}
		if sym.Kind != "file" && terms[sym.Name] {
			return 1 / float64(rrfK+1)
		}
		return 0
	}
	seeds := map[uint32]float64{}
	for _, sym := range view.Symbols {
		if strengthOf(sym) > 0 {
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
		if strengthOf(sym) == 0 {
			continue
		}
		if sym.Kind == "file" && rrf[sym.ID] == 0 {
			continue
		}
		out = append(out, RankedSymbol{
			SymbolID: sym.ID,
			FileID:   sym.FileID,
			RRF:      rrf[sym.ID],
			PageRank: fileRank[sym.FileID],
		})
	}
	if len(out) == 0 {
		return nil, fileRank
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		as, bs := strengthOf(byID[a.SymbolID]), strengthOf(byID[b.SymbolID])
		if as != bs {
			return as > bs
		}
		if a.PageRank != b.PageRank {
			return a.PageRank > b.PageRank
		}
		aFile := byID[a.SymbolID].Kind == "file"
		bFile := byID[b.SymbolID].Kind == "file"
		if aFile != bFile {
			return !aFile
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
	return out, fileRank
}
