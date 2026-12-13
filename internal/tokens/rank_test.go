package tokens

import (
	"fmt"
	"math"
	"testing"

	"phonon/internal/store"
	"phonon/internal/symbols"
)

func TestRank(t *testing.T) {
	if Rank(nil, nil, nil, "VerifyToken") != nil {
		t.Fatal("nil view")
	}
	alpha := symbols.ID(1, 1)
	beta := symbols.ID(2, 1)
	view := &store.Snapshot{
		Files: []store.FileRecord{{ID: 1, Path: "a.go"}, {ID: 2, Path: "b.go"}},
		Symbols: []store.Symbol{
			{ID: alpha, FileID: 1, Name: "Alpha", Kind: "func", StartLine: 4},
			{ID: beta, FileID: 2, Name: "Beta", Kind: "func", StartLine: 2},
			{ID: symbols.ID(1, 9), FileID: 1, Name: "Alpha", Kind: "file", StartLine: 1},
		},
	}
	got := Rank(view,
		[]RankInput{{SymbolID: alpha, FileID: 1}, {SymbolID: alpha, FileID: 1}},
		[]RankInput{{SymbolID: beta, FileID: 2}, {SymbolID: alpha, FileID: 1}},
		"nope")
	byID := map[uint64]RankedSymbol{}
	for _, row := range got {
		if row.SymbolID == symbols.ID(1, 9) {
			t.Fatal("file symbol returned")
		}
		byID[row.SymbolID] = row
	}
	if math.Abs(byID[alpha].RRF-(1.0/61+1.0/62)) > 1e-12 {
		t.Fatalf("alpha rrf %v", byID[alpha].RRF)
	}
	if math.Abs(byID[beta].RRF-1.0/61) > 1e-12 {
		t.Fatalf("beta rrf %v", byID[beta].RRF)
	}
	if len(got) != 2 || got[0].SymbolID != alpha {
		t.Fatalf("order %+v", got)
	}
	if Rank(view, nil, nil, "nope") != nil {
		t.Fatal("expected no match")
	}

	_, snap := buildPackFixture(t)
	metric := symbols.ID(3, 1)
	semantic := Rank(snap, []RankInput{{SymbolID: metric, FileID: 3}}, nil, "unrelated semantic query")
	if len(semantic) == 0 || semantic[0].SymbolID != metric {
		t.Fatalf("semantic first %+v", semantic)
	}
	named := Rank(snap, nil, nil, "VerifyToken")
	if len(named) == 0 || named[0].SymbolID != symbols.ID(1, 1) {
		t.Fatalf("name first %+v", named)
	}
	if Rank(snap, nil, nil, "verifytoken") != nil {
		t.Fatal("name match is case-sensitive")
	}
}

func TestRankMatchStrengthAndStaleHits(t *testing.T) {
	leaf := symbols.ID(1, 1)
	hub := symbols.ID(2, 1)
	pad := symbols.ID(9, 1)
	fileSym := symbols.ID(3, 0)
	files := make([]store.FileRecord, 0, 9)
	for id := uint32(1); id <= 9; id++ {
		files = append(files, store.FileRecord{ID: id, Path: fmt.Sprintf("f%d.go", id)})
	}
	view := &store.Snapshot{
		Files: files,
		Symbols: []store.Symbol{
			{ID: leaf, FileID: 1, Name: "Leaf", Kind: "func", StartLine: 2},
			{ID: hub, FileID: 2, Name: "Hub", Kind: "func", StartLine: 2},
			{ID: pad, FileID: 9, Name: "Pad", Kind: "func", StartLine: 2},
			{ID: fileSym, FileID: 3, Name: "f3.go", Kind: "file", StartLine: 1},
			{ID: symbols.ID(1, 0), FileID: 1, Name: "f1.go", Kind: "file", StartLine: 1},
		},
	}
	for id := uint32(3); id <= 8; id++ {
		view.Edges = append(view.Edges, store.Edge{Kind: "calls", From: symbols.ID(id, 1), To: hub})
	}

	fused := Rank(view, []RankInput{{SymbolID: leaf, FileID: 1}, {SymbolID: hub, FileID: 2}}, nil, "nope")
	if len(fused) < 2 || fused[0].SymbolID != leaf || fused[1].SymbolID != hub {
		t.Fatalf("strength order %+v", fused)
	}
	if fused[1].PageRank <= fused[0].PageRank {
		t.Fatalf("hub pagerank %v leaf %v", fused[1].PageRank, fused[0].PageRank)
	}

	stale := Rank(view, []RankInput{{SymbolID: symbols.ID(50, 1), FileID: 50}, {SymbolID: hub, FileID: 2}}, nil, "nope")
	if len(stale) == 0 || stale[0].SymbolID != hub || math.Abs(stale[0].RRF-1.0/61) > 1e-12 {
		t.Fatalf("stale rank %+v", stale)
	}
	fileRow := Rank(view, []RankInput{{SymbolID: symbols.ID(1, 0), FileID: 1}, {SymbolID: hub, FileID: 2}}, nil, "nope")
	if len(fileRow) == 0 || fileRow[0].SymbolID != hub || math.Abs(fileRow[0].RRF-1.0/61) > 1e-12 {
		t.Fatalf("file symbol consumed a rank %+v", fileRow)
	}

	window := Rank(view, []RankInput{{SymbolID: 0, FileID: 3}}, nil, "nope")
	if len(window) == 0 || window[0].SymbolID != fileSym {
		t.Fatalf("window %+v", window)
	}

	named := Rank(view, []RankInput{{SymbolID: pad, FileID: 9}, {SymbolID: hub, FileID: 2}}, nil, "Leaf")
	leafAt, hubAt := -1, -1
	for i, row := range named {
		switch row.SymbolID {
		case leaf:
			leafAt = i
		case hub:
			hubAt = i
		}
	}
	if leafAt < 0 || hubAt < 0 || leafAt > hubAt {
		t.Fatalf("name vs weaker vector %+v", named)
	}
}
