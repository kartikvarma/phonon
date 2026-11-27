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

	"github.com/dlclark/regexp2/v2"
	"golang.org/x/text/unicode/norm"
)

const gpt2SplitPattern = `'s|'t|'re|'ve|'m|'ll|'d| ?\p{L}+| ?\p{N}+| ?[^\s\p{L}\p{N}]+|\s+(?!\S)|\s+`

type hfAddedToken struct {
	ID      uint32 `json:"id"`
	Content string `json:"content"`
	Special bool   `json:"special"`
}

type hfPattern struct {
	String string `json:"String"`
	Regex  string `json:"Regex"`
}

type hfNormalizerJSON struct {
	Type        string             `json:"type"`
	Normalizers []hfNormalizerJSON `json:"normalizers"`
	Pattern     *hfPattern         `json:"pattern"`
	Content     string             `json:"content"`
	Prepend     string             `json:"prepend"`
	StripLeft   bool               `json:"strip_left"`
	StripRight  bool               `json:"strip_right"`
}

type hfPreTokenizerJSON struct {
	Type          string               `json:"type"`
	Pretokenizers []hfPreTokenizerJSON `json:"pretokenizers"`
	Pattern       *hfPattern           `json:"pattern"`
	Behavior      string               `json:"behavior"`
	Invert        bool                 `json:"invert"`
	AddPrefix     bool                 `json:"add_prefix_space"`
	UseRegex      *bool                `json:"use_regex"`
	Replacement   string               `json:"replacement"`
	PrependScheme string               `json:"prepend_scheme"`
	Split         *bool                `json:"split"`
}

type hfDecoderJSON struct {
	Type          string          `json:"type"`
	Decoders      []hfDecoderJSON `json:"decoders"`
	Replacement   string          `json:"replacement"`
	PrependScheme string          `json:"prepend_scheme"`
}

type hfTokenizerFile struct {
	AddedTokens  []hfAddedToken  `json:"added_tokens"`
	Normalizer   json.RawMessage `json:"normalizer"`
	PreTokenizer json.RawMessage `json:"pre_tokenizer"`
	Decoder      json.RawMessage `json:"decoder"`
	Model        struct {
		Type   string            `json:"type"`
		Vocab  map[string]uint32 `json:"vocab"`
		Merges json.RawMessage   `json:"merges"`
		Unk    string            `json:"unk_token"`
	} `json:"model"`
}

type prePiece struct {
	text      string
	byteLevel bool
}

type preStep func([]prePiece) []prePiece

type hfBPETokenizer struct {
	name            string
	vocab           map[string]uint32
	idToToken       []string
	ranks           map[[2]string]int
	specials        []hfAddedToken
	normalize       func(string) string
	preTokenize     preStep
	byteLevel       bool
	metaspaceRep    string
	metaspaceScheme string
	unkID           uint32
	hasUnk          bool
}

var (
	byteToRune [256]rune
	runeToByte map[rune]byte
	gpt2Regex  *regexp2.Regexp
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
	gpt2Regex = regexp2.MustCompile(gpt2SplitPattern, regexp2.Unicode)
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

	normFn, err := buildNormalizer(doc.Normalizer)
	if err != nil {
		return nil, fmt.Errorf("normalizer in %q: %w", path, err)
	}
	preFn, preByteLevel, metaRep, metaScheme, err := buildPreTokenizer(doc.PreTokenizer)
	if err != nil {
		return nil, fmt.Errorf("pre_tokenizer in %q: %w", path, err)
	}
	decByteLevel, decMetaRep, decMetaScheme := inspectDecoder(doc.Decoder)
	byteLevel := preByteLevel || decByteLevel
	if decMetaRep != "" {
		metaRep = decMetaRep
		metaScheme = decMetaScheme
	}

	name := filepath.Base(path)
	if name == "" || name == "." {
		name = path
	}

	return &hfBPETokenizer{
		name:            name,
		vocab:           vocab,
		idToToken:       idToToken,
		ranks:           ranks,
		specials:        specials,
		normalize:       normFn,
		preTokenize:     preFn,
		byteLevel:       byteLevel,
		metaspaceRep:    metaRep,
		metaspaceScheme: metaScheme,
		unkID:           unkID,
		hasUnk:          hasUnk,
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

func compileRegex2(expr string) (*regexp2.Regexp, error) {
	if re, err := regexp2.Compile(expr, regexp2.Unicode); err == nil {
		return re, nil
	}
	if re, err := regexp2.Compile(expr, regexp2.None); err == nil {
		return re, nil
	}
	relaxed := strings.NewReplacer("++", "+", "*+", "*", "?+", "?").Replace(expr)
	if re, err := regexp2.Compile(relaxed, regexp2.Unicode); err == nil {
		return re, nil
	}
	return regexp2.Compile(relaxed, regexp2.None)
}

func buildNormalizer(raw json.RawMessage) (func(string) string, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var cfg hfNormalizerJSON
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return nil, err
	}
	return compileNormalizer(cfg)
}

func compileNormalizer(cfg hfNormalizerJSON) (func(string) string, error) {
	switch cfg.Type {
	case "":
		return nil, nil
	case "NFC":
		return norm.NFC.String, nil
	case "NFKC":
		return norm.NFKC.String, nil
	case "NFD":
		return norm.NFD.String, nil
	case "NFKD":
		return norm.NFKD.String, nil
	case "Lowercase":
		return strings.ToLower, nil
	case "Prepend":
		p := cfg.Prepend
		return func(s string) string {
			if s == "" {
				return ""
			}
			return p + s
		}, nil
	case "Strip":
		left, right := cfg.StripLeft, cfg.StripRight
		return func(s string) string {
			if left {
				s = strings.TrimLeftFunc(s, unicode.IsSpace)
			}
			if right {
				s = strings.TrimRightFunc(s, unicode.IsSpace)
			}
			return s
		}, nil
	case "Replace":
		if cfg.Pattern == nil {
			return nil, nil
		}
		if cfg.Pattern.String != "" {
			oldStr, newStr := cfg.Pattern.String, cfg.Content
			return func(s string) string {
				return strings.ReplaceAll(s, oldStr, newStr)
			}, nil
		}
		if cfg.Pattern.Regex != "" {
			re, err := compileRegex2(cfg.Pattern.Regex)
			if err != nil {
				return nil, err
			}
			rep := cfg.Content
			return func(s string) string {
				out, err := re.Replace(s, rep, 0, -1)
				if err != nil {
					return s
				}
				return out
			}, nil
		}
		return nil, nil
	case "Sequence":
		var fns []func(string) string
		for _, sub := range cfg.Normalizers {
			fn, err := compileNormalizer(sub)
			if err != nil {
				return nil, err
			}
			if fn != nil {
				fns = append(fns, fn)
			}
		}
		if len(fns) == 0 {
			return nil, nil
		}
		return func(s string) string {
			for _, fn := range fns {
				s = fn(s)
			}
			return s
		}, nil
	default:
		return nil, fmt.Errorf("unsupported normalizer type %q", cfg.Type)
	}
}

func buildPreTokenizer(raw json.RawMessage) (preStep, bool, string, string, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return regexSplitStep(gpt2Regex, "Isolated", false), false, "", "", nil
	}
	var cfg hfPreTokenizerJSON
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return nil, false, "", "", err
	}
	return compilePreTokenizer(cfg)
}

func compilePreTokenizer(cfg hfPreTokenizerJSON) (preStep, bool, string, string, error) {
	switch cfg.Type {
	case "":
		return regexSplitStep(gpt2Regex, "Isolated", false), false, "", "", nil
	case "Sequence":
		var steps []preStep
		byteLevel := false
		metaRep, metaScheme := "", ""
		for _, sub := range cfg.Pretokenizers {
			step, bl, rep, scheme, err := compilePreTokenizer(sub)
			if err != nil {
				return nil, false, "", "", err
			}
			if step != nil {
				steps = append(steps, step)
			}
			byteLevel = byteLevel || bl
			if rep != "" {
				metaRep = rep
				metaScheme = scheme
			}
		}
		if len(steps) == 0 {
			return nil, byteLevel, metaRep, metaScheme, nil
		}
		return func(pieces []prePiece) []prePiece {
			for _, step := range steps {
				pieces = step(pieces)
			}
			return pieces
		}, byteLevel, metaRep, metaScheme, nil
	case "Split":
		if cfg.Pattern == nil {
			return nil, false, "", "", nil
		}
		var re *regexp2.Regexp
		var err error
		if cfg.Pattern.Regex != "" {
			re, err = compileRegex2(cfg.Pattern.Regex)
		} else if cfg.Pattern.String != "" {
			re, err = regexp2.Compile(regexp2.Escape(cfg.Pattern.String), regexp2.None)
		}
		if err != nil {
			return nil, false, "", "", err
		}
		if re == nil {
			return nil, false, "", "", nil
		}
		behavior := cfg.Behavior
		if behavior == "" {
			behavior = "Isolated"
		}
		return regexSplitStep(re, behavior, cfg.Invert), false, "", "", nil
	case "ByteLevel":
		useRegex := cfg.UseRegex == nil || *cfg.UseRegex
		addPrefix := cfg.AddPrefix
		return func(pieces []prePiece) []prePiece {
			var out []prePiece
			for idx, p := range pieces {
				text := p.text
				if idx == 0 && addPrefix && text != "" && !strings.HasPrefix(text, " ") {
					text = " " + text
				}
				var parts []string
				if useRegex {
					parts = splitWithRegex2(text, gpt2Regex, "Isolated", false)
				} else if text != "" {
					parts = []string{text}
				}
				for _, part := range parts {
					out = append(out, prePiece{text: part, byteLevel: true})
				}
			}
			return out
		}, true, "", "", nil
	case "Metaspace":
		rep := cfg.Replacement
		if rep == "" {
			rep = "▁"
		}
		scheme := cfg.PrependScheme
		if scheme == "" {
			scheme = "always"
		}
		doSplit := cfg.Split == nil || *cfg.Split
		return func(pieces []prePiece) []prePiece {
			var out []prePiece
			for idx, p := range pieces {
				text := strings.ReplaceAll(p.text, " ", rep)
				if text == "" {
					continue
				}
				if (scheme == "always" || (scheme == "first" && idx == 0)) && !strings.HasPrefix(text, rep) {
					text = rep + text
				}
				if !doSplit {
					out = append(out, prePiece{text: text, byteLevel: p.byteLevel})
					continue
				}
				parts := splitBeforeDelimiter(text, rep)
				for _, part := range parts {
					out = append(out, prePiece{text: part, byteLevel: p.byteLevel})
				}
			}
			return out
		}, false, rep, scheme, nil
	case "Whitespace":
		re := regexp2.MustCompile(`\w+|[^\w\s]+`, regexp2.Unicode)
		return regexSplitStep(re, "Removed", true), false, "", "", nil
	case "WhitespaceSplit":
		return func(pieces []prePiece) []prePiece {
			var out []prePiece
			for _, p := range pieces {
				for _, field := range strings.Fields(p.text) {
					out = append(out, prePiece{text: field, byteLevel: p.byteLevel})
				}
			}
			return out
		}, false, "", "", nil
	default:
		return nil, false, "", "", fmt.Errorf("unsupported pre_tokenizer type %q", cfg.Type)
	}
}

func regexSplitStep(re *regexp2.Regexp, behavior string, invert bool) preStep {
	return func(pieces []prePiece) []prePiece {
		var out []prePiece
		for _, p := range pieces {
			if p.text == "" {
				continue
			}
			for _, part := range splitWithRegex2(p.text, re, behavior, invert) {
				out = append(out, prePiece{text: part, byteLevel: p.byteLevel})
			}
		}
		return out
	}
}

type splitSpan struct {
	start int
	end   int
	match bool
}

func splitWithRegex2(s string, re *regexp2.Regexp, behavior string, invert bool) []string {
	if s == "" {
		return nil
	}
	runes := []rune(s)
	var matches [][2]int
	m, err := re.FindRunesMatch(runes)
	for err == nil && m != nil {
		if m.RuneLength > 0 {
			matches = append(matches, [2]int{m.RuneIndex, m.RuneIndex + m.RuneLength})
		}
		m, err = re.FindNextMatch(m)
	}
	if len(matches) == 0 {
		if invert && behavior == "Removed" {
			return nil
		}
		return []string{s}
	}

	var spans []splitSpan
	pos := 0
	for _, span := range matches {
		if span[0] > pos {
			spans = append(spans, splitSpan{start: pos, end: span[0], match: invert})
		}
		spans = append(spans, splitSpan{start: span[0], end: span[1], match: !invert})
		pos = span[1]
	}
	if pos < len(runes) {
		spans = append(spans, splitSpan{start: pos, end: len(runes), match: invert})
	}

	var out []string
	switch behavior {
	case "Removed":
		for _, sp := range spans {
			if !sp.match && sp.end > sp.start {
				out = append(out, string(runes[sp.start:sp.end]))
			}
		}
	case "MergedWithPrevious":
		for _, sp := range spans {
			if sp.end <= sp.start {
				continue
			}
			chunk := string(runes[sp.start:sp.end])
			if sp.match && len(out) > 0 {
				out[len(out)-1] += chunk
			} else {
				out = append(out, chunk)
			}
		}
	case "MergedWithNext":
		pending := ""
		for _, sp := range spans {
			if sp.end <= sp.start {
				continue
			}
			chunk := string(runes[sp.start:sp.end])
			if sp.match {
				pending += chunk
			} else {
				out = append(out, pending+chunk)
				pending = ""
			}
		}
		if pending != "" {
			out = append(out, pending)
		}
	case "Contiguous":
		prevMatch := false
		for _, sp := range spans {
			if sp.end <= sp.start {
				continue
			}
			chunk := string(runes[sp.start:sp.end])
			if sp.match && prevMatch && len(out) > 0 {
				out[len(out)-1] += chunk
			} else {
				out = append(out, chunk)
			}
			prevMatch = sp.match
		}
	default: // "Isolated"
		for _, sp := range spans {
			if sp.end > sp.start {
				out = append(out, string(runes[sp.start:sp.end]))
			}
		}
	}
	return out
}

func splitBeforeDelimiter(s, delim string) []string {
	if s == "" || delim == "" {
		return nil
	}
	var out []string
	start := 0
	for {
		if start == 0 && !strings.HasPrefix(s, delim) {
			idx := strings.Index(s, delim)
			if idx < 0 {
				return []string{s}
			}
			if idx > 0 {
				out = append(out, s[:idx])
				start = idx
				continue
			}
		}
		idx := strings.Index(s[start+len(delim):], delim)
		if idx < 0 {
			out = append(out, s[start:])
			break
		}
		next := start + len(delim) + idx
		out = append(out, s[start:next])
		start = next
	}
	return out
}

func inspectDecoder(raw json.RawMessage) (byteLevel bool, metaRep, metaScheme string) {
	if len(raw) == 0 || string(raw) == "null" {
		return false, "", ""
	}
	var cfg hfDecoderJSON
	if json.Unmarshal(raw, &cfg) != nil {
		return false, "", ""
	}
	var walk func(hfDecoderJSON)
	walk = func(d hfDecoderJSON) {
		switch d.Type {
		case "ByteLevel":
			byteLevel = true
		case "Metaspace":
			metaRep = d.Replacement
			if metaRep == "" {
				metaRep = "▁"
			}
			metaScheme = d.PrependScheme
			if metaScheme == "" {
				metaScheme = "always"
			}
		}
		for _, sub := range d.Decoders {
			walk(sub)
		}
	}
	walk(cfg)
	return byteLevel, metaRep, metaScheme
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
	if t.normalize != nil {
		seg = t.normalize(seg)
	}
	if seg == "" {
		return dst
	}
	pieces := []prePiece{{text: seg, byteLevel: false}}
	if t.preTokenize != nil {
		pieces = t.preTokenize(pieces)
	}
	for _, piece := range pieces {
		if piece.text == "" {
			continue
		}
		useByte := piece.byteLevel || t.byteLevel
		var symbols []string
		if useByte {
			symbols = make([]string, len(piece.text))
			for i := 0; i < len(piece.text); i++ {
				symbols[i] = string(byteToRune[piece.text[i]])
			}
		} else {
			for _, r := range piece.text {
				symbols = append(symbols, string(r))
			}
		}
		merged := t.bpe(symbols)
		for _, sym := range merged {
			dst = t.emitSymbol(dst, sym, useByte)
		}
	}
	return dst
}

func (t *hfBPETokenizer) emitSymbol(dst []uint32, sym string, byteLevel bool) []uint32 {
	if id, ok := t.vocab[sym]; ok {
		return append(dst, id)
	}
	for _, r := range sym {
		if id, ok := t.vocab[string(r)]; ok {
			dst = append(dst, id)
			continue
		}
		if byteLevel {
			if origByte, ok := runeToByte[r]; ok {
				byteTok := fmt.Sprintf("<0x%02X>", origByte)
				if id, ok := t.vocab[byteTok]; ok {
					dst = append(dst, id)
				} else if t.hasUnk {
					dst = append(dst, t.unkID)
				}
				continue
			}
		}
		var buf [utf8.UTFMax]byte
		n := utf8.EncodeRune(buf[:], r)
		for i := 0; i < n; i++ {
			byteTok := fmt.Sprintf("<0x%02X>", buf[i])
			if id, ok := t.vocab[byteTok]; ok {
				dst = append(dst, id)
			} else if t.hasUnk {
				dst = append(dst, t.unkID)
			}
		}
	}
	return dst
}

// bpe merges the single leftmost lowest-rank adjacent pair per step, matching HF tokenizers.
func (t *hfBPETokenizer) bpe(word []string) []string {
	if len(word) <= 1 || len(t.ranks) == 0 {
		return word
	}
	for len(word) > 1 {
		bestRank := -1
		bestIdx := -1
		for i := 0; i+1 < len(word); i++ {
			pair := [2]string{word[i], word[i+1]}
			if r, ok := t.ranks[pair]; ok && (bestRank < 0 || r < bestRank) {
				bestRank = r
				bestIdx = i
			}
		}
		if bestIdx < 0 {
			break
		}
		merged := word[bestIdx] + word[bestIdx+1]
		next := make([]string, 0, len(word)-1)
		next = append(next, word[:bestIdx]...)
		next = append(next, merged)
		next = append(next, word[bestIdx+2:]...)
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
	res := out.String()
	if t.metaspaceRep != "" {
		res = strings.ReplaceAll(res, t.metaspaceRep, " ")
		if t.metaspaceScheme != "never" && strings.HasPrefix(res, " ") {
			res = res[1:]
		}
	}
	return res
}
