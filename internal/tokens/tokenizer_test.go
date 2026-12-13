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

	// 3) Real ByteLevel sequence (Split GPT-2 regex + ByteLevel use_regex=false):
	// contractions ("don't"), repeated whitespace ("a  b"), multibyte UTF-8,
	// single-occurrence BPE merge ordering (["a","b","a","b"] -> ["aba","b"]),
	// and unknown byte-level rune fallback via <0xHH> / <unk>.
	realPath := filepath.Join(dir, "real_bytelevel.json")
	realJSON := `{
  "added_tokens": [
    {"id": 0, "content": "<unk>", "special": true}
  ],
  "pre_tokenizer": {
    "type": "Sequence",
    "pretokenizers": [
      {
        "type": "Split",
        "pattern": {"Regex": "'s|'t|'re|'ve|'m|'ll|'d| ?\\p{L}+| ?\\p{N}+| ?[^\\s\\p{L}\\p{N}]+|\\s+(?!\\S)|\\s+"},
        "behavior": "Isolated",
        "invert": false
      },
      {
        "type": "ByteLevel",
        "add_prefix_space": false,
        "use_regex": false
      }
    ]
  },
  "decoder": {"type": "ByteLevel"},
  "model": {
    "type": "BPE",
    "unk_token": "<unk>",
    "vocab": {
      "<unk>": 0,
      "d": 1, "o": 2, "n": 3, "'": 4, "t": 5, "a": 6, "b": 7,
      "Ġ": 8, "c": 9, "f": 10, "é": 11,
      "don": 12, "'t": 13,
      "Ġa": 14, "Ġb": 15,
      "ab": 16, "aba": 17,
      "caf": 18, "Ã": 19, "©": 20,
      "<0x20>": 21,
      "Ä": 22, "£": 23
    },
    "merges": [
      "ab a",
      "a b",
      "d o",
      "do n",
      "' t",
      "Ġ a",
      "Ġ b",
      "c a",
      "ca f"
    ]
  }
}`
	if err := os.WriteFile(realPath, []byte(realJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	realTok, err := Open(realPath)
	if err != nil {
		t.Fatalf("Open(%q): %v", realPath, err)
	}
	// Contraction: "don't" splits into "don" (12) + "'t" (13), not "don"+"'"+"t".
	if got := realTok.Encode("don't"); !reflect.DeepEqual(got, []uint32{12, 13}) {
		t.Fatalf("contraction Encode(\"don't\") = %v, want [12 13]", got)
	}
	// Repeated spaces: "a  b" splits into "a" (6) + " " (8) + " b" (15).
	if got := realTok.Encode("a  b"); !reflect.DeepEqual(got, []uint32{6, 8, 15}) {
		t.Fatalf("double space Encode(\"a  b\") = %v, want [6 8 15]", got)
	}
	if got := realTok.Decode([]uint32{6, 8, 15}); got != "a  b" {
		t.Fatalf("double space Decode = %q, want %q", got, "a  b")
	}
	// Single-occurrence merge priority: (ab,a)=0 beats (a,b)=1 so "abab" -> ["aba", "b"] = [17, 7].
	if got := realTok.Encode("abab"); !reflect.DeepEqual(got, []uint32{17, 7}) {
		t.Fatalf("BPE merge priority Encode(\"abab\") = %v, want [17 7]", got)
	}
	// Multibyte UTF-8: "café" -> "caf"(18) + 0xC3(Ã=19) + 0xA9(©=20) -> round-trips cleanly.
	cafeIDs := realTok.Encode("café")
	if !reflect.DeepEqual(cafeIDs, []uint32{18, 19, 20}) {
		t.Fatalf("multibyte Encode(\"café\") = %v, want [18 19 20]", cafeIDs)
	}
	if got := realTok.Decode(cafeIDs); got != "café" {
		t.Fatalf("multibyte Decode = %q, want %q", got, "café")
	}
	// Unknown symbol containing byte-level 'Ġ' when 'Ġ' is removed from vocab must map back to <0x20> (not UTF-8 bytes of U+0120).
	hf := realTok.(*hfBPETokenizer)
	delete(hf.vocab, "Ġ")
	if got := realTok.Encode("a  b"); !reflect.DeepEqual(got, []uint32{6, 21, 15}) {
		t.Fatalf("byte-level <0x20> fallback = %v, want [6 21 15]", got)
	}

	// 4) Metaspace + Normalizer (Replace + Lowercase).
	metaPath := filepath.Join(dir, "metaspace.json")
	metaJSON := `{
  "normalizer": {
    "type": "Sequence",
    "normalizers": [
      {"type": "Replace", "pattern": {"String": "\t"}, "content": " "},
      {"type": "Lowercase"}
    ]
  },
  "pre_tokenizer": {"type": "Metaspace", "replacement": "▁", "prepend_scheme": "always"},
  "decoder": {"type": "Metaspace", "replacement": "▁", "prepend_scheme": "always"},
  "model": {
    "type": "BPE",
    "vocab": {"▁": 0, "h": 1, "i": 2, "▁hi": 3, "▁go": 4, "g": 5, "o": 6},
    "merges": ["▁ h", "▁h i", "▁ g", "▁g o"]
  }
}`
	if err := os.WriteFile(metaPath, []byte(metaJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	metaTok, err := Open(metaPath)
	if err != nil {
		t.Fatalf("Open(%q): %v", metaPath, err)
	}
	metaIDs := metaTok.Encode("HI\tGo")
	if !reflect.DeepEqual(metaIDs, []uint32{3, 4}) {
		t.Fatalf("Metaspace Encode = %v, want [3 4]", metaIDs)
	}
	if got := metaTok.Decode(metaIDs); got != "hi go" {
		t.Fatalf("Metaspace Decode = %q, want %q", got, "hi go")
	}

	// 5) NFC normalizer: composed "caf\u00e9" and decomposed "cafe\u0301" produce identical IDs.
	nfcPath := filepath.Join(dir, "nfc.json")
	nfcJSON := `{
  "normalizer": {"type": "NFC"},
  "pre_tokenizer": {"type": "WhitespaceSplit"},
  "model": {
    "type": "BPE",
    "vocab": {"c": 0, "a": 1, "f": 2, "é": 3, "ca": 4, "caf": 5, "café": 6},
    "merges": ["c a", "ca f", "caf é"]
  }
}`
	if err := os.WriteFile(nfcPath, []byte(nfcJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	nfcTok, err := Open(nfcPath)
	if err != nil {
		t.Fatalf("Open(%q): %v", nfcPath, err)
	}
	composed := nfcTok.Encode("caf\u00e9")
	decomposed := nfcTok.Encode("cafe\u0301")
	if !reflect.DeepEqual(composed, []uint32{6}) || !reflect.DeepEqual(composed, decomposed) {
		t.Fatalf("NFC Encode composed=%v decomposed=%v, want [6]", composed, decomposed)
	}

	// 6) Error cases: missing file, unsupported model type, unknown normalizer, unknown pre_tokenizer.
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
	badNormPath := filepath.Join(dir, "bad_norm.json")
	if err := os.WriteFile(badNormPath, []byte(`{"normalizer":{"type":"BertNormalizer"},"model":{"type":"BPE","vocab":{"a":0},"merges":[]}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(badNormPath); err == nil {
		t.Fatal("expected error for unsupported normalizer type")
	}
	badPrePath := filepath.Join(dir, "bad_pre.json")
	if err := os.WriteFile(badPrePath, []byte(`{"pre_tokenizer":{"type":"Punctuation"},"model":{"type":"BPE","vocab":{"a":0},"merges":[]}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(badPrePath); err == nil {
		t.Fatal("expected error for unsupported pre_tokenizer type")
	}
}
