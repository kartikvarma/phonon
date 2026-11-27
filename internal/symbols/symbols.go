// Package symbols extracts names, resolves relative references, and answers
// define, callers, and map.
package symbols

import (
	"bytes"
	"math"
	"path"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"phonon/internal/fuzzy"
	"phonon/internal/store"
)

// ID packs a file id and a local id. Local 0 is the file container.
func ID(fileID, local uint32) uint64 {
	return uint64(fileID)<<32 | uint64(local)
}

// Capture is one tags.scm capture. Name has no leading @.
type Capture struct {
	Match     int
	Name      string
	Text      string
	StartLine int
	EndLine   int
	StartByte int
	EndByte   int
}

var skipWord = map[string]bool{
	"if": true, "for": true, "while": true, "switch": true,
	"return": true, "else": true, "catch": true,
}

var (
	goFunc  = regexp.MustCompile(`^\s*func\s+(?:\(([^)]*)\)\s*)?([A-Za-z_][A-Za-z0-9_]*)\b`)
	goType  = regexp.MustCompile(`^\s*type\s+([A-Za-z_][A-Za-z0-9_]*)\b`)
	goVar   = regexp.MustCompile(`^(?:var|const)\s+([A-Za-z_][A-Za-z0-9_]*)\b`)
	pyDef   = regexp.MustCompile(`^\s*(?:async\s+)?def\s+([A-Za-z_][A-Za-z0-9_]*)\b`)
	pyClass = regexp.MustCompile(`^\s*class\s+([A-Za-z_][A-Za-z0-9_]*)\b`)
	jsFunc  = regexp.MustCompile(`^\s*(?:export\s+)?(?:default\s+)?(?:async\s+)?function\s+([A-Za-z_$][\w$]*)\b`)
	jsClass = regexp.MustCompile(`^\s*(?:export\s+)?(?:default\s+)?class\s+([A-Za-z_$][\w$]*)\b`)
	jsFace  = regexp.MustCompile(`^\s*(?:export\s+)?interface\s+([A-Za-z_$][\w$]*)\b`)
	jsType  = regexp.MustCompile(`^\s*(?:export\s+)?type\s+([A-Za-z_$][\w$]*)\b`)
	jsEnum  = regexp.MustCompile(`^\s*(?:export\s+)?enum\s+([A-Za-z_$][\w$]*)\b`)
	jsLet   = regexp.MustCompile(`^\s*(?:export\s+)?(?:const|let)\s+([A-Za-z_$][\w$]*)\s*=\s*(?:async\s+)?(?:function\b|\([^;]*\)\s*=>|[A-Za-z_$][\w$]*\s*=>)`)
	rsDecl  = regexp.MustCompile(`^\s*(?:pub(?:\([^)]*\))?\s+)?(?:async\s+)?(?:unsafe\s+)?(?:fn|struct|enum|trait|mod|type)\s+([A-Za-z_][A-Za-z0-9_]*)\b`)
	rsImpl  = regexp.MustCompile(`^\s*(?:unsafe\s+)?impl(?:<[^>]*>)?\s+(?:[A-Za-z_][A-Za-z0-9_]*\s+for\s+)?([A-Za-z_][A-Za-z0-9_]*)\b`)
	jvmType = regexp.MustCompile(`^\s*(?:(?:public|private|protected|internal|abstract|final|open|data|sealed|static|partial)\s+)*(class|interface|enum|record|object|trait|struct)\s+([A-Za-z_][A-Za-z0-9_]*)\b`)
	cAgg    = regexp.MustCompile(`^\s*(struct|enum|class)\s+([A-Za-z_][A-Za-z0-9_]*)\b`)
	cDef    = regexp.MustCompile(`^\s*#\s*define\s+([A-Za-z_][A-Za-z0-9_]*)\b`)
	cFunc   = regexp.MustCompile(`^\s*(?:[\w*]+\s+)+([A-Za-z_][A-Za-z0-9_]*)\s*\(`)
	rbDef   = regexp.MustCompile(`^\s*def\s+(?:self\.)?([A-Za-z_][A-Za-z0-9_]*[!?=]?)`)
	rbClass = regexp.MustCompile(`^\s*class\s+([A-Za-z_][A-Za-z0-9_]*)\b`)
	rbMod   = regexp.MustCompile(`^\s*module\s+([A-Za-z_][A-Za-z0-9_]*)\b`)
	otherKw = regexp.MustCompile(`^\s*(func|function|def|class|struct|interface|enum|fn)\s+([A-Za-z_][A-Za-z0-9_]*)\b`)
)

type named struct {
	name string
	kind string
}

// DeclLine reports whether line declares ident. A later mention of ident is false.
func DeclLine(filePath, line, ident string) bool {
	if ident == "" || len(line) > 500 {
		return false
	}
	for _, d := range declarations(filePath, line) {
		if d.name == ident {
			return true
		}
	}
	return false
}

// Outline records single-line names and contains edges. It records no call edges.
func Outline(fileID uint32, filePath string, src []byte) ([]store.Symbol, []store.Edge) {
	syms := []store.Symbol{container(fileID, filePath, 1, false)}
	edges := []store.Edge{}
	local := uint32(1)
	lineNo := 1
	start := 0
	for start <= len(src) {
		end := start
		for end < len(src) && src[end] != '\n' {
			end++
		}
		if end-start <= 500 {
			text := string(src[start:end])
			for _, d := range declarations(filePath, text) {
				if skipWord[d.name] {
					continue
				}
				sym := store.Symbol{
					ID: ID(fileID, local), FileID: fileID, Name: d.name, Kind: d.kind,
					StartLine: lineNo, EndLine: lineNo, Sig: signature(text), SpanKnown: false,
				}
				syms = append(syms, sym)
				edges = append(edges, store.Edge{Kind: "contains", From: ID(fileID, 0), To: sym.ID, Confidence: "extracted"})
				local++
			}
		}
		if end >= len(src) {
			break
		}
		start = end + 1
		lineNo++
	}
	return syms, edges
}

// FromTags turns tags.scm captures into symbols and unresolved edges.
// parsed false yields the container only and failed true. Missing tags yield the container only.
func FromTags(fileID uint32, filePath string, src []byte, caps []Capture, hasTags, parsed bool) ([]store.Symbol, []store.Edge, bool) {
	if !parsed {
		return []store.Symbol{container(fileID, filePath, 1, false)}, nil, true
	}
	endLine := 1
	if len(src) > 0 {
		endLine = 1 + bytes.Count(src, []byte{'\n'})
		if src[len(src)-1] == '\n' && endLine > 1 {
			endLine--
		}
	}
	syms := []store.Symbol{container(fileID, filePath, endLine, true)}
	if !hasTags {
		return syms, nil, false
	}
	type one struct {
		kind, name, text string
		line, end        int
		b0, b1           int
		call, imp, impl  bool
		ref              string
	}
	grouped := map[int]*one{}
	order := []int{}
	for _, cap := range caps {
		item := grouped[cap.Match]
		if item == nil {
			item = &one{line: cap.StartLine, end: cap.EndLine, b0: cap.StartByte, b1: cap.EndByte}
			grouped[cap.Match] = item
			order = append(order, cap.Match)
		}
		if cap.StartByte < item.b0 {
			item.b0 = cap.StartByte
		}
		if cap.EndByte > item.b1 {
			item.b1 = cap.EndByte
		}
		switch {
		case cap.Name == "name" || strings.HasPrefix(cap.Name, "name."):
			item.name = strings.TrimSpace(cap.Text)
		case strings.HasPrefix(cap.Name, "definition."):
			item.kind = definitionKind(cap.Name)
			item.text = cap.Text
			item.line = cap.StartLine
			item.end = cap.EndLine
			if cap.Name == "definition.module" {
				item.imp = true
				item.ref = strings.Trim(strings.TrimSpace(cap.Text), `"'`)
			}
		case cap.Name == "reference.call":
			item.call = true
			if item.ref == "" {
				item.ref = strings.TrimSpace(cap.Text)
			}
		case cap.Name == "reference.import":
			item.imp = true
			item.ref = strings.Trim(strings.TrimSpace(cap.Text), `"'`)
		case cap.Name == "reference.implementation":
			item.impl = true
			item.ref = strings.TrimSpace(cap.Text)
		}
	}
	var spans []byteSpan
	local := uint32(1)
	var edges []store.Edge
	for _, id := range order {
		item := grouped[id]
		if item.kind == "" {
			continue
		}
		name := item.name
		if name == "" {
			name = item.ref
		}
		if name == "" || skipWord[name] {
			continue
		}
		if item.line < 1 {
			item.line = 1
		}
		if item.end < item.line {
			item.end = item.line
		}
		sym := store.Symbol{
			ID: ID(fileID, local), FileID: fileID, Name: name, Kind: item.kind,
			StartLine: item.line, EndLine: item.end, Sig: signature(firstLine(item.text)), SpanKnown: true,
		}
		syms = append(syms, sym)
		edges = append(edges, store.Edge{Kind: "contains", From: ID(fileID, 0), To: sym.ID, Confidence: "extracted"})
		spans = append(spans, byteSpan{id: sym.ID, b0: item.b0, b1: item.b1})
		local++
		if item.imp && item.ref != "" {
			edges = append(edges, store.Edge{Kind: "imports", From: sym.ID, To: 0, Confidence: "inferred", Unresolved: item.ref})
		}
	}
	for _, sp := range spans {
		if parent := enclosing(spans, sp.b0, sp.b1, sp.id); parent != 0 {
			edges = append(edges, store.Edge{Kind: "contains", From: parent, To: sp.id, Confidence: "extracted"})
		}
	}
	for _, id := range order {
		item := grouped[id]
		if item.kind != "" {
			continue
		}
		from := enclosing(spans, item.b0, item.b1, 0)
		if from == 0 {
			from = ID(fileID, 0)
		}
		if item.call {
			name := callee(item.name)
			if name == "" {
				name = callee(item.ref)
			}
			if name == "" || skipWord[name] {
				continue
			}
			edges = append(edges, store.Edge{Kind: "calls", From: from, To: 0, Confidence: "inferred", Unresolved: name})
		}
		if item.imp && item.ref != "" {
			edges = append(edges, store.Edge{Kind: "imports", From: from, To: 0, Confidence: "inferred", Unresolved: item.ref})
		}
		if item.impl {
			name := callee(item.name)
			if name == "" {
				name = callee(item.ref)
			}
			if name == "" {
				continue
			}
			edges = append(edges, store.Edge{Kind: "implements", From: from, To: 0, Confidence: "inferred", Unresolved: name})
		}
	}
	return syms, edges, false
}

type byteSpan struct {
	id     uint64
	b0, b1 int
}

func enclosing(spans []byteSpan, b0, b1 int, skip uint64) uint64 {
	best := uint64(0)
	bestSize := int(^uint(0) >> 1)
	for _, sp := range spans {
		if sp.id == skip {
			continue
		}
		if sp.b0 <= b0 && b1 <= sp.b1 && sp.b1 >= sp.b0 {
			size := sp.b1 - sp.b0
			if size < bestSize {
				best = sp.id
				bestSize = size
			}
		}
	}
	return best
}

func container(fileID uint32, filePath string, endLine int, known bool) store.Symbol {
	if endLine < 1 {
		endLine = 1
	}
	return store.Symbol{
		ID: ID(fileID, 0), FileID: fileID, Name: baseName(filePath), Kind: "file",
		StartLine: 1, EndLine: endLine, Sig: baseName(filePath), SpanKnown: known,
	}
}

func definitionKind(capture string) string {
	suffix := strings.TrimPrefix(capture, "definition.")
	switch suffix {
	case "function":
		return "func"
	case "method":
		return "method"
	case "class":
		return "class"
	case "interface":
		return "interface"
	case "module":
		return "module"
	default:
		return suffix
	}
}

func callee(name string) string {
	name = strings.TrimSpace(name)
	if i := strings.LastIndex(name, "."); i >= 0 {
		name = name[i+1:]
	}
	return strings.TrimSpace(name)
}

func signature(line string) string {
	line = strings.TrimSpace(line)
	if utf8.RuneCountInString(line) <= 200 {
		return line
	}
	r := []rune(line)
	return string(r[:200])
}

func firstLine(text string) string {
	line, _, _ := strings.Cut(text, "\n")
	return line
}

func baseName(p string) string {
	return path.Base(p)
}

func declarations(filePath, line string) []named {
	if strings.TrimSpace(line) == "" {
		return nil
	}
	var out []named
	add := func(name, kind string) {
		if name != "" && !skipWord[name] {
			out = append(out, named{name: name, kind: kind})
		}
	}
	switch family(filePath) {
	case "go":
		if m := goFunc.FindStringSubmatch(line); m != nil {
			kind := "func"
			if m[1] != "" {
				kind = "method"
			}
			add(m[2], kind)
		}
		if m := goType.FindStringSubmatch(line); m != nil {
			add(m[1], "type")
		}
		if m := goVar.FindStringSubmatch(line); m != nil {
			kind := "var"
			if strings.HasPrefix(strings.TrimSpace(line), "const") {
				kind = "const"
			}
			add(m[1], kind)
		}
	case "python":
		if m := pyDef.FindStringSubmatch(line); m != nil {
			add(m[1], "func")
		}
		if m := pyClass.FindStringSubmatch(line); m != nil {
			add(m[1], "class")
		}
	case "js":
		if m := jsFunc.FindStringSubmatch(line); m != nil {
			add(m[1], "func")
		}
		if m := jsClass.FindStringSubmatch(line); m != nil {
			add(m[1], "class")
		}
		if m := jsFace.FindStringSubmatch(line); m != nil {
			add(m[1], "interface")
		}
		if m := jsType.FindStringSubmatch(line); m != nil {
			add(m[1], "type")
		}
		if m := jsEnum.FindStringSubmatch(line); m != nil {
			add(m[1], "enum")
		}
		if m := jsLet.FindStringSubmatch(line); m != nil {
			add(m[1], "func")
		}
	case "rust":
		if m := rsDecl.FindStringSubmatch(line); m != nil {
			kind := "fn"
			switch {
			case strings.Contains(line, "struct "):
				kind = "struct"
			case strings.Contains(line, "enum "):
				kind = "enum"
			case strings.Contains(line, "trait "):
				kind = "trait"
			case strings.Contains(line, " mod ") || strings.HasPrefix(strings.TrimSpace(line), "mod "):
				kind = "module"
			case strings.Contains(line, "type "):
				kind = "type"
			default:
				kind = "func"
			}
			add(m[1], kind)
		}
		if m := rsImpl.FindStringSubmatch(line); m != nil && strings.Contains(line, "impl") {
			add(m[1], "impl")
		}
	case "jvm":
		if m := jvmType.FindStringSubmatch(line); m != nil {
			add(m[2], m[1])
			break
		}
		if name, ok := jvmMethod(line); ok {
			add(name, "method")
		}
	case "c":
		if m := cAgg.FindStringSubmatch(line); m != nil {
			add(m[2], m[1])
		}
		if m := cDef.FindStringSubmatch(line); m != nil {
			add(m[1], "define")
		}
		if m := cFunc.FindStringSubmatch(line); m != nil && !leadingKeyword(line) {
			add(m[1], "func")
		}
	case "ruby":
		if m := rbDef.FindStringSubmatch(line); m != nil {
			add(m[1], "func")
		}
		if m := rbClass.FindStringSubmatch(line); m != nil {
			add(m[1], "class")
		}
		if m := rbMod.FindStringSubmatch(line); m != nil {
			add(m[1], "module")
		}
	default:
		if m := otherKw.FindStringSubmatch(line); m != nil {
			kind := m[1]
			if kind == "function" || kind == "fn" || kind == "def" || kind == "func" {
				kind = "func"
			}
			add(m[2], kind)
		}
	}
	return out
}

func jvmMethod(line string) (string, bool) {
	if !wordHas(line, "public") && !wordHas(line, "private") && !wordHas(line, "protected") && !wordHas(line, "internal") {
		return "", false
	}
	i := strings.IndexByte(line, '(')
	if i < 0 {
		return "", false
	}
	fields := strings.Fields(line[:i])
	if len(fields) == 0 {
		return "", false
	}
	name := fields[len(fields)-1]
	if j := strings.IndexByte(name, '<'); j >= 0 {
		name = name[:j]
	}
	name = strings.Trim(name, "*&")
	if name == "" || skipWord[name] {
		return "", false
	}
	for _, r := range name {
		if r != '_' && (r < 'A' || r > 'Z') && (r < 'a' || r > 'z') && (r < '0' || r > '9') {
			return "", false
		}
	}
	return name, true
}

func wordHas(line, word string) bool {
	for _, field := range strings.Fields(line) {
		if field == word {
			return true
		}
	}
	return false
}

func leadingKeyword(line string) bool {
	fields := strings.Fields(line)
	return len(fields) > 0 && skipWord[fields[0]]
}

func family(filePath string) string {
	switch strings.ToLower(path.Ext(filePath)) {
	case ".go":
		return "go"
	case ".py", ".pyi":
		return "python"
	case ".js", ".jsx", ".mjs", ".cjs", ".ts", ".tsx":
		return "js"
	case ".rs":
		return "rust"
	case ".java", ".kt", ".kts", ".scala", ".cs":
		return "jvm"
	case ".c", ".h", ".cc", ".cpp", ".cxx", ".hpp", ".hh":
		return "c"
	case ".rb":
		return "ruby"
	default:
		return "other"
	}
}

// Resolve turns relative ./ and ../ imports, and unique call or heritage names,
// into extracted edges. Zero or many candidates stay unresolved.
func Resolve(files []store.FileRecord, syms []store.Symbol, edges []store.Edge) []store.Edge {
	pathOf := make(map[uint32]string, len(files))
	byPath := make(map[string]uint32, len(files))
	for _, file := range files {
		pathOf[file.ID] = file.Path
		byPath[file.Path] = file.ID
	}
	byFile := map[uint32][]store.Symbol{}
	byID := map[uint64]store.Symbol{}
	for _, sym := range syms {
		byID[sym.ID] = sym
		byFile[sym.FileID] = append(byFile[sym.FileID], sym)
	}
	out := append([]store.Edge(nil), edges...)
	imported := map[uint32]map[uint32]bool{}
	for i, edge := range out {
		if edge.Kind != "imports" || edge.To != 0 {
			continue
		}
		from, ok := byID[edge.From]
		if !ok {
			continue
		}
		target, unique := resolveImport(pathOf[from.FileID], edge.Unresolved, byPath)
		if !unique {
			continue
		}
		out[i].To = ID(target, 0)
		out[i].Confidence = "extracted"
		if imported[from.FileID] == nil {
			imported[from.FileID] = map[uint32]bool{}
		}
		imported[from.FileID][target] = true
	}
	for i, edge := range out {
		if edge.To != 0 || (edge.Kind != "calls" && edge.Kind != "implements" && edge.Kind != "extends") {
			continue
		}
		from, ok := byID[edge.From]
		if !ok {
			continue
		}
		if id, ok := uniqueName(byFile[from.FileID], edge.Unresolved); ok {
			out[i].To = id
			out[i].Confidence = "extracted"
			continue
		}
		if id, ok := uniqueNameInFiles(byFile, imported[from.FileID], edge.Unresolved); ok {
			out[i].To = id
			out[i].Confidence = "extracted"
		}
	}
	return out
}

func uniqueName(syms []store.Symbol, name string) (uint64, bool) {
	var id uint64
	n := 0
	for _, sym := range syms {
		if sym.Kind == "file" || sym.Name != name {
			continue
		}
		n++
		id = sym.ID
	}
	if n != 1 {
		return 0, false
	}
	return id, true
}

func uniqueNameInFiles(byFile map[uint32][]store.Symbol, files map[uint32]bool, name string) (uint64, bool) {
	if len(files) == 0 {
		return 0, false
	}
	var id uint64
	n := 0
	for fileID := range files {
		for _, sym := range byFile[fileID] {
			if sym.Kind == "file" || sym.Name != name {
				continue
			}
			n++
			if n > 1 {
				return 0, false
			}
			id = sym.ID
		}
	}
	if n != 1 {
		return 0, false
	}
	return id, true
}

func resolveImport(fromPath, text string, byPath map[string]uint32) (uint32, bool) {
	text = strings.TrimSpace(text)
	text = strings.Trim(text, `"'`)
	if !strings.HasPrefix(text, "./") && !strings.HasPrefix(text, "../") {
		return 0, false
	}
	dir := path.Dir(fromPath)
	if dir == "." {
		dir = ""
	}
	joined := path.Clean(path.Join(dir, text))
	if joined == ".." || strings.HasPrefix(joined, "../") {
		return 0, false
	}
	var hits []uint32
	add := func(p string) {
		if id, ok := byPath[p]; ok {
			hits = append(hits, id)
		}
	}
	if path.Ext(joined) != "" {
		add(joined)
	} else {
		for _, ext := range languageExts(fromPath) {
			add(joined + ext)
		}
	}
	if len(hits) == 0 {
		return 0, false
	}
	uniq := map[uint32]struct{}{}
	var one uint32
	for _, id := range hits {
		uniq[id] = struct{}{}
		one = id
	}
	if len(uniq) != 1 {
		return 0, false
	}
	return one, true
}

// Define returns every symbol whose name equals query, path order then line order.
func Define(view *store.Snapshot, name string) []store.Symbol {
	if view == nil || strings.TrimSpace(name) == "" {
		return nil
	}
	pathOf := filePaths(view)
	var got []store.Symbol
	for _, sym := range view.Symbols {
		if sym.Name == name {
			got = append(got, sym)
		}
	}
	sort.Slice(got, func(i, j int) bool {
		pi, pj := pathOf[got[i].FileID], pathOf[got[j].FileID]
		if pi != pj {
			return pi < pj
		}
		if got[i].StartLine != got[j].StartLine {
			return got[i].StartLine < got[j].StartLine
		}
		return got[i].ID < got[j].ID
	})
	return got
}

// Call is one symbol reached by a calls edge.
type Call struct {
	Path  string
	Line  int
	Name  string
	Kind  string
	Depth int
}

// Calls walks calls edges. Several name matches return them as ambiguous and no edges.
// depth defaults to 1 and caps at 2. direction "out" walks edges that leave the symbol.
func Calls(view *store.Snapshot, name, filePath string, line int, direction string, depth int) (hits []Call, ambiguous []store.Symbol) {
	if view == nil || strings.TrimSpace(name) == "" {
		return nil, nil
	}
	matches := Define(view, name)
	if filePath != "" || line > 0 {
		pathOf := filePaths(view)
		var kept []store.Symbol
		for _, sym := range matches {
			if filePath != "" && pathOf[sym.FileID] != filePath {
				continue
			}
			if line > 0 && !lineHits(sym, line) {
				continue
			}
			kept = append(kept, sym)
		}
		matches = kept
	}
	if len(matches) != 1 {
		if len(matches) > 1 {
			return nil, matches
		}
		return nil, nil
	}
	if depth < 1 {
		depth = 1
	}
	if depth > 2 {
		depth = 2
	}
	if direction != "out" {
		direction = "in"
	}
	return walkCalls(view, matches[0], direction, depth), nil
}

func lineHits(sym store.Symbol, line int) bool {
	if sym.StartLine == line {
		return true
	}
	return sym.SpanKnown && line >= sym.StartLine && line <= sym.EndLine
}

func walkCalls(view *store.Snapshot, start store.Symbol, direction string, depth int) []Call {
	byID := make(map[uint64]store.Symbol, len(view.Symbols))
	for _, sym := range view.Symbols {
		byID[sym.ID] = sym
	}
	adj := make(map[uint64][]uint64)
	for _, edge := range view.Edges {
		if edge.Kind != "calls" || edge.To == 0 {
			continue
		}
		if direction == "out" {
			adj[edge.From] = append(adj[edge.From], edge.To)
		} else {
			adj[edge.To] = append(adj[edge.To], edge.From)
		}
	}
	pathOf := filePaths(view)
	seen := map[uint64]bool{start.ID: true}
	cur := []uint64{start.ID}
	var hits []Call
	for d := 1; d <= depth; d++ {
		var next []uint64
		for _, id := range cur {
			for _, other := range adj[id] {
				if other == start.ID || seen[other] {
					continue
				}
				sym, ok := byID[other]
				if !ok {
					continue
				}
				seen[other] = true
				hits = append(hits, Call{
					Path: pathOf[sym.FileID], Line: sym.StartLine, Name: sym.Name, Kind: sym.Kind, Depth: d,
				})
				next = append(next, other)
			}
		}
		cur = next
	}
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].Path != hits[j].Path {
			return hits[i].Path < hits[j].Path
		}
		if hits[i].Line != hits[j].Line {
			return hits[i].Line < hits[j].Line
		}
		return hits[i].Name < hits[j].Name
	})
	return hits
}

// Map renders signature lines of the highest-ranked files until budget tokens are spent.
// One token is four UTF-8 bytes, rounded up per line. An empty query returns no lines.
func Map(view *store.Snapshot, query string, budget int) []string {
	lines, _ := MapSymbols(view, query, budget)
	return lines
}

// MapSymbols behaves like Map and also returns the corresponding symbol records.
func MapSymbols(view *store.Snapshot, query string, budget int) ([]string, []store.Symbol) {
	return MapSymbolsWith(view, query, budget, nil)
}

// RankFiles computes Personalized PageRank over resolved calls and imports edges
// using the supplied per-file seed weights (defaulting unlisted files to 1).
func RankFiles(view *store.Snapshot, seeds map[uint32]float64) map[uint32]float64 {
	if view == nil {
		return map[uint32]float64{}
	}
	personal := make(map[uint32]float64, len(view.Files))
	for _, file := range view.Files {
		w := 1.0
		if sw, ok := seeds[file.ID]; ok {
			w = sw
		}
		personal[file.ID] = w
	}
	weight := map[[2]uint32]float64{}
	for _, edge := range view.Edges {
		if edge.To == 0 || (edge.Kind != "calls" && edge.Kind != "imports") {
			continue
		}
		from := uint32(edge.From >> 32)
		to := uint32(edge.To >> 32)
		if from == 0 || to == 0 || from == to {
			continue
		}
		weight[[2]uint32{from, to}]++
	}
	for key, n := range weight {
		weight[key] = math.Sqrt(n)
	}
	return pageRank(personal, weight)
}

// MapSymbolsWith behaves like MapSymbols but measures each signature's token
// cost using count when non-nil (falling back to 4 bytes/token when nil).
func MapSymbolsWith(view *store.Snapshot, query string, budget int, count func(string) int) ([]string, []store.Symbol) {
	if view == nil || strings.TrimSpace(query) == "" {
		return nil, nil
	}
	if budget <= 0 {
		budget = 1024
	}
	if budget > 8192 {
		budget = 8192
	}
	terms := map[string]bool{}
	for _, term := range strings.Fields(query) {
		terms[term] = true
	}
	seeds := map[uint32]float64{}
	for _, sym := range view.Symbols {
		if sym.Kind != "file" && terms[sym.Name] {
			seeds[sym.FileID] = 10
		}
	}
	rank := RankFiles(view, seeds)
	pathOf := filePaths(view)
	ids := make([]uint32, 0, len(view.Files))
	for _, file := range view.Files {
		ids = append(ids, file.ID)
	}
	sort.Slice(ids, func(i, j int) bool {
		if rank[ids[i]] != rank[ids[j]] {
			return rank[ids[i]] > rank[ids[j]]
		}
		return pathOf[ids[i]] < pathOf[ids[j]]
	})
	byFile := map[uint32][]store.Symbol{}
	for _, sym := range view.Symbols {
		if sym.Kind == "file" || sym.Sig == "" {
			continue
		}
		byFile[sym.FileID] = append(byFile[sym.FileID], sym)
	}
	used := 0
	var lines []string
	var syms []store.Symbol
	for _, id := range ids {
		sigs := byFile[id]
		sort.SliceStable(sigs, func(i, j int) bool {
			ni, nj := terms[sigs[i].Name], terms[sigs[j].Name]
			if ni != nj {
				return ni
			}
			return sigs[i].StartLine < sigs[j].StartLine
		})
		for _, sym := range sigs {
			var cost int
			if count != nil {
				cost = count(sym.Sig)
			} else {
				cost = (len(sym.Sig) + 3) / 4
			}
			if cost < 1 {
				cost = 1
			}
			if used+cost > budget {
				return lines, syms
			}
			lines = append(lines, sym.Sig)
			syms = append(syms, sym)
			used += cost
		}
	}
	return lines, syms
}

func pageRank(personal map[uint32]float64, weight map[[2]uint32]float64) map[uint32]float64 {
	nodes := make([]uint32, 0, len(personal))
	for id := range personal {
		nodes = append(nodes, id)
	}
	sort.Slice(nodes, func(i, j int) bool { return nodes[i] < nodes[j] })

	sum := 0.0
	for _, id := range nodes {
		sum += personal[id]
	}
	if sum == 0 {
		return map[uint32]float64{}
	}
	p := make(map[uint32]float64, len(nodes))
	for _, id := range nodes {
		p[id] = personal[id] / sum
	}

	edges := make([][2]uint32, 0, len(weight))
	for key := range weight {
		edges = append(edges, key)
	}
	sort.Slice(edges, func(i, j int) bool {
		if edges[i][0] != edges[j][0] {
			return edges[i][0] < edges[j][0]
		}
		return edges[i][1] < edges[j][1]
	})

	out := map[uint32]float64{}
	for _, key := range edges {
		out[key[0]] += weight[key]
	}
	rank := make(map[uint32]float64, len(nodes))
	for _, id := range nodes {
		rank[id] = p[id]
	}
	const damp = 0.85
	for step := 0; step < 20; step++ {
		next := make(map[uint32]float64, len(nodes))
		dangling := 0.0
		for _, id := range nodes {
			next[id] = (1 - damp) * p[id]
			if out[id] == 0 {
				dangling += rank[id]
			}
		}
		for _, key := range edges {
			if out[key[0]] == 0 {
				continue
			}
			next[key[1]] += damp * rank[key[0]] * weight[key] / out[key[0]]
		}
		for _, id := range nodes {
			next[id] += damp * dangling * p[id]
		}
		rank = next
	}
	return rank
}

// FindSymbols ranks declaration names with the path scorer.
func FindSymbols(view *store.Snapshot, query string, limit int) []fuzzy.Hit {
	if view == nil || strings.TrimSpace(query) == "" {
		return nil
	}
	if limit < 1 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	pathOf := filePaths(view)
	var hits []fuzzy.Hit
	for _, sym := range view.Symbols {
		if sym.Kind == "file" {
			continue
		}
		score, ok := fuzzy.Match(sym.Name, query)
		if !ok {
			continue
		}
		hits = append(hits, fuzzy.Hit{
			Kind: sym.Kind, Path: pathOf[sym.FileID], Name: sym.Name, Line: sym.StartLine, Score: score,
		})
	}
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].Score != hits[j].Score {
			return hits[i].Score > hits[j].Score
		}
		if hits[i].Path != hits[j].Path {
			return hits[i].Path < hits[j].Path
		}
		return hits[i].Line < hits[j].Line
	})
	if len(hits) > limit {
		hits = hits[:limit]
	}
	return hits
}

// Enclosing returns the tightest spanKnown symbol in fileID whose range contains line.
// A regex outline has no known span, so it returns 0.
func Enclosing(syms []store.Symbol, fileID uint32, line int) uint64 {
	best := uint64(0)
	bestSpan := int(^uint(0) >> 1)
	for _, sym := range syms {
		if sym.FileID != fileID || sym.Kind == "file" || !sym.SpanKnown {
			continue
		}
		if line < sym.StartLine || line > sym.EndLine {
			continue
		}
		span := sym.EndLine - sym.StartLine
		if span < bestSpan {
			best = sym.ID
			bestSpan = span
		}
	}
	return best
}

func filePaths(view *store.Snapshot) map[uint32]string {
	out := make(map[uint32]string, len(view.Files))
	for _, file := range view.Files {
		out[file.ID] = file.Path
	}
	return out
}

func languageExts(filePath string) []string {
	switch family(filePath) {
	case "go":
		return []string{".go"}
	case "python":
		return []string{".py", ".pyi"}
	case "js":
		return []string{".js", ".jsx", ".mjs", ".cjs", ".ts", ".tsx"}
	case "rust":
		return []string{".rs"}
	case "jvm":
		return []string{".java", ".kt", ".kts", ".scala", ".cs"}
	case "c":
		return []string{".c", ".h", ".cc", ".cpp", ".cxx", ".hpp", ".hh"}
	case "ruby":
		return []string{".rb"}
	default:
		ext := strings.ToLower(path.Ext(filePath))
		if ext == "" {
			return nil
		}
		return []string{ext}
	}
}
