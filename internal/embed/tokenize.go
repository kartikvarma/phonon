package embed

import (
	"encoding/json"
	"os"

	"phonon/internal/tokens"
)

type modelTokenizer struct {
	tok    tokens.Tokenizer
	bosIDs []uint32
	eosIDs []uint32
	padID  uint32
}

type hfTokenizerPostConfig struct {
	AddedTokens []struct {
		ID      uint32 `json:"id"`
		Content string `json:"content"`
	} `json:"added_tokens"`
	PostProcessor json.RawMessage `json:"post_processor"`
}

type hfPostProcessorNode struct {
	Type          string                 `json:"type"`
	Processors    []hfPostProcessorNode  `json:"processors"`
	Single        []hfTemplateItem       `json:"single"`
	SpecialTokens map[string]hfTokenSpec `json:"special_tokens"`
}

type hfTemplateItem struct {
	SpecialToken *struct {
		ID string `json:"id"`
	} `json:"SpecialToken"`
	Sequence *struct {
		ID string `json:"id"`
	} `json:"Sequence"`
}

type hfTokenSpec struct {
	IDs []uint32 `json:"ids"`
}

func openModelTokenizer(path string) (*modelTokenizer, error) {
	tok, err := tokens.Open(path)
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var cfg hfTokenizerPostConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return nil, err
	}
	bos, eos := parsePostProcessor(cfg.PostProcessor)
	padID := resolvePadID(cfg.AddedTokens)
	return &modelTokenizer{
		tok:    tok,
		bosIDs: bos,
		eosIDs: eos,
		padID:  padID,
	}, nil
}

func resolvePadID(added []struct {
	ID      uint32 `json:"id"`
	Content string `json:"content"`
}) uint32 {
	for _, tok := range added {
		if tok.Content == "<pad>" {
			return tok.ID
		}
	}
	for _, tok := range added {
		if tok.Content == "<|endoftext|>" {
			return tok.ID
		}
	}
	return 0
}

func parsePostProcessor(raw json.RawMessage) (bosIDs, eosIDs []uint32) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var node hfPostProcessorNode
	if err := json.Unmarshal(raw, &node); err != nil {
		return nil, nil
	}
	return extractTemplateTokens(node)
}

func extractTemplateTokens(node hfPostProcessorNode) (bosIDs, eosIDs []uint32) {
	switch node.Type {
	case "TemplateProcessing":
		seenSeq := false
		for _, item := range node.Single {
			if item.Sequence != nil {
				seenSeq = true
				continue
			}
			if item.SpecialToken == nil {
				continue
			}
			spec, ok := node.SpecialTokens[item.SpecialToken.ID]
			if !ok {
				continue
			}
			if seenSeq {
				eosIDs = append(eosIDs, spec.IDs...)
			} else {
				bosIDs = append(bosIDs, spec.IDs...)
			}
		}
		return bosIDs, eosIDs
	case "Sequence":
		for _, sub := range node.Processors {
			b, e := extractTemplateTokens(sub)
			bosIDs = append(bosIDs, b...)
			eosIDs = append(eosIDs, e...)
		}
		return bosIDs, eosIDs
	default:
		return nil, nil
	}
}

// Encode tokenizes text, enforces maxTokens while preserving BOS/EOS special tokens,
// and ensures at least one token ID is returned.
func (m *modelTokenizer) Encode(text string, maxTokens int) []uint32 {
	raw := m.tok.Encode(text)
	if maxTokens > 0 {
		budget := maxTokens - len(m.bosIDs) - len(m.eosIDs)
		if budget < 0 {
			budget = 0
		}
		if len(raw) > budget {
			raw = raw[:budget]
		}
	}
	out := make([]uint32, 0, len(m.bosIDs)+len(raw)+len(m.eosIDs))
	out = append(out, m.bosIDs...)
	out = append(out, raw...)
	out = append(out, m.eosIDs...)
	if len(out) == 0 {
		return []uint32{m.padID}
	}
	return out
}

func encodeBatch(m *modelTokenizer, inputs []string, maxTokens int) (inputIDs, attnMask []int64, masks [][]bool, seqLen int) {
	seqs := make([][]uint32, len(inputs))
	seqLen = 1
	for i, text := range inputs {
		seq := m.Encode(text, maxTokens)
		seqs[i] = seq
		if len(seq) > seqLen {
			seqLen = len(seq)
		}
	}
	total := len(inputs) * seqLen
	inputIDs = make([]int64, total)
	attnMask = make([]int64, total)
	masks = make([][]bool, len(inputs))
	for i, seq := range seqs {
		mask := make([]bool, seqLen)
		base := i * seqLen
		for j := 0; j < seqLen; j++ {
			if j < len(seq) {
				inputIDs[base+j] = int64(seq[j])
				attnMask[base+j] = 1
				mask[j] = true
			} else {
				inputIDs[base+j] = int64(m.padID)
			}
		}
		masks[i] = mask
	}
	return inputIDs, attnMask, masks, seqLen
}
