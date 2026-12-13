package embed

import (
	"math"
	"strings"
	"testing"
)

func TestLookupProfiles(t *testing.T) {
	def, err := Lookup("")
	if err != nil {
		t.Fatal(err)
	}
	if def.ID != "gemma2" || def.NativeDims != 768 || def.DefaultDims != 256 || def.MaxTokens != 2048 {
		t.Fatalf("default = %+v", def)
	}
	if def.Pooling != "mean" || def.Quantization != "q8" {
		t.Fatalf("gemma2 pooling/quant = %s %s", def.Pooling, def.Quantization)
	}
	if got := def.FormatQuery("foo"); got != "task: code retrieval | query: foo" {
		t.Fatalf("FormatQuery = %q", got)
	}
	if got := def.FormatDoc("a.go", "Foo", "return 1"); got != "title: a.go:Foo | text: return 1" {
		t.Fatalf("FormatDoc = %q", got)
	}
	if err := def.CheckQuantization("fp16"); err == nil {
		t.Fatal("gemma2 accepted fp16")
	}
	if err := def.CheckQuantization("q4"); err != nil {
		t.Fatal(err)
	}

	qwen, err := Lookup("qwen3")
	if err != nil {
		t.Fatal(err)
	}
	if qwen.Pooling != "last" || qwen.NativeDims != 1024 || qwen.DefaultDims != 256 {
		t.Fatalf("qwen3 = %+v", qwen)
	}
	if !strings.HasPrefix(qwen.FormatQuery("bar"), "Instruct: Given a code search query") || !strings.HasSuffix(qwen.FormatQuery("bar"), "Query: bar") {
		t.Fatalf("qwen3 query = %q", qwen.FormatQuery("bar"))
	}
	if qwen.FormatDoc("a.go", "Foo", "body") != "body" {
		t.Fatalf("qwen3 doc = %q", qwen.FormatDoc("a.go", "Foo", "body"))
	}
	if qwen.Allowed(16, true) != true || qwen.Allowed(16, false) || qwen.Allowed(8, true) {
		t.Fatalf("qwen3 gate: 16/accel=%v 16/cpu=%v 8/accel=%v", qwen.Allowed(16, true), qwen.Allowed(16, false), qwen.Allowed(8, true))
	}

	off, err := Lookup("none")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := off.Pool([][]float32{{1}}, nil, 1); err == nil {
		t.Fatal("none pooled")
	}
	if _, err := Lookup("missing"); err == nil {
		t.Fatal("missing profile accepted")
	}
}

func TestGemma2MeanPoolTruncatesAndNormalizes(t *testing.T) {
	spec, err := Lookup("gemma2")
	if err != nil {
		t.Fatal(err)
	}
	keep := filled(768, 1)
	drop := filled(768, 9)
	got, err := spec.Pool([][]float32{keep, drop}, []bool{true, false}, 256)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 256 {
		t.Fatalf("len = %d", len(got))
	}
	want := float32(1 / math.Sqrt(256))
	for i, v := range got {
		if math.Abs(float64(v-want)) > 1e-5 {
			t.Fatalf("dim %d = %v, want %v", i, v, want)
		}
	}
}

func TestQwen3LastTokenPool(t *testing.T) {
	spec, err := Lookup("qwen3")
	if err != nil {
		t.Fatal(err)
	}
	last := filled(1024, 0)
	last[0] = 3
	got, err := spec.Pool([][]float32{filled(1024, 1), last}, []bool{true, true}, 256)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 256 || math.Abs(float64(got[0]-1)) > 1e-5 || got[1] != 0 {
		t.Fatalf("last-token pool = %v", got[:2])
	}
}

func TestPoolRejectsShortMask(t *testing.T) {
	spec, err := Lookup("gemma2")
	if err != nil {
		t.Fatal(err)
	}
	_, err = spec.Pool([][]float32{filled(768, 1), filled(768, 1)}, []bool{true}, 8)
	if err == nil || !strings.Contains(err.Error(), "mask length") {
		t.Fatalf("err = %v", err)
	}
	_, err = spec.Pool([][]float32{filled(768, 1)}, []bool{true, false}, 8)
	if err == nil || !strings.Contains(err.Error(), "mask length") {
		t.Fatalf("long mask err = %v", err)
	}
}

func filled(n int, v float32) []float32 {
	out := make([]float32, n)
	for i := range out {
		out[i] = v
	}
	return out
}
