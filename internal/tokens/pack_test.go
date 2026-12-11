package tokens

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"phonon/internal/store"
	"phonon/internal/symbols"
)

func buildPackFixture(t *testing.T) (string, *store.Snapshot) {
	t.Helper()
	root := t.TempDir()
	files := map[string]string{
		"auth.go": `package auth

// VerifyToken checks an incoming token.
func VerifyToken(tok string) bool {
	// strip whitespace
	if tok == "" {
		return false
	}

	return checkSig(tok)
}

func checkSig(tok string) bool {
	return len(tok) > 3
}
`,
		"handler.go": `package auth

func HandleLogin(tok string) string {
	if VerifyToken(tok) {
		return "ok"
	}
	return "denied"
}
`,
		"metrics.go": `package auth

func RecordMetric(name string) {
	_ = name
}
`,
		"utils.go": `package auth

func HelperOne() int { return 1 }
func HelperTwo() int { return 2 }
`,
	}
	for rel, body := range files {
		if err := os.WriteFile(filepath.Join(root, rel), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	authVerify := symbols.ID(1, 1)
	authCheck := symbols.ID(1, 2)
	handlerLogin := symbols.ID(2, 1)
	metricsRec := symbols.ID(3, 1)
	utilOne := symbols.ID(4, 1)
	utilTwo := symbols.ID(4, 2)

	snap := &store.Snapshot{
		Phase: "ready",
		Files: []store.FileRecord{
			{ID: 1, Path: "auth.go", Trigrammed: true, Symbolled: true, Hash: []byte{1}},
			{ID: 2, Path: "handler.go", Trigrammed: true, Symbolled: true, Hash: []byte{2}},
			{ID: 3, Path: "metrics.go", Trigrammed: true, Symbolled: true, Hash: []byte{3}},
			{ID: 4, Path: "utils.go", Trigrammed: true, Symbolled: true, Hash: []byte{4}},
		},
		Symbols: []store.Symbol{
			{ID: authVerify, FileID: 1, Name: "VerifyToken", Kind: "func", StartLine: 4, EndLine: 11, Sig: "func VerifyToken(tok string) bool", SpanKnown: true},
			{ID: authCheck, FileID: 1, Name: "checkSig", Kind: "func", StartLine: 13, EndLine: 15, Sig: "func checkSig(tok string) bool", SpanKnown: true},
			{ID: handlerLogin, FileID: 2, Name: "HandleLogin", Kind: "func", StartLine: 3, EndLine: 8, Sig: "func HandleLogin(tok string) string", SpanKnown: true},
			{ID: metricsRec, FileID: 3, Name: "RecordMetric", Kind: "func", StartLine: 3, EndLine: 5, Sig: "func RecordMetric(name string)", SpanKnown: true},
			{ID: utilOne, FileID: 4, Name: "HelperOne", Kind: "func", StartLine: 3, EndLine: 3, Sig: "func HelperOne() int", SpanKnown: true},
			{ID: utilTwo, FileID: 4, Name: "HelperTwo", Kind: "func", StartLine: 4, EndLine: 4, Sig: "func HelperTwo() int", SpanKnown: true},
		},
		Edges: []store.Edge{
			{Kind: "calls", From: handlerLogin, To: authVerify, Confidence: "extracted"},
			{Kind: "calls", From: authVerify, To: authCheck, Confidence: "extracted"},
		},
	}
	return root, snap
}

func TestPackBudgetsAndDropOrder(t *testing.T) {
	root, snap := buildPackFixture(t)
	tok := Default()
	packer := &Packer{Tokenizer: tok}

	// Medium budget: all 3 tiers populated and strictly within budget.
	med := packer.Pack(context.Background(), snap, nil, "VerifyToken", PackOpts{
		Root:   root,
		Budget: 130,
	})
	if !med.Partial {
		t.Fatalf("expected Partial=true without vectors")
	}
	if med.Tokenizer != "o200k_base" || med.Budget != 130 {
		t.Fatalf("meta = %+v", med)
	}
	if med.Tier1 == 0 || med.Focal[0].Name != "VerifyToken" {
		t.Fatalf("expected VerifyToken as top focal, got %+v", med.Focal)
	}
	if med.Tier2 == 0 {
		t.Fatalf("expected 1-hop neighbors (HandleLogin/checkSig), got 0 (focal=%+v)", med.Focal)
	}
	if med.Tier3 == 0 {
		t.Fatalf("expected peripheral files, got 0 (used=%d/%d)", med.TokensUsed, med.Budget)
	}
	if med.TokensUsed > med.Budget {
		t.Fatalf("TokensUsed %d > Budget %d", med.TokensUsed, med.Budget)
	}
	assertExactTokens(t, tok, med)

	// Tight budget: Tier 3 then Tier 2 drop before Tier 1 is truncated.
	for _, b := range []int{60, 40, 25} {
		res := packer.Pack(context.Background(), snap, nil, "VerifyToken", PackOpts{
			Root:   root,
			Budget: b,
		})
		if res.TokensUsed > b {
			t.Fatalf("budget %d exceeded: TokensUsed=%d", b, res.TokensUsed)
		}
		if res.Tier1 < 1 {
			t.Fatalf("budget %d dropped all focal items", b)
		}
		assertExactTokens(t, tok, res)
	}
	// Tiny budget below even a single row's metadata stays <= budget.
	tiny := packer.Pack(context.Background(), snap, nil, "VerifyToken", PackOpts{
		Root:   root,
		Budget: 8,
	})
	if tiny.TokensUsed > 8 {
		t.Fatalf("tiny budget 8 exceeded: TokensUsed=%d", tiny.TokensUsed)
	}
	assertExactTokens(t, tok, tiny)
}

func TestPackPruneAndVectorPartial(t *testing.T) {
	root, snap := buildPackFixture(t)
	packer := &Packer{Tokenizer: Default()}

	unpruned := packer.Pack(context.Background(), snap, nil, "VerifyToken", PackOpts{
		Root:   root,
		Budget: 512,
		Prune:  false,
	})
	pruned := packer.Pack(context.Background(), snap, nil, "VerifyToken", PackOpts{
		Root:   root,
		Budget: 512,
		Prune:  true,
	})
	if strings.Contains(pruned.Focal[0].Code, "// strip whitespace") {
		t.Fatalf("pruned code still contains comment:\n%s", pruned.Focal[0].Code)
	}
	if pruned.Focal[0].Tokens >= unpruned.Focal[0].Tokens {
		t.Fatalf("expected pruned tokens (%d) < unpruned (%d)", pruned.Focal[0].Tokens, unpruned.Focal[0].Tokens)
	}
	if pruned.Focal[0].ChunkHash == unpruned.Focal[0].ChunkHash {
		t.Fatalf("expected ChunkHash to change when code is pruned")
	}

	// Vector hits set Partial=false and can promote a non-lexical symbol.
	vecRes := packer.Pack(context.Background(), snap, []VectorHit{
		{SymbolID: symbols.ID(3, 1), FileID: 3, Score: 1.0},
	}, "unrelated semantic query", PackOpts{
		Root:   root,
		Budget: 512,
	})
	if vecRes.Partial {
		t.Fatalf("expected Partial=false when vectors provided")
	}
	if len(vecRes.Focal) == 0 || vecRes.Focal[0].Name != "RecordMetric" {
		t.Fatalf("expected vector hit RecordMetric to rank first, got %+v", vecRes.Focal)
	}
}

func TestPackPrefersStrongerFusionOverPageRank(t *testing.T) {
	root, snap := buildPackFixture(t)
	res := (&Packer{Tokenizer: Default()}).Pack(context.Background(), snap, []VectorHit{
		{SymbolID: symbols.ID(3, 1), FileID: 3, Score: 0.9},
		{SymbolID: symbols.ID(1, 1), FileID: 1, Score: 0.2},
	}, "unrelated semantic query", PackOpts{Root: root, Budget: 512})
	if len(res.Focal) == 0 || res.Focal[0].Name != "RecordMetric" {
		t.Fatalf("focal %+v", res.Focal)
	}
}

func TestPackUsesFileWindowVector(t *testing.T) {
	root, snap := buildPackFixture(t)
	snap.Symbols = append(snap.Symbols, store.Symbol{
		ID: symbols.ID(3, 0), FileID: 3, Name: "metrics.go", Kind: "file",
		StartLine: 1, EndLine: 5, SpanKnown: true, Sig: "metrics.go",
	})
	res := (&Packer{Tokenizer: Default()}).Pack(context.Background(), snap, []VectorHit{
		{FileID: 3},
	}, "unrelated semantic query", PackOpts{Root: root, Budget: 512})
	if res.Partial || len(res.Focal) == 0 || res.Focal[0].Name != "metrics.go" {
		t.Fatalf("window partial=%v focal %+v", res.Partial, res.Focal)
	}
	missed := (&Packer{Tokenizer: Default()}).Pack(context.Background(), snap, []VectorHit{
		{FileID: 99},
	}, "unrelated semantic query", PackOpts{Root: root, Budget: 512})
	if !missed.Partial {
		t.Fatal("unused window hit cleared partial")
	}
}

func TestExtractFileSymbolKeepsBody(t *testing.T) {
	lines := []string{"package p", "", "func Beta() {}", "func Gamma() {}"}
	decls := []store.Symbol{
		{Kind: "func", Name: "Beta", StartLine: 3},
		{Kind: "func", Name: "Gamma", StartLine: 4},
	}
	fileSym := store.Symbol{Kind: "file", Name: "p.go", StartLine: 1, EndLine: 1, SpanKnown: false}
	code, end := extractSymbolCode(fileSym, "p.go", decls, lines, false)
	if end != len(lines) || !strings.Contains(code, "func Beta") || !strings.Contains(code, "func Gamma") {
		t.Fatalf("file code %q end %d", code, end)
	}
	fn := store.Symbol{Kind: "func", Name: "Beta", StartLine: 3, EndLine: 3, SpanKnown: false}
	code, end = extractSymbolCode(fn, "p.go", decls, lines, false)
	if end != 3 || strings.Contains(code, "Gamma") || !strings.Contains(code, "func Beta") {
		t.Fatalf("func code %q end %d", code, end)
	}
}

func assertExactTokens(t *testing.T, tok Tokenizer, res PackResult) {
	t.Helper()
	sum := 0
	for _, f := range res.Focal {
		c := tok.Count(f.Code)
		if c < 1 && f.Code != "" {
			c = 1
		}
		if f.Tokens != c {
			t.Fatalf("focal %s Tokens=%d != tok.Count=%d", f.Name, f.Tokens, c)
		}
		rc := tok.Count(formatFocalTOONRow(f.Path, f.StartLine, f.Kind, f.Name, f.Tokens, f.Code))
		if rc < 1 {
			rc = 1
		}
		sum += rc
	}
	for _, n := range res.Neighbors {
		c := tok.Count(n.Sig)
		if c < 1 {
			c = 1
		}
		if n.Tokens != c {
			t.Fatalf("neighbor %s Tokens=%d != tok.Count=%d", n.Name, n.Tokens, c)
		}
		rc := tok.Count(formatNeighborTOONRow(n.Path, n.StartLine, n.Kind, n.Sig))
		if rc < 1 {
			rc = 1
		}
		sum += rc
	}
	for _, p := range res.Peripheral {
		rc := tok.Count(formatPeripheralTOONRow(p.Path, p.Symbols))
		if rc < 1 {
			rc = 1
		}
		sum += rc
	}
	if sum != res.TokensUsed {
		t.Fatalf("emitted row sum %d != TokensUsed %d", sum, res.TokensUsed)
	}
}
