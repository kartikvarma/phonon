package symbols

import (
	"math"
	"strings"
	"testing"

	"phonon/internal/store"
)

func TestDeclLineIsTheDeclarationOnly(t *testing.T) {
	if !DeclLine("a.go", "func Foo()", "Foo") {
		t.Fatal("func Foo() declares Foo")
	}
	if DeclLine("a.go", "func Bar() {", "Foo") {
		t.Fatal("func Bar does not declare Foo")
	}
	if DeclLine("a.go", "\tFoo()", "Foo") {
		t.Fatal("a mention is not a declaration")
	}
}

func TestJavaOutlineRecordsClassWithoutCalls(t *testing.T) {
	src := []byte("public class Hello {\n    public void greet() { foo(); }\n}\n")
	syms, edges := Outline(1, "Hello.java", src)
	var kinds []string
	for _, sym := range syms {
		if sym.Kind == "file" {
			if sym.ID != ID(1, 0) || sym.SpanKnown {
				t.Fatalf("container %+v", sym)
			}
			continue
		}
		kinds = append(kinds, sym.Kind+":"+sym.Name)
		if sym.SpanKnown || sym.EndLine != sym.StartLine {
			t.Fatalf("span %+v", sym)
		}
	}
	if strings.Join(kinds, ",") != "class:Hello,method:greet" {
		t.Fatalf("decls %v", kinds)
	}
	for _, edge := range edges {
		if edge.Kind != "contains" {
			t.Fatalf("edge %+v", edge)
		}
	}
}

func TestSameFileCallResolvesUntilTheNameIsRepeated(t *testing.T) {
	src := []byte("func Foo() {}\nfunc Bar() { Foo() }\n")
	fooEnd := len("func Foo() {}")
	callAt := strings.Index(string(src), "Foo()")
	caps := []Capture{
		{Match: 0, Name: "definition.function", Text: "func Foo() {}", StartLine: 1, EndLine: 1, StartByte: 0, EndByte: fooEnd},
		{Match: 0, Name: "name", Text: "Foo", StartLine: 1, EndLine: 1, StartByte: 5, EndByte: 8},
		{Match: 1, Name: "definition.function", Text: "func Bar() { Foo() }", StartLine: 2, EndLine: 2, StartByte: fooEnd + 1, EndByte: len(src)},
		{Match: 1, Name: "name", Text: "Bar", StartLine: 2, EndLine: 2, StartByte: fooEnd + 6, EndByte: fooEnd + 9},
		{Match: 2, Name: "reference.call", Text: "Foo()", StartLine: 2, EndLine: 2, StartByte: callAt, EndByte: callAt + 5},
		{Match: 2, Name: "name", Text: "Foo", StartLine: 2, EndLine: 2, StartByte: callAt, EndByte: callAt + 3},
	}
	files := []store.FileRecord{{ID: 1, Path: "a.go"}}
	syms, edges, failed := FromTags(1, "a.go", src, caps, true, true)
	if failed {
		t.Fatal("parsed file failed")
	}
	edges = Resolve(files, syms, edges)
	var calls int
	for _, edge := range edges {
		if edge.Kind != "calls" {
			continue
		}
		calls++
		if edge.To == 0 || edge.Confidence != "extracted" || edge.Unresolved != "Foo" {
			t.Fatalf("call %+v", edge)
		}
	}
	if calls != 1 {
		t.Fatalf("calls %d", calls)
	}

	dup := append([]Capture(nil), caps...)
	dup = append(dup, Capture{Match: 3, Name: "definition.function", Text: "func Foo() {}", StartLine: 3, EndLine: 3, StartByte: 0, EndByte: 1})
	dup = append(dup, Capture{Match: 3, Name: "name", Text: "Foo", StartLine: 3, EndLine: 3, StartByte: 0, EndByte: 1})
	syms, edges, _ = FromTags(1, "a.go", src, dup, true, true)
	edges = Resolve(files, syms, edges)
	for _, edge := range edges {
		if edge.Kind == "calls" && (edge.To != 0 || edge.Confidence != "inferred") {
			t.Fatalf("repeated name resolved %+v", edge)
		}
	}
}

func TestRelativePythonImport(t *testing.T) {
	files := []store.FileRecord{{ID: 1, Path: "pkg/a.py"}, {ID: 2, Path: "pkg/neighbor.py"}}
	from := ID(1, 0)
	edges := []store.Edge{{Kind: "imports", From: from, To: 0, Confidence: "inferred", Unresolved: "./neighbor"}}
	got := Resolve(files, []store.Symbol{{ID: from, FileID: 1, Kind: "file", Name: "a.py"}}, edges)
	if got[0].To != ID(2, 0) || got[0].Confidence != "extracted" {
		t.Fatalf("%+v", got[0])
	}
	files = append(files, store.FileRecord{ID: 3, Path: "pkg/neighbor.pyi"})
	got = Resolve(files, []store.Symbol{{ID: from, FileID: 1, Kind: "file", Name: "a.py"}}, edges)
	if got[0].To != 0 || got[0].Unresolved != "./neighbor" {
		t.Fatalf("two suffixes %+v", got[0])
	}
}

func TestMapTinyBudgetPrefersTheNamedFile(t *testing.T) {
	view := &store.Snapshot{
		Files: []store.FileRecord{{ID: 1, Path: "b.go"}, {ID: 2, Path: "a.go"}},
		Symbols: []store.Symbol{
			{ID: ID(1, 1), FileID: 1, Name: "Other", Kind: "func", Sig: "func Other()", StartLine: 1},
			{ID: ID(2, 1), FileID: 2, Name: "Widget", Kind: "func", Sig: "func Widget()", StartLine: 1},
		},
	}
	lines := Map(view, "Widget", 4)
	if len(lines) != 1 || lines[0] != "func Widget()" {
		t.Fatalf("%q", lines)
	}
	used := 0
	for _, line := range lines {
		used += (len(line) + 3) / 4
	}
	if used > 4 {
		t.Fatalf("tokens %d", used)
	}
	gotLines, gotSyms := MapSymbols(view, "Widget", 4)
	if len(gotLines) != 1 || gotLines[0] != "func Widget()" || len(gotSyms) != 1 || gotSyms[0].FileID != 2 || gotSyms[0].StartLine != 1 {
		t.Fatalf("MapSymbols %q %+v", gotLines, gotSyms)
	}
}

func TestCallersDepthDoesNotReturnToTheStart(t *testing.T) {
	a, b, c := ID(1, 1), ID(1, 2), ID(1, 3)
	view := &store.Snapshot{
		Files: []store.FileRecord{{ID: 1, Path: "a.go"}},
		Symbols: []store.Symbol{
			{ID: a, FileID: 1, Name: "A", Kind: "func", StartLine: 1},
			{ID: b, FileID: 1, Name: "B", Kind: "func", StartLine: 2},
			{ID: c, FileID: 1, Name: "C", Kind: "func", StartLine: 3},
		},
		Edges: []store.Edge{
			{Kind: "calls", From: a, To: b, Confidence: "extracted"},
			{Kind: "calls", From: b, To: c, Confidence: "extracted"},
			{Kind: "calls", From: c, To: a, Confidence: "extracted"},
		},
	}
	hits, amb := Calls(view, "A", "", 0, "out", 2)
	if len(amb) != 0 || len(hits) != 2 || hits[0].Name != "B" || hits[1].Name != "C" {
		t.Fatalf("hits %+v amb %+v", hits, amb)
	}
	if _, amb := Calls(view, "A", "", 0, "in", 1); len(amb) != 0 {
		t.Fatal(amb)
	}
	view.Symbols = append(view.Symbols, store.Symbol{ID: ID(1, 4), FileID: 1, Name: "A", Kind: "func", StartLine: 4})
	hits, amb = Calls(view, "A", "", 0, "in", 1)
	if len(hits) != 0 || len(amb) != 2 {
		t.Fatalf("hits %+v amb %d", hits, len(amb))
	}
}

func TestUnparsedFileDoesNotUseTheOutline(t *testing.T) {
	src := []byte("func Foo() {}\n")
	syms, edges, failed := FromTags(1, "a.go", src, nil, false, false)
	if !failed || len(edges) != 0 || len(syms) != 1 || syms[0].Kind != "file" {
		t.Fatalf("failed %v syms %+v edges %+v", failed, syms, edges)
	}
	syms, edges, failed = FromTags(1, "a.go", src, nil, false, true)
	if failed || len(edges) != 0 || len(syms) != 1 {
		t.Fatalf("missing tags %+v %+v %v", syms, edges, failed)
	}
}

func TestDeclLineIgnoresCMentionAndJvmSubstring(t *testing.T) {
	if DeclLine("a.c", "return foo();", "foo") {
		t.Fatal("return foo() is a mention")
	}
	if !DeclLine("a.c", "int foo(void)", "foo") {
		t.Fatal("int foo(void) declares foo")
	}
	if DeclLine("A.java", "void publication()", "publication") {
		t.Fatal("publication is not an access modifier")
	}
	if !DeclLine("A.java", "public void publication()", "publication") {
		t.Fatal("public method")
	}
}

func TestNestedDefinitionContainsItsParent(t *testing.T) {
	caps := []Capture{
		{Match: 0, Name: "definition.class", Text: "class Foo { void bar() {} }", StartLine: 1, EndLine: 1, StartByte: 0, EndByte: 28},
		{Match: 0, Name: "name", Text: "Foo", StartLine: 1, EndLine: 1, StartByte: 6, EndByte: 9},
		{Match: 1, Name: "definition.method", Text: "void bar()", StartLine: 1, EndLine: 1, StartByte: 12, EndByte: 22},
		{Match: 1, Name: "name", Text: "bar", StartLine: 1, EndLine: 1, StartByte: 17, EndByte: 20},
	}
	_, edges, failed := FromTags(1, "A.java", []byte("class Foo { void bar() {} }\n"), caps, true, true)
	if failed {
		t.Fatal(failed)
	}
	var nested bool
	for _, edge := range edges {
		if edge.Kind == "contains" && edge.From == ID(1, 1) && edge.To == ID(1, 2) {
			nested = true
		}
	}
	if !nested {
		t.Fatalf("edges %+v", edges)
	}
}

func TestEnclosingSkipsTheRegexOutline(t *testing.T) {
	syms := []store.Symbol{
		{ID: ID(1, 1), FileID: 1, Kind: "func", StartLine: 3, EndLine: 4, SpanKnown: false},
		{ID: ID(1, 2), FileID: 1, Kind: "func", StartLine: 3, EndLine: 5, SpanKnown: true},
		{ID: ID(1, 3), FileID: 1, Kind: "method", StartLine: 4, EndLine: 4, SpanKnown: true},
	}
	if got := Enclosing(syms, 1, 4); got != ID(1, 3) {
		t.Fatalf("tightest %d", got)
	}
	if got := Enclosing(syms, 1, 3); got != ID(1, 2) {
		t.Fatalf("outer %d", got)
	}
}

func TestRankFilesIsBitwiseDeterministic(t *testing.T) {
	view := &store.Snapshot{
		Files: []store.FileRecord{
			{ID: 1, Path: "f1.go"}, {ID: 2, Path: "f2.go"}, {ID: 3, Path: "f3.go"},
			{ID: 4, Path: "f4.go"}, {ID: 5, Path: "f5.go"}, {ID: 6, Path: "f6.go"},
			{ID: 7, Path: "f7.go"}, {ID: 8, Path: "f8.go"},
		},
		Edges: []store.Edge{
			{Kind: "calls", From: ID(1, 1), To: ID(2, 1)},
			{Kind: "calls", From: ID(1, 1), To: ID(3, 1)},
			{Kind: "calls", From: ID(2, 1), To: ID(4, 1)},
			{Kind: "calls", From: ID(3, 1), To: ID(4, 1)},
			{Kind: "calls", From: ID(5, 1), To: ID(6, 1)},
			{Kind: "calls", From: ID(6, 1), To: ID(7, 1)},
			{Kind: "calls", From: ID(7, 1), To: ID(5, 1)},
			{Kind: "imports", From: ID(4, 0), To: ID(8, 0)},
		},
	}
	seeds := map[uint32]float64{1: 10, 5: 10}
	baseline := RankFiles(view, seeds)
	for run := 0; run < 50; run++ {
		got := RankFiles(view, seeds)
		for _, f := range view.Files {
			if math.Float64bits(got[f.ID]) != math.Float64bits(baseline[f.ID]) {
				t.Fatalf("run %d file %d rank bits differed: %x vs %x", run, f.ID, math.Float64bits(got[f.ID]), math.Float64bits(baseline[f.ID]))
			}
		}
	}
}
