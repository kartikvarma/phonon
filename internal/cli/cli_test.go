package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"phonon/internal/daemon"
	"phonon/internal/embed"
)

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "phonon-cli-test-")
	if err != nil {
		panic(err)
	}
	os.Setenv("PHONON_CONFIG_DIR", filepath.Join(dir, "config"))
	os.Setenv("PHONON_CACHE_DIR", filepath.Join(dir, "cache"))
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

func isolateEmbedDirs(t *testing.T) {
	t.Helper()
	root := t.TempDir()
	t.Setenv("PHONON_CONFIG_DIR", filepath.Join(root, "config"))
	t.Setenv("PHONON_CACHE_DIR", filepath.Join(root, "cache"))
}

func TestMCPHelpAndUnknownFlag(t *testing.T) {
	var out bytes.Buffer
	if code := Run([]string{"mcp", "--help"}, &out); code != 0 || !strings.Contains(out.String(), "phonon mcp --root PATH") {
		t.Fatalf("exit %d\n%s", code, out.String())
	}
	out.Reset()
	code := Run([]string{"mcp", "--nope"}, &out)
	if code != 2 || !strings.Contains(out.String(), "error: unknown_flag") {
		t.Fatalf("exit %d\n%s", code, out.String())
	}
}

func TestUnknownFlag(t *testing.T) {
	var out bytes.Buffer
	code := Run([]string{"find", "a", "--nope"}, &out)
	if code != 2 {
		t.Fatalf("exit %d\n%s", code, out.String())
	}
	if !strings.Contains(out.String(), "error: unknown_flag") || !strings.Contains(out.String(), "ok: false") {
		t.Fatalf("%s", out.String())
	}
}

func TestFindTOONAndJSON(t *testing.T) {
	root := shortRoot(t)
	if err := os.WriteFile(filepath.Join(root, "alpha.go"), []byte("package alpha\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go daemon.Serve(ctx, root)
	waitSocket(t, root)

	var out bytes.Buffer
	var code int
	var text string
	deadline := time.Now().Add(2 * time.Second)
	for {
		out.Reset()
		code = Run([]string{"find", "alpha", "--root", root}, &out)
		text = out.String()
		if code == 0 && strings.Contains(text, "Index ready.") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("exit %d\n%s", code, text)
		}
		time.Sleep(20 * time.Millisecond)
	}
	for _, want := range []string{"phase: ready", "message: Index ready.", "partial: false", "hits[1]{path,kind,line}:", "  alpha.go,path,0"} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q in\n%s", want, text)
		}
	}

	out.Reset()
	code = Run([]string{"find", "alpha", "--root", root, "--json"}, &out)
	if code != 0 {
		t.Fatalf("exit %d\n%s", code, out.String())
	}
	if !strings.Contains(out.String(), `"ok":true`) || !strings.Contains(out.String(), `"path":"alpha.go"`) {
		t.Fatalf("%s", out.String())
	}

	out.Reset()
	code = Run([]string{"--root", root}, &out)
	if code != 0 {
		t.Fatalf("exit %d\n%s", code, out.String())
	}
	if !strings.Contains(out.String(), "phase: ready") || !strings.Contains(out.String(), "description: Index one worktree") {
		t.Fatalf("%s", out.String())
	}
}

func TestSearchTOONEmptyAndFull(t *testing.T) {
	root := shortRoot(t)
	if err := os.WriteFile(filepath.Join(root, "alpha.go"), []byte("package alpha\nvar hmac = 1\nfunc Widget() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go daemon.Serve(ctx, root)
	waitSocket(t, root)

	var out bytes.Buffer
	deadline := time.Now().Add(2 * time.Second)
	var text string
	for {
		out.Reset()
		code := Run([]string{"search", "hmac", "--root", root}, &out)
		text = out.String()
		if code == 0 && strings.Contains(text, "Index ready.") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("exit %d\n%s", code, text)
		}
		time.Sleep(20 * time.Millisecond)
	}
	for _, want := range []string{"hits[1]{path,line,def,mid}:", "  alpha.go,2,true,hmac", "partial: false", "scanned: false"} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q in\n%s", want, text)
		}
	}
	out.Reset()
	code := Run([]string{"search", "nope", "--root", root}, &out)
	if code != 0 {
		t.Fatalf("exit %d\n%s", code, out.String())
	}
	if !strings.Contains(out.String(), "count: 0") || !strings.Contains(out.String(), "hits[0]:") {
		t.Fatalf("%s", out.String())
	}
	out.Reset()
	code = Run([]string{"search", "hmac", "--root", root, "--full"}, &out)
	if code != 0 {
		t.Fatalf("exit %d\n%s", code, out.String())
	}
	if !strings.Contains(out.String(), "hits[1]{path,line,def,mid,pre,post,symbol}:") {
		t.Fatalf("%s", out.String())
	}
	out.Reset()
	code = Run([]string{"search", "Widget", "--semantic", "--root", root}, &out)
	if code != 0 {
		t.Fatalf("exit %d\n%s", code, out.String())
	}
	if !strings.Contains(out.String(), "hits[") || !strings.Contains(out.String(), "Widget") || !strings.Contains(out.String(), "kind,name") {
		t.Fatalf("semantic\n%s", out.String())
	}
	out.Reset()
	code = Run([]string{"search", "missing", "--semantic", "--root", root}, &out)
	if code != 0 || !strings.Contains(out.String(), "count: 0") || !strings.Contains(out.String(), "--semantic") {
		t.Fatalf("empty semantic exit %d\n%s", code, out.String())
	}
	out.Reset()
	code = Run([]string{"search", "Widget", "--semantic", "--fields", "symbol", "--root", root}, &out)
	if code != 0 || !strings.Contains(out.String(), "kind,name,symbol") {
		t.Fatalf("semantic fields exit %d\n%s", code, out.String())
	}
	out.Reset()
	code = Run([]string{"search", "hmac", "--nope"}, &out)
	if code != 2 || !strings.Contains(out.String(), "error: unknown_flag") {
		t.Fatalf("exit %d\n%s", code, out.String())
	}
}

func TestDefineTOON(t *testing.T) {
	root := shortRoot(t)
	body := "package a\nfunc Foo() {}\nfunc Bar() {}\n"
	if err := os.WriteFile(filepath.Join(root, "a.go"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go daemon.Serve(ctx, root)
	waitSocket(t, root)
	var out bytes.Buffer
	var text string
	deadline := time.Now().Add(2 * time.Second)
	for {
		out.Reset()
		code := Run([]string{"define", "Foo", "--partial", "--root", root}, &out)
		text = out.String()
		if code == 0 && strings.Contains(text, "Index ready.") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("exit %d\n%s", code, text)
		}
		time.Sleep(20 * time.Millisecond)
	}
	for _, want := range []string{"symbols[1]{path,line,kind,sig}:", "  a.go,2,func,func Foo() {}", "Run `phonon callers Foo`"} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q in\n%s", want, text)
		}
	}
	out.Reset()
	code := Run([]string{"callers", "Foo", "--nope"}, &out)
	if code != 2 || !strings.Contains(out.String(), "error: unknown_flag") {
		t.Fatalf("exit %d\n%s", code, out.String())
	}

	out.Reset()
	if code = Run([]string{"map", "Foo", "--root", root}, &out); code != 0 {
		t.Fatalf("exit %d\n%s", code, out.String())
	}
	if !strings.Contains(out.String(), "lines[2]:\n") || !strings.Contains(out.String(), "  func Foo() {}") {
		t.Fatalf("default map:\n%s", out.String())
	}

	out.Reset()
	if code = Run([]string{"map", "Foo", "--fields", "path,line", "--root", root}, &out); code != 0 {
		t.Fatalf("exit %d\n%s", code, out.String())
	}
	if !strings.Contains(out.String(), "symbols[2]{path,line,sig}:\n") || !strings.Contains(out.String(), "  a.go,2,func Foo() {}") {
		t.Fatalf("map --fields:\n%s", out.String())
	}
}

func TestPackAndTokensCLI(t *testing.T) {
	root := shortRoot(t)
	body := "package a\n\n// Foo comment\nfunc Foo() int {\n\t// inner comment\n\treturn 42\n}\n\nfunc Bar() int { return Foo() }\n"
	if err := os.WriteFile(filepath.Join(root, "a.go"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go daemon.Serve(ctx, root)
	waitSocket(t, root)

	var out bytes.Buffer
	deadline := time.Now().Add(2 * time.Second)
	var text string
	for {
		out.Reset()
		code := Run([]string{"pack", "Foo", "--prune", "--root", root}, &out)
		text = out.String()
		if code == 0 && strings.Contains(text, "Index ready.") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("pack wait failed: exit %d\n%s", code, text)
		}
		time.Sleep(20 * time.Millisecond)
	}
	for _, want := range []string{"tokenizer: o200k_base", "partial: true", "focal[", "neighbors[", "peripheral["} {
		if !strings.Contains(text, want) {
			t.Fatalf("pack TOON missing %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "// inner comment") {
		t.Fatalf("pack --prune kept comment:\n%s", text)
	}

	out.Reset()
	if code := Run([]string{"pack", "Foo", "--fields", "path,line,name", "--json", "--root", root}, &out); code != 0 {
		t.Fatalf("pack --json exit %d\n%s", code, out.String())
	}
	if !strings.Contains(out.String(), `"pack":{`) || !strings.Contains(out.String(), `"tokenizer":"o200k_base"`) {
		t.Fatalf("pack --json unexpected:\n%s", out.String())
	}

	out.Reset()
	if code := Run([]string{"pack", "Foo", "--nope"}, &out); code != 2 || !strings.Contains(out.String(), "error: unknown_flag") {
		t.Fatalf("pack unknown flag exit %d\n%s", code, out.String())
	}

	out.Reset()
	if code := Run([]string{"tokens", "Foo", "--format", "ids", "--tokens", "256", "--root", root}, &out); code != 0 {
		t.Fatalf("tokens TOON exit %d\n%s", code, out.String())
	}
	for _, want := range []string{"format: ids", "tokenizer: o200k_base", "spans[", "ids["} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("tokens TOON missing %q:\n%s", want, out.String())
		}
	}

	out.Reset()
	if code := Run([]string{"tokens", "Foo", "--format", "ids", "--json", "--root", root}, &out); code != 0 {
		t.Fatalf("tokens --json exit %d\n%s", code, out.String())
	}
	if !strings.Contains(out.String(), `"tokens":{`) || !strings.Contains(out.String(), `"ids":[`) {
		t.Fatalf("tokens --json unexpected:\n%s", out.String())
	}

	out.Reset()
	if code := Run([]string{"tokens", "Foo", "--format", "vec", "--root", root}, &out); code != 0 {
		t.Fatalf("tokens --format vec exit %d\n%s", code, out.String())
	}
	for _, want := range []string{"format: vec", "partial: true", "shape[2]: 0,0"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("tokens --format vec TOON missing %q:\n%s", want, out.String())
		}
	}

	out.Reset()
	if code := Run([]string{"tokens", "Foo", "--format", "vec", "--dtype", "int8", "--json", "--root", root}, &out); code != 0 {
		t.Fatalf("tokens --format vec --dtype int8 --json exit %d\n%s", code, out.String())
	}
	if !strings.Contains(out.String(), `"format":"vec"`) || !strings.Contains(out.String(), `"dtype":"int8"`) {
		t.Fatalf("tokens --format vec --json unexpected:\n%s", out.String())
	}

	out.Reset()
	if code := Run([]string{"tokens", "Foo", "--format", "bogus", "--root", root}, &out); code != 1 || !strings.Contains(out.String(), "error: invalid_query") {
		t.Fatalf("tokens --format bogus exit %d\n%s", code, out.String())
	}

	out.Reset()
	if code := Run([]string{"tokens", "Foo", "--format", "vec", "--dtype", "bogus", "--root", root}, &out); code != 1 || !strings.Contains(out.String(), "error: invalid_query") {
		t.Fatalf("tokens --dtype bogus exit %d\n%s", code, out.String())
	}

	out.Reset()
	if code := Run([]string{"tokens", "Foo", "--nope"}, &out); code != 2 || !strings.Contains(out.String(), "error: unknown_flag") {
		t.Fatalf("tokens unknown flag exit %d\n%s", code, out.String())
	}

	// Relative --tokenizer path is resolved against the client's working directory.
	clientDir := t.TempDir()
	tokJSON := `{"model":{"type":"BPE","vocab":{"a":0,"b":1,"c":2," ":3},"merges":[]}}`
	if err := os.WriteFile(filepath.Join(clientDir, "local_tok.json"), []byte(tokJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(clientDir)

	out.Reset()
	if code := Run([]string{"pack", "Foo", "--tokenizer", "./local_tok.json", "--root", root}, &out); code != 0 || !strings.Contains(out.String(), "tokenizer: local_tok.json") {
		t.Fatalf("pack relative tokenizer exit %d\n%s", code, out.String())
	}

	out.Reset()
	if code := Run([]string{"tokens", "Foo", "--tokenizer", "./local_tok.json", "--root", root}, &out); code != 0 || !strings.Contains(out.String(), "tokenizer: local_tok.json") {
		t.Fatalf("tokens relative tokenizer exit %d\n%s", code, out.String())
	}
}

func TestSetupPromptsOnDevTTY(t *testing.T) {
	isolateEmbedDirs(t)
	t.Setenv("PHONON_MODEL", "gemma2")
	var gotModel string
	prevSpawn := spawnPrefetch
	spawnPrefetch = func(_, model string) error {
		gotModel = model
		return nil
	}
	var prompt bytes.Buffer
	prevTTY := openSetupTTY
	openSetupTTY = func() (io.ReadWriteCloser, error) {
		return &ttyStub{Reader: bytes.NewReader([]byte("2\n")), w: &prompt}, nil
	}
	t.Cleanup(func() {
		spawnPrefetch = prevSpawn
		openSetupTTY = prevTTY
	})
	var out bytes.Buffer
	if code := Run([]string{"setup"}, &out); code != 0 {
		t.Fatalf("exit %d\n%s", code, out.String())
	}
	if gotModel != "qwen3" {
		t.Fatalf("spawned %q, want qwen3\n%s", gotModel, out.String())
	}
	if strings.Contains(out.String(), "not pinned") {
		t.Fatalf("stdout %s", out.String())
	}
	if cfg := readSetupConfig(t); cfg.Model != "qwen3" {
		t.Fatalf("config %+v", cfg)
	}
	if !strings.Contains(prompt.String(), "1) gemma2 (default)") || !strings.Contains(prompt.String(), "3) none") || !strings.Contains(prompt.String(), "Select model [1]: ") {
		t.Fatalf("prompt %q", prompt.String())
	}
	if strings.Contains(out.String(), "gemma2 (default)") {
		t.Fatalf("prompt went to stdout:\n%s", out.String())
	}
}

type ttyStub struct {
	io.Reader
	w *bytes.Buffer
}

func (s *ttyStub) Write(p []byte) (int, error) { return s.w.Write(p) }
func (s *ttyStub) Close() error                { return nil }

func TestSetupNoneWritesConfigWithoutSpawn(t *testing.T) {
	isolateEmbedDirs(t)
	t.Setenv("PHONON_MODEL", "qwen3")

	spawned := false
	prev := spawnPrefetch
	spawnPrefetch = func(string, string) error {
		spawned = true
		return nil
	}
	t.Cleanup(func() { spawnPrefetch = prev })

	var out bytes.Buffer
	if code := Run([]string{"setup", "--model", "none"}, &out); code != 0 {
		t.Fatalf("exit %d\n%s", code, out.String())
	}
	if spawned {
		t.Fatal("prefetch spawned for none")
	}
	cfg := readSetupConfig(t)
	if cfg.Model != "none" || cfg.Dims != 256 || cfg.Accelerator != "auto" {
		t.Fatalf("%+v", cfg)
	}
}

func TestSetupSpawnsAndNonTTYDefaults(t *testing.T) {
	isolateEmbedDirs(t)
	t.Setenv("PHONON_MODEL", "")

	var gotModel string
	prevSpawn := spawnPrefetch
	spawnPrefetch = func(_, model string) error {
		gotModel = model
		return nil
	}
	prevTTY := openSetupTTY
	openSetupTTY = func() (io.ReadWriteCloser, error) {
		return nil, os.ErrClosed
	}
	t.Cleanup(func() {
		spawnPrefetch = prevSpawn
		openSetupTTY = prevTTY
	})

	var out bytes.Buffer
	if code := Run([]string{"setup", "--model", "gemma2"}, &out); code != 0 || gotModel != "gemma2" || strings.Contains(out.String(), "not pinned") {
		t.Fatalf("exit %d model %q\n%s", code, gotModel, out.String())
	}
	if cfg := readSetupConfig(t); cfg.Model != "gemma2" || cfg.Dims != 256 || cfg.Accelerator != "auto" {
		t.Fatalf("%+v", cfg)
	}

	gotModel = ""
	out.Reset()
	t.Setenv("PHONON_MODEL", "qwen3")
	if code := Run([]string{"setup", "--yes"}, &out); code != 0 || gotModel != "qwen3" || strings.Contains(out.String(), "not pinned") {
		t.Fatalf("yes exit %d model %q\n%s", code, gotModel, out.String())
	}
	if cfg := readSetupConfig(t); cfg.Model != "qwen3" {
		t.Fatalf("yes config %+v", cfg)
	}

	gotModel = ""
	out.Reset()
	t.Setenv("PHONON_MODEL", "")
	if code := Run([]string{"setup"}, &out); code != 0 || gotModel != "gemma2" || strings.Contains(out.String(), "not pinned") {
		t.Fatalf("notty exit %d model %q\n%s", code, gotModel, out.String())
	}
	if cfg := readSetupConfig(t); cfg.Model != "gemma2" {
		t.Fatalf("notty config %+v", cfg)
	}

	gotModel = ""
	t.Setenv("PHONON_MODEL", "none")
	if code := Run([]string{"setup"}, &out); code != 0 || gotModel != "" {
		t.Fatalf("notty none exit %d spawned %q\n%s", code, gotModel, out.String())
	}
	if cfg := readSetupConfig(t); cfg.Model != "none" {
		t.Fatalf("%+v", cfg)
	}

	prevPinned := modelPinned
	modelPinned = func(string) bool { return false }
	t.Cleanup(func() { modelPinned = prevPinned })
	gotModel = ""
	out.Reset()
	t.Setenv("PHONON_MODEL", "")
	if code := Run([]string{"setup", "--model", "gemma2"}, &out); code != 0 || gotModel != "" || !strings.Contains(out.String(), "not pinned") {
		t.Fatalf("unpinned exit %d model %q\n%s", code, gotModel, out.String())
	}
}

func TestSetupAndPrefetchHelp(t *testing.T) {
	isolateEmbedDirs(t)
	for _, args := range [][]string{
		{"setup", "-h"},
		{"setup", "--help"},
		{"prefetch", "-h"},
		{"prefetch", "--help"},
	} {
		var out bytes.Buffer
		if code := Run(args, &out); code != 0 || !strings.Contains(out.String(), "phonon "+args[0]) || strings.Contains(out.String(), "unknown_flag") {
			t.Fatalf("%v exit %d\n%s", args, code, out.String())
		}
	}
	for _, args := range [][]string{{"setup", "--nope"}, {"prefetch", "--nope"}} {
		var out bytes.Buffer
		if code := Run(args, &out); code != 2 || !strings.Contains(out.String(), "error: unknown_flag") {
			t.Fatalf("%v exit %d\n%s", args, code, out.String())
		}
	}
}

func TestPrefetchCLI(t *testing.T) {
	isolateEmbedDirs(t)
	t.Setenv("PHONON_MODEL", "")
	var out bytes.Buffer
	if code := Run([]string{"prefetch"}, &out); code != 2 || !strings.Contains(out.String(), "error: invalid_query") || !strings.Contains(out.String(), "no model") {
		t.Fatalf("exit %d\n%s", code, out.String())
	}
	out.Reset()
	if code := Run([]string{"prefetch", "--model", "nope"}, &out); code != 2 || !strings.Contains(out.String(), "error: invalid_query") {
		t.Fatalf("exit %d\n%s", code, out.String())
	}
	prevArtifacts := prefetchArtifacts
	prefetchArtifacts = func(string) []embed.Artifact {
		return []embed.Artifact{{Name: "tokenizer.json"}}
	}
	t.Cleanup(func() { prefetchArtifacts = prevArtifacts })

	out.Reset()
	if code := Run([]string{"prefetch", "--model", "gemma2"}, &out); code != 1 || !strings.Contains(out.String(), "error: io_error") || !strings.Contains(out.String(), "sha256") {
		t.Fatalf("exit %d\n%s", code, out.String())
	}
}

func readSetupConfig(t *testing.T) embed.Config {
	t.Helper()
	path, err := embed.ConfigPath()
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var cfg embed.Config
	if err := json.Unmarshal(b, &cfg); err != nil {
		t.Fatal(err)
	}
	return cfg
}

func shortRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "ce")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

func waitSocket(t *testing.T, root string) {
	t.Helper()
	sock := filepath.Join(root, ".phonon", "daemon.sock")
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(sock); err == nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("socket did not appear")
}
