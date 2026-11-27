package tokens

import (
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
)

func TestOpenBuiltinsAndRoundTrip(t *testing.T) {
	def := Default()
	if def.Encoding() != "o200k_base" {
		t.Fatalf("Default encoding = %q", def.Encoding())
	}

	// Known o200k_base vector: "hello world" -> [24912, 2375]
	helloIDs := def.Encode("hello world")
	wantHello := []uint32{24912, 2375}
	if !reflect.DeepEqual(helloIDs, wantHello) {
		t.Fatalf("o200k_base Encode(\"hello world\") = %v, want %v", helloIDs, wantHello)
	}

	fixtures := []struct {
		name string
		text string
	}{
		{"go", "package main\n\nimport \"fmt\"\n\nfunc Greet(name string) string {\n\treturn fmt.Sprintf(\"Hello, %s! 🚀\", name)\n}\n"},
		{"python", "def greet(name: str) -> str:\n    # greeting with unicode: café, naïve\n    return f\"Hello, {name}!\"\n"},
		{"typescript", "export async function fetchUser(id: number): Promise<{ name: string }> {\n  return { name: `user_${id}` };\n}\n"},
		{"empty", ""},
	}

	for _, spec := range []string{"", "o200k_base", "cl100k_base"} {
		tok, err := Open(spec)
		if err != nil {
			t.Fatalf("Open(%q): %v", spec, err)
		}
		for _, fx := range fixtures {
			ids := tok.Encode(fx.text)
			if got := tok.Count(fx.text); got != len(ids) {
				t.Fatalf("%s/%s: Count=%d != len(Encode)=%d", spec, fx.name, got, len(ids))
			}
			decoded := tok.Decode(ids)
			if decoded != fx.text {
				t.Fatalf("%s/%s: round-trip mismatch:\ngot:  %q\nwant: %q", spec, fx.name, decoded, fx.text)
			}
		}
	}
}

func TestTokenizerConcurrency(t *testing.T) {
	tok := Default()
	sample := "func (s *Store) LookupPosting(gram uint32) []uint32 { return nil }\n"
	wantIDs := tok.Encode(sample)
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 25; j++ {
				ids := tok.Encode(sample)
				if !reflect.DeepEqual(ids, wantIDs) {
					t.Errorf("concurrent Encode mismatch: %v vs %v", ids, wantIDs)
					return
				}
				if tok.Count(sample) != len(ids) {
					t.Errorf("concurrent Count mismatch")
					return
				}
				if got := tok.Decode(ids); got != sample {
					t.Errorf("concurrent Decode mismatch: %q", got)
					return
				}
			}
		}()
	}
	wg.Wait()
}

func TestHFTokenizerJSON(t *testing.T) {
	dir := t.TempDir()

	// 1) ByteLevel BPE with []string merges and special tokens.
	strPath := filepath.Join(dir, "tok_str.json")
	strJSON := `{
  "added_tokens": [
    {"id": 100, "content": "<|endoftext|>", "special": true}
  ],
  "pre_tokenizer": {"type": "ByteLevel"},
  "decoder": {"type": "ByteLevel"},
  "model": {
    "type": "BPE",
    "vocab": {
      "h": 0, "e": 1, "l": 2, "o": 3, "Ġ": 4, "w": 5, "r": 6, "d": 7, "!": 8,
      "he": 9, "ll": 10, "hell": 11, "hello": 12, "Ġw": 13, "or": 14, "ld": 15, "orld": 16, "Ġworld": 17
    },
    "merges": [
      "h e",
      "l l",
      "he ll",
      "hell o",
      "Ġ w",
      "o r",
      "l d",
      "or ld",
      "Ġw orld"
    ]
  }
}`
	if err := os.WriteFile(strPath, []byte(strJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	tok, err := Open(strPath)
	if err != nil {
		t.Fatalf("Open(%q): %v", strPath, err)
	}
	if tok.Encoding() != "tok_str.json" {
		t.Fatalf("Encoding = %q", tok.Encoding())
	}
	input := "hello world!<|endoftext|>"
	ids := tok.Encode(input)
	want := []uint32{12, 17, 8, 100}
	if !reflect.DeepEqual(ids, want) {
		t.Fatalf("HF Encode = %v, want %v", ids, want)
	}
	if tok.Count(input) != len(want) {
		t.Fatalf("HF Count = %d, want %d", tok.Count(input), len(want))
	}
	if got := tok.Decode(ids); got != input {
		t.Fatalf("HF Decode = %q, want %q", got, input)
	}

	// 2) [][]string merges format without ByteLevel.
	pairPath := filepath.Join(dir, "tok_pair.json")
	pairJSON := `{
  "model": {
    "type": "BPE",
    "vocab": {"a": 0, "b": 1, "c": 2, "ab": 3, "abc": 4},
    "merges": [["a", "b"], ["ab", "c"]]
  }
}`
	if err := os.WriteFile(pairPath, []byte(pairJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	tok2, err := Open(pairPath)
	if err != nil {
		t.Fatalf("Open(%q): %v", pairPath, err)
	}
	ids2 := tok2.Encode("abc")
	if !reflect.DeepEqual(ids2, []uint32{4}) {
		t.Fatalf("pair merges Encode = %v, want [4]", ids2)
	}
	if tok2.Decode(ids2) != "abc" {
		t.Fatalf("pair merges Decode = %q", tok2.Decode(ids2))
	}

	// 3) Error cases: missing file and unsupported model type.
	if _, err := Open(filepath.Join(dir, "missing.json")); err == nil {
		t.Fatal("expected error for missing tokenizer file")
	}
	badPath := filepath.Join(dir, "unigram.json")
	if err := os.WriteFile(badPath, []byte(`{"model":{"type":"Unigram","vocab":{"a":0}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(badPath); err == nil {
		t.Fatal("expected error for unsupported model type")
	}
}
