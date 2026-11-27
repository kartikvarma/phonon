package tokens

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

type hfAddedToken struct {
	ID      uint32 `json:"id"`
	Content string `json:"content"`
	Special bool   `json:"special"`
}

type hfStage struct {
	Type          string    `json:"type"`
	PreTokenizers []hfStage `json:"pretokenizers"`
	Decoders      []hfStage `json:"decoders"`
}

type hfTokenizerFile struct {
	AddedTokens  []hfAddedToken  `json:"added_tokens"`
	PreTokenizer json.RawMessage `json:"pre_tokenizer"`
	Decoder      json.RawMessage `json:"decoder"`
	Model        struct {
		Type   string            `json:"type"`
		Vocab  map[string]uint32 `json:"vocab"`
		Merges json.RawMessage   `json:"merges"`
		Unk    string            `json:"unk_token"`
	} `json:"model"`
}

type hfBPETokenizer struct {
	name      string
	vocab     map[string]uint32
	idToToken []string
	ranks     map[[2]string]int
	specials  []hfAddedToken
	byteLevel bool
	unkID     uint32
	hasUnk    bool
}

var (
	byteToRune [256]rune
	runeToByte map[rune]byte
)

func init() {
	isDirect := func(b int) bool {
		return (b >= '!' && b <= '~') || (b >= 0xA1 && b <= 0xAC) || (b >= 0xAE && b <= 0xFF)
	}
	runeToByte = make(map[rune]byte, 256)
	nextExtra := rune(256)
	for b := 0; b < 256; b++ {
		var r rune
		if isDirect(b) {
			r = rune(b)
		} else {
			r = nextExtra
			nextExtra++
		}
		byteToRune[b] = r
		runeToByte[r] = byte(b)
	}
}

func openHFTokenizerJSON(path string) (Tokenizer, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read tokenizer %q: %w", path, err)
	}
	var doc hfTokenizerFile
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("parse tokenizer %q: %w", path, err)
	}
	if doc.Model.Type != "" && doc.Model.Type != "BPE" {
		return nil, fmt.Errorf("unsupported tokenizer model type %q (expected BPE)", doc.Model.Type)
	}
	if len(doc.Model.Vocab) == 0 {
		return nil, fmt.Errorf("tokenizer %q has empty vocab", path)
	}
	merges, err := parseMerges(doc.Model.Merges)
	if err != nil {
		return nil, fmt.Errorf("parse merges in %q: %w", path, err)
	}

	vocab := make(map[string]uint32, len(doc.Model.Vocab)+len(doc.AddedTokens))
	var maxID uint32
	for tok, id := range doc.Model.Vocab {
		vocab[tok] = id
		if id > maxID {
			maxID = id
		}
	}
	var specials []hfAddedToken
	for _, add := range doc.AddedTokens {
		if add.Content == "" {
			continue
		}
		vocab[add.Content] = add.ID
		if add.ID > maxID {
			maxID = add.ID
		}
		if add.Special {
			specials = append(specials, add)
		}
	}
	sort.Slice(specials, func(i, j int) bool {
		if len(specials[i].Content) != len(specials[j].Content) {
			return len(specials[i].Content) > len(specials[j].Content)
		}
		return specials[i].Content < specials[j].Content
	})

	idToToken := make([]string, int(maxID)+1)
	for tok, id := range vocab {
		if int(id) < len(idToToken) {
			idToToken[id] = tok
		}
	}
	for _, add := range doc.AddedTokens {
		if add.Content != "" && int(add.ID) < len(idToToken) {
			idToToken[add.ID] = add.Content
		}
	}

	ranks := make(map[[2]string]int, len(merges))
	for idx, pair := range merges {
		ranks[pair] = idx
	}

	var unkID uint32
	hasUnk := false
	if doc.Model.Unk != "" {
		if id, ok := vocab[doc.Model.Unk]; ok {
			unkID = id
			hasUnk = true
		}
	}

	byteLevel := hasByteLevel(doc.PreTokenizer) || hasByteLevel(doc.Decoder)
	name := filepath.Base(path)
	if name == "" || name == "." {
		name = path
	}

	return &hfBPETokenizer{
		name:      name,
		vocab:     vocab,
		idToToken: idToToken,
		ranks:     ranks,
		specials:  specials,
		byteLevel: byteLevel,
		unkID:     unkID,
		hasUnk:    hasUnk,
	}, nil
}

func parseMerges(raw json.RawMessage) ([][2]string, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var strList []string
	if err := json.Unmarshal(raw, &strList); err == nil {
		out := make([][2]string, 0, len(strList))
		for _, line := range strList {
			a, b, ok := strings.Cut(line, " ")
			if !ok {
				return nil, fmt.Errorf("invalid merge entry %q", line)
			}
			out = append(out, [2]string{a, b})
		}
		return out, nil
	}
	var pairList [][]string
	if err := json.Unmarshal(raw, &pairList); err == nil {
		out := make([][2]string, 0, len(pairList))
		for _, pair := range pairList {
			if len(pair) != 2 {
				return nil, fmt.Errorf("invalid merge pair length %d", len(pair))
			}
			out = append(out, [2]string{pair[0], pair[1]})
		}
		return out, nil
	}
	return nil, fmt.Errorf("unsupported merges format")
}

func hasByteLevel(raw json.RawMessage) bool {
	if len(raw) == 0 || string(raw) == "null" {
		return false
	}
	var stage hfStage
	if json.Unmarshal(raw, &stage) != nil {
		return false
	}
	var walk func(hfStage) bool
	walk = func(s hfStage) bool {
		if s.Type == "ByteLevel" {
			return true
		}
		for _, sub := range s.PreTokenizers {
			if walk(sub) {
				return true
			}
		}
		for _, sub := range s.Decoders {
			if walk(sub) {
				return true
			}
		}
		return false
	}
	return walk(stage)
}

func (t *hfBPETokenizer) Encoding() string { return t.name }

func (t *hfBPETokenizer) Count(text string) int {
	return len(t.Encode(text))
}

func (t *hfBPETokenizer) Encode(text string) []uint32 {
	if text == "" {
		return nil
	}
	var ids []uint32
	for pos := 0; pos < len(text); {
		if tok, matched := t.matchSpecial(text[pos:]); matched {
			ids = append(ids, tok.ID)
			pos += len(tok.Content)
			continue
		}
		nextSpec := len(text)
		for _, sp := range t.specials {
			if idx := strings.Index(text[pos:], sp.Content); idx >= 0 && pos+idx < nextSpec {
				nextSpec = pos + idx
			}
		}
		ids = t.encodeSegment(ids, text[pos:nextSpec])
		pos = nextSpec
	}
	return ids
}

func (t *hfBPETokenizer) matchSpecial(s string) (hfAddedToken, bool) {
	for _, sp := range t.specials {
		if strings.HasPrefix(s, sp.Content) {
			return sp, true
		}
	}
	return hfAddedToken{}, false
}

func (t *hfBPETokenizer) encodeSegment(dst []uint32, seg string) []uint32 {
	for _, piece := range splitPreTokens(seg) {
		var symbols []string
		if t.byteLevel {
			symbols = make([]string, len(piece))
			for i := 0; i < len(piece); i++ {
				symbols[i] = string(byteToRune[piece[i]])
			}
		} else {
			for _, r := range piece {
				symbols = append(symbols, string(r))
			}
		}
		merged := t.bpe(symbols)
		for _, sym := range merged {
			if id, ok := t.vocab[sym]; ok {
				dst = append(dst, id)
				continue
			}
			for i := 0; i < len(sym); i++ {
				byteTok := fmt.Sprintf("<0x%02X>", sym[i])
				if id, ok := t.vocab[byteTok]; ok {
					dst = append(dst, id)
				} else if t.hasUnk {
					dst = append(dst, t.unkID)
				}
			}
		}
	}
	return dst
}

func (t *hfBPETokenizer) bpe(word []string) []string {
	if len(word) <= 1 || len(t.ranks) == 0 {
		return word
	}
	for len(word) > 1 {
		bestRank := -1
		var bestPair [2]string
		for i := 0; i+1 < len(word); i++ {
			pair := [2]string{word[i], word[i+1]}
			if r, ok := t.ranks[pair]; ok && (bestRank < 0 || r < bestRank) {
				bestRank = r
				bestPair = pair
			}
		}
		if bestRank < 0 {
			break
		}
		next := make([]string, 0, len(word))
		for i := 0; i < len(word); {
			if i+1 < len(word) && word[i] == bestPair[0] && word[i+1] == bestPair[1] {
				next = append(next, bestPair[0]+bestPair[1])
				i += 2
			} else {
				next = append(next, word[i])
				i++
			}
		}
		word = next
	}
	return word
}

func (t *hfBPETokenizer) Decode(ids []uint32) string {
	if len(ids) == 0 {
		return ""
	}
	var out strings.Builder
	specialSet := make(map[uint32]string, len(t.specials))
	for _, sp := range t.specials {
		specialSet[sp.ID] = sp.Content
	}
	var buf []byte
	flushBuf := func() {
		if len(buf) > 0 {
			out.Write(buf)
			buf = buf[:0]
		}
	}
	for _, id := range ids {
		if sp, ok := specialSet[id]; ok {
			flushBuf()
			out.WriteString(sp)
			continue
		}
		if int(id) >= len(t.idToToken) {
			continue
		}
		tok := t.idToToken[id]
		if tok == "" {
			continue
		}
		if strings.HasPrefix(tok, "<0x") && strings.HasSuffix(tok, ">") && len(tok) == 6 {
			if v, err := strconv.ParseUint(tok[3:5], 16, 8); err == nil {
				buf = append(buf, byte(v))
				continue
			}
		}
		if !t.byteLevel {
			flushBuf()
			out.WriteString(tok)
			continue
		}
		for _, r := range tok {
			if b, ok := runeToByte[r]; ok {
				buf = append(buf, b)
			} else {
				flushBuf()
				out.WriteRune(r)
			}
		}
	}
	flushBuf()
	return out.String()
}

// splitPreTokens splits text into GPT-style pre-token pieces (optional leading
// space attached to letters/numbers/punctuation, plus standalone whitespace runs)
// without requiring lookahead regex support.
func splitPreTokens(s string) []string {
	var pieces []string
	for i := 0; i < len(s); {
		r, w := utf8.DecodeRuneInString(s[i:])
		if r == ' ' && i+w < len(s) {
			nr, nw := utf8.DecodeRuneInString(s[i+w:])
			if !unicode.IsSpace(nr) {
				end := scanSameClass(s, i+w, nr, nw)
				pieces = append(pieces, s[i:end])
				i = end
				continue
			}
		}
		if unicode.IsSpace(r) {
			end := i + w
			for end < len(s) {
				nr, nw := utf8.DecodeRuneInString(s[end:])
				if !unicode.IsSpace(nr) {
					break
				}
				// Leave a trailing single space attached to the next non-space token.
				if nr == ' ' && end+nw < len(s) {
					after, _ := utf8.DecodeRuneInString(s[end+nw:])
					if !unicode.IsSpace(after) && end > i {
						break
					}
				}
				end += nw
			}
			pieces = append(pieces, s[i:end])
			i = end
			continue
		}
		end := scanSameClass(s, i, r, w)
		pieces = append(pieces, s[i:end])
		i = end
	}
	return pieces
}

func scanSameClass(s string, start int, first rune, firstW int) int {
	class := runeClass(first)
	end := start + firstW
	for end < len(s) {
		r, w := utf8.DecodeRuneInString(s[end:])
		if runeClass(r) != class {
			break
		}
		end += w
	}
	return end
}

func runeClass(r rune) int {
	switch {
	case unicode.IsSpace(r):
		return 0
	case unicode.IsLetter(r):
		return 1
	case unicode.IsNumber(r):
		return 2
	default:
		return 3
	}
}
