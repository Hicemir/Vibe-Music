package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"sync"
	"unicode"

	"github.com/ikawaha/kagome-dict/ipa"
	"github.com/ikawaha/kagome/v2/tokenizer"
	"github.com/mozillazg/go-pinyin"
)

var (
	jaTokOnce sync.Once
	jaTok     *tokenizer.Tokenizer
	jaTokErr  error

	pinyinArgs = func() pinyin.Args {
		a := pinyin.NewArgs()
		a.Style = pinyin.Normal
		return a
	}()
)

// getJapaneseTokenizer lazily initializes the Kagome IPADIC tokenizer once
// so app startup and English-only playback pay zero CPU or memory cost.
func getJapaneseTokenizer() (*tokenizer.Tokenizer, error) {
	jaTokOnce.Do(func() {
		jaTok, jaTokErr = tokenizer.New(ipa.Dict(), tokenizer.OmitBosEos())
	})
	return jaTok, jaTokErr
}

func isHiragana(r rune) bool { return r >= 0x3040 && r <= 0x309F }
func isKatakana(r rune) bool { return (r >= 0x30A0 && r <= 0x30FF) || (r >= 0x31F0 && r <= 0x31FF) }
func isHangul(r rune) bool {
	return (r >= 0xAC00 && r <= 0xD7AF) || (r >= 0x1100 && r <= 0x11FF) || (r >= 0x3130 && r <= 0x318F)
}
func isHan(r rune) bool {
	return (r >= 0x4E00 && r <= 0x9FFF) || (r >= 0x3400 && r <= 0x4DBF) || (r >= 0xF900 && r <= 0xFAFF)
}

func isNonLatinLetter(r rune) bool {
	if !unicode.IsLetter(r) {
		return false
	}
	return !unicode.In(r, unicode.Latin)
}

func lineHasNonLatin(s string) bool {
	for _, r := range s {
		if isNonLatinLetter(r) {
			return true
		}
	}
	return false
}

func detectLyricsScript(lines []LyricLine) (script string, hasNonLatin bool) {
	hasKana := false
	hasHangul := false
	hasHan := false
	hasOther := false

	for _, ln := range lines {
		for _, r := range ln.Text {
			switch {
			case isHiragana(r) || isKatakana(r):
				hasKana = true
				hasNonLatin = true
			case isHangul(r):
				hasHangul = true
				hasNonLatin = true
			case isHan(r):
				hasHan = true
				hasNonLatin = true
			case isNonLatinLetter(r):
				hasOther = true
				hasNonLatin = true
			}
		}
	}

	if !hasNonLatin {
		return "", false
	}
	switch {
	case hasKana:
		return "ja", true
	case hasHangul:
		return "ko", true
	case hasHan:
		return "zh", true
	case hasOther:
		return "other", true
	default:
		return "", false
	}
}

// RomanizeLines populates LyricLine.Rom completely offline using SQLite caching.
func RomanizeLines(_ context.Context, store *Store, lines []LyricLine, script string) []LyricLine {
	if len(lines) == 0 {
		return lines
	}
	if script == "" {
		detected, has := detectLyricsScript(lines)
		if !has {
			return lines
		}
		script = detected
	}

	out := make([]LyricLine, len(lines))
	copy(out, lines)

	// Collect unique non-Latin lines preserving order.
	var unique []string
	seen := map[string]int{}
	rawJoined := make([]string, len(lines))
	for i, ln := range lines {
		rawJoined[i] = ln.Text
		if lineHasNonLatin(ln.Text) {
			if _, ok := seen[ln.Text]; !ok {
				seen[ln.Text] = len(unique)
				unique = append(unique, ln.Text)
			}
		}
	}
	if len(unique) == 0 {
		return out
	}

	sum := sha256.Sum256([]byte(script + "\x00" + strings.Join(rawJoined, "\n")))
	cacheKey := hex.EncodeToString(sum[:])

	if store != nil {
		if cached, ok := store.GetRomajiCache(cacheKey); ok && len(cached) == len(lines) {
			cacheValid := true
			for i := range out {
				if lineHasNonLatin(out[i].Text) {
					c := strings.TrimSpace(cached[i])
					if c == "" || lineHasNonLatin(c) {
						cacheValid = false
						break
					}
				}
			}
			if cacheValid {
				for i := range out {
					if lineHasNonLatin(out[i].Text) {
						out[i].Rom = strings.TrimSpace(cached[i])
					}
				}
				return out
			}
		}
	}

	mapped := make([]string, len(unique))
	complete := true
	for i, u := range unique {
		conv := offlineRomanizeLine(u, script)
		mapped[i] = conv
		if strings.TrimSpace(conv) == "" || lineHasNonLatin(conv) {
			complete = false
		}
	}

	cacheLines := make([]string, len(out))
	for i := range out {
		if idx, ok := seen[out[i].Text]; ok {
			rom := strings.TrimSpace(mapped[idx])
			if rom != "" && rom != out[i].Text {
				out[i].Rom = rom
				cacheLines[i] = rom
			}
		}
	}

	if complete && store != nil {
		_ = store.PutRomajiCache(cacheKey, script, cacheLines)
	}
	return out
}

func offlineRomanize(s string) string {
	return offlineRomanizeLine(s, "")
}

func inferLineScript(s string) string {
	hasHangul := false
	hasHan := false
	for _, r := range s {
		if isHiragana(r) || isKatakana(r) {
			return "ja"
		}
		if isHangul(r) {
			hasHangul = true
		} else if isHan(r) {
			hasHan = true
		}
	}
	if hasHangul {
		return "ko"
	}
	if hasHan {
		return "zh"
	}
	return "other"
}

func firstRuneIsNonLatin(s string) bool {
	for _, r := range strings.TrimSpace(s) {
		return isNonLatinLetter(r)
	}
	return false
}

func capitalizeFirstLatin(s string) string {
	rs := []rune(s)
	for i, r := range rs {
		if unicode.IsLetter(r) {
			if unicode.In(r, unicode.Latin) {
				rs[i] = unicode.ToUpper(r)
				return string(rs)
			}
			return s
		}
	}
	return s
}

func normalizeRomanizedSpacing(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	fields := strings.Fields(s)
	return strings.Join(fields, " ")
}

func offlineRomanizeLine(s, script string) string {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return ""
	}
	if script == "" {
		script = inferLineScript(trimmed)
	}

	var conv string
	switch script {
	case "ja":
		conv = japaneseToRomaji(s)
	case "zh":
		conv = chineseToPinyin(s)
	case "ko":
		conv = koreanToRomaji(s)
	default:
		if inferLineScript(trimmed) == "ja" {
			conv = japaneseToRomaji(s)
		} else {
			conv = genericOfflineRomanize(s)
		}
	}

	conv = normalizeRomanizedSpacing(conv)
	if firstRuneIsNonLatin(s) {
		conv = capitalizeFirstLatin(conv)
	}
	return conv
}

func koreanToRomaji(s string) string {
	s = hangulToRomaji(s)
	s = kanaToRomaji(s)
	s = cyrillicAndGreekToLatin(s)
	if lineHasNonLatin(s) {
		s = hanFallbackToPinyin(s)
	}
	return s
}

func genericOfflineRomanize(s string) string {
	s = cyrillicAndGreekToLatin(s)
	s = hangulToRomaji(s)
	s = kanaToRomaji(s)
	if lineHasNonLatin(s) {
		s = hanFallbackToPinyin(s)
	}
	return s
}

// ---------- Offline Japanese Morphological Romaji ----------

func isOnlyKana(s string) bool {
	hasKana := false
	for _, r := range s {
		if isHiragana(r) || isKatakana(r) || r == 'ー' {
			hasKana = true
			continue
		}
		return false
	}
	return hasKana
}

func startsWithSmallKana(s string) bool {
	for _, r := range s {
		switch r {
		case 'ゃ', 'ゅ', 'ょ', 'ぁ', 'ぃ', 'ぅ', 'ぇ', 'ぉ', 'っ', 'ゎ',
			'ャ', 'ュ', 'ョ', 'ァ', 'ィ', 'ゥ', 'ェ', 'ォ', 'ッ', 'ヮ', 'ー':
			return true
		default:
			return false
		}
	}
	return false
}

func endsWithSokuon(s string) bool {
	return strings.HasSuffix(s, "っ") || strings.HasSuffix(s, "ッ")
}

func endsWithOpenParen(s string) bool {
	return strings.HasSuffix(s, "(") || strings.HasSuffix(s, "「") || strings.HasSuffix(s, "『")
}

func isStandaloneCopulaOrAux(surface string) bool {
	switch surface {
	case "です", "でした", "でしょう", "でしょ", "なら", "だ", "だった", "だろう":
		return true
	default:
		return false
	}
}

func isJoiningConjunctiveParticle(surface string) bool {
	switch surface {
	case "て", "で", "ば", "ちゃ", "じゃ", "つつ", "ながら", "たり":
		return true
	default:
		return false
	}
}

func isJoiningDependentNoun(surface string) bool {
	switch surface {
	case "さ", "み", "たち", "達", "ら", "そう":
		return true
	default:
		return false
	}
}

func isContinuativeAuxVerb(surface string) bool {
	switch surface {
	case "い", "いる", "いれ", "いて", "いた", "る", "てる", "て", "おり", "おる", "てい":
		return true
	default:
		return false
	}
}

func mapJapanesePunctuation(surface string) (out string, attachBefore bool, spaceAfter bool, ok bool) {
	switch surface {
	case "、", "，":
		return ",", true, true, true
	case "。", "．":
		return ".", true, true, true
	case "！":
		return "!", true, true, true
	case "？":
		return "?", true, true, true
	case "・":
		return " ", false, false, true
	case "「", "『":
		return "\"", false, false, true
	case "」", "』":
		return "\"", true, true, true
	case "（":
		return "(", false, false, true
	case "）":
		return ")", true, true, true
	case "〜", "～":
		return "~", true, true, true
	case "…":
		return "...", true, true, true
	case "　":
		return " ", false, false, true
	default:
		return "", false, false, false
	}
}

func convertUnknownToken(surface string) string {
	var b strings.Builder
	needSpace := false
	lastHan := false
	rs := []rune(surface)
	for i := 0; i < len(rs); i++ {
		r := rs[i]
		switch {
		case unicode.IsSpace(r):
			needSpace = b.Len() > 0
			lastHan = false
		case isHiragana(r) || isKatakana(r) || r == 'ー':
			// Convert contiguous kana runs together so digraphs/sokuon apply.
			j := i + 1
			for j < len(rs) && (isHiragana(rs[j]) || isKatakana(rs[j]) || rs[j] == 'ー') {
				j++
			}
			if (needSpace || lastHan) && b.Len() > 0 {
				b.WriteByte(' ')
			}
			b.WriteString(kanaToRomaji(string(rs[i:j])))
			i = j - 1
			needSpace = false
			lastHan = false
		case isHan(r):
			py := singleHanToPinyin(r)
			if py != "" {
				if (needSpace || lastHan || b.Len() > 0) && b.Len() > 0 {
					b.WriteByte(' ')
				}
				b.WriteString(py)
				needSpace = false
				lastHan = true
			}
		case isHangul(r):
			if needSpace && b.Len() > 0 {
				b.WriteByte(' ')
			}
			b.WriteString(hangulToRomaji(string(r)))
			needSpace = false
			lastHan = false
		case isNonLatinLetter(r):
			rep := cyrillicAndGreekToLatin(string(r))
			if (needSpace || lastHan) && b.Len() > 0 {
				b.WriteByte(' ')
			}
			b.WriteString(rep)
			needSpace = false
			lastHan = false
		default:
			if (needSpace || lastHan) && b.Len() > 0 && unicode.IsLetter(r) {
				b.WriteByte(' ')
			}
			b.WriteRune(r)
			needSpace = false
			lastHan = false
		}
	}
	return b.String()
}

func japaneseToRomaji(s string) string {
	tok, err := getJapaneseTokenizer()
	if err != nil {
		return convertUnknownToken(s)
	}

	tokens := tok.Tokenize(s)
	var out strings.Builder
	var pendingKana strings.Builder

	hasPendingSpace := false
	suppressNextSpace := false
	prevWasNonJa := false
	prevEnd := -1

	prevJaPos0 := ""
	prevJaPos1 := ""
	prevJaSurface := ""
	prevJaReading := ""

	appendSpaceIfNeeded := func() {
		if suppressNextSpace {
			suppressNextSpace = false
			return
		}
		if out.Len() > 0 && !strings.HasSuffix(out.String(), " ") && !endsWithOpenParen(out.String()) {
			out.WriteByte(' ')
		}
	}

	flushPendingKana := func() {
		if pendingKana.Len() == 0 {
			return
		}
		rom := kanaToRomaji(pendingKana.String())
		pendingKana.Reset()
		if rom == "" {
			return
		}
		if hasPendingSpace || out.Len() > 0 {
			appendSpaceIfNeeded()
		}
		suppressNextSpace = false
		out.WriteString(rom)
		hasPendingSpace = false
		prevWasNonJa = false
	}

	shouldAttachToPending := func(pos0, pos1, surface, reading string) bool {
		if pendingKana.Len() == 0 {
			return false
		}
		if endsWithSokuon(pendingKana.String()) {
			return true
		}
		if prevJaPos0 == "接頭詞" {
			return true
		}
		if pos0 == "助動詞" && !isStandaloneCopulaOrAux(surface) {
			return true
		}
		if pos0 == "助詞" && pos1 == "接続助詞" && isJoiningConjunctiveParticle(surface) {
			return true
		}
		if pos0 == "動詞" && pos1 == "非自立" && isContinuativeAuxVerb(surface) &&
			(prevJaPos0 == "動詞" || (prevJaPos0 == "助詞" && prevJaPos1 == "接続助詞" && (prevJaSurface == "て" || prevJaSurface == "で"))) {
			return true
		}
		if pos1 == "接尾" || (pos0 == "名詞" && pos1 == "非自立" && isJoiningDependentNoun(surface)) {
			return true
		}
		if startsWithSmallKana(reading) || startsWithSmallKana(surface) {
			return true
		}
		return false
	}

	for i, t := range tokens {
		if t.Class == tokenizer.DUMMY {
			continue
		}
		surface := t.Surface
		if strings.TrimSpace(surface) == "" {
			flushPendingKana()
			hasPendingSpace = true
			prevJaPos0 = ""
			prevJaPos1 = ""
			prevJaSurface = ""
			prevEnd = t.End
			continue
		}

		if punc, attachBefore, spaceAfter, isPunc := mapJapanesePunctuation(surface); isPunc {
			flushPendingKana()
			if punc == " " {
				hasPendingSpace = true
			} else {
				if !attachBefore && out.Len() > 0 {
					appendSpaceIfNeeded()
				}
				suppressNextSpace = !attachBefore && !spaceAfter
				out.WriteString(punc)
				hasPendingSpace = spaceAfter
			}
			prevWasNonJa = false
			prevJaPos0 = ""
			prevJaPos1 = ""
			prevJaSurface = ""
			prevEnd = t.End
			continue
		}

		// Preserve Latin words, numbers, contractions, and musical symbols without spurious spaces.
		if !lineHasNonLatin(surface) {
			flushPendingKana()
			adjacentASCII := prevWasNonJa && t.Start == prevEnd && !hasPendingSpace
			if !adjacentASCII && (hasPendingSpace || out.Len() > 0) {
				appendSpaceIfNeeded()
			}
			suppressNextSpace = false
			out.WriteString(surface)
			hasPendingSpace = false
			prevWasNonJa = true
			prevEnd = t.End
			prevJaPos0 = ""
			prevJaPos1 = ""
			prevJaSurface = ""
			continue
		}

		pos := t.POS()
		pos0, pos1 := "", ""
		if len(pos) > 0 {
			pos0 = pos[0]
		}
		if len(pos) > 1 {
			pos1 = pos[1]
		}

		reading := ""
		if r, ok := t.Reading(); ok && r != "" && r != "*" {
			reading = r
		}

		// Override historical particle & greeting spellings that IPADIC keeps literal in Reading().
		switch {
		case pos0 == "助詞" && surface == "は":
			reading = "ワ"
		case pos0 == "助詞" && surface == "へ":
			reading = "エ"
		case pos0 == "助詞" && surface == "を":
			reading = "オ"
		case surface == "こんにちは" || surface == "コンニチハ":
			reading = "コンニチワ"
		case surface == "こんばんは" || surface == "コンバンハ":
			reading = "コンバンワ"
		case surface == "愛し" && reading == "イトシ":
			if i+1 < len(tokens) && strings.HasPrefix(tokens[i+1].Surface, "て") {
				reading = "アイシ"
				pos0 = "動詞"
			}
		case surface == "々" && prevJaReading != "":
			reading = prevJaReading
		}

		if reading == "" {
			if isOnlyKana(surface) {
				reading = surface
			} else {
				flushPendingKana()
				conv := convertUnknownToken(surface)
				if conv != "" {
					if hasPendingSpace || out.Len() > 0 {
						appendSpaceIfNeeded()
					}
					out.WriteString(conv)
					hasPendingSpace = true
				}
				prevWasNonJa = false
				prevEnd = t.End
				prevJaPos0 = pos0
				prevJaPos1 = pos1
				prevJaSurface = surface
				prevJaReading = ""
				continue
			}
		}

		if shouldAttachToPending(pos0, pos1, surface, reading) {
			pendingKana.WriteString(reading)
		} else {
			flushPendingKana()
			if out.Len() > 0 {
				hasPendingSpace = true
			}
			pendingKana.WriteString(reading)
		}

		prevWasNonJa = false
		prevEnd = t.End
		prevJaPos0 = pos0
		prevJaPos1 = pos1
		prevJaSurface = surface
		prevJaReading = reading
	}

	flushPendingKana()
	return out.String()
}

// ---------- Offline Chinese Pinyin & Han Fallback ----------

func singleHanToPinyin(r rune) string {
	py := pinyin.SinglePinyin(r, pinyinArgs)
	if len(py) > 0 {
		return py[0]
	}
	return ""
}

func hanFallbackToPinyin(s string) string {
	var b strings.Builder
	b.Grow(len(s) * 2)
	prevHan := false
	prevLatinOrDigit := false
	for _, r := range s {
		if isHan(r) {
			py := singleHanToPinyin(r)
			if py != "" {
				if (prevHan || prevLatinOrDigit) && b.Len() > 0 && !strings.HasSuffix(b.String(), " ") {
					b.WriteByte(' ')
				}
				b.WriteString(py)
				prevHan = true
				prevLatinOrDigit = false
				continue
			}
		}
		if (prevHan && (unicode.IsLetter(r) || unicode.IsDigit(r))) && b.Len() > 0 && !strings.HasSuffix(b.String(), " ") {
			b.WriteByte(' ')
		}
		b.WriteRune(r)
		prevHan = false
		prevLatinOrDigit = unicode.IsLetter(r) || unicode.IsDigit(r)
	}
	return b.String()
}

func chineseToPinyin(s string) string {
	var b strings.Builder
	b.Grow(len(s) * 2)
	pendingSpace := false
	lastToken := 0 // 0=none, 1=han, 2=latin/other

	for _, r := range s {
		if unicode.IsSpace(r) {
			if b.Len() > 0 {
				pendingSpace = true
			}
			lastToken = 0
			continue
		}
		if punc, attachBefore, spaceAfter, isPunc := mapJapanesePunctuation(string(r)); isPunc {
			if punc == " " {
				if b.Len() > 0 {
					pendingSpace = true
				}
				lastToken = 0
			} else {
				if (!attachBefore || pendingSpace) && b.Len() > 0 && !strings.HasSuffix(b.String(), " ") && !endsWithOpenParen(b.String()) {
					b.WriteByte(' ')
				}
				b.WriteString(punc)
				pendingSpace = spaceAfter
				lastToken = 0
			}
			continue
		}
		if isHan(r) {
			py := singleHanToPinyin(r)
			if py == "" {
				continue
			}
			if (pendingSpace || lastToken != 0) && b.Len() > 0 && !strings.HasSuffix(b.String(), " ") && !endsWithOpenParen(b.String()) {
				b.WriteByte(' ')
			}
			b.WriteString(py)
			pendingSpace = false
			lastToken = 1
			continue
		}
		if isHiragana(r) || isKatakana(r) {
			if (pendingSpace || lastToken == 1) && b.Len() > 0 && !strings.HasSuffix(b.String(), " ") {
				b.WriteByte(' ')
			}
			b.WriteString(kanaToRomaji(string(r)))
			pendingSpace = false
			lastToken = 1
			continue
		}
		if isHangul(r) {
			if (pendingSpace || lastToken == 1) && b.Len() > 0 && !strings.HasSuffix(b.String(), " ") {
				b.WriteByte(' ')
			}
			b.WriteString(hangulToRomaji(string(r)))
			pendingSpace = false
			lastToken = 1
			continue
		}
		if isNonLatinLetter(r) {
			if (pendingSpace || lastToken == 1) && b.Len() > 0 && !strings.HasSuffix(b.String(), " ") {
				b.WriteByte(' ')
			}
			b.WriteString(cyrillicAndGreekToLatin(string(r)))
			pendingSpace = false
			lastToken = 2
			continue
		}
		// Keep contiguous ASCII words (e.g. "Baby", "don't") intact without splitting letters.
		if (pendingSpace || (lastToken == 1 && (unicode.IsLetter(r) || unicode.IsDigit(r)))) &&
			b.Len() > 0 && !strings.HasSuffix(b.String(), " ") && !endsWithOpenParen(b.String()) {
			b.WriteByte(' ')
		}
		b.WriteRune(r)
		pendingSpace = false
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '\'' || r == '’' {
			lastToken = 2
		} else {
			lastToken = 0
		}
	}
	return b.String()
}

// ---------- Pure-Go Kana, Hangul, Cyrillic & Greek Transliterators ----------

func katakanaToHiraganaRune(r rune) rune {
	if r >= 0x30A1 && r <= 0x30F6 {
		return r - 0x60
	}
	return r
}

var kanaDigraphs = map[string]string{
	"きゃ": "kya", "きゅ": "kyu", "きょ": "kyo",
	"しゃ": "sha", "しゅ": "shu", "しょ": "sho",
	"ちゃ": "cha", "ちゅ": "chu", "ちょ": "cho",
	"にゃ": "nya", "にゅ": "nyu", "にょ": "nyo",
	"ひゃ": "hya", "ひゅ": "hyu", "ひょ": "hyo",
	"みゃ": "mya", "みゅ": "myu", "みょ": "myo",
	"りゃ": "rya", "りゅ": "ryu", "りょ": "ryo",
	"ぎゃ": "gya", "ぎゅ": "gyu", "ぎょ": "gyo",
	"じゃ": "ja", "じゅ": "ju", "じょ": "jo",
	"ぢゃ": "ja", "ぢゅ": "ju", "ぢょ": "jo",
	"びゃ": "bya", "びゅ": "byu", "びょ": "byo",
	"ぴゃ": "pya", "ぴゅ": "pyu", "ぴょ": "pyo",
	"ふぁ": "fa", "ふぃ": "fi", "ふぇ": "fe", "ふぉ": "fo", "ふゅ": "fyu",
	"うぃ": "wi", "うぇ": "we", "うぉ": "wo",
	"ゔぁ": "va", "ゔぃ": "vi", "ゔぇ": "ve", "ゔぉ": "vo", "ゔゅ": "vyu",
	"てぃ": "ti", "でぃ": "di", "とぅ": "tu", "どぅ": "du",
	"てゅ": "tyu", "でゅ": "dyu",
	"しぇ": "she", "じぇ": "je", "ちぇ": "che", "いぇ": "ye",
	"つぁ": "tsa", "つぃ": "tsi", "つぇ": "tse", "つぉ": "tso",
	"くぁ": "kwa", "くぃ": "kwi", "くぇ": "kwe", "くぉ": "kwo", "ぐぁ": "gwa",
}

var kanaMonographs = map[rune]string{
	'あ': "a", 'い': "i", 'う': "u", 'え': "e", 'お': "o",
	'ぁ': "a", 'ぃ': "i", 'ぅ': "u", 'ぇ': "e", 'ぉ': "o",
	'か': "ka", 'き': "ki", 'く': "ku", 'け': "ke", 'こ': "ko",
	'さ': "sa", 'し': "shi", 'す': "su", 'せ': "se", 'そ': "so",
	'た': "ta", 'ち': "chi", 'つ': "tsu", 'て': "te", 'と': "to",
	'な': "na", 'に': "ni", 'ぬ': "nu", 'ね': "ne", 'の': "no",
	'は': "ha", 'ひ': "hi", 'ふ': "fu", 'へ': "he", 'ほ': "ho",
	'ま': "ma", 'み': "mi", 'む': "mu", 'め': "me", 'も': "mo",
	'や': "ya", 'ゆ': "yu", 'よ': "yo",
	'ゃ': "ya", 'ゅ': "yu", 'ょ': "yo",
	'ら': "ra", 'り': "ri", 'る': "ru", 'れ': "re", 'ろ': "ro",
	'わ': "wa", 'ゐ': "wi", 'ゑ': "we", 'を': "o", 'ゎ': "wa",
	'ん': "n",
	'が': "ga", 'ぎ': "gi", 'ぐ': "gu", 'げ': "ge", 'ご': "go",
	'ざ': "za", 'じ': "ji", 'ず': "zu", 'ぜ': "ze", 'ぞ': "zo",
	'だ': "da", 'ぢ': "ji", 'づ': "zu", 'で': "de", 'ど': "do",
	'ば': "ba", 'び': "bi", 'ぶ': "bu", 'べ': "be", 'ぼ': "bo",
	'ぱ': "pa", 'ぴ': "pi", 'ぷ': "pu", 'ぺ': "pe", 'ぽ': "po",
	'ゔ': "vu",
}

func kanaToRomaji(s string) string {
	rs := []rune(s)
	var b strings.Builder
	b.Grow(len(s))
	lastVowel := byte(0)

	lookupKanaAt := func(idx int) (rom string, step int) {
		if idx >= len(rs) {
			return "", 0
		}
		r1 := katakanaToHiraganaRune(rs[idx])
		if idx+1 < len(rs) {
			r2 := katakanaToHiraganaRune(rs[idx+1])
			pair := string([]rune{r1, r2})
			if v, ok := kanaDigraphs[pair]; ok {
				return v, 2
			}
		}
		if v, ok := kanaMonographs[r1]; ok {
			return v, 1
		}
		return "", 0
	}

	for i := 0; i < len(rs); {
		r := rs[i]
		hr := katakanaToHiraganaRune(r)

		if r == 'ー' {
			if lastVowel != 0 {
				b.WriteByte(lastVowel)
			}
			i++
			continue
		}

		if hr == 'っ' {
			nextRom, _ := lookupKanaAt(i + 1)
			if len(nextRom) > 0 {
				c := nextRom[0]
				if c == 'c' && strings.HasPrefix(nextRom, "ch") {
					b.WriteByte('t')
				} else if c >= 'a' && c <= 'z' && c != 'a' && c != 'i' && c != 'u' && c != 'e' && c != 'o' && c != 'n' {
					b.WriteByte(c)
				}
			}
			i++
			continue
		}

		rom, step := lookupKanaAt(i)
		if step > 0 {
			if rom == "n" {
				nextRom, _ := lookupKanaAt(i + step)
				if len(nextRom) > 0 {
					c := nextRom[0]
					if c == 'a' || c == 'i' || c == 'u' || c == 'e' || c == 'o' || c == 'y' {
						b.WriteString("n'")
					} else {
						b.WriteByte('n')
					}
				} else {
					b.WriteByte('n')
				}
				lastVowel = 0
			} else {
				b.WriteString(rom)
				last := rom[len(rom)-1]
				if last == 'a' || last == 'i' || last == 'u' || last == 'e' || last == 'o' {
					lastVowel = last
				} else {
					lastVowel = 0
				}
			}
			i += step
			continue
		}

		b.WriteRune(r)
		lastVowel = 0
		i++
	}
	return b.String()
}

var (
	hangulInitials = []string{"g", "kk", "n", "d", "tt", "r", "m", "b", "pp", "s", "ss", "", "j", "jj", "ch", "k", "t", "p", "h"}
	hangulMedials  = []string{"a", "ae", "ya", "yae", "eo", "e", "yeo", "ye", "o", "wa", "wae", "oe", "yo", "u", "wo", "we", "wi", "yu", "eu", "ui", "i"}
	hangulFinals   = []string{"", "k", "k", "k", "n", "n", "n", "t", "l", "l", "l", "l", "l", "l", "l", "l", "m", "p", "p", "t", "t", "ng", "t", "t", "k", "t", "p", "t"}
)

func hangulToRomaji(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r >= 0xAC00 && r <= 0xD7A3 {
			code := int(r - 0xAC00)
			fin := code % 28
			med := (code / 28) % 21
			ini := code / (28 * 21)
			b.WriteString(hangulInitials[ini])
			b.WriteString(hangulMedials[med])
			b.WriteString(hangulFinals[fin])
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

var cyrillicGreekMap = map[rune]string{
	// Russian / Cyrillic
	'а': "a", 'б': "b", 'в': "v", 'г': "g", 'д': "d", 'е': "e", 'ё': "yo", 'ж': "zh",
	'з': "z", 'и': "i", 'й': "y", 'к': "k", 'л': "l", 'м': "m", 'н': "n", 'о': "o",
	'п': "p", 'р': "r", 'с': "s", 'т': "t", 'у': "u", 'ф': "f", 'х': "kh", 'ц': "ts",
	'ч': "ch", 'ш': "sh", 'щ': "shch", 'ъ': "", 'ы': "y", 'ь': "", 'э': "e", 'ю': "yu", 'я': "ya",
	'А': "A", 'Б': "B", 'В': "V", 'Г': "G", 'Д': "D", 'Е': "E", 'Ё': "Yo", 'Ж': "Zh",
	'З': "Z", 'И': "I", 'Й': "Y", 'К': "K", 'Л': "L", 'М': "M", 'Н': "N", 'О': "O",
	'П': "P", 'Р': "R", 'С': "S", 'Т': "T", 'У': "U", 'Ф': "F", 'Х': "Kh", 'Ц': "Ts",
	'Ч': "Ch", 'Ш': "Sh", 'Щ': "Shch", 'Ъ': "", 'Ы': "Y", 'Ь': "", 'Э': "E", 'Ю': "Yu", 'Я': "Ya",
	'і': "i", 'ї': "yi", 'є': "ye", 'ґ': "g", 'І': "I", 'Ї': "Yi", 'Є': "Ye", 'Ґ': "G",
	// Greek
	'α': "a", 'β': "v", 'γ': "g", 'δ': "d", 'ε': "e", 'ζ': "z", 'η': "i", 'θ': "th",
	'ι': "i", 'κ': "k", 'λ': "l", 'μ': "m", 'ν': "n", 'ξ': "x", 'ο': "o", 'π': "p",
	'ρ': "r", 'σ': "s", 'ς': "s", 'τ': "t", 'υ': "y", 'φ': "f", 'χ': "ch", 'ψ': "ps", 'ω': "o",
	'Α': "A", 'Β': "V", 'Γ': "G", 'Δ': "D", 'Ε': "E", 'Ζ': "Z", 'Η': "I", 'Θ': "Th",
	'Ι': "I", 'Κ': "K", 'Λ': "L", 'Μ': "M", 'Ν': "N", 'Ξ': "X", 'Ο': "O", 'Π': "P",
	'Ρ': "R", 'Σ': "S", 'Τ': "T", 'Υ': "Y", 'Φ': "F", 'Χ': "Ch", 'Ψ': "Ps", 'Ω': "O",
	'ά': "a", 'έ': "e", 'ή': "i", 'ί': "i", 'ό': "o", 'ύ': "y", 'ώ': "o",
	'Ά': "A", 'Έ': "E", 'Ή': "I", 'Ί': "I", 'Ό': "O", 'Ύ': "Y", 'Ώ': "O",
}

func cyrillicAndGreekToLatin(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if rep, ok := cyrillicGreekMap[r]; ok {
			b.WriteString(rep)
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}
