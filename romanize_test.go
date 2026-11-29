package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
)

func TestDetectLyricsScript(t *testing.T) {
	cases := []struct {
		name   string
		lines  []string
		wantSc string
		wantNL bool
	}{
		{"english", []string{"Hello world", "Sing along"}, "", false},
		{"japanese_mixed", []string{"夜に駆ける", "Oh yeah"}, "ja", true},
		{"japanese_kana", []string{"あいうえお"}, "ja", true},
		{"chinese_hanzi", []string{"月亮代表我的心"}, "zh", true},
		{"korean_hangul", []string{"사랑해요", "Baby"}, "ko", true},
		{"cyrillic", []string{"Привет мир"}, "other", true},
	}
	for _, tc := range cases {
		var ls []LyricLine
		for _, txt := range tc.lines {
			ls = append(ls, LyricLine{Time: 1, Text: txt})
		}
		sc, nl := detectLyricsScript(ls)
		if sc != tc.wantSc || nl != tc.wantNL {
			t.Errorf("%s: got (%q, %v), want (%q, %v)", tc.name, sc, nl, tc.wantSc, tc.wantNL)
		}
	}
}

func TestOfflineRomanizers(t *testing.T) {
	if got := kanaToRomaji("しんじゅく"); got != "shinjuku" {
		t.Errorf("kanaToRomaji(しんじゅく) = %q", got)
	}
	if got := kanaToRomaji("ロック・オン"); !strings.Contains(got, "rokku") {
		t.Errorf("kanaToRomaji(ロック・オン) = %q", got)
	}
	if got := kanaToRomaji("きんようび"); got != "kin'youbi" {
		t.Errorf("kanaToRomaji(きんようび) = %q", got)
	}
	if got := hangulToRomaji("안녕"); got != "annyeong" {
		t.Errorf("hangulToRomaji(안녕) = %q", got)
	}
	if got := cyrillicAndGreekToLatin("Привет"); got != "Privet" {
		t.Errorf("cyrillicAndGreekToLatin(Привет) = %q", got)
	}
}

func TestJapaneseOfflineRomaji(t *testing.T) {
	screenshotLines := []struct {
		text     string
		contains []string
	}{
		{"ハロー こんにちは 久しぶり", []string{"konnichiwa", "hisashiburi"}},
		{"私は今何をしていますか", []string{"watashi wa", "nani o", "shiteimasu"}},
		{"元気ならいいけど", []string{"genki"}},
		{"ところであの時の気持ちは", []string{"kimochi wa"}},
		{"忘れることができたでしょうか", []string{"wasureru", "dekita"}},
		{"今はまだ無理です", []string{"ima wa", "muri desu"}},
		{"いつの日かもっと年をとったら", []string{"tottara"}},
		{"わかる日がくるのでしょうか", []string{"wakaru"}},
		{"本当にこれでよかったのかな", []string{"hontou", "yokatta"}},
		{"たまに思うことがあるけど", []string{"omou"}},
		{"そんな事は言わないでおこう", []string{"sonna", "iwanaide"}},
		{"だって私は知ってるから", []string{"datte", "watashi wa", "shitteru"}},
		{"自分の物語を", []string{"jibun no", "monogatari o"}},
		{"♪", nil},
	}

	var lyrics []LyricLine
	for i, tc := range screenshotLines {
		lyrics = append(lyrics, LyricLine{Time: float64(i + 1), Text: tc.text})
	}

	out := RomanizeLines(context.Background(), nil, lyrics, "ja")
	if len(out) != len(screenshotLines) {
		t.Fatalf("expected %d lines, got %d", len(screenshotLines), len(out))
	}

	for i, tc := range screenshotLines {
		rom := out[i].Rom
		t.Logf("[%02d] %s -> %s", i+1, tc.text, rom)
		if tc.text == "♪" {
			if rom != "" {
				t.Errorf("symbol line should stay empty Rom, got %q", rom)
			}
			continue
		}
		if rom == "" {
			t.Errorf("line %d (%s) produced empty romaji", i+1, tc.text)
			continue
		}
		if lineHasNonLatin(rom) {
			t.Errorf("line %d (%s) still has non-Latin chars: %q", i+1, tc.text, rom)
		}
		lower := strings.ToLower(rom)
		for _, want := range tc.contains {
			if !strings.Contains(lower, want) {
				t.Errorf("line %d (%s): got %q, expected substring %q", i+1, tc.text, rom, want)
			}
		}
	}

	extra := []struct {
		text     string
		contains []string
	}{
		{"Baby 愛してるよ", []string{"baby", "aishiteru"}},
		{"I don't know ずっと", []string{"i don't know", "zutto"}},
		{"人々の声", []string{"hitobito", "koe"}},
		{"時々思い出す", []string{"tokidoki"}},
		{"夜に駆ける", []string{"yoru ni kakeru"}},
		{"沈むように", []string{"shizumu you ni"}},
	}
	for _, tc := range extra {
		got := offlineRomanizeLine(tc.text, "ja")
		t.Logf("[extra] %s -> %s", tc.text, got)
		if got == "" || lineHasNonLatin(got) {
			t.Errorf("%s produced invalid romaji: %q", tc.text, got)
		}
		lower := strings.ToLower(got)
		for _, want := range tc.contains {
			if !strings.Contains(lower, want) {
				t.Errorf("%s: got %q, expected substring %q", tc.text, got, want)
			}
		}
	}
}

func TestChineseOfflinePinyin(t *testing.T) {
	got1 := offlineRomanizeLine("月亮代表我的心", "zh")
	t.Logf("[zh] 月亮代表我的心 -> %s", got1)
	if lineHasNonLatin(got1) || strings.ToLower(got1) != "yue liang dai biao wo de xin" {
		t.Fatalf("unexpected chinese pinyin: %q", got1)
	}

	got2 := offlineRomanizeLine("我爱你 Baby", "zh")
	t.Logf("[zh] 我爱你 Baby -> %s", got2)
	if lineHasNonLatin(got2) || !strings.Contains(strings.ToLower(got2), "wo ai ni") || !strings.Contains(got2, "Baby") {
		t.Fatalf("unexpected mixed chinese pinyin: %q", got2)
	}
}

func TestRomanizeCacheAndStaleInvalidation(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_DATA_HOME", dir)
	st, err := OpenStore()
	if err != nil {
		t.Fatal(err)
	}
	defer st.db.Close()

	in := []LyricLine{
		{Time: 1.0, Text: "私は今何をしていますか"},
		{Time: 3.0, Text: "English line stays clean"},
		{Time: 5.0, Text: "だって私は知ってるから"},
	}

	rawJoined := []string{in[0].Text, in[1].Text, in[2].Text}
	sum := sha256.Sum256([]byte("ja\x00" + strings.Join(rawJoined, "\n")))
	cacheKey := hex.EncodeToString(sum[:])

	// Pre-seed a broken partial cache entry containing untranslated Kanji.
	staleLines := []string{"私ha今何oshiteimasuka", "", "datte私ha知tterukara"}
	if err := st.PutRomajiCache(cacheKey, "ja", staleLines); err != nil {
		t.Fatal(err)
	}

	res1 := RomanizeLines(context.Background(), st, in, "ja")
	if res1[0].Rom == "" || lineHasNonLatin(res1[0].Rom) || res1[0].Rom == staleLines[0] {
		t.Fatalf("stale corrupted cache entry was not invalidated: %+v", res1[0])
	}
	if res1[1].Rom != "" {
		t.Fatalf("expected English line Rom to stay empty, got %+v", res1[1])
	}
	if res1[2].Rom == "" || lineHasNonLatin(res1[2].Rom) || res1[2].Rom == staleLines[2] {
		t.Fatalf("stale corrupted cache entry was not invalidated for line 2: %+v", res1[2])
	}

	// Verify SQLite cache was overwritten with clean offline output.
	cached, ok := st.GetRomajiCache(cacheKey)
	if !ok || len(cached) != len(in) || lineHasNonLatin(cached[0]) || lineHasNonLatin(cached[2]) {
		t.Fatalf("expected overwritten clean cache in SQLite, got ok=%v cached=%+v", ok, cached)
	}

	// Second call should read the clean cached lines.
	res2 := RomanizeLines(context.Background(), st, in, "ja")
	if res2[0].Rom != res1[0].Rom || res2[2].Rom != res1[2].Rom {
		t.Fatalf("cached second call mismatch: %+v vs %+v", res2, res1)
	}
}
