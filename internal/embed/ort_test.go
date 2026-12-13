//go:build !noembed

package embed

import (
	"context"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestEmbeddingsEnabled(t *testing.T) {
	if !EmbeddingsEnabled() {
		t.Fatal("embeddings disabled")
	}
}

func TestOpenBackendMissingLibrary(t *testing.T) {
	spec, err := Lookup("gemma2")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	_, err = OpenBackend(spec, dir, nil)
	if err == nil {
		t.Fatal("expected error")
	}
	path := ortLibPath(dir)
	if !strings.Contains(err.Error(), path) {
		t.Fatalf("err = %v, want %s", err, path)
	}
}

func TestOpenBackendDlopenRejectsNonLibrary(t *testing.T) {
	spec, err := Lookup("gemma2")
	if err != nil {
		t.Fatal(err)
	}
	if spec.Quantization != "q8" {
		t.Fatalf("quantization = %s", spec.Quantization)
	}
	dir := t.TempDir()
	lib := ortLibPath(dir)
	if err := os.MkdirAll(filepath.Dir(lib), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(lib, []byte("not a shared library"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = OpenBackend(spec, dir, nil)
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), lib) || strings.Contains(err.Error(), "session unavailable") {
		t.Fatalf("err = %v, want path %s", err, lib)
	}
}

func TestOpenBackendRejectsGemma2FP16BeforeLibrary(t *testing.T) {
	spec, err := Lookup("gemma2")
	if err != nil {
		t.Fatal(err)
	}
	spec.Quantization = "fp16"
	dir := t.TempDir()
	lib := ortLibPath(dir)
	if err := os.MkdirAll(filepath.Dir(lib), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(lib, []byte("not a library"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = OpenBackend(spec, dir, func(string) { t.Fatal("logged") })
	if err == nil || !strings.Contains(err.Error(), "fp16") || strings.Contains(err.Error(), filepath.Base(lib)) {
		t.Fatalf("err = %v", err)
	}
}

func compileFakeORT(t *testing.T, cacheDir string) string {
	t.Helper()
	cc, err := exec.LookPath("cc")
	if err != nil {
		cc, err = exec.LookPath("clang")
		if err != nil {
			t.Skip("no C compiler available")
		}
	}
	out := ortLibPath(cacheDir)
	if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join("testdata", "fake_ort.c")
	cmd := exec.Command(cc, "-shared", "-fPIC", "-O2", "-o", out, src)
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("compile fake_ort.c: %v\n%s", err, b)
	}
	return out
}

func writeFakeModel(t *testing.T, cacheDir, modelID, modelName, body, tokJSON string) {
	t.Helper()
	dir := filepath.Join(cacheDir, "models", modelID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if modelName != "" {
		if err := os.WriteFile(filepath.Join(dir, modelName), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if tokJSON != "" {
		if err := os.WriteFile(filepath.Join(dir, "tokenizer.json"), []byte(tokJSON), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestOpenBackendMissingModelAndTokenizer(t *testing.T) {
	spec, err := Lookup("gemma2")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	compileFakeORT(t, dir)

	_, err = OpenBackend(spec, dir, nil)
	if err == nil || !strings.Contains(err.Error(), "model_quantized.onnx") {
		t.Fatalf("missing model err = %v", err)
	}

	writeFakeModel(t, dir, "gemma2", "model.onnx", "mode=3d\n", "")
	_, err = OpenBackend(spec, dir, nil)
	if err == nil || !strings.Contains(err.Error(), "tokenizer.json") {
		t.Fatalf("missing tokenizer err = %v", err)
	}
}

func TestOpenBackendLifecycleAndFallback(t *testing.T) {
	spec, err := Lookup("gemma2")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	compileFakeORT(t, dir)
	leakPath := filepath.Join(t.TempDir(), "leaks.txt")
	body := "mode=3d\ndims=768\nfail_ep=CoreML,CUDA,MIGraphX,OpenVINO\nleak_log=" + leakPath + "\n"
	writeFakeModel(t, dir, "gemma2", "model_quantized.onnx", body, miniTokenizer)

	var logs []string
	b, err := OpenBackend(spec, dir, func(s string) { logs = append(logs, s) })
	if err != nil {
		t.Fatal(err)
	}
	info := b.Info()
	if info.Provider != "CPU" || info.Accelerator != "cpu" || info.ModelID != "gemma2" || info.Dims != 256 || info.MaxTokens != 2048 {
		t.Fatalf("info = %+v", info)
	}
	if len(providersFor(runtime.GOOS, runtime.GOARCH)) > 1 && len(logs) != 1 {
		t.Fatalf("expected 1 fallback log, got %v", logs)
	}
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	if err := b.Close(); err != nil {
		t.Fatalf("second close: %v", err)
	}
	leaks, err := os.ReadFile(leakPath)
	if err != nil {
		t.Fatal(err)
	}
	want := "env=0 opts=0 sess=0 mem=0 val=0 type=0 shape=0 alloc=0"
	if strings.TrimSpace(string(leaks)) != want {
		t.Fatalf("leaks = %q, want %q", strings.TrimSpace(string(leaks)), want)
	}
}

func TestOpenBackendSelectedProvider(t *testing.T) {
	spec, err := Lookup("qwen3")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	compileFakeORT(t, dir)
	writeFakeModel(t, dir, "qwen3", "model_quantized.onnx", "mode=qwen3_kv\ndims=1024\n", miniTokenizer)

	b, err := OpenBackend(spec, dir, func(s string) { t.Fatalf("unexpected fallback log: %s", s) })
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	wantProvider := providersFor(runtime.GOOS, runtime.GOARCH)[0]
	info := b.Info()
	if info.Provider != wantProvider || info.Accelerator != acceleratorFor(wantProvider) {
		t.Fatalf("info = %+v, want provider %s", info, wantProvider)
	}
}

func TestAppendExecutionProviderLinuxGPUs(t *testing.T) {
	if acceleratorFor("MIGraphX") != "gpu" || acceleratorFor("CUDA") != "gpu" || acceleratorFor("ROCm") != "" {
		t.Fatal("unexpected gpu accelerator mapping for CUDA, MIGraphX, or ROCm")
	}

	dir := t.TempDir()
	libPath := compileFakeORT(t, dir)
	writeFakeModel(t, dir, "gemma2", "model_quantized.onnx", "mode=3d\ndims=768\nfail_ep=CUDA\n", miniTokenizer)

	api, err := loadORTAPI(libPath)
	if err != nil {
		t.Fatal(err)
	}
	var env uintptr
	if err := api.statusErr("CreateEnv", api.createEnv(ortLoggingLevelError, "phonon", &env)); err != nil {
		t.Fatal(err)
	}
	defer api.releaseEnv(env)

	var rocmOpts uintptr
	if err := api.statusErr("CreateSessionOptions", api.createSessionOptions(&rocmOpts)); err != nil {
		t.Fatal(err)
	}
	if err := api.appendExecutionProvider(rocmOpts, "ROCm"); err == nil || !strings.Contains(err.Error(), "unsupported execution provider") {
		api.releaseSessionOpts(rocmOpts)
		t.Fatalf("appendExecutionProvider(ROCm) = %v, want unsupported execution provider", err)
	}
	api.releaseSessionOpts(rocmOpts)

	modelPath := filepath.Join(dir, "models", "gemma2", "model_quantized.onnx")
	for _, tc := range []struct {
		provider string
		wantFail bool
	}{
		{"CUDA", true},
		{"MIGraphX", false},
	} {
		var opts uintptr
		if err := api.statusErr("CreateSessionOptions", api.createSessionOptions(&opts)); err != nil {
			t.Fatal(err)
		}
		err := api.appendExecutionProvider(opts, tc.provider)
		if err != nil {
			api.releaseSessionOpts(opts)
			t.Fatalf("appendExecutionProvider(%s): %v", tc.provider, err)
		}
		var sess uintptr
		err = api.statusErr("CreateSession", api.createSession(env, modelPath, opts, &sess))
		api.releaseSessionOpts(opts)
		if tc.wantFail {
			if err == nil || !strings.Contains(err.Error(), tc.provider) {
				if sess != 0 {
					api.releaseSession(sess)
				}
				t.Fatalf("provider %s CreateSession = %v, want failure", tc.provider, err)
			}
			continue
		}
		if err != nil {
			t.Fatalf("provider %s CreateSession = %v", tc.provider, err)
		}
		api.releaseSession(sess)
	}
}

func TestOpenBackendEmbedGemma2_3DMeanPool(t *testing.T) {
	spec, err := Lookup("gemma2")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	compileFakeORT(t, dir)
	leakPath := filepath.Join(t.TempDir(), "leaks.txt")
	body := "mode=3d\ndims=768\nfail_ep=CoreML\nleak_log=" + leakPath + "\n"
	writeFakeModel(t, dir, "gemma2", "model_quantized.onnx", body, gemmaTestTokenizer)

	b, err := OpenBackend(spec, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	vecs, err := b.Embed(context.Background(), []string{"a", "aba"})
	if err != nil {
		t.Fatal(err)
	}
	if len(vecs) != 2 || len(vecs[0]) != 256 || len(vecs[1]) != 256 {
		t.Fatalf("shape = %d x %d", len(vecs), len(vecs[0]))
	}
	single, err := b.Embed(context.Background(), []string{"a"})
	if err != nil {
		t.Fatal(err)
	}
	if !vecClose(single[0], vecs[0]) {
		t.Fatal("right-padding affected masked mean pooling")
	}
	if vecClose(vecs[0], vecs[1]) {
		t.Fatal("different sequences produced identical vectors")
	}
	for i, v := range vecs {
		if n := l2(v); math.Abs(n-1) > 1e-5 {
			t.Fatalf("vec[%d] norm = %v, want 1", i, n)
		}
		// Because fake_ort.c fills d=0..D-1 with monotonic (d+1)/D, vec[0] < vec[255]
		if v[0] >= v[255] {
			t.Fatalf("vec[%d] unexpected values v[0]=%v v[255]=%v", i, v[0], v[255])
		}
	}
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	leaks, err := os.ReadFile(leakPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(leaks)) != "env=0 opts=0 sess=0 mem=0 val=0 type=0 shape=0 alloc=0" {
		t.Fatalf("leaks = %q", string(leaks))
	}
}

func TestOpenBackendEmbedGemma2_2DSentenceEmbedding(t *testing.T) {
	spec, err := Lookup("gemma2")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	compileFakeORT(t, dir)
	writeFakeModel(t, dir, "gemma2", "model_quantized.onnx", "mode=2d\ndims=768\n", gemmaTestTokenizer)

	b, err := OpenBackend(spec, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()

	vecs, err := b.Embed(context.Background(), []string{"a", "bb"})
	if err != nil {
		t.Fatal(err)
	}
	if len(vecs) != 2 || len(vecs[0]) != 256 || len(vecs[1]) != 256 {
		t.Fatalf("shape = %d x %d", len(vecs), len(vecs[0]))
	}
	if vecClose(vecs[0], vecs[1]) {
		t.Fatal("2D sentence_embedding did not distinguish inputs")
	}
	for i, v := range vecs {
		if n := l2(v); math.Abs(n-1) > 1e-5 {
			t.Fatalf("vec[%d] norm = %v", i, n)
		}
	}
}

func TestOpenBackendEmbedQwen3_LastTokenAndKVCache(t *testing.T) {
	spec, err := Lookup("qwen3")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	compileFakeORT(t, dir)
	leakPath := filepath.Join(t.TempDir(), "leaks.txt")
	body := "mode=qwen3_kv\ndims=1024\nleak_log=" + leakPath + "\n"
	writeFakeModel(t, dir, "qwen3", "model_quantized.onnx", body, qwen3TestTokenizer)

	b, err := OpenBackend(spec, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Sequence 0: "a" + <|endoftext|> (len 2, padded to 4)
	// Sequence 1: "aba" + <|endoftext|> (len 4)
	// fake_ort.c writes row[0] = ids[idx] + 1 and row[1..] = (t+1)*(d+1)/D for unmasked tokens,
	// and 9999.0 for masked pads. Last-token pooling must pick t=1 for seq 0 and t=3 for seq 1.
	vecs, err := b.Embed(context.Background(), []string{"a", "aba"})
	if err != nil {
		t.Fatal(err)
	}
	if len(vecs) != 2 || len(vecs[0]) != 256 || len(vecs[1]) != 256 {
		t.Fatalf("shape = %d x %d", len(vecs), len(vecs[0]))
	}
	for i, v := range vecs {
		if n := l2(v); math.Abs(n-1) > 1e-5 {
			t.Fatalf("vec[%d] norm = %v", i, n)
		}
	}
	if vecClose(vecs[0], vecs[1]) {
		t.Fatal("qwen3 last-token vectors matched for different lengths")
	}
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	leaks, err := os.ReadFile(leakPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(leaks)) != "env=0 opts=0 sess=0 mem=0 val=0 type=0 shape=0 alloc=0" {
		t.Fatalf("leaks = %q", string(leaks))
	}
}

func TestOpenBackendEmbedEdgeCases(t *testing.T) {
	spec, err := Lookup("gemma2")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	compileFakeORT(t, dir)
	writeFakeModel(t, dir, "gemma2", "model_quantized.onnx", "mode=3d\ndims=768\n", gemmaTestTokenizer)

	b, err := OpenBackend(spec, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	vecs, err := b.Embed(context.Background(), nil)
	if err != nil || vecs != nil {
		t.Fatalf("empty batch got (%v, %v)", vecs, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := b.Embed(ctx, []string{"a"}); err != context.Canceled {
		t.Fatalf("cancelled err = %v", err)
	}
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Embed(context.Background(), []string{"a"}); err == nil || !strings.Contains(err.Error(), "closed") {
		t.Fatalf("closed err = %v", err)
	}
}

const gemmaTestTokenizer = `{
  "added_tokens": [
    {"id": 0, "content": "<pad>", "special": true},
    {"id": 1, "content": "<eos>", "special": true},
    {"id": 2, "content": "<bos>", "special": true},
    {"id": 3, "content": "<unk>", "special": true}
  ],
  "post_processor": {
    "type": "TemplateProcessing",
    "single": [
      {"SpecialToken": {"id": "<bos>", "type_id": 0}},
      {"Sequence": {"id": "A", "type_id": 0}},
      {"SpecialToken": {"id": "<eos>", "type_id": 0}}
    ],
    "special_tokens": {
      "<bos>": {"id": "<bos>", "ids": [2], "tokens": ["<bos>"]},
      "<eos>": {"id": "<eos>", "ids": [1], "tokens": ["<eos>"]}
    }
  },
  "model": {
    "type": "BPE",
    "unk_token": "<unk>",
    "vocab": {"<unk>": 3, "a": 4, "b": 5},
    "merges": []
  }
}`

const qwen3TestTokenizer = `{
  "added_tokens": [
    {"id": 151643, "content": "<|endoftext|>", "special": true}
  ],
  "post_processor": {
    "type": "Sequence",
    "processors": [
      {"type": "ByteLevel", "add_prefix_space": false, "use_regex": false},
      {
        "type": "TemplateProcessing",
        "single": [
          {"Sequence": {"id": "A", "type_id": 0}},
          {"SpecialToken": {"id": "<|endoftext|>", "type_id": 0}}
        ],
        "special_tokens": {
          "<|endoftext|>": {"id": "<|endoftext|>", "ids": [151643], "tokens": ["<|endoftext|>"]}
        }
      }
    ]
  },
  "model": {
    "type": "BPE",
    "vocab": {"a": 10, "b": 11},
    "merges": []
  }
}`
