//go:build !noembed

package embed

import (
	"os"
	"path/filepath"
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
