package embed

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"phonon/internal/tokens"
)

func TestOpenBackendReturnsError(t *testing.T) {
	for _, id := range []string{"none", "gemma2"} {
		spec, err := Lookup(id)
		if err != nil {
			t.Fatal(err)
		}
		_, err = OpenBackend(spec, t.TempDir(), func(string) { t.Fatal("logged") })
		if err == nil {
			t.Fatalf("%s: expected error", id)
		}
		if id == "none" && !strings.Contains(err.Error(), "disabled") {
			t.Fatalf("err = %v", err)
		}
	}
}

func TestNewFakeBackendNone(t *testing.T) {
	spec, err := Lookup("none")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewFakeBackend(spec); err == nil {
		t.Fatal("none accepted")
	}
	if _, err := NewFakeBackend(ModelSpec{}); err == nil {
		t.Fatal("empty spec accepted")
	}
}

func TestFakeBackendInfo(t *testing.T) {
	spec, err := Lookup("qwen3")
	if err != nil {
		t.Fatal(err)
	}
	b, err := NewFakeBackend(spec)
	if err != nil {
		t.Fatal(err)
	}
	info := b.Info()
	if info.Provider != "fake" || info.Accelerator != "none" || info.ModelID != "qwen3" || info.Dims != spec.DefaultDims || info.MaxTokens != spec.MaxTokens {
		t.Fatalf("info = %+v", info)
	}
}

func TestFakeBackendDeterministicUnitVectors(t *testing.T) {
	spec, err := Lookup("gemma2")
	if err != nil {
		t.Fatal(err)
	}
	b, err := NewFakeBackend(spec)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	first, err := b.Embed(ctx, []string{"alpha", "beta"})
	if err != nil {
		t.Fatal(err)
	}
	second, err := b.Embed(ctx, []string{"alpha", "beta"})
	if err != nil {
		t.Fatal(err)
	}
	if len(first) != 2 || len(first[0]) != spec.DefaultDims || len(first[1]) != spec.DefaultDims {
		t.Fatalf("shape = %d x %d", len(first), len(first[0]))
	}
	if !vecClose(first[0], second[0]) || !vecClose(first[1], second[1]) {
		t.Fatal("same input changed")
	}
	if vecClose(first[0], first[1]) {
		t.Fatal("different inputs matched")
	}
	if vecClose(first[0], shaUnit(spec.FormatQuery("alpha"), spec.DefaultDims)) {
		t.Fatal("FormatQuery was applied")
	}
	want := shaUnit("alpha", spec.DefaultDims)
	if !vecClose(first[0], want) {
		t.Fatalf("alpha = %v, want %v", first[0][:4], want[:4])
	}
	if n := l2(first[0]); math.Abs(n-1) > 1e-5 {
		t.Fatalf("norm = %v", n)
	}
	if signBits(first[0]) == signBits(first[1]) {
		t.Fatal("sign sketches match")
	}
	var neg, pos bool
	for _, v := range first[0] {
		if v < 0 {
			neg = true
		} else {
			pos = true
		}
	}
	if !neg || !pos {
		t.Fatal("expected both signs")
	}
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestSelectProviderFallbackLogsOnce(t *testing.T) {
	var lines []string
	got, err := selectProvider([]string{"CoreML", "CPU"}, func(p string) error {
		if p == "CoreML" {
			return fmt.Errorf("coreml unavailable")
		}
		return nil
	}, func(s string) { lines = append(lines, s) })
	if err != nil {
		t.Fatal(err)
	}
	if got != "CPU" {
		t.Fatalf("provider = %s", got)
	}
	if len(lines) != 1 || !strings.Contains(lines[0], "CoreML") || !strings.Contains(lines[0], "CPU") {
		t.Fatalf("log = %v", lines)
	}
}

func TestSelectProviderCPUOnlySilent(t *testing.T) {
	n := 0
	got, err := selectProvider([]string{"CPU"}, func(string) error { return nil }, func(string) { n++ })
	if err != nil || got != "CPU" || n != 0 {
		t.Fatalf("got %s err %v logs %d", got, err, n)
	}
}

func TestSelectProviderNilLog(t *testing.T) {
	got, err := selectProvider([]string{"CoreML", "CPU"}, func(p string) error {
		if p != "CPU" {
			return fmt.Errorf("no")
		}
		return nil
	}, nil)
	if err != nil || got != "CPU" {
		t.Fatalf("got %s err %v", got, err)
	}
}

func TestSelectProviderAllFail(t *testing.T) {
	_, err := selectProvider([]string{"CUDA", "ROCm", "OpenVINO", "CPU"}, func(string) error {
		return fmt.Errorf("session unavailable")
	}, func(string) { t.Fatal("logged on total failure") })
	if err == nil || !strings.Contains(err.Error(), "session unavailable") {
		t.Fatalf("err = %v", err)
	}
}

func TestProvidersFor(t *testing.T) {
	cases := []struct {
		goos, goarch, want string
	}{
		{"darwin", "arm64", "CoreML,CPU"},
		{"darwin", "amd64", "CPU"},
		{"linux", "amd64", "CUDA,ROCm,OpenVINO,CPU"},
		{"linux", "arm64", "CUDA,ROCm,OpenVINO,CPU"},
		{"windows", "amd64", "CPU"},
	}
	for _, tc := range cases {
		got := strings.Join(providersFor(tc.goos, tc.goarch), ",")
		if got != tc.want {
			t.Errorf("%s/%s = %s, want %s", tc.goos, tc.goarch, got, tc.want)
		}
	}
}

func TestPoolHiddenGemma2AndQwen3(t *testing.T) {
	gemma, err := Lookup("gemma2")
	if err != nil {
		t.Fatal(err)
	}
	got, err := poolHidden(gemma, [][]float32{filled(768, 1)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != gemma.DefaultDims {
		t.Fatalf("gemma len = %d", len(got))
	}
	want := float32(1 / math.Sqrt(float64(gemma.DefaultDims)))
	for i, v := range got {
		if math.Abs(float64(v-want)) > 1e-5 {
			t.Fatalf("gemma dim %d = %v", i, v)
		}
	}

	qwen, err := Lookup("qwen3")
	if err != nil {
		t.Fatal(err)
	}
	row := filled(1024, 0)
	row[0] = 4
	got, err = poolHidden(qwen, [][]float32{filled(1024, 1), row}, []bool{false, true})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != qwen.DefaultDims || math.Abs(float64(got[0]-1)) > 1e-5 || got[1] != 0 {
		t.Fatalf("qwen pool = %v", got[:2])
	}
}

func TestRuntimeEmbedMissingTokenizer(t *testing.T) {
	spec, err := Lookup("gemma2")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	b := &runtimeBackend{spec: spec, cacheDir: dir}
	_, err = b.Embed(context.Background(), []string{"foo"})
	want := filepath.Join(dir, "models", "gemma2", "tokenizer.json")
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("err = %v, want %s", err, want)
	}
}

func TestRuntimeEmbedSessionUnavailable(t *testing.T) {
	spec, err := Lookup("gemma2")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	modelDir := filepath.Join(dir, "models", spec.ID)
	if err := os.MkdirAll(modelDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(modelDir, "tokenizer.json"), []byte(miniTokenizer), 0o644); err != nil {
		t.Fatal(err)
	}
	b := &runtimeBackend{spec: spec, cacheDir: dir}
	vecs, err := b.Embed(context.Background(), []string{"foo"})
	if err == nil || vecs != nil || !strings.Contains(err.Error(), "session unavailable") {
		t.Fatalf("vecs=%v err=%v", vecs, err)
	}
}

func TestEncodeQueriesUsesPrefix(t *testing.T) {
	spec, err := Lookup("gemma2")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "tokenizer.json")
	if err := os.WriteFile(path, []byte(miniTokenizer), 0o644); err != nil {
		t.Fatal(err)
	}
	tok, err := tokens.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	got := encodeQueries(spec, tok, []string{"foo"})
	if !reflect.DeepEqual(got, [][]uint32{tok.Encode(spec.FormatQuery("foo"))}) {
		t.Fatalf("encoded = %v", got)
	}
	if reflect.DeepEqual(got[0], tok.Encode("foo")) {
		t.Fatal("query prefix was not applied")
	}
}

const miniTokenizer = `{
  "model": {
    "type": "BPE",
    "unk_token": "<unk>",
    "vocab": {"<unk>": 0, "a": 1},
    "merges": []
  }
}`

func shaUnit(text string, dims int) []float32 {
	raw := make([]float32, dims)
	h := sha256.New()
	var n uint32
	var block []byte
	var ctr [4]byte
	for i := 0; i < dims; {
		binary.LittleEndian.PutUint32(ctr[:], n)
		n++
		h.Reset()
		_, _ = h.Write([]byte(text))
		_, _ = h.Write(ctr[:])
		block = h.Sum(block[:0])
		for _, b := range block {
			if i == dims {
				break
			}
			raw[i] = float32(int(b) - 128)
			i++
		}
	}
	return normalize(raw)
}

func signBits(v []float32) string {
	b := make([]byte, (len(v)+7)/8)
	for i, x := range v {
		if x >= 0 {
			b[i/8] |= 1 << (i % 8)
		}
	}
	return string(b)
}

func l2(v []float32) float64 {
	var sum float64
	for _, x := range v {
		sum += float64(x) * float64(x)
	}
	return math.Sqrt(sum)
}

func vecClose(a, b []float32) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if math.Abs(float64(a[i]-b[i])) > 1e-6 {
			return false
		}
	}
	return true
}
