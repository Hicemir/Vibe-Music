package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCleanLyricsQuery(t *testing.T) {
	tr := Track{
		Title:  "YOASOBI - 夜に駆ける (Official Music Video) [dQw4w9WgXcQ]",
		Artist: "YOASOBI - Topic",
		Album:  "THE BOOK",
	}
	title, artist, primary, album := cleanLyricsQuery(tr)
	if title == "" || strings.Contains(strings.ToLower(title), "official") {
		t.Fatalf("unexpected cleaned title: %q", title)
	}
	if artist != "YOASOBI" || primary != "YOASOBI" {
		t.Fatalf("unexpected artist=%q primary=%q", artist, primary)
	}
	if album != "THE BOOK" {
		t.Fatalf("unexpected album=%q", album)
	}

	tr2 := Track{
		Title:  "Daft Punk - Harder Better Faster Stronger",
		Artist: "Unknown Artist",
		Path:   "/music/Daft Punk - Harder Better Faster Stronger.mp3",
	}
	title2, artist2, _, _ := cleanLyricsQuery(tr2)
	if artist2 != "Daft Punk" || title2 != "Harder Better Faster Stronger" {
		t.Fatalf("fallback artist/title failed: artist=%q title=%q", artist2, title2)
	}
}

func TestPickBestLRCLIBCandidate(t *testing.T) {
	cands := []lrclibRecord{
		{
			ID:           1,
			TrackName:    "Unravel (Live at Budokan)",
			ArtistName:   "TK from Ling tosite sigure",
			Duration:     290, // >6s diff
			SyncedLyrics: "[00:01.00]wrong duration",
		},
		{
			ID:          2,
			TrackName:   "Unravel",
			ArtistName:  "TK from Ling tosite sigure",
			Duration:    238,
			PlainLyrics: "oshiete yo",
		},
		{
			ID:           3,
			TrackName:    "Unravel",
			ArtistName:   "TK from Ling tosite sigure",
			Duration:     239,
			SyncedLyrics: "[00:05.12]oshiete oshiete yo",
			PlainLyrics:  "oshiete oshiete yo",
		},
	}
	best := pickBestLRCLIBCandidate(cands, "Unravel", "TK from Ling tosite sigure", 238.5)
	if best == nil || best.ID != 3 {
		t.Fatalf("expected candidate 3 (synced), got %+v", best)
	}

	// Wrong track should be rejected
	wrong := []lrclibRecord{
		{ID: 9, TrackName: "Completely Different Song", ArtistName: "Other Artist", Duration: 238, SyncedLyrics: "[00:01.00]nope"},
	}
	if got := pickBestLRCLIBCandidate(wrong, "Unravel", "TK from Ling tosite sigure", 238); got != nil {
		t.Fatalf("expected nil for mismatched candidate, got %+v", got)
	}
}

func TestFetchLyricsForTrackLRCLIBAndYouTubeFallback(t *testing.T) {
	lrclibSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/get":
			if r.URL.Query().Get("track_name") == "Synced Track" {
				_ = json.NewEncoder(w).Encode(lrclibRecord{
					ID:           10,
					TrackName:    "Synced Track",
					ArtistName:   "Tester",
					SyncedLyrics: "[00:01.50]Line one\n[00:04.00]Line two",
				})
				return
			}
			w.WriteHeader(http.StatusNotFound)
		case "/api/search":
			if strings.Contains(r.URL.RawQuery, "Plain") {
				_ = json.NewEncoder(w).Encode([]lrclibRecord{
					{
						ID:          11,
						TrackName:   "Plain Track",
						ArtistName:  "Tester",
						Duration:    180,
						PlainLyrics: "First plain line\nSecond plain line",
					},
				})
				return
			}
			_ = json.NewEncoder(w).Encode([]lrclibRecord{})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer lrclibSrv.Close()

	ytmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/youtubei/v1/next":
			_, _ = w.Write([]byte(`{
				"contents": {
					"singleColumnMusicWatchNextResultsRenderer": {
						"tabbedRenderer": {
							"watchNextTabbedResultsRenderer": {
								"tabs": [
									{"tabRenderer": {"title": "Up next"}},
									{"tabRenderer": {"title": "Lyrics", "endpoint": {"browseEndpoint": {"browseId": "MPLYt_123"}}}}
								]
							}
						}
					}
				}
			}`))
		case "/youtubei/v1/browse":
			_, _ = w.Write([]byte(`{
				"contents": {
					"sectionListRenderer": {
						"contents": [
							{
								"musicDescriptionShelfRenderer": {
									"description": {
										"runs": [
											{"text": "YT fallback line 1\nYT fallback line 2"}
										]
									}
								}
							}
						]
					}
				}
			}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer ytmSrv.Close()

	mgr := NewLyricsManager(nil)
	mgr.lrclibBaseURL = lrclibSrv.URL
	mgr.ytmBaseURL = ytmSrv.URL

	// 1. Synced via /api/get
	content, synced, src, _, err := mgr.fetchLyricsForTrack(context.Background(), Track{
		Title:    "Synced Track",
		Artist:   "Tester",
		Duration: 200,
	})
	if err != nil || !synced || src != "LRCLIB" || !strings.Contains(content, "[00:01.50]") {
		t.Fatalf("synced fetch failed: content=%q synced=%v src=%q err=%v", content, synced, src, err)
	}

	// 2. Unsynced plain fallback via /api/search
	content2, synced2, src2, _, err2 := mgr.fetchLyricsForTrack(context.Background(), Track{
		Title:    "Plain Track",
		Artist:   "Tester",
		Duration: 180,
	})
	if err2 != nil || synced2 || src2 != "LRCLIB" || !strings.Contains(content2, "First plain line") {
		t.Fatalf("plain fetch failed: content=%q synced=%v src=%q err=%v", content2, synced2, src2, err2)
	}

	// 3. YouTube Music InnerTube fallback when LRCLIB misses
	content3, synced3, src3, _, err3 := mgr.fetchLyricsForTrack(context.Background(), Track{
		Title:    "Unknown To LRCLIB",
		Artist:   "Tester",
		YtID:     "dQw4w9WgXcQ",
		Duration: 190,
	})
	if err3 != nil || synced3 || src3 != "YouTube Music" || !strings.Contains(content3, "YT fallback line 1") {
		t.Fatalf("ytm fallback failed: content=%q synced=%v src=%q err=%v", content3, synced3, src3, err3)
	}
}

func TestWriteLrcAtomicAndMissCache(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_DATA_HOME", dir)
	st, err := OpenStore()
	if err != nil {
		t.Fatal(err)
	}
	defer st.db.Close()

	if !st.LoadSettings().AutoFetchLyrics {
		t.Fatal("expected AutoFetchLyrics to default to true")
	}

	audioPath := filepath.Join(dir, "Song.m4a")
	_ = os.WriteFile(audioPath, []byte("audio"), 0o644)

	if err := writeLrcAtomic(audioPath, "[00:01.00]Hello"); err != nil {
		t.Fatal(err)
	}
	has, synced := HasLyricsOnDisk(audioPath)
	if !has || !synced {
		t.Fatalf("expected synced lyrics on disk, got has=%v synced=%v", has, synced)
	}

	miss := map[string]LyricsMissEntry{
		"yt:abc": {Status: "not_found", CheckedAt: 12345},
	}
	if err := st.SaveLyricsMissCache(miss); err != nil {
		t.Fatal(err)
	}
	loaded := st.LoadLyricsMissCache()
	if loaded["yt:abc"].Status != "not_found" {
		t.Fatalf("miss cache mismatch: %+v", loaded)
	}
}

func TestBuildLyricsQueriesAndCrossScriptRescue(t *testing.T) {
	qs := buildLyricsQueries(Track{
		Title:  "YOASOBI「アイドル」 Official Music Video",
		Artist: "Ayase / YOASOBI",
	})
	var titles []string
	for _, q := range qs {
		titles = append(titles, q.title)
	}
	if !strings.Contains(strings.Join(titles, "|"), "アイドル") {
		t.Fatalf("expected quoted title アイドル in queries: %+v", qs)
	}

	qs2 := buildLyricsQueries(Track{
		Title:  "うっせぇわ / Usseewa",
		Artist: "Ado",
	})
	if len(qs2) < 3 {
		t.Fatalf("expected bilingual split queries, got %+v", qs2)
	}

	// Cross-script artist rescue: Kenshi Yonezu vs 米津玄師 with tight duration & exact title
	cross := []lrclibRecord{
		{
			ID:           42,
			TrackName:    "Lemon",
			ArtistName:   "米津玄師",
			Duration:     255,
			SyncedLyrics: "[00:05.00]夢ならばどれほどよかったでしょう",
		},
	}
	if got := pickBestLRCLIBCandidate(cross, "Lemon", "Kenshi Yonezu", 256); got == nil || got.ID != 42 {
		t.Fatalf("expected cross-script rescue match, got %+v", got)
	}

	// Relaxed MV duration window (>15s && <=45s) accepted in pickBestLRCLIBCandidate
	mv := []lrclibRecord{
		{
			ID:           43,
			TrackName:    "Blinding Lights",
			ArtistName:   "The Weeknd",
			Duration:     200,
			SyncedLyrics: "[00:10.00]I've been tryna call",
			PlainLyrics:  "I've been tryna call",
		},
	}
	if got := pickBestLRCLIBCandidate(mv, "Blinding Lights", "The Weeknd", 225); got == nil || got.ID != 43 {
		t.Fatalf("expected relaxed MV duration match, got %+v", got)
	}
}

func TestYtmSearchNeteaseAndLyricsOvhFallbacks(t *testing.T) {
	emptyLrclib := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer emptyLrclib.Close()

	ytmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/youtubei/v1/search":
			_, _ = w.Write([]byte(`{
				"contents": {
					"tabbedSearchResultsRenderer": {
						"tabs": [{"tabRenderer": {"content": {"sectionListRenderer": {"contents": [{"musicShelfRenderer": {"contents": [
							{"musicResponsiveListItemRenderer": {
								"playlistItemData": {"videoId": "abcdefghijk"},
								"flexColumns": [
									{"musicResponsiveListItemFlexColumnRenderer": {"text": {"runs": [{"text": "Searched Song"}]}}},
									{"musicResponsiveListItemFlexColumnRenderer": {"text": {"runs": [{"text": "Song Artist"}]}}}
								]
							}}
						]}}]}}}}]
					}
				}
			}`))
		case "/youtubei/v1/next":
			_, _ = w.Write([]byte(`{
				"contents": {"singleColumnMusicWatchNextResultsRenderer": {"tabbedRenderer": {"watchNextTabbedResultsRenderer": {"tabs": [
					{"tabRenderer": {"title": "Lyrics", "endpoint": {"browseEndpoint": {"browseId": "MPLYt_search"}}}}
				]}}}}
			}`))
		case "/youtubei/v1/browse":
			_, _ = w.Write([]byte(`{
				"contents": {"sectionListRenderer": {"contents": [{"musicDescriptionShelfRenderer": {"description": {"runs": [{"text": "YTM search lyrics"}]}}}]}}
			}`))
		}
	}))
	defer ytmSrv.Close()

	neSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/search/get/web":
			_, _ = w.Write([]byte(`{"result":{"songs":[{"id":991,"name":"Netease Song","duration":200000,"artists":[{"name":"NE Artist"}]}]}}`))
		case "/api/song/lyric":
			_, _ = w.Write([]byte(`{"lrc":{"lyric":"[00:02.00]Netease line"}}`))
		}
	}))
	defer neSrv.Close()

	ovhSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"lyrics":"Paroles de la chanson Test\nOVH plain line"}`))
	}))
	defer ovhSrv.Close()

	mgr := NewLyricsManager(nil)
	mgr.lrclibBaseURL = emptyLrclib.URL
	mgr.ytmBaseURL = ytmSrv.URL
	mgr.neteaseBaseURL = neSrv.URL
	mgr.lyricsOvhBase = ovhSrv.URL

	// 1. YTM search fallback
	c1, _, src1, _, err1 := mgr.fetchLyricsForTrack(context.Background(), Track{Title: "Searched Song", Artist: "Song Artist"})
	if err1 != nil || src1 != "YouTube Music" || c1 != "YTM search lyrics" {
		t.Fatalf("YTM search fallback failed: c=%q src=%q err=%v", c1, src1, err1)
	}

	// 2. NetEase fallback (disable YTM server)
	mgr.ytmBaseURL = emptyLrclib.URL
	c2, s2, src2, _, err2 := mgr.fetchLyricsForTrack(context.Background(), Track{Title: "Netease Song", Artist: "NE Artist", Duration: 200})
	if err2 != nil || !s2 || src2 != "NetEase" || !strings.Contains(c2, "Netease line") {
		t.Fatalf("NetEase fallback failed: c=%q s=%v src=%q err=%v", c2, s2, src2, err2)
	}

	// 3. lyrics.ovh fallback (disable NetEase)
	mgr.neteaseBaseURL = emptyLrclib.URL
	c3, s3, src3, _, err3 := mgr.fetchLyricsForTrack(context.Background(), Track{Title: "Other Song", Artist: "Other Artist"})
	if err3 != nil || s3 || src3 != "lyrics.ovh" || c3 != "OVH plain line" {
		t.Fatalf("lyrics.ovh fallback failed: c=%q s=%v src=%q err=%v", c3, s3, src3, err3)
	}
}

func TestRejectSameScriptWrongArtistAndSyncUpgrade(t *testing.T) {
	// Same-script wrong artist with exact title and close duration must be rejected.
	cands := []lrclibRecord{
		{
			ID:           101,
			TrackName:    "Everlasting Flame",
			ArtistName:   "Different Artist",
			Duration:     182,
			SyncedLyrics: "[00:05.00]Hundred meter blade, put him back inside his grave",
		},
	}
	if got := pickBestLRCLIBCandidate(cands, "Everlasting Flame", "Bladee", 180); got != nil {
		t.Fatalf("expected same-script wrong artist to be rejected, got %+v", got)
	}

	// Cross-script rescue must still pass.
	cross := []lrclibRecord{
		{
			ID:           102,
			TrackName:    "Lemon",
			ArtistName:   "米津玄師",
			Duration:     255,
			SyncedLyrics: "[00:05.00]夢ならばどれほどよかったでしょう",
		},
	}
	if got := pickBestLRCLIBCandidate(cross, "Lemon", "Kenshi Yonezu", 256); got == nil || got.ID != 102 {
		t.Fatalf("expected cross-script match to survive, got %+v", got)
	}

	// Stopwords alone ("The", "New", etc.) must not count as matching artist.
	stopwordCands := []lrclibRecord{
		{
			ID:           103,
			TrackName:    "Never Give Up",
			ArtistName:   "The Builders",
			Duration:     187,
			SyncedLyrics: "[00:01.00]Wrong song",
		},
	}
	if got := pickBestLRCLIBCandidate(stopwordCands, "Never Give Up", "The StayLoose", 187); got != nil {
		t.Fatalf("expected stopword-only artist overlap to be rejected, got %+v", got)
	}

	// YTM song search must reject wrong-artist results.
	ytmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/youtubei/v1/search":
			_, _ = w.Write([]byte(`{
				"contents": {
					"tabbedSearchResultsRenderer": {
						"tabs": [{"tabRenderer": {"content": {"sectionListRenderer": {"contents": [{"musicShelfRenderer": {"contents": [
							{"musicResponsiveListItemRenderer": {
								"playlistItemData": {"videoId": "wrongvid1234"},
								"flexColumns": [
									{"musicResponsiveListItemFlexColumnRenderer": {"text": {"runs": [{"text": "Everlasting Flame"}]}}},
									{"musicResponsiveListItemFlexColumnRenderer": {"text": {"runs": [{"text": "Different Artist • 3:02"}]}}}
								]
							}}
						]}}]}}}}]
					}
				}
			}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer ytmSrv.Close()

	mgr := NewLyricsManager(nil)
	mgr.ytmBaseURL = ytmSrv.URL
	if id := mgr.searchYouTubeMusicSongID(context.Background(), "Everlasting Flame", "Bladee", 180); id != "" {
		t.Fatalf("expected YTM search to reject wrong artist, got %q", id)
	}
}
