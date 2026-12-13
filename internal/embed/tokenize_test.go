package embed

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestModelTokenizerGemma2TemplateAndPad(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tokenizer.json")
	raw := `{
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
	if err := os.WriteFile(path, []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	mt, err := openModelTokenizer(path)
	if err != nil {
		t.Fatal(err)
	}
	if mt.padID != 0 {
		t.Fatalf("padID = %d, want 0", mt.padID)
	}
	got := mt.Encode("aba", 10)
	if !reflect.DeepEqual(got, []uint32{2, 4, 5, 4, 1}) {
		t.Fatalf("Encode = %v", got)
	}
	// Truncates raw tokens while preserving BOS and EOS.
	trunc := mt.Encode("aba", 4)
	if !reflect.DeepEqual(trunc, []uint32{2, 4, 5, 1}) {
		t.Fatalf("truncated = %v", trunc)
	}
}

func TestModelTokenizerQwen3SequenceAndBatchPad(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tokenizer.json")
	raw := `{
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
	if err := os.WriteFile(path, []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	mt, err := openModelTokenizer(path)
	if err != nil {
		t.Fatal(err)
	}
	if mt.padID != 151643 {
		t.Fatalf("padID = %d, want 151643", mt.padID)
	}
	ids, mask, boolMasks, seqLen := encodeBatch(mt, []string{"a", "aba"}, 2048)
	if seqLen != 4 {
		t.Fatalf("seqLen = %d, want 4", seqLen)
	}
	wantIDs := []int64{10, 151643, 151643, 151643, 10, 11, 10, 151643}
	wantMask := []int64{1, 1, 0, 0, 1, 1, 1, 1}
	if !reflect.DeepEqual(ids, wantIDs) {
		t.Fatalf("ids = %v, want %v", ids, wantIDs)
	}
	if !reflect.DeepEqual(mask, wantMask) {
		t.Fatalf("mask = %v, want %v", mask, wantMask)
	}
	wantBool := [][]bool{{true, true, false, false}, {true, true, true, true}}
	if !reflect.DeepEqual(boolMasks, wantBool) {
		t.Fatalf("boolMasks = %v, want %v", boolMasks, wantBool)
	}
}

func TestModelTokenizerEmptyInputFallback(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tokenizer.json")
	if err := os.WriteFile(path, []byte(miniTokenizer), 0o644); err != nil {
		t.Fatal(err)
	}
	mt, err := openModelTokenizer(path)
	if err != nil {
		t.Fatal(err)
	}
	got := mt.Encode("", 16)
	if !reflect.DeepEqual(got, []uint32{0}) {
		t.Fatalf("empty Encode = %v, want [0]", got)
	}
}
