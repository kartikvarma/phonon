//go:build !noembed

package embed

import (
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
	body := "mode=3d\ndims=768\nfail_ep=CoreML,CUDA,ROCm,OpenVINO\nleak_log=" + leakPath + "\n"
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
