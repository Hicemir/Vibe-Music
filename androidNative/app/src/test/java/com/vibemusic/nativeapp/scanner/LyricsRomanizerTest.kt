package com.vibemusic.nativeapp.scanner

import com.vibemusic.nativeapp.data.LyricLine
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class LyricsRomanizerTest {

    @Test
    fun japaneseOfflineRomajiMatchesScreenshotAndMixedLines() {
        val screenshotLines = listOf(
            "ハロー こんにちは 久しぶり" to listOf("konnichiwa", "hisashiburi"),
            "私は今何をしていますか" to listOf("watashi wa", "nani o", "shiteimasu"),
            "元気ならいいけど" to listOf("genki"),
            "ところであの時の気持ちは" to listOf("kimochi wa"),
            "忘れることができたでしょうか" to listOf("wasureru", "dekita"),
            "今はまだ無理です" to listOf("ima wa", "muri desu"),
            "いつの日かもっと年をとったら" to listOf("tottara"),
            "わかる日がくるのでしょうか" to listOf("wakaru"),
            "本当にこれでよかったのかな" to listOf("hontou", "yokatta"),
            "たまに思うことがあるけど" to listOf("omou"),
            "そんな事は言わないでおこう" to listOf("sonna", "iwanaide"),
            "だって私は知ってるから" to listOf("datte", "watashi wa", "shitteru"),
            "自分の物語を" to listOf("jibun no", "monogatari o"),
            "♪" to emptyList()
        )

        val input = screenshotLines.mapIndexed { idx, (text, _) ->
            LyricLine((idx + 1) * 1000L, text)
        }
        val out = LyricsRomanizer.romanizeLines(null, input, "ja")
        assertEquals(screenshotLines.size, out.size)

        screenshotLines.forEachIndexed { idx, (text, expectedParts) ->
            val rom = out[idx].rom
            println("[${idx + 1}] $text -> $rom")
            if (text == "♪") {
                assertEquals("", rom)
            } else {
                assertTrue("Line ${idx + 1} ($text) produced empty romaji", rom.isNotBlank())
                assertFalse(
                    "Line ${idx + 1} ($text) still has non-Latin chars: $rom",
                    LyricsRomanizer.lineHasNonLatin(rom)
                )
                val lower = rom.lowercase()
                for (want in expectedParts) {
                    assertTrue("Line ${idx + 1} ($text) got '$rom', expected '$want'", lower.contains(want))
                }
            }
        }

        val extras = listOf(
            "Baby 愛してるよ" to listOf("baby", "aishiteru"),
            "I don't know ずっと" to listOf("i don't know", "zutto"),
            "人々の声" to listOf("hitobito", "koe"),
            "時々思い出す" to listOf("tokidoki"),
            "夜に駆ける" to listOf("yoru ni kakeru"),
            "沈むように" to listOf("shizumu you ni")
        )
        for ((text, expectedParts) in extras) {
            val got = LyricsRomanizer.offlineRomanizeLine(text, "ja")
            println("[extra] $text -> $got")
            assertTrue("$text produced blank romaji", got.isNotBlank())
            assertFalse("$text still has non-Latin chars: $got", LyricsRomanizer.lineHasNonLatin(got))
            val lower = got.lowercase()
            for (want in expectedParts) {
                assertTrue("$text got '$got', expected '$want'", lower.contains(want))
            }
        }
    }

    @Test
    fun chineseKoreanCyrillicOfflineRomanization() {
        val zh1 = LyricsRomanizer.offlineRomanizeLine("月亮代表我的心", "zh")
        println("[zh] 月亮代表我的心 -> $zh1")
        assertFalse(LyricsRomanizer.lineHasNonLatin(zh1))
        assertEquals("yue liang dai biao wo de xin", zh1.lowercase())

        val zh2 = LyricsRomanizer.offlineRomanizeLine("我爱你 Baby", "zh")
        println("[zh] 我爱你 Baby -> $zh2")
        assertFalse(LyricsRomanizer.lineHasNonLatin(zh2))
        assertTrue(zh2.lowercase().contains("wo ai ni"))
        assertTrue(zh2.contains("Baby"))

        val ko1 = LyricsRomanizer.offlineRomanizeLine("사랑해요", "ko")
        assertFalse(LyricsRomanizer.lineHasNonLatin(ko1))
        assertEquals("saranghaeyo", ko1.lowercase())

        val ko2 = LyricsRomanizer.offlineRomanizeLine("안녕", "ko")
        assertEquals("annyeong", ko2.lowercase())

        val ru = LyricsRomanizer.offlineRomanizeLine("Привет мир", "other")
        assertFalse(LyricsRomanizer.lineHasNonLatin(ru))
        assertEquals("Privet mir", ru)
    }
}
