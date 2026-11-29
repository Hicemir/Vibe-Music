package com.vibemusic.nativeapp.scanner

import com.atilika.kuromoji.ipadic.Tokenizer
import com.vibemusic.nativeapp.data.LyricLine
import com.vibemusic.nativeapp.data.VibeStore
import net.sourceforge.pinyin4j.PinyinHelper
import net.sourceforge.pinyin4j.format.HanyuPinyinCaseType
import net.sourceforge.pinyin4j.format.HanyuPinyinOutputFormat
import net.sourceforge.pinyin4j.format.HanyuPinyinToneType
import net.sourceforge.pinyin4j.format.HanyuPinyinVCharType
import java.security.MessageDigest

object LyricsRomanizer {

    // Lazy-loaded on first uncached Japanese track (called on Dispatchers.IO) so startup pays 0 ms.
    private val jaTokenizer: Tokenizer? by lazy(LazyThreadSafetyMode.SYNCHRONIZED) {
        try {
            Tokenizer()
        } catch (_: Throwable) {
            null
        }
    }

    private val pinyinFormat: HanyuPinyinOutputFormat by lazy {
        HanyuPinyinOutputFormat().apply {
            caseType = HanyuPinyinCaseType.LOWERCASE
            toneType = HanyuPinyinToneType.WITHOUT_TONE
            vCharType = HanyuPinyinVCharType.WITH_V
        }
    }

    private fun isHiragana(ch: Char): Boolean = ch in '\u3040'..'\u309F'
    private fun isKatakana(ch: Char): Boolean = (ch in '\u30A0'..'\u30FF') || (ch in '\u31F0'..'\u31FF')
    private fun isHangul(ch: Char): Boolean =
        (ch in '\uAC00'..'\uD7AF') || (ch in '\u1100'..'\u11FF') || (ch in '\u3130'..'\u318F')
    private fun isHan(ch: Char): Boolean =
        (ch in '\u4E00'..'\u9FFF') || (ch in '\u3400'..'\u4DBF') || (ch in '\uF900'..'\uFAFF')

    private fun isLatinLetter(ch: Char): Boolean {
        if (!Character.isLetter(ch)) return false
        val block = Character.UnicodeBlock.of(ch)
        return block == Character.UnicodeBlock.BASIC_LATIN ||
            block == Character.UnicodeBlock.LATIN_1_SUPPLEMENT ||
            block == Character.UnicodeBlock.LATIN_EXTENDED_A ||
            block == Character.UnicodeBlock.LATIN_EXTENDED_B ||
            block == Character.UnicodeBlock.LATIN_EXTENDED_ADDITIONAL
    }

    private fun isNonLatinLetter(ch: Char): Boolean = Character.isLetter(ch) && !isLatinLetter(ch)

    fun lineHasNonLatin(s: String): Boolean {
        for (ch in s) {
            if (isNonLatinLetter(ch)) return true
        }
        return false
    }

    fun detectLyricsScript(lines: List<LyricLine>): Pair<String, Boolean> {
        var hasKana = false
        var hasHangul = false
        var hasHan = false
        var hasOther = false
        var hasNonLatin = false

        for (ln in lines) {
            for (ch in ln.text) {
                when {
                    isHiragana(ch) || isKatakana(ch) -> {
                        hasKana = true
                        hasNonLatin = true
                    }
                    isHangul(ch) -> {
                        hasHangul = true
                        hasNonLatin = true
                    }
                    isHan(ch) -> {
                        hasHan = true
                        hasNonLatin = true
                    }
                    isNonLatinLetter(ch) -> {
                        hasOther = true
                        hasNonLatin = true
                    }
                }
            }
        }
        if (!hasNonLatin) return "" to false
        return when {
            hasKana -> "ja" to true
            hasHangul -> "ko" to true
            hasHan -> "zh" to true
            hasOther -> "other" to true
            else -> "" to false
        }
    }

    fun romanizeLines(store: VibeStore?, lines: List<LyricLine>, scriptHint: String = ""): List<LyricLine> {
        if (lines.isEmpty()) return lines
        val script = scriptHint.ifBlank {
            val (det, has) = detectLyricsScript(lines)
            if (!has) return lines
            det
        }

        val unique = ArrayList<String>()
        val seen = HashMap<String, Int>()
        val rawJoined = ArrayList<String>(lines.size)
        for (ln in lines) {
            rawJoined.add(ln.text)
            if (lineHasNonLatin(ln.text) && !seen.containsKey(ln.text)) {
                seen[ln.text] = unique.size
                unique.add(ln.text)
            }
        }
        if (unique.isEmpty()) return lines

        val cacheKey = sha256Hex("$script\u0000${rawJoined.joinToString("\n")}")
        if (store != null) {
            val cached = store.getRomajiCache(cacheKey)
            if (cached != null && cached.size == lines.size) {
                // Reject any previously corrupted/partial cache entry that still has non-Latin letters.
                val cacheValid = lines.indices.all { idx ->
                    val ln = lines[idx]
                    if (!lineHasNonLatin(ln.text)) {
                        true
                    } else {
                        val c = cached[idx].trim()
                        c.isNotEmpty() && !lineHasNonLatin(c)
                    }
                }
                if (cacheValid) {
                    return lines.mapIndexed { idx, ln ->
                        val r = cached[idx].trim()
                        if (lineHasNonLatin(ln.text) && r.isNotEmpty() && r != ln.text) ln.copy(rom = r) else ln
                    }
                }
            }
        }

        val mapped = Array(unique.size) { "" }
        var complete = true
        for (i in unique.indices) {
            val conv = offlineRomanizeLine(unique[i], script)
            mapped[i] = conv
            if (conv.isBlank() || lineHasNonLatin(conv)) {
                complete = false
            }
        }

        val cacheLines = ArrayList<String>(lines.size)
        val out = ArrayList<LyricLine>(lines.size)
        for (ln in lines) {
            val idx = seen[ln.text]
            val rom = if (idx != null) mapped[idx].trim() else ""
            if (rom.isNotEmpty() && rom != ln.text) {
                out.add(ln.copy(rom = rom))
                cacheLines.add(rom)
            } else {
                out.add(ln)
                cacheLines.add("")
            }
        }
        if (complete && store != null) {
            store.putRomajiCache(cacheKey, script, cacheLines)
        }
        return out
    }

    internal fun offlineRomanizeLine(s: String, scriptHint: String = ""): String {
        val trimmed = s.trim()
        if (trimmed.isEmpty()) return ""
        val script = scriptHint.ifBlank { inferLineScript(trimmed) }

        var conv = when (script) {
            "ja" -> japaneseToRomaji(s)
            "zh" -> chineseToPinyin(s)
            "ko" -> koreanToRomaji(s)
            else -> if (inferLineScript(trimmed) == "ja") japaneseToRomaji(s) else genericOfflineRomanize(s)
        }

        conv = normalizeRomanizedSpacing(conv)
        if (firstCharIsNonLatin(s)) {
            conv = capitalizeFirstLatin(conv)
        }
        return conv
    }

    private fun inferLineScript(s: String): String {
        var hasHangul = false
        var hasHan = false
        for (ch in s) {
            if (isHiragana(ch) || isKatakana(ch)) return "ja"
            if (isHangul(ch)) hasHangul = true
            else if (isHan(ch)) hasHan = true
        }
        return when {
            hasHangul -> "ko"
            hasHan -> "zh"
            else -> "other"
        }
    }

    private fun firstCharIsNonLatin(s: String): Boolean {
        for (ch in s.trim()) {
            return isNonLatinLetter(ch)
        }
        return false
    }

    private fun capitalizeFirstLatin(s: String): String {
        val chars = s.toCharArray()
        for (i in chars.indices) {
            val ch = chars[i]
            if (Character.isLetter(ch)) {
                return if (isLatinLetter(ch)) {
                    chars[i] = ch.uppercaseChar()
                    String(chars)
                } else {
                    s
                }
            }
        }
        return s
    }

    private fun normalizeRomanizedSpacing(s: String): String {
        val trimmed = s.trim()
        if (trimmed.isEmpty()) return ""
        return trimmed.split(Regex("\\s+")).filter { it.isNotEmpty() }.joinToString(" ")
    }

    private fun koreanToRomaji(s: String): String {
        var res = cyrillicAndGreekToLatin(kanaToRomaji(hangulToRomaji(s)))
        if (lineHasNonLatin(res)) res = hanFallbackToPinyin(res)
        return res
    }

    private fun genericOfflineRomanize(s: String): String {
        var res = kanaToRomaji(hangulToRomaji(cyrillicAndGreekToLatin(s)))
        if (lineHasNonLatin(res)) res = hanFallbackToPinyin(res)
        return res
    }

    // ---------- Offline Japanese Morphological Romaji ----------

    private fun isOnlyKana(s: String): Boolean {
        var hasKana = false
        for (ch in s) {
            if (isHiragana(ch) || isKatakana(ch) || ch == 'ー') {
                hasKana = true
            } else {
                return false
            }
        }
        return hasKana
    }

    private fun startsWithSmallKana(s: String): Boolean {
        if (s.isEmpty()) return false
        return when (s[0]) {
            'ゃ', 'ゅ', 'ょ', 'ぁ', 'ぃ', 'ぅ', 'ぇ', 'ぉ', 'っ', 'ゎ',
            'ャ', 'ュ', 'ョ', 'ァ', 'ィ', 'ゥ', 'ェ', 'ォ', 'ッ', 'ヮ', 'ー' -> true
            else -> false
        }
    }

    private fun endsWithSokuon(s: String): Boolean = s.endsWith("っ") || s.endsWith("ッ")

    private fun endsWithOpenParen(s: String): Boolean =
        s.endsWith("(") || s.endsWith("「") || s.endsWith("『")

    private fun isStandaloneCopulaOrAux(surface: String): Boolean = when (surface) {
        "です", "でした", "でしょう", "でしょ", "なら", "だ", "だった", "だろう" -> true
        else -> false
    }

    private fun isJoiningConjunctiveParticle(surface: String): Boolean = when (surface) {
        "て", "で", "ば", "ちゃ", "じゃ", "つつ", "ながら", "たり" -> true
        else -> false
    }

    private fun isJoiningDependentNoun(surface: String): Boolean = when (surface) {
        "さ", "み", "たち", "達", "ら", "そう" -> true
        else -> false
    }

    private fun isContinuativeAuxVerb(surface: String): Boolean = when (surface) {
        "い", "いる", "いれ", "いて", "いた", "る", "てる", "て", "おり", "おる", "てい" -> true
        else -> false
    }

    private data class PuncRule(val out: String, val attachBefore: Boolean, val spaceAfter: Boolean)

    private fun mapJapanesePunctuation(surface: String): PuncRule? = when (surface) {
        "、", "，" -> PuncRule(",", true, true)
        "。", "．" -> PuncRule(".", true, true)
        "！" -> PuncRule("!", true, true)
        "？" -> PuncRule("?", true, true)
        "・" -> PuncRule(" ", false, false)
        "「", "『" -> PuncRule("\"", false, false)
        "」", "』" -> PuncRule("\"", true, true)
        "（" -> PuncRule("(", false, false)
        "）" -> PuncRule(")", true, true)
        "〜", "～" -> PuncRule("~", true, true)
        "…" -> PuncRule("...", true, true)
        "　" -> PuncRule(" ", false, false)
        else -> null
    }

    private fun convertUnknownToken(surface: String): String {
        val sb = StringBuilder()
        var needSpace = false
        var lastHan = false
        var i = 0
        while (i < surface.length) {
            val ch = surface[i]
            when {
                Character.isWhitespace(ch) -> {
                    needSpace = sb.isNotEmpty()
                    lastHan = false
                }
                isHiragana(ch) || isKatakana(ch) || ch == 'ー' -> {
                    var j = i + 1
                    while (j < surface.length && (isHiragana(surface[j]) || isKatakana(surface[j]) || surface[j] == 'ー')) {
                        j++
                    }
                    if ((needSpace || lastHan) && sb.isNotEmpty()) sb.append(' ')
                    sb.append(kanaToRomaji(surface.substring(i, j)))
                    i = j - 1
                    needSpace = false
                    lastHan = false
                }
                isHan(ch) -> {
                    val py = singleHanToPinyin(ch)
                    if (py.isNotEmpty()) {
                        if ((needSpace || lastHan || sb.isNotEmpty()) && sb.isNotEmpty()) sb.append(' ')
                        sb.append(py)
                        needSpace = false
                        lastHan = true
                    }
                }
                isHangul(ch) -> {
                    if (needSpace && sb.isNotEmpty()) sb.append(' ')
                    sb.append(hangulToRomaji(ch.toString()))
                    needSpace = false
                    lastHan = false
                }
                isNonLatinLetter(ch) -> {
                    if ((needSpace || lastHan) && sb.isNotEmpty()) sb.append(' ')
                    sb.append(cyrillicAndGreekToLatin(ch.toString()))
                    needSpace = false
                    lastHan = false
                }
                else -> {
                    if ((needSpace || lastHan) && sb.isNotEmpty() && Character.isLetter(ch)) sb.append(' ')
                    sb.append(ch)
                    needSpace = false
                    lastHan = false
                }
            }
            i++
        }
        return sb.toString()
    }

    private fun japaneseToRomaji(s: String): String {
        val tok = jaTokenizer ?: return convertUnknownToken(s)
        val tokens = tok.tokenize(s)

        val out = StringBuilder()
        val pendingKana = StringBuilder()

        var hasPendingSpace = false
        var suppressNextSpace = false
        var prevWasNonJa = false
        var prevEnd = -1

        var prevJaPos0 = ""
        var prevJaPos1 = ""
        var prevJaSurface = ""
        var prevJaReading = ""

        fun appendSpaceIfNeeded() {
            if (suppressNextSpace) {
                suppressNextSpace = false
                return
            }
            if (out.isNotEmpty() && out.last() != ' ' && !endsWithOpenParen(out.toString())) {
                out.append(' ')
            }
        }

        fun flushPendingKana() {
            if (pendingKana.isEmpty()) return
            val rom = kanaToRomaji(pendingKana.toString())
            pendingKana.setLength(0)
            if (rom.isEmpty()) return
            if (hasPendingSpace || out.isNotEmpty()) {
                appendSpaceIfNeeded()
            }
            suppressNextSpace = false
            out.append(rom)
            hasPendingSpace = false
            prevWasNonJa = false
        }

        fun shouldAttachToPending(pos0: String, pos1: String, surface: String, reading: String): Boolean {
            if (pendingKana.isEmpty()) return false
            if (endsWithSokuon(pendingKana.toString())) return true
            if (prevJaPos0 == "接頭詞") return true
            if (pos0 == "助動詞" && !isStandaloneCopulaOrAux(surface)) return true
            if (pos0 == "助詞" && pos1 == "接続助詞" && isJoiningConjunctiveParticle(surface)) return true
            if (pos0 == "動詞" && pos1 == "非自立" && isContinuativeAuxVerb(surface) &&
                (prevJaPos0 == "動詞" || (prevJaPos0 == "助詞" && prevJaPos1 == "接続助詞" && (prevJaSurface == "て" || prevJaSurface == "で")))
            ) {
                return true
            }
            if (pos1 == "接尾" || (pos0 == "名詞" && pos1 == "非自立" && isJoiningDependentNoun(surface))) {
                return true
            }
            if (startsWithSmallKana(reading) || startsWithSmallKana(surface)) return true
            return false
        }

        for (i in tokens.indices) {
            val t = tokens[i]
            val surface = t.surface ?: ""
            val tokStart = t.position
            val tokEnd = tokStart + surface.length

            if (surface.isBlank()) {
                flushPendingKana()
                hasPendingSpace = true
                prevJaPos0 = ""
                prevJaPos1 = ""
                prevJaSurface = ""
                prevEnd = tokEnd
                continue
            }

            val punc = mapJapanesePunctuation(surface)
            if (punc != null) {
                flushPendingKana()
                if (punc.out == " ") {
                    hasPendingSpace = true
                } else {
                    if (!punc.attachBefore && out.isNotEmpty()) {
                        appendSpaceIfNeeded()
                    }
                    suppressNextSpace = !punc.attachBefore && !punc.spaceAfter
                    out.append(punc.out)
                    hasPendingSpace = punc.spaceAfter
                }
                prevWasNonJa = false
                prevJaPos0 = ""
                prevJaPos1 = ""
                prevJaSurface = ""
                prevEnd = tokEnd
                continue
            }

            if (!lineHasNonLatin(surface)) {
                flushPendingKana()
                val adjacentASCII = prevWasNonJa && tokStart == prevEnd && !hasPendingSpace
                if (!adjacentASCII && (hasPendingSpace || out.isNotEmpty())) {
                    appendSpaceIfNeeded()
                }
                suppressNextSpace = false
                out.append(surface)
                hasPendingSpace = false
                prevWasNonJa = true
                prevEnd = tokEnd
                prevJaPos0 = ""
                prevJaPos1 = ""
                prevJaSurface = ""
                continue
            }

            var pos0 = t.partOfSpeechLevel1 ?: ""
            val pos1 = t.partOfSpeechLevel2 ?: ""
            val rawReading = t.reading
            var reading = if (!rawReading.isNullOrBlank() && rawReading != "*") rawReading else ""

            when {
                pos0 == "助詞" && surface == "は" -> reading = "ワ"
                pos0 == "助詞" && surface == "へ" -> reading = "エ"
                pos0 == "助詞" && surface == "を" -> reading = "オ"
                surface == "こんにちは" || surface == "コンニチハ" -> reading = "コンニチワ"
                surface == "こんばんは" || surface == "コンバンハ" -> reading = "コンバンワ"
                surface == "愛し" && reading == "イトシ" -> {
                    val nextSurf = if (i + 1 < tokens.size) tokens[i + 1].surface ?: "" else ""
                    if (nextSurf.startsWith("て")) {
                        reading = "アイシ"
                        pos0 = "動詞"
                    }
                }
                surface == "々" && prevJaReading.isNotEmpty() -> reading = prevJaReading
            }

            if (reading.isEmpty()) {
                if (isOnlyKana(surface)) {
                    reading = surface
                } else {
                    flushPendingKana()
                    val conv = convertUnknownToken(surface)
                    if (conv.isNotEmpty()) {
                        if (hasPendingSpace || out.isNotEmpty()) {
                            appendSpaceIfNeeded()
                        }
                        out.append(conv)
                        hasPendingSpace = true
                    }
                    prevWasNonJa = false
                    prevEnd = tokEnd
                    prevJaPos0 = pos0
                    prevJaPos1 = pos1
                    prevJaSurface = surface
                    prevJaReading = ""
                    continue
                }
            }

            if (shouldAttachToPending(pos0, pos1, surface, reading)) {
                pendingKana.append(reading)
            } else {
                flushPendingKana()
                if (out.isNotEmpty()) {
                    hasPendingSpace = true
                }
                pendingKana.append(reading)
            }

            prevWasNonJa = false
            prevEnd = tokEnd
            prevJaPos0 = pos0
            prevJaPos1 = pos1
            prevJaSurface = surface
            prevJaReading = reading
        }

        flushPendingKana()
        return out.toString()
    }

    // ---------- Offline Chinese Pinyin & Han Fallback ----------

    private fun singleHanToPinyin(ch: Char): String {
        return try {
            val arr = PinyinHelper.toHanyuPinyinStringArray(ch, pinyinFormat)
            val first = arr?.firstOrNull()?.trim().orEmpty()
            if (first.isNotEmpty() && first != "none") first else ""
        } catch (_: Throwable) {
            ""
        }
    }

    private fun hanFallbackToPinyin(s: String): String {
        val sb = StringBuilder(s.length * 2)
        var prevHan = false
        var prevLatinOrDigit = false
        for (ch in s) {
            if (isHan(ch)) {
                val py = singleHanToPinyin(ch)
                if (py.isNotEmpty()) {
                    if ((prevHan || prevLatinOrDigit) && sb.isNotEmpty() && sb.last() != ' ') {
                        sb.append(' ')
                    }
                    sb.append(py)
                    prevHan = true
                    prevLatinOrDigit = false
                    continue
                }
            }
            if (prevHan && Character.isLetterOrDigit(ch) && sb.isNotEmpty() && sb.last() != ' ') {
                sb.append(' ')
            }
            sb.append(ch)
            prevHan = false
            prevLatinOrDigit = Character.isLetterOrDigit(ch)
        }
        return sb.toString()
    }

    private fun chineseToPinyin(s: String): String {
        val sb = StringBuilder(s.length * 2)
        var pendingSpace = false
        var lastToken = 0 // 0=none, 1=han, 2=latin/other

        for (ch in s) {
            if (Character.isWhitespace(ch)) {
                if (sb.isNotEmpty()) pendingSpace = true
                lastToken = 0
                continue
            }
            val punc = mapJapanesePunctuation(ch.toString())
            if (punc != null) {
                if (punc.out == " ") {
                    if (sb.isNotEmpty()) pendingSpace = true
                    lastToken = 0
                } else {
                    if ((!punc.attachBefore || pendingSpace) && sb.isNotEmpty() && sb.last() != ' ' && !endsWithOpenParen(sb.toString())) {
                        sb.append(' ')
                    }
                    sb.append(punc.out)
                    pendingSpace = punc.spaceAfter
                    lastToken = 0
                }
                continue
            }
            if (isHan(ch)) {
                val py = singleHanToPinyin(ch)
                if (py.isEmpty()) continue
                if ((pendingSpace || lastToken != 0) && sb.isNotEmpty() && sb.last() != ' ' && !endsWithOpenParen(sb.toString())) {
                    sb.append(' ')
                }
                sb.append(py)
                pendingSpace = false
                lastToken = 1
                continue
            }
            if (isHiragana(ch) || isKatakana(ch)) {
                if ((pendingSpace || lastToken == 1) && sb.isNotEmpty() && sb.last() != ' ') sb.append(' ')
                sb.append(kanaToRomaji(ch.toString()))
                pendingSpace = false
                lastToken = 1
                continue
            }
            if (isHangul(ch)) {
                if ((pendingSpace || lastToken == 1) && sb.isNotEmpty() && sb.last() != ' ') sb.append(' ')
                sb.append(hangulToRomaji(ch.toString()))
                pendingSpace = false
                lastToken = 1
                continue
            }
            if (isNonLatinLetter(ch)) {
                if ((pendingSpace || lastToken == 1) && sb.isNotEmpty() && sb.last() != ' ') sb.append(' ')
                sb.append(cyrillicAndGreekToLatin(ch.toString()))
                pendingSpace = false
                lastToken = 2
                continue
            }
            if ((pendingSpace || (lastToken == 1 && Character.isLetterOrDigit(ch))) &&
                sb.isNotEmpty() && sb.last() != ' ' && !endsWithOpenParen(sb.toString())
            ) {
                sb.append(' ')
            }
            sb.append(ch)
            pendingSpace = false
            lastToken = if (Character.isLetterOrDigit(ch) || ch == '\'' || ch == '’') 2 else 0
        }
        return sb.toString()
    }

    private fun sha256Hex(s: String): String {
        val digest = MessageDigest.getInstance("SHA-256").digest(s.toByteArray(Charsets.UTF_8))
        return digest.joinToString("") { "%02x".format(it) }
    }

    // ---------- Pure-Kotlin Kana, Hangul, Cyrillic & Greek Transliterators ----------

    private fun katakanaToHiragana(ch: Char): Char =
        if (ch in '\u30A1'..'\u30F6') (ch.code - 0x60).toChar() else ch

    private val kanaDigraphs = mapOf(
        "きゃ" to "kya", "きゅ" to "kyu", "きょ" to "kyo",
        "しゃ" to "sha", "しゅ" to "shu", "しょ" to "sho",
        "ちゃ" to "cha", "ちゅ" to "chu", "ちょ" to "cho",
        "にゃ" to "nya", "にゅ" to "nyu", "にょ" to "nyo",
        "ひゃ" to "hya", "ひゅ" to "hyu", "ひょ" to "hyo",
        "みゃ" to "mya", "みゅ" to "myu", "みょ" to "myo",
        "りゃ" to "rya", "りゅ" to "ryu", "りょ" to "ryo",
        "ぎゃ" to "gya", "ぎゅ" to "gyu", "ぎょ" to "gyo",
        "じゃ" to "ja", "じゅ" to "ju", "じょ" to "jo",
        "ぢゃ" to "ja", "ぢゅ" to "ju", "ぢょ" to "jo",
        "びゃ" to "bya", "びゅ" to "byu", "びょ" to "byo",
        "ぴゃ" to "pya", "ぴゅ" to "pyu", "ぴょ" to "pyo",
        "ふぁ" to "fa", "ふぃ" to "fi", "ふぇ" to "fe", "ふぉ" to "fo", "ふゅ" to "fyu",
        "うぃ" to "wi", "うぇ" to "we", "うぉ" to "wo",
        "ゔぁ" to "va", "ゔぃ" to "vi", "ゔぇ" to "ve", "ゔぉ" to "vo", "ゔゅ" to "vyu",
        "てぃ" to "ti", "でぃ" to "di", "とぅ" to "tu", "どぅ" to "du",
        "てゅ" to "tyu", "でゅ" to "dyu",
        "しぇ" to "she", "じぇ" to "je", "ちぇ" to "che", "いぇ" to "ye",
        "つぁ" to "tsa", "つぃ" to "tsi", "つぇ" to "tse", "つぉ" to "tso",
        "くぁ" to "kwa", "くぃ" to "kwi", "くぇ" to "kwe", "くぉ" to "kwo", "ぐぁ" to "gwa"
    )

    private val kanaMonographs = mapOf(
        'あ' to "a", 'い' to "i", 'う' to "u", 'え' to "e", 'お' to "o",
        'ぁ' to "a", 'ぃ' to "i", 'ぅ' to "u", 'ぇ' to "e", 'ぉ' to "o",
        'か' to "ka", 'き' to "ki", 'く' to "ku", 'け' to "ke", 'こ' to "ko",
        'さ' to "sa", 'し' to "shi", 'す' to "su", 'せ' to "se", 'そ' to "so",
        'た' to "ta", 'ち' to "chi", 'つ' to "tsu", 'て' to "te", 'と' to "to",
        'な' to "na", 'に' to "ni", 'ぬ' to "nu", 'ね' to "ne", 'の' to "no",
        'は' to "ha", 'ひ' to "hi", 'ふ' to "fu", 'へ' to "he", 'ほ' to "ho",
        'ま' to "ma", 'み' to "mi", 'む' to "mu", 'め' to "me", 'も' to "mo",
        'や' to "ya", 'ゆ' to "yu", 'よ' to "yo",
        'ゃ' to "ya", 'ゅ' to "yu", 'ょ' to "yo",
        'ら' to "ra", 'り' to "ri", 'る' to "ru", 'れ' to "re", 'ろ' to "ro",
        'わ' to "wa", 'ゐ' to "wi", 'ゑ' to "we", 'を' to "o", 'ゎ' to "wa",
        'ん' to "n",
        'が' to "ga", 'ぎ' to "gi", 'ぐ' to "gu", 'げ' to "ge", 'ご' to "go",
        'ざ' to "za", 'じ' to "ji", 'ず' to "zu", 'ぜ' to "ze", 'ぞ' to "zo",
        'だ' to "da", 'ぢ' to "ji", 'づ' to "zu", 'で' to "de", 'ど' to "do",
        'ば' to "ba", 'び' to "bi", 'ぶ' to "bu", 'べ' to "be", 'ぼ' to "bo",
        'ぱ' to "pa", 'ぴ' to "pi", 'ぷ' to "pu", 'ぺ' to "pe", 'ぽ' to "po",
        'ゔ' to "vu"
    )

    fun kanaToRomaji(s: String): String {
        val sb = StringBuilder(s.length)
        var lastVowel = '\u0000'

        fun lookupAt(idx: Int): Pair<String, Int> {
            if (idx >= s.length) return "" to 0
            val c1 = katakanaToHiragana(s[idx])
            if (idx + 1 < s.length) {
                val c2 = katakanaToHiragana(s[idx + 1])
                val pair = "$c1$c2"
                kanaDigraphs[pair]?.let { return it to 2 }
            }
            kanaMonographs[c1]?.let { return it to 1 }
            return "" to 0
        }

        var i = 0
        while (i < s.length) {
            val ch = s[i]
            val hr = katakanaToHiragana(ch)
            if (ch == 'ー') {
                if (lastVowel != '\u0000') sb.append(lastVowel)
                i++
                continue
            }
            if (hr == 'っ') {
                val (nextRom, _) = lookupAt(i + 1)
                if (nextRom.isNotEmpty()) {
                    val c = nextRom[0]
                    if (nextRom.startsWith("ch")) {
                        sb.append('t')
                    } else if (c in 'a'..'z' && c !in "aeioun") {
                        sb.append(c)
                    }
                }
                i++
                continue
            }
            val (rom, step) = lookupAt(i)
            if (step > 0) {
                if (rom == "n") {
                    val (nextRom, _) = lookupAt(i + step)
                    if (nextRom.isNotEmpty() && nextRom[0] in "aeiouy") {
                        sb.append("n'")
                    } else {
                        sb.append('n')
                    }
                    lastVowel = '\u0000'
                } else {
                    sb.append(rom)
                    val last = rom.last()
                    lastVowel = if (last in "aeiou") last else '\u0000'
                }
                i += step
                continue
            }
            sb.append(ch)
            lastVowel = '\u0000'
            i++
        }
        return sb.toString()
    }

    private val hangulInitials = arrayOf("g", "kk", "n", "d", "tt", "r", "m", "b", "pp", "s", "ss", "", "j", "jj", "ch", "k", "t", "p", "h")
    private val hangulMedials = arrayOf("a", "ae", "ya", "yae", "eo", "e", "yeo", "ye", "o", "wa", "wae", "oe", "yo", "u", "wo", "we", "wi", "yu", "eu", "ui", "i")
    private val hangulFinals = arrayOf("", "k", "k", "k", "n", "n", "n", "t", "l", "l", "l", "l", "l", "l", "l", "l", "m", "p", "p", "t", "t", "ng", "t", "t", "k", "t", "p", "t")

    fun hangulToRomaji(s: String): String {
        val sb = StringBuilder(s.length)
        for (ch in s) {
            if (ch in '\uAC00'..'\uD7A3') {
                val code = ch.code - 0xAC00
                val fin = code % 28
                val med = (code / 28) % 21
                val ini = code / (28 * 21)
                sb.append(hangulInitials[ini]).append(hangulMedials[med]).append(hangulFinals[fin])
            } else {
                sb.append(ch)
            }
        }
        return sb.toString()
    }

    private val cyrillicGreekMap = mapOf(
        'а' to "a", 'б' to "b", 'в' to "v", 'г' to "g", 'д' to "d", 'е' to "e", 'ё' to "yo", 'ж' to "zh",
        'з' to "z", 'и' to "i", 'й' to "y", 'к' to "k", 'л' to "l", 'м' to "m", 'н' to "n", 'о' to "o",
        'п' to "p", 'р' to "r", 'с' to "s", 'т' to "t", 'у' to "u", 'ф' to "f", 'х' to "kh", 'ц' to "ts",
        'ч' to "ch", 'ш' to "sh", 'щ' to "shch", 'ъ' to "", 'ы' to "y", 'ь' to "", 'э' to "e", 'ю' to "yu", 'я' to "ya",
        'А' to "A", 'Б' to "B", 'В' to "V", 'Г' to "G", 'Д' to "D", 'Е' to "E", 'Ё' to "Yo", 'Ж' to "Zh",
        'З' to "Z", 'И' to "I", 'Й' to "Y", 'К' to "K", 'Л' to "L", 'М' to "M", 'Н' to "N", 'О' to "O",
        'П' to "P", 'Р' to "R", 'С' to "S", 'Т' to "T", 'У' to "U", 'Ф' to "F", 'Х' to "Kh", 'Ц' to "Ts",
        'Ч' to "Ch", 'Ш' to "Sh", 'Щ' to "Shch", 'Ъ' to "", 'Ы' to "Y", 'Ь' to "", 'Э' to "E", 'Ю' to "Yu", 'Я' to "Ya",
        'і' to "i", 'ї' to "yi", 'є' to "ye", 'ґ' to "g", 'І' to "I", 'Ї' to "Yi", 'Є' to "Ye", 'Ґ' to "G",
        'α' to "a", 'β' to "v", 'γ' to "g", 'δ' to "d", 'ε' to "e", 'ζ' to "z", 'η' to "i", 'θ' to "th",
        'ι' to "i", 'κ' to "k", 'λ' to "l", 'μ' to "m", 'ν' to "n", 'ξ' to "x", 'ο' to "o", 'π' to "p",
        'ρ' to "r", 'σ' to "s", 'ς' to "s", 'τ' to "t", 'υ' to "y", 'φ' to "f", 'χ' to "ch", 'ψ' to "ps", 'ω' to "o",
        'Α' to "A", 'Β' to "V", 'Γ' to "G", 'Δ' to "D", 'Ε' to "E", 'Ζ' to "Z", 'Η' to "I", 'Θ' to "Th",
        'Ι' to "I", 'Κ' to "K", 'Λ' to "L", 'Μ' to "M", 'Ν' to "N", 'Ξ' to "X", 'Ο' to "O", 'Π' to "P",
        'Ρ' to "R", 'Σ' to "S", 'Τ' to "T", 'Υ' to "Y", 'Φ' to "F", 'Χ' to "Ch", 'Ψ' to "Ps", 'Ω' to "O",
        'ά' to "a", 'έ' to "e", 'ή' to "i", 'ί' to "i", 'ό' to "o", 'ύ' to "y", 'ώ' to "o",
        'Ά' to "A", 'Έ' to "E", 'Ή' to "I", 'Ί' to "I", 'Ό' to "O", 'Ύ' to "Y", 'Ώ' to "O"
    )

    fun cyrillicAndGreekToLatin(s: String): String {
        val sb = StringBuilder(s.length)
        for (ch in s) {
            sb.append(cyrillicGreekMap[ch] ?: ch)
        }
        return sb.toString()
    }
}
