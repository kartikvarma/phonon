// Package query is the socket request, the TOON rendering, and the client dial.
package query

import (
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/sys/unix"
)

// MaxFrame is the maximum serialized socket frame payload in bytes (4 MiB).
const MaxFrame = 4 << 20

// Request is one daemon operation. Unused fields are ignored by the handler.
type Request struct {
	Op        string `json:"op"`
	Query     string `json:"query,omitempty"`
	Scope     string `json:"scope,omitempty"`
	Limit     int    `json:"limit,omitempty"`
	Path      string `json:"path,omitempty"`
	Regex     bool   `json:"regex,omitempty"`
	Case      bool   `json:"case,omitempty"`
	Word      bool   `json:"word,omitempty"`
	Glob      string `json:"glob,omitempty"`
	PerFile   int    `json:"per_file,omitempty"`
	Partial   bool   `json:"partial,omitempty"`
	Line      int    `json:"line,omitempty"`
	Depth     int    `json:"depth,omitempty"`
	Budget    int    `json:"budget,omitempty"`
	Direction string `json:"direction,omitempty"`
	Tokenizer string `json:"tokenizer,omitempty"`
	Prune     bool   `json:"prune,omitempty"`
	Focal     int    `json:"focal,omitempty"`
	Format    string `json:"format,omitempty"`
	DType     string `json:"dtype,omitempty"`
	Semantic  bool   `json:"semantic,omitempty"`
}

// Ref is one symbol row for define, callers, or an ambiguous list.
type Ref struct {
	Path  string `json:"path"`
	Line  int    `json:"line,omitempty"`
	Kind  string `json:"kind,omitempty"`
	Name  string `json:"name,omitempty"`
	Sig   string `json:"sig,omitempty"`
	Depth int    `json:"depth,omitempty"`
}

// Hit is one find or search result.
type Hit struct {
	Path   string `json:"path"`
	Kind   string `json:"kind,omitempty"`
	Name   string `json:"name,omitempty"`
	Line   int    `json:"line"`
	Score  int    `json:"score,omitempty"`
	Pre    string `json:"pre,omitempty"`
	Mid    string `json:"mid,omitempty"`
	Post   string `json:"post,omitempty"`
	Def    bool   `json:"def,omitempty"`
	Symbol uint64 `json:"symbol,omitempty"`
	Cut    bool   `json:"cut,omitempty"`
	Runes  int    `json:"runes,omitempty"`
}

// Status is the indexer line the client shows.
type Status struct {
	Phase          string `json:"phase"`
	Message        string `json:"message"`
	FilesListed    int    `json:"filesListed"`
	FilesIndexed   int    `json:"filesIndexed"`
	FilesSymbolled int    `json:"filesSymbolled"`
	Grammar        string `json:"grammar"`
	Errors         int    `json:"errors,omitempty"`
	Partial        bool   `json:"partial"`
	LoadMs         int64  `json:"loadMs,omitempty"`
	WalkMs         int64  `json:"walkMs,omitempty"`
	TrigramMs      int64  `json:"trigramMs,omitempty"`
	SymbolMs       int64  `json:"symbolMs,omitempty"`
	SaveMs         int64  `json:"saveMs,omitempty"`
	IndexBytes     int64  `json:"indexBytes,omitempty"`
	FilesEmbedded  int    `json:"filesEmbedded,omitempty"`
	ChunksEmbedded int    `json:"chunksEmbedded,omitempty"`
	EmbedMs        int64  `json:"embedMs,omitempty"`
	Accelerator    string `json:"accelerator,omitempty"`
	Provider       string `json:"provider,omitempty"`
	Model          string `json:"model,omitempty"`
}

// Error is a failed operation.
type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// PackFocal is one Tier 1 symbol in a pack result.
type PackFocal struct {
	Path      string `json:"path"`
	Line      int    `json:"line"`
	EndLine   int    `json:"endLine,omitempty"`
	Kind      string `json:"kind"`
	Name      string `json:"name"`
	Tokens    int    `json:"tokens"`
	ChunkHash string `json:"chunkHash,omitempty"`
	Code      string `json:"code"`
}

// PackNeighbor is one Tier 2 1-hop neighbor signature in a pack result.
type PackNeighbor struct {
	Path string `json:"path"`
	Line int    `json:"line"`
	Kind string `json:"kind"`
	Sig  string `json:"sig"`
}

// PackPeripheral is one Tier 3 file summary in a pack result.
type PackPeripheral struct {
	Path    string `json:"path"`
	Symbols string `json:"symbols"`
}

// PackResult is the wire payload for the pack operation.
type PackResult struct {
	TokensUsed int              `json:"tokensUsed"`
	Budget     int              `json:"budget"`
	Tokenizer  string           `json:"tokenizer"`
	Tier1      int              `json:"tier1"`
	Tier2      int              `json:"tier2"`
	Tier3      int              `json:"tier3"`
	Focal      []PackFocal      `json:"focal"`
	Neighbors  []PackNeighbor   `json:"neighbors"`
	Peripheral []PackPeripheral `json:"peripheral"`
}

// TokenSpan maps a contiguous slice of token IDs to a source chunk.
type TokenSpan struct {
	Tier       int    `json:"tier"`
	SymbolID   uint64 `json:"symbolId,omitempty"`
	Path       string `json:"path"`
	StartLine  int    `json:"startLine,omitempty"`
	EndLine    int    `json:"endLine,omitempty"`
	StartToken int    `json:"startToken"`
	EndToken   int    `json:"endToken"`
	ChunkHash  string `json:"chunkHash"`
}

// TokensResult is the wire payload for the tokens operation.
type TokensResult struct {
	Format     string      `json:"format"`
	Tokenizer  string      `json:"tokenizer"`
	Model      string      `json:"model,omitempty"`
	Budget     int         `json:"budget"`
	TokensUsed int         `json:"tokensUsed"`
	IDs        []uint32    `json:"ids"`
	Spans      []TokenSpan `json:"spans"`
	DType      string      `json:"dtype,omitempty"`
	Shape      []uint32    `json:"shape,omitempty"`
	Tensor     []byte      `json:"tensor,omitempty"`
	Scales     []float32   `json:"scales,omitempty"`
	TensorPath string      `json:"tensorPath,omitempty"`
}

// Response is the socket success or failure object.
type Response struct {
	OK        bool          `json:"ok"`
	Partial   bool          `json:"partial"`
	Scanned   bool          `json:"scanned,omitempty"`
	Truncated bool          `json:"truncated"`
	Semantic  bool          `json:"semantic,omitempty"`
	Hits      []Hit         `json:"hits,omitempty"`
	Symbols   []Ref         `json:"symbols,omitempty"`
	Edges     []Ref         `json:"edges,omitempty"`
	Ambiguous []Ref         `json:"ambiguous,omitempty"`
	Lines     []string      `json:"lines,omitempty"`
	Pack      *PackResult   `json:"pack,omitempty"`
	Tokens    *TokensResult `json:"tokens,omitempty"`
	Status    Status        `json:"status"`
	Error     *Error        `json:"error,omitempty"`
}

// WriteFrame writes a 4-byte big-endian length and a JSON payload.
func WriteFrame(w io.Writer, v any) error {
	body, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if len(body) > MaxFrame {
		return fmt.Errorf("frame exceeds %d bytes", MaxFrame)
	}
	var hdr [4]byte
	binary.BigEndian.PutUint32(hdr[:], uint32(len(body)))
	if _, err := w.Write(hdr[:]); err != nil {
		return err
	}
	_, err = w.Write(body)
	return err
}

// ReadFrame reads one length-prefixed JSON payload.
func ReadFrame(r io.Reader, v any) error {
	var hdr [4]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return err
	}
	n := binary.BigEndian.Uint32(hdr[:])
	if n > MaxFrame {
		return fmt.Errorf("frame exceeds %d bytes", MaxFrame)
	}
	body := make([]byte, n)
	if _, err := io.ReadFull(r, body); err != nil {
		return err
	}
	return json.Unmarshal(body, v)
}

// Call dials the daemon for root, starting it when the socket is absent.
func Call(root string, req Request) (Response, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return Response{}, err
	}
	if err := ensure(abs); err != nil {
		return Response{}, err
	}
	conn, err := net.Dial("unix", socketPath(abs))
	if err != nil {
		return Response{}, err
	}
	defer conn.Close()
	if err := WriteFrame(conn, req); err != nil {
		return Response{}, err
	}
	var resp Response
	if err := ReadFrame(conn, &resp); err != nil {
		return Response{}, err
	}
	return resp, nil
}

func ensure(root string) error {
	sock := socketPath(root)
	conn, dialErr := net.Dial("unix", sock)
	if dialErr == nil {
		conn.Close()
		return nil
	}
	removeStalePid(root)
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if strings.HasSuffix(exe, ".test") {
		return fmt.Errorf("daemon socket is absent: %s: %v", sock, dialErr)
	}
	cmd := exec.Command(exe, "daemon", "--root", root)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		conn, err := net.Dial("unix", sock)
		if err == nil {
			conn.Close()
			return nil
		}
		time.Sleep(20 * time.Millisecond)
	}
	return fmt.Errorf("daemon did not start")
}

func socketPath(root string) string {
	return filepath.Join(root, ".phonon", "daemon.sock")
}

// removeStalePid drops a leftover pid file so a dead daemon can be replaced.
// A symlinked state directory is left untouched: Remove would follow it and
// delete daemon.pid in whatever directory the link names.
func removeStalePid(root string) {
	dir := filepath.Join(root, ".phonon")
	info, err := os.Lstat(dir)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return
	}
	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
	if err != nil {
		return
	}
	defer unix.Close(fd)
	_ = unix.Unlinkat(fd, "daemon.pid", 0)
}

// FormatFind renders a find result. fields may include "score".
func FormatFind(resp Response, fields []string) string {
	cols := []string{"path", "kind", "line"}
	for _, field := range fields {
		if field == "score" {
			cols = append(cols, "score")
		}
	}
	rows := make([][]string, len(resp.Hits))
	for i, hit := range resp.Hits {
		row := []string{hit.Path, hit.Kind, fmt.Sprintf("%d", hit.Line)}
		for _, field := range fields {
			if field == "score" {
				row = append(row, fmt.Sprintf("%d", hit.Score))
			}
		}
		rows[i] = row
	}
	var b strings.Builder
	b.WriteString(header(resp))
	fmt.Fprintf(&b, "count: %d\n", len(resp.Hits))
	fmt.Fprintf(&b, "truncated: %t\n", resp.Truncated)
	b.WriteString(table("hits", cols, rows))
	b.WriteString(list("help", []string{"Run `phonon search <query>`"}))
	return b.String()
}

// FormatSearch renders a search result. full adds pre, post, and symbol.
func FormatSearch(resp Response, full bool, fields []string) string {
	if resp.Semantic || semanticShape(resp) {
		return formatSemantic(resp, full, fields)
	}
	extra := map[string]bool{}
	if full {
		extra["pre"] = true
		extra["post"] = true
		extra["symbol"] = true
	}
	for _, field := range fields {
		switch field {
		case "pre", "post", "symbol":
			extra[field] = true
		}
	}
	cols := []string{"path", "line", "def", "mid"}
	for _, name := range []string{"pre", "post", "symbol"} {
		if extra[name] {
			cols = append(cols, name)
		}
	}
	rows := make([][]string, len(resp.Hits))
	for i, hit := range resp.Hits {
		mid := hit.Mid
		if hit.Cut && !full {
			mid = fmt.Sprintf("%s (truncated, %d runes, use --full)", hit.Mid, hit.Runes)
		}
		row := []string{hit.Path, fmt.Sprintf("%d", hit.Line), fmt.Sprintf("%t", hit.Def), mid}
		for _, name := range []string{"pre", "post", "symbol"} {
			if !extra[name] {
				continue
			}
			switch name {
			case "pre":
				row = append(row, hit.Pre)
			case "post":
				row = append(row, hit.Post)
			case "symbol":
				row = append(row, fmt.Sprintf("%d", hit.Symbol))
			}
		}
		rows[i] = row
	}
	var b strings.Builder
	b.WriteString(header(resp))
	fmt.Fprintf(&b, "count: %d\n", len(resp.Hits))
	fmt.Fprintf(&b, "scanned: %t\n", resp.Scanned)
	fmt.Fprintf(&b, "truncated: %t\n", resp.Truncated)
	b.WriteString(table("hits", cols, rows))
	b.WriteString(list("help", []string{"Run `phonon search <query> --glob <pattern>`"}))
	return b.String()
}

func semanticShape(resp Response) bool {
	for _, hit := range resp.Hits {
		if hit.Name != "" {
			return true
		}
	}
	return false
}

func formatSemantic(resp Response, full bool, fields []string) string {
	extra := map[string]bool{}
	if full {
		extra["symbol"] = true
	}
	for _, field := range fields {
		switch field {
		case "pre", "post", "symbol":
			extra[field] = true
		}
	}
	cols := []string{"path", "line", "kind", "name"}
	for _, name := range []string{"pre", "post", "symbol"} {
		if extra[name] {
			cols = append(cols, name)
		}
	}
	rows := make([][]string, len(resp.Hits))
	for i, hit := range resp.Hits {
		row := []string{hit.Path, fmt.Sprintf("%d", hit.Line), hit.Kind, hit.Name}
		for _, name := range []string{"pre", "post", "symbol"} {
			if !extra[name] {
				continue
			}
			switch name {
			case "pre":
				row = append(row, hit.Pre)
			case "post":
				row = append(row, hit.Post)
			case "symbol":
				row = append(row, fmt.Sprintf("%d", hit.Symbol))
			}
		}
		rows[i] = row
	}
	var b strings.Builder
	b.WriteString(header(resp))
	fmt.Fprintf(&b, "count: %d\n", len(resp.Hits))
	fmt.Fprintf(&b, "scanned: %t\n", resp.Scanned)
	fmt.Fprintf(&b, "truncated: %t\n", resp.Truncated)
	b.WriteString(table("hits", cols, rows))
	b.WriteString(list("help", []string{"Run `phonon search <query> --semantic`"}))
	return b.String()
}

// FormatDefine renders one definition, or the ambiguous list when several match.
func FormatDefine(resp Response, name string, fields []string) string {
	cols := []string{"path", "line", "kind", "sig"}
	showName := false
	for _, field := range fields {
		if field == "name" {
			showName = true
			cols = append(cols, "name")
		}
	}
	rowsOf := func(refs []Ref) [][]string {
		rows := make([][]string, len(refs))
		for i, ref := range refs {
			row := []string{ref.Path, fmt.Sprintf("%d", ref.Line), ref.Kind, ref.Sig}
			if showName {
				row = append(row, ref.Name)
			}
			rows[i] = row
		}
		return rows
	}
	var b strings.Builder
	b.WriteString(header(resp))
	if len(resp.Ambiguous) > 0 {
		b.WriteString("count: 0\n")
		b.WriteString(table("ambiguous", []string{"path", "line", "kind", "name"}, refRows(resp.Ambiguous, "path", "line", "kind", "name")))
		b.WriteString(list("help", []string{"Run `phonon callers " + name + " --path <path> --line <line>`"}))
		return b.String()
	}
	fmt.Fprintf(&b, "count: %d\n", len(resp.Symbols))
	b.WriteString(table("symbols", cols, rowsOf(resp.Symbols)))
	b.WriteString(list("help", []string{"Run `phonon callers " + name + "`"}))
	return b.String()
}

func refRows(refs []Ref, cols ...string) [][]string {
	rows := make([][]string, len(refs))
	for i, ref := range refs {
		row := make([]string, len(cols))
		for j, col := range cols {
			switch col {
			case "path":
				row[j] = ref.Path
			case "line":
				row[j] = fmt.Sprintf("%d", ref.Line)
			case "kind":
				row[j] = ref.Kind
			case "name":
				row[j] = ref.Name
			case "sig":
				row[j] = ref.Sig
			case "depth":
				row[j] = fmt.Sprintf("%d", ref.Depth)
			}
		}
		rows[i] = row
	}
	return rows
}

// FormatCallers renders callers or callees. Several matches fill ambiguous and leave edges empty.
func FormatCallers(resp Response, name string, fields []string) string {
	cols := []string{"path", "line", "name"}
	for _, field := range fields {
		if field == "depth" {
			cols = append(cols, "depth")
		}
	}
	var b strings.Builder
	b.WriteString(header(resp))
	if len(resp.Ambiguous) > 0 {
		b.WriteString("count: 0\n")
		b.WriteString(table("ambiguous", []string{"path", "line", "kind", "name"}, refRows(resp.Ambiguous, "path", "line", "kind", "name")))
		b.WriteString(list("help", []string{"Run `phonon callers " + name + " --path <path> --line <line>`"}))
		return b.String()
	}
	fmt.Fprintf(&b, "count: %d\n", len(resp.Edges))
	b.WriteString(table("edges", cols, refRows(resp.Edges, cols...)))
	b.WriteString(list("help", []string{"Run `phonon define <name>`"}))
	return b.String()
}

// FormatMap renders one signature per row, or a symbol table when fields are requested.
func FormatMap(resp Response, fields ...string) string {
	var b strings.Builder
	b.WriteString(header(resp))
	if len(fields) == 0 {
		b.WriteString(list("lines", resp.Lines))
		return b.String()
	}
	cols := mapCols(fields)
	b.WriteString(table("symbols", cols, refRows(resp.Symbols, cols...)))
	return b.String()
}

// FormatPack renders a 3-tier context pack in TOON.
func FormatPack(resp Response, fields []string) string {
	pack := resp.Pack
	if pack == nil {
		pack = &PackResult{}
	}
	var b strings.Builder
	b.WriteString(header(resp))
	fmt.Fprintf(&b, "tokenizer: %s\n", pack.Tokenizer)
	fmt.Fprintf(&b, "tokens: %d/%d\n", pack.TokensUsed, pack.Budget)
	fmt.Fprintf(&b, "tier1: %d\n", pack.Tier1)
	fmt.Fprintf(&b, "tier2: %d\n", pack.Tier2)
	fmt.Fprintf(&b, "tier3: %d\n", pack.Tier3)

	cols := packFocalCols(fields)
	focalRows := make([][]string, len(pack.Focal))
	for i, item := range pack.Focal {
		row := make([]string, len(cols))
		for j, col := range cols {
			switch col {
			case "path":
				row[j] = item.Path
			case "line":
				row[j] = fmt.Sprintf("%d", item.Line)
			case "kind":
				row[j] = item.Kind
			case "name":
				row[j] = item.Name
			case "tokens":
				row[j] = fmt.Sprintf("%d", item.Tokens)
			case "chunk_hash":
				row[j] = item.ChunkHash
			case "code":
				row[j] = item.Code
			}
		}
		focalRows[i] = row
	}
	b.WriteString(toonTable("focal", cols, focalRows))

	neighborRows := make([][]string, len(pack.Neighbors))
	for i, item := range pack.Neighbors {
		neighborRows[i] = []string{item.Path, fmt.Sprintf("%d", item.Line), item.Kind, item.Sig}
	}
	b.WriteString(toonTable("neighbors", []string{"path", "line", "kind", "sig"}, neighborRows))

	periphRows := make([][]string, len(pack.Peripheral))
	for i, item := range pack.Peripheral {
		periphRows[i] = []string{item.Path, item.Symbols}
	}
	b.WriteString(toonTable("peripheral", []string{"path", "symbols"}, periphRows))
	b.WriteString(list("help", []string{"Run `phonon callers <name>`"}))
	return b.String()
}

func packFocalCols(fields []string) []string {
	defaults := []string{"path", "line", "kind", "name", "tokens", "code"}
	if len(fields) == 0 {
		return defaults
	}
	want := map[string]bool{}
	for _, f := range fields {
		want[f] = true
	}
	var cols []string
	for _, col := range []string{"path", "line", "kind", "name", "tokens", "chunk_hash", "code"} {
		if want[col] {
			cols = append(cols, col)
		}
	}
	if len(cols) == 0 {
		return defaults
	}
	return cols
}

func toonTable(name string, cols []string, rows [][]string) string {
	if len(rows) == 0 {
		return fmt.Sprintf("%s[0]:\n", name)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s[%d]{%s}:\n", name, len(rows), strings.Join(cols, ","))
	for _, row := range rows {
		b.WriteString("  ")
		for i, cell := range row {
			if i > 0 {
				b.WriteByte(',')
			}
			b.WriteString(EscapeTOON(cell))
		}
		b.WriteByte('\n')
	}
	return b.String()
}

// EscapeTOON quotes and escapes a TOON table cell per TOON string rules
// (quoting empty strings, leading/trailing spaces, delimiters/brackets/colons/
// hashes/backslashes, and controls using only \", \\, \n, \r, \t, \u00xx).
func EscapeTOON(cell string) string {
	if !needsTOONQuote(cell) {
		return cell
	}
	var b strings.Builder
	b.Grow(len(cell) + 2)
	b.WriteByte('"')
	for i := 0; i < len(cell); {
		r, w := utf8.DecodeRuneInString(cell[i:])
		if r == utf8.RuneError && w == 1 {
			b.WriteString(`\ufffd`)
			i++
			continue
		}
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			if r < 0x20 || r == 0x7f {
				fmt.Fprintf(&b, `\u%04x`, r)
			} else {
				b.WriteRune(r)
			}
		}
		i += w
	}
	b.WriteByte('"')
	return b.String()
}

func needsTOONQuote(cell string) bool {
	if cell == "" || !utf8.ValidString(cell) {
		return true
	}
	first, _ := utf8.DecodeRuneInString(cell)
	last, _ := utf8.DecodeLastRuneInString(cell)
	if unicode.IsSpace(first) || unicode.IsSpace(last) {
		return true
	}
	for _, r := range cell {
		if r < 0x20 || r == 0x7f {
			return true
		}
		switch r {
		case ',', '"', '{', '}', '[', ']', ':', '\\', '#':
			return true
		}
	}
	return false
}

// FormatTokens renders exported token IDs or latent tensors and spans in TOON.
func FormatTokens(resp Response) string {
	tok := resp.Tokens
	if tok == nil {
		tok = &TokensResult{}
	}
	if tok.Format == "vec" {
		return formatTokensVec(resp, tok)
	}
	var b strings.Builder
	b.WriteString(header(resp))
	fmt.Fprintf(&b, "format: %s\n", tok.Format)
	fmt.Fprintf(&b, "tokenizer: %s\n", tok.Tokenizer)
	fmt.Fprintf(&b, "tokens: %d/%d\n", tok.TokensUsed, tok.Budget)

	spanRows := make([][]string, len(tok.Spans))
	for i, sp := range tok.Spans {
		spanRows[i] = []string{
			fmt.Sprintf("%d", sp.Tier),
			sp.Path,
			fmt.Sprintf("%d", sp.StartToken),
			fmt.Sprintf("%d", sp.EndToken),
			sp.ChunkHash,
		}
	}
	b.WriteString(toonTable("spans", []string{"tier", "path", "startToken", "endToken", "chunkHash"}, spanRows))
	if len(tok.IDs) == 0 {
		b.WriteString("ids[0]:\n")
		return b.String()
	}
	fmt.Fprintf(&b, "ids[%d]: ", len(tok.IDs))
	for i, id := range tok.IDs {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, "%d", id)
	}
	b.WriteByte('\n')
	return b.String()
}

func formatTokensVec(resp Response, tok *TokensResult) string {
	var b strings.Builder
	b.WriteString(header(resp))
	b.WriteString("format: vec\n")
	if tok.Model != "" {
		fmt.Fprintf(&b, "model: %s\n", tok.Model)
	}
	fmt.Fprintf(&b, "dtype: %s\n", tok.DType)
	if len(tok.Shape) > 0 {
		fmt.Fprintf(&b, "shape[%d]: ", len(tok.Shape))
		for i, dim := range tok.Shape {
			if i > 0 {
				b.WriteByte(',')
			}
			fmt.Fprintf(&b, "%d", dim)
		}
		b.WriteByte('\n')
	}
	fmt.Fprintf(&b, "tokens: %d/%d\n", tok.TokensUsed, tok.Budget)

	spanRows := make([][]string, len(tok.Spans))
	for i, sp := range tok.Spans {
		spanRows[i] = []string{
			fmt.Sprintf("%d", sp.Tier),
			fmt.Sprintf("%d", sp.SymbolID),
			sp.Path,
			fmt.Sprintf("%d", sp.StartLine),
			fmt.Sprintf("%d", sp.EndLine),
			sp.ChunkHash,
		}
	}
	b.WriteString(toonTable("spans", []string{"tier", "symbolId", "path", "startLine", "endLine", "chunkHash"}, spanRows))
	if len(tok.Scales) > 0 {
		fmt.Fprintf(&b, "scales[%d]: ", len(tok.Scales))
		for i, s := range tok.Scales {
			if i > 0 {
				b.WriteByte(',')
			}
			b.WriteString(strconv.FormatFloat(float64(s), 'g', -1, 32))
		}
		b.WriteByte('\n')
	}
	if tok.TensorPath != "" {
		fmt.Fprintf(&b, "tensorPath: %s\n", EscapeTOON(tok.TensorPath))
		return b.String()
	}
	fmt.Fprintf(&b, "tensorBytes: %d\n", len(tok.Tensor))
	if len(tok.Tensor) > 0 {
		fmt.Fprintf(&b, "tensor: %s\n", base64.StdEncoding.EncodeToString(tok.Tensor))
	}
	return b.String()
}

func mapCols(fields []string) []string {
	want := map[string]bool{}
	for _, field := range fields {
		want[field] = true
	}
	var cols []string
	for _, col := range []string{"path", "line", "kind", "name"} {
		if want[col] {
			cols = append(cols, col)
		}
	}
	return append(cols, "sig")
}

// FormatStatus renders the no-argument and status views.
func FormatStatus(bin string, resp Response) string {
	var b strings.Builder
	if bin != "" {
		fmt.Fprintf(&b, "bin: %s\n", bin)
		b.WriteString("description: Index one worktree and answer path, content, and symbol queries.\n")
	}
	b.WriteString(header(resp))
	b.WriteString(list("help", []string{
		"Run `phonon find <query>`",
		"Run `phonon search <query>`",
		"Run `phonon --help`",
	}))
	return b.String()
}

// FormatError renders a failure on stdout.
func FormatError(resp Response) string {
	code := ""
	msg := ""
	if resp.Error != nil {
		code = resp.Error.Code
		msg = resp.Error.Message
	}
	return fmt.Sprintf("ok: false\nerror: %s\nmessage: %s\n", code, msg)
}

func header(resp Response) string {
	return fmt.Sprintf("phase: %s\nmessage: %s\npartial: %t\n", resp.Status.Phase, resp.Status.Message, resp.Partial)
}

func table(name string, cols []string, rows [][]string) string {
	if len(rows) == 0 {
		return fmt.Sprintf("%s[0]:\n", name)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s[%d]{%s}:\n", name, len(rows), strings.Join(cols, ","))
	for _, row := range rows {
		b.WriteString("  ")
		for i, cell := range row {
			if i > 0 {
				b.WriteByte(',')
			}
			b.WriteString(escapeCell(cell))
		}
		b.WriteByte('\n')
	}
	return b.String()
}

func list(name string, items []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s[%d]:\n", name, len(items))
	for _, item := range items {
		b.WriteString("  ")
		b.WriteString(item)
		b.WriteByte('\n')
	}
	return b.String()
}

func escapeCell(cell string) string {
	if strings.ContainsAny(cell, ",\"\n") {
		return `"` + strings.ReplaceAll(cell, `"`, `""`) + `"`
	}
	return cell
}
