//go:build !noembed

package daemon

import (
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"phonon/internal/embed"
	"phonon/internal/query"
	"phonon/internal/store"
	"phonon/internal/tokens"
	"phonon/internal/vectors"
)

func expectedPrimaryProvider() string {
	switch runtime.GOOS {
	case "darwin":
		if runtime.GOARCH == "arm64" {
			return "CoreML"
		}
	case "linux":
		return "CUDA"
	}
	return "CPU"
}

func setupFakeORTDaemon(t *testing.T, modelBody string) (string, *Daemon) {
	t.Helper()
	cc, err := exec.LookPath("cc")
	if err != nil {
		cc, err = exec.LookPath("clang")
		if err != nil {
			t.Skip("no C compiler available")
		}
	}

	dirs := t.TempDir()
	cfgDir := filepath.Join(dirs, "config")
	cacheDir := filepath.Join(dirs, "cache")
	t.Setenv("PHONON_CONFIG_DIR", cfgDir)
	t.Setenv("PHONON_CACHE_DIR", cacheDir)
	t.Setenv("PHONON_MODEL", "")

	if err := embed.SaveConfig(embed.Config{Model: "gemma2", Dims: 256, Accelerator: "auto"}); err != nil {
		t.Fatal(err)
	}

	libPath := embed.ORTLibPath(cacheDir)
	if err := os.MkdirAll(filepath.Dir(libPath), 0o755); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join("..", "embed", "testdata", "fake_ort.c")
	if out, err := exec.Command(cc, "-shared", "-fPIC", "-O2", "-o", libPath, src).CombinedOutput(); err != nil {
		t.Fatalf("compile fake_ort.c: %v\n%s", err, out)
	}

	modelDir := filepath.Join(cacheDir, "models", "gemma2")
	if err := os.MkdirAll(modelDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(modelDir, "model_quantized.onnx"), []byte(modelBody), 0o644); err != nil {
		t.Fatal(err)
	}
	tokJSON := `{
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
	if err := os.WriteFile(filepath.Join(modelDir, "tokenizer.json"), []byte(tokJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "alpha.go"), []byte("package alpha\n\nfunc Alpha() int {\n\treturn 42\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Uses real Daemon.openBackend (embed.OpenBackend) rather than FakeBackend.
	d := mustDaemon(t, root)
	t.Cleanup(d.closeBackend)
	return root, d
}

func TestDaemonEmbedRealORT(t *testing.T) {
	root, d := setupFakeORTDaemon(t, "mode=3d\ndims=768\n")
	if err := d.Build(t.Context()); err != nil {
		t.Fatal(err)
	}

	st := d.Handle(t.Context(), query.Request{Op: "status"})
	if !st.OK || st.Status.Phase != "ready" || st.Status.Message != "Index ready." {
		t.Fatalf("status = %+v", st.Status)
	}
	wantProvider := expectedPrimaryProvider()
	if st.Status.Model != "gemma2" || st.Status.Provider != wantProvider || st.Status.FilesEmbedded != 1 || st.Status.ChunksEmbedded < 1 {
		t.Fatalf("embed status = %+v (want provider %s)", st.Status, wantProvider)
	}

	vecPath := filepath.Join(root, ".phonon", "snapshot", "vectors.bin")
	set, ok := vectors.Load(vecPath, "gemma2", 256)
	if !ok || set.Len() < 1 {
		t.Fatalf("vectors.Load ok=%v len=%d", ok, set.Len())
	}
	spec, err := embed.Lookup("gemma2")
	if err != nil {
		t.Fatal(err)
	}
	view := d.store.View()
	if len(view.Files) == 0 {
		t.Fatal("no files in store")
	}
	var file store.FileRecord
	for _, f := range view.Files {
		file = f
		break
	}
	srcBody, err := os.ReadFile(filepath.Join(root, file.Path))
	if err != nil {
		t.Fatal(err)
	}
	chunks := vectors.Chunks(spec, file.ID, file.Path, srcBody, view.Symbols, tokens.Default().Count)
	if len(chunks) == 0 {
		t.Fatal("no chunks")
	}
	vec, found := set.Lookup(chunks[0].Hash)
	if !found || len(vec) != 256 {
		t.Fatalf("Lookup found=%v len=%d", found, len(vec))
	}
	var sumSq float64
	for _, x := range vec {
		sumSq += float64(x) * float64(x)
	}
	if math.Abs(math.Sqrt(sumSq)-1) > 0.02 {
		t.Fatalf("loaded fp16 vector norm = %v", math.Sqrt(sumSq))
	}
}

func TestDaemonEmbedRealORTFallbackProvider(t *testing.T) {
	root, d := setupFakeORTDaemon(t, "mode=3d\ndims=768\nfail_ep=CoreML,CUDA,MIGraphX,OpenVINO\n")
	if err := d.Build(t.Context()); err != nil {
		t.Fatal(err)
	}
	st := d.Handle(t.Context(), query.Request{Op: "status"})
	if !st.OK || st.Status.Provider != "CPU" || st.Status.ChunksEmbedded < 1 {
		t.Fatalf("fallback status = %+v", st.Status)
	}
	if expectedPrimaryProvider() != "CPU" {
		logBytes, err := os.ReadFile(filepath.Join(root, ".phonon", "daemon.log"))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(logBytes), "failed, using CPU") {
			t.Fatalf("daemon.log missing fallback line:\n%s", logBytes)
		}
	}
}
