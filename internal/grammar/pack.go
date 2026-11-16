//go:build !notreesitter

package grammar

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	tree_sitter "github.com/tree-sitter/go-tree-sitter"
	tspack "github.com/xberg-io/tree-sitter-language-pack/packages/go"

	"context-engine/internal/symbols"
)

// Pack downloads only the languages whose extensions appear and caches them
// under CacheDir. The pack stores its libraries in a versioned subdirectory.
type Pack struct {
	mu          sync.Mutex
	downloading string
	done        chan struct{}
	detected    chan struct{}
	started     bool
	extLang     map[string]string
	langReady   map[string]chan struct{}
	loaded      map[string]*langParser
	failed      map[string]bool
}

type langParser struct {
	language     *tree_sitter.Language
	query        *tree_sitter.Query
	captureNames []string
	hasTags      bool
}

func newPack() Cache {
	return &Pack{}
}

func (p *Pack) Start(exts []string) {
	p.mu.Lock()
	if p.started {
		p.mu.Unlock()
		return
	}
	p.started = true
	p.done = make(chan struct{})
	p.detected = make(chan struct{})
	p.mu.Unlock()
	go p.load(exts)
}

func (p *Pack) Finish(ctx context.Context) []string {
	p.mu.Lock()
	started := p.started
	done := p.done
	p.mu.Unlock()
	if !started {
		return nil
	}
	select {
	case <-done:
	case <-ctx.Done():
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	var names []string
	seen := map[string]bool{}
	for lang, bad := range p.failed {
		if bad && !seen[lang] {
			seen[lang] = true
			names = append(names, lang)
		}
	}
	return names
}

func (p *Pack) Downloading() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.downloading
}

func (p *Pack) Extract(path string, src []byte) (kind string, caps []symbols.Capture, err error) {
	defer func() {
		if recover() != nil {
			kind, caps, err = "failed", nil, errPanic
		}
	}()
	ext := strings.ToLower(filepath.Ext(path))
	p.mu.Lock()
	started := p.started
	detected := p.detected
	p.mu.Unlock()
	if !started {
		return "regex", nil, nil
	}
	<-detected
	p.mu.Lock()
	lang := p.extLang[ext]
	var ready chan struct{}
	if lang != "" {
		ready = p.langReady[lang]
	}
	p.mu.Unlock()
	if ready != nil {
		<-ready
	}
	p.mu.Lock()
	bad := lang != "" && p.failed[lang]
	loaded := p.loaded[lang]
	p.mu.Unlock()
	if lang == "" || bad || loaded == nil {
		return "regex", nil, nil
	}
	return runTags(loaded, src)
}

func (p *Pack) load(exts []string) {
	defer close(p.done)
	if err := configureCache(); err != nil {
		p.failAll(exts, err)
		close(p.detected)
		return
	}
	extLang := map[string]string{}
	var names []string
	seen := map[string]bool{}
	for _, ext := range exts {
		ext = strings.ToLower(ext)
		bare := strings.TrimPrefix(ext, ".")
		got := tspack.DetectLanguageFromExtension(bare)
		if got == nil || *got == "" {
			continue
		}
		extLang[ext] = *got
		if !seen[*got] {
			seen[*got] = true
			names = append(names, *got)
		}
	}
	ready := make(map[string]chan struct{}, len(names))
	for _, name := range names {
		ready[name] = make(chan struct{})
	}
	p.mu.Lock()
	p.extLang = extLang
	p.loaded = map[string]*langParser{}
	p.failed = map[string]bool{}
	p.langReady = ready
	p.mu.Unlock()
	close(p.detected)
	for _, name := range names {
		p.loadOne(name)
	}
	p.mu.Lock()
	p.downloading = ""
	p.mu.Unlock()
}

func (p *Pack) loadOne(name string) {
	defer close(p.langReady[name])
	p.mu.Lock()
	p.downloading = name
	p.mu.Unlock()
	if _, err := tspack.Download([]string{name}); err != nil {
		p.mu.Lock()
		p.failed[name] = true
		p.mu.Unlock()
		return
	}
	language, err := tspack.GetLanguage(name)
	if err != nil || language == nil {
		p.mu.Lock()
		p.failed[name] = true
		p.mu.Unlock()
		return
	}
	lp := &langParser{language: language}
	if tags := tspack.GetTagsQuery(name); tags != nil && *tags != "" {
		query, qerr := tree_sitter.NewQuery(language, *tags)
		if qerr != nil {
			p.mu.Lock()
			p.failed[name] = true
			p.mu.Unlock()
			return
		}
		lp.query = query
		lp.captureNames = query.CaptureNames()
		lp.hasTags = true
	}
	p.mu.Lock()
	p.loaded[name] = lp
	p.mu.Unlock()
}

func (p *Pack) failAll(exts []string, _ error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.extLang = map[string]string{}
	p.failed = map[string]bool{}
	for _, ext := range exts {
		ext = strings.ToLower(ext)
		bare := strings.TrimPrefix(ext, ".")
		if bare == "" {
			continue
		}
		p.extLang[ext] = bare
		p.failed[bare] = true
	}
}

var (
	configureOnce sync.Once
	configureErr  error
)

func configureCache() error {
	configureOnce.Do(func() {
		dir, err := CacheDir()
		if err != nil {
			configureErr = err
			return
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			configureErr = err
			return
		}
		configureErr = tspack.Configure(tspack.PackConfig{CacheDir: tspack.Ptr(dir)})
	})
	return configureErr
}

type parseError struct{ msg string }

func (e parseError) Error() string { return e.msg }

var errPanic = parseError{msg: "parser panic"}

var (
	poolCap    = max(1, runtime.GOMAXPROCS(0))
	parserPool = make(chan *tree_sitter.Parser, poolCap)
	cursorPool = make(chan *tree_sitter.QueryCursor, poolCap)
)

func acquireParser() *tree_sitter.Parser {
	select {
	case p := <-parserPool:
		return p
	default:
		return tree_sitter.NewParser()
	}
}

func releaseParser(p *tree_sitter.Parser) {
	select {
	case parserPool <- p:
	default:
		p.Close()
	}
}

func acquireCursor() *tree_sitter.QueryCursor {
	select {
	case c := <-cursorPool:
		return c
	default:
		return tree_sitter.NewQueryCursor()
	}
}

func releaseCursor(c *tree_sitter.QueryCursor) {
	select {
	case cursorPool <- c:
	default:
		c.Close()
	}
}

func runTags(lp *langParser, src []byte) (string, []symbols.Capture, error) {
	parser := acquireParser()
	completed := false
	defer func() {
		if !completed {
			parser.Close()
			return
		}
		parser.Reset()
		releaseParser(parser)
	}()
	kind, caps, err := runTagsWithParser(parser, lp, src)
	completed = true
	return kind, caps, err
}

func runTagsWithParser(parser *tree_sitter.Parser, lp *langParser, src []byte) (string, []symbols.Capture, error) {
	parser.SetTimeoutMicros(1_000_000)
	if err := parser.SetLanguage(lp.language); err != nil {
		return "failed", nil, err
	}
	tree := parser.Parse(src, nil)
	if tree == nil {
		return "failed", nil, parseError{msg: "parse failed"}
	}
	defer tree.Close()
	root := tree.RootNode()
	if root == nil || root.HasError() {
		return "failed", nil, parseError{msg: "parse failed"}
	}
	if !lp.hasTags || lp.query == nil {
		return "notags", nil, nil
	}
	cursor := acquireCursor()
	completed := false
	defer func() {
		if !completed {
			cursor.Close()
			return
		}
		releaseCursor(cursor)
	}()
	matches := cursor.Matches(lp.query, root, src)
	names := lp.captureNames
	var caps []symbols.Capture
	match := 0
	for {
		got := matches.Next()
		if got == nil {
			break
		}
		for _, cap := range got.Captures {
			if int(cap.Index) >= len(names) {
				continue
			}
			node := cap.Node
			caps = append(caps, symbols.Capture{
				Match: match, Name: names[cap.Index], Text: node.Utf8Text(src),
				StartLine: int(node.StartPosition().Row) + 1, EndLine: int(node.EndPosition().Row) + 1,
				StartByte: int(node.StartByte()), EndByte: int(node.EndByte()),
			})
		}
		match++
	}
	completed = true
	return "tags", caps, nil
}
