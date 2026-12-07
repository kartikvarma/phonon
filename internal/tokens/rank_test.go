package tokens

import (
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
