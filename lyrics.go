package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

type LyricsStatus struct {
	Running      bool   `json:"running"`
	Done         int    `json:"done"`
	Total        int    `json:"total"`
	Found        int    `json:"found"`
	SyncedFound  int    `json:"syncedFound"`
	PlainFound   int    `json:"plainFound"`
	NotFound     int    `json:"notFound"`
	WithLyrics   int    `json:"withLyrics"`
	MissedCount  int    `json:"missedCount"`
	LibraryTotal int    `json:"libraryTotal"`
	Message      string `json:"message"`
	Error        string `json:"error"`
}

type TrackLyricsResult struct {
	Found   bool   `json:"found"`
	Synced  bool   `json:"synced"`
	Source  string `json:"source"`
	Message string `json:"message"`
}

type lrclibRecord struct {
	ID           int     `json:"id"`
	TrackName    string  `json:"trackName"`
	ArtistName   string  `json:"artistName"`
	AlbumName    string  `json:"albumName"`
	Duration     float64 `json:"duration"`
	Instrumental bool    `json:"instrumental"`
	PlainLyrics  string  `json:"plainLyrics"`
	SyncedLyrics string  `json:"syncedLyrics"`
}

type LyricsManager struct {
	app *App

	mu          sync.Mutex
	running     bool
	cancel      context.CancelFunc
	done        int
	total       int
	found       int
	syncedFound int
	plainFound  int
	notFound    int
	message     string
	errMsg      string

	client         *http.Client
	lrclibBaseURL  string
	ytmBaseURL     string
	neteaseBaseURL string
	lyricsOvhBase  string
}

func NewLyricsManager(app *App) *LyricsManager {
	return &LyricsManager{
		app:            app,
		client:         &http.Client{Timeout: 15 * time.Second},
		lrclibBaseURL:  "https://lrclib.net",
		ytmBaseURL:     "https://music.youtube.com",
		neteaseBaseURL: "https://music.163.com",
		lyricsOvhBase:  "https://api.lyrics.ovh",
	}
}

func (m *LyricsManager) Status() LyricsStatus {
	var tracks []Track
	var missCache map[string]LyricsMissEntry
	if m.app != nil {
		m.app.trMu.RLock()
		tracks = make([]Track, 0, len(m.app.tracks))
		for _, t := range m.app.tracks {
			tracks = append(tracks, t)
		}
		m.app.trMu.RUnlock()
		if m.app.store != nil {
			missCache = m.app.store.LoadLyricsMissCache()
		}
	}

	withLyrics := 0
	missed := 0
	for _, t := range tracks {
		if has, _ := HasLyricsOnDisk(t.Path); has {
			withLyrics++
		} else if missCache != nil {
			if _, ok := missCache[t.ID]; ok {
				missed++
			}
		}
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	return LyricsStatus{
		Running:      m.running,
		Done:         m.done,
		Total:        m.total,
		Found:        m.found,
		SyncedFound:  m.syncedFound,
		PlainFound:   m.plainFound,
		NotFound:     m.notFound,
		WithLyrics:   withLyrics,
		MissedCount:  missed,
		LibraryTotal: len(tracks),
		Message:      m.message,
		Error:        m.errMsg,
	}
}

func (m *LyricsManager) publish() {
	if m.app != nil {
		m.app.emit("lyrics:status", m.Status())
	}
}

func (m *LyricsManager) Cancel() {
	m.mu.Lock()
	cancel := m.cancel
	m.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (m *LyricsManager) StartBatch(retryMissed bool) string {
	if m.app == nil || m.app.store == nil {
		return "App not ready"
	}

	m.app.trMu.RLock()
	allTracks := make([]Track, 0, len(m.app.tracks))
	for _, t := range m.app.tracks {
		allTracks = append(allTracks, t)
	}
	m.app.trMu.RUnlock()

	missCache := m.app.store.LoadLyricsMissCache()
	var targets []Track
	for _, t := range allTracks {
		if t.Path == "" {
			continue
		}
		if has, _ := HasLyricsOnDisk(t.Path); has {
			continue
		}
		if !retryMissed {
			if _, missed := missCache[t.ID]; missed {
				continue
			}
		}
		targets = append(targets, t)
	}

	if len(targets) == 0 {
		m.mu.Lock()
		m.message = "All eligible tracks already have lyrics"
		m.errMsg = ""
		m.mu.Unlock()
		m.publish()
		return ""
	}

	m.mu.Lock()
	if m.running {
		m.mu.Unlock()
		return "Lyrics fetch is already running"
	}
	ctx, cancel := context.WithCancel(context.Background())
	m.running = true
	m.cancel = cancel
	m.done = 0
	m.total = len(targets)
	m.found = 0
	m.syncedFound = 0
	m.plainFound = 0
	m.notFound = 0
	m.message = fmt.Sprintf("Fetching lyrics for %d tracks…", len(targets))
	m.errMsg = ""
	m.mu.Unlock()
	m.publish()

	go m.runBatch(ctx, targets, missCache)
	return ""
}

func (m *LyricsManager) runBatch(ctx context.Context, targets []Track, missCache map[string]LyricsMissEntry) {
	defer func() {
		m.mu.Lock()
		m.running = false
		m.cancel = nil
		m.mu.Unlock()
		m.publish()
	}()

	var cacheMu sync.Mutex
	if missCache == nil {
		missCache = map[string]LyricsMissEntry{}
	}

	jobs := make(chan Track, len(targets))
	for _, t := range targets {
		jobs <- t
	}
	close(jobs)

	var lastEmit atomic.Int64
	workers := 3
	if len(targets) < workers {
		workers = len(targets)
	}
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for t := range jobs {
				if ctx.Err() != nil {
					return
				}
				content, synced, _, missStatus, err := m.fetchLyricsForTrack(ctx, t)
				if ctx.Err() != nil {
					return
				}
				wrote := false
				if err == nil && strings.TrimSpace(content) != "" {
					if writeErr := writeLrcAtomic(t.Path, content); writeErr == nil {
						wrote = true
						cacheMu.Lock()
						delete(missCache, t.ID)
						cacheMu.Unlock()
						if m.app != nil {
							m.app.emit("lyrics:updated", t.ID)
						}
					}
				} else if err == nil {
					// Definite miss or instrumental (not a transient network error)
					if missStatus == "" {
						missStatus = "not_found"
					}
					cacheMu.Lock()
					missCache[t.ID] = LyricsMissEntry{Status: missStatus, CheckedAt: time.Now().Unix()}
					cacheMu.Unlock()
				}

				m.mu.Lock()
				m.done++
				if wrote {
					m.found++
					if synced {
						m.syncedFound++
					} else {
						m.plainFound++
					}
				} else {
					m.notFound++
				}
				m.message = fmt.Sprintf("Fetching lyrics (%d/%d)… %d found", m.done, m.total, m.found)
				m.mu.Unlock()

				now := time.Now().UnixMilli()
				prev := lastEmit.Load()
				if now-prev >= 200 && lastEmit.CompareAndSwap(prev, now) {
					m.publish()
				}
			}
		}()
	}
	wg.Wait()

	cacheMu.Lock()
	_ = m.app.store.SaveLyricsMissCache(missCache)
	cacheMu.Unlock()

	m.mu.Lock()
	if ctx.Err() != nil {
		m.message = fmt.Sprintf("Stopped (%d/%d checked, %d found)", m.done, m.total, m.found)
	} else {
		m.message = fmt.Sprintf("Done: %d found (%d synced, %d plain), %d not found", m.found, m.syncedFound, m.plainFound, m.notFound)
	}
	m.mu.Unlock()
}

func (m *LyricsManager) FetchTrack(id string, overwrite bool) TrackLyricsResult {
	if m.app == nil {
		return TrackLyricsResult{Message: "App not ready"}
	}
	t, ok := m.app.lookup(id)
	if !ok || t.Path == "" {
		return TrackLyricsResult{Message: "Track not found"}
	}
	if !overwrite {
		if has, synced := HasLyricsOnDisk(t.Path); has {
			return TrackLyricsResult{Found: true, Synced: synced, Source: "local", Message: "Lyrics already exist"}
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	content, synced, source, missStatus, err := m.fetchLyricsForTrack(ctx, t)
	if err != nil {
		return TrackLyricsResult{Message: "Failed to fetch lyrics: " + err.Error()}
	}
	if strings.TrimSpace(content) == "" {
		if m.app.store != nil {
			cache := m.app.store.LoadLyricsMissCache()
			if missStatus == "" {
				missStatus = "not_found"
			}
			cache[t.ID] = LyricsMissEntry{Status: missStatus, CheckedAt: time.Now().Unix()}
			_ = m.app.store.SaveLyricsMissCache(cache)
		}
		m.publish()
		if missStatus == "instrumental" {
			return TrackLyricsResult{Message: "Track appears to be instrumental"}
		}
		return TrackLyricsResult{Message: "No lyrics found for this track"}
	}

	if err := writeLrcAtomic(t.Path, content); err != nil {
		return TrackLyricsResult{Message: "Could not save .lrc file: " + err.Error()}
	}
	if m.app.store != nil {
		cache := m.app.store.LoadLyricsMissCache()
		if _, had := cache[t.ID]; had {
			delete(cache, t.ID)
			_ = m.app.store.SaveLyricsMissCache(cache)
		}
	}
	m.app.emit("lyrics:updated", t.ID)
	m.publish()
	kind := "plain"
	if synced {
		kind = "synced"
	}
	return TrackLyricsResult{
		Found:   true,
		Synced:  synced,
		Source:  source,
		Message: fmt.Sprintf("Saved %s lyrics (%s)", kind, source),
	}
}

func (m *LyricsManager) AutoFetchForFiles(files []string) {
	if m.app == nil || len(files) == 0 {
		return
	}
	if !m.app.Settings().AutoFetchLyrics {
		return
	}
	var targets []Track
	seen := map[string]bool{}
	for _, f := range files {
		t, ok := m.app.store.TrackByPath(f)
		if !ok || t.Path == "" || seen[t.ID] {
			continue
		}
		seen[t.ID] = true
		if has, _ := HasLyricsOnDisk(t.Path); has {
			continue
		}
		targets = append(targets, t)
	}
	if len(targets) == 0 {
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(len(targets)*20+30)*time.Second)
	defer cancel()

	missCache := m.app.store.LoadLyricsMissCache()
	cacheDirty := false
	for _, t := range targets {
		if !m.app.Settings().AutoFetchLyrics {
			break
		}
		content, _, _, missStatus, err := m.fetchLyricsForTrack(ctx, t)
		if err != nil {
			continue
		}
		if strings.TrimSpace(content) != "" {
			if writeLrcAtomic(t.Path, content) == nil {
				if _, had := missCache[t.ID]; had {
					delete(missCache, t.ID)
					cacheDirty = true
				}
				m.app.emit("lyrics:updated", t.ID)
			}
		} else {
			if missStatus == "" {
				missStatus = "not_found"
			}
			missCache[t.ID] = LyricsMissEntry{Status: missStatus, CheckedAt: time.Now().Unix()}
			cacheDirty = true
		}
	}
	if cacheDirty {
		_ = m.app.store.SaveLyricsMissCache(missCache)
	}
	m.publish()
}

// ---------- query cleaning & matching ----------

type lyricsQuery struct {
	title         string
	artist        string
	primaryArtist string
	album         string
}

var channelNoiseRe = regexp.MustCompile(`(?i)\b(?:vevo|official\s*(?:channel|music|artist)?|channel|records|music)\b`)

func cleanLyricsArtist(raw string) string {
	s := strings.TrimSpace(raw)
	if strings.EqualFold(s, "Unknown Artist") {
		return ""
	}
	s = cleanArtistString(s)
	if strings.EqualFold(s, "Unknown Artist") {
		return ""
	}
	return s
}

func stripArtistChannelNoise(raw string) string {
	s := topicSuffixRe.ReplaceAllString(strings.TrimSpace(raw), "")
	s = channelNoiseRe.ReplaceAllString(s, " ")
	return strings.Join(strings.Fields(s), " ")
}

func cleanLyricsQuery(t Track) (title, artist, primaryArtist, album string) {
	qs := buildLyricsQueries(t)
	if len(qs) == 0 {
		return "", "", "", ""
	}
	return qs[0].title, qs[0].artist, qs[0].primaryArtist, qs[0].album
}

func buildLyricsQueries(t Track) []lyricsQuery {
	rawTitle := strings.TrimSpace(t.Title)
	if rawTitle == "" && t.Path != "" {
		_, tt := fallbackTitle(t.Path)
		rawTitle = tt
	}
	baseTitle := strings.TrimSpace(stripTitleDecorations(rawTitle))
	if baseTitle == "" {
		baseTitle = rawTitle
	}
	rawArtist := strings.TrimSpace(t.Artist)
	if strings.EqualFold(rawArtist, "Unknown Artist") {
		rawArtist = ""
	}
	if rawArtist == "" && t.Path != "" {
		if a, tt := fallbackTitle(t.Path); tt != "" {
			if a != "" {
				rawArtist = a
			}
			if baseTitle == "" {
				baseTitle = strings.TrimSpace(stripTitleDecorations(tt))
			}
		}
	}

	album := strings.TrimSpace(t.Album)
	if strings.EqualFold(album, "Unknown Album") || strings.EqualFold(album, baseTitle) {
		album = ""
	}

	var out []lyricsQuery
	seen := map[string]bool{}
	add := func(tt, art, alb string) {
		tt = strings.TrimSpace(stripTitleDecorations(tt))
		if tt == "" {
			return
		}
		art = cleanLyricsArtist(art)
		prim := art
		if art != "" {
			if parts := splitArtistsGo(art); len(parts) > 0 {
				prim = parts[0]
			}
		}
		key := strings.ToLower(tt + "\x00" + art)
		if seen[key] {
			return
		}
		seen[key] = true
		out = append(out, lyricsQuery{
			title:         tt,
			artist:        art,
			primaryArtist: prim,
			album:         alb,
		})
	}

	// Primary cleaned query (stripping "Artist - " prefix when artist matches)
	primaryTitle := baseTitle
	if rawArtist != "" {
		if a, tt, ok := strings.Cut(baseTitle, " - "); ok && strings.EqualFold(strings.TrimSpace(a), cleanLyricsArtist(rawArtist)) {
			primaryTitle = strings.TrimSpace(tt)
		}
	}
	add(primaryTitle, rawArtist, album)

	// Quoted titles inside rawTitle (e.g. YOASOBI「アイドル」 Official MV)
	for _, m := range quotedJaRe.FindAllStringSubmatch(rawTitle, -1) {
		if len(m) == 2 {
			add(m[1], rawArtist, "")
		}
	}
	for _, m := range quotedASCIIRe.FindAllStringSubmatch(rawTitle, -1) {
		if len(m) == 2 {
			add(m[1], rawArtist, "")
		}
	}

	// Split "Left - Right" on dash/em-dash/en-dash when title may embed real artist or uploader mismatch
	for _, sep := range []string{" - ", " — ", " – ", " ― "} {
		if left, right, ok := strings.Cut(baseTitle, sep); ok {
			left = strings.TrimSpace(left)
			right = strings.TrimSpace(right)
			if left != "" && right != "" {
				if rawArtist == "" || strings.EqualFold(left, cleanLyricsArtist(rawArtist)) {
					add(right, left, "")
				} else {
					add(right, left, "")
					add(left, rawArtist, "")
				}
			}
			break
		}
	}

	// Bilingual title splits on " / " or " | " (e.g. "うっせぇわ / Usseewa")
	for _, sep := range []string{" / ", " | ", "｜"} {
		if strings.Contains(primaryTitle, sep) {
			for _, part := range strings.Split(primaryTitle, sep) {
				part = strings.TrimSpace(part)
				if utf8.RuneCountInString(part) >= 2 {
					add(part, rawArtist, "")
				}
			}
		}
	}

	// Fallback original stripped title if not already added
	add(baseTitle, rawArtist, album)
	return out
}

func (m *LyricsManager) fetchLyricsForTrack(ctx context.Context, t Track) (content string, synced bool, source string, missStatus string, err error) {
	queries := buildLyricsQueries(t)
	if len(queries) == 0 {
		return "", false, "", "", nil
	}
	primary := queries[0]

	// 1. Try LRCLIB across candidate queries
	var lrcErr error
	var instr bool
	var matchedContent string
	var matchedSynced bool

	for qi, q := range queries {
		if qi >= 3 {
			break
		}
		var rec *lrclibRecord
		var recInstr bool
		var qErr error

		if q.artist != "" {
			rec, recInstr, qErr = m.queryLRCLIBGet(ctx, q.title, q.artist, q.album, t.Duration)
			if rec == nil && !recInstr && qErr == nil && q.album != "" {
				rec, recInstr, qErr = m.queryLRCLIBGet(ctx, q.title, q.artist, "", t.Duration)
			}
			if rec == nil && !recInstr && qErr == nil && q.primaryArtist != "" && !strings.EqualFold(q.primaryArtist, q.artist) {
				rec, recInstr, qErr = m.queryLRCLIBGet(ctx, q.title, q.primaryArtist, "", t.Duration)
			}
		}
		if rec == nil && !recInstr {
			var sRec *lrclibRecord
			var sErr error
			if q.primaryArtist != "" {
				sRec, sErr = m.queryLRCLIBSearch(ctx, q.title, q.primaryArtist, t.Duration, false)
			}
			if sRec == nil && sErr == nil {
				sRec, sErr = m.queryLRCLIBSearch(ctx, q.title, q.artist, t.Duration, true)
			}
			// Title-only search fallback for uploader/cross-script mismatches (filtered strictly by pickBestLRCLIBCandidate)
			if sRec == nil && sErr == nil && utf8.RuneCountInString(q.title) >= 3 {
				sRec, sErr = m.queryLRCLIBSearch(ctx, q.title, q.artist, t.Duration, false, true)
			}
			if sRec != nil {
				rec = sRec
				qErr = nil
			} else if qErr == nil {
				qErr = sErr
			}
		}
		if rec != nil {
			diff := 0.0
			if t.Duration > 1 && rec.Duration > 1 {
				diff = math.Abs(t.Duration - rec.Duration)
			}
			s := strings.TrimSpace(rec.SyncedLyrics)
			p := strings.TrimSpace(rec.PlainLyrics)
			// If duration differs by >15s (e.g. MV intro), prefer plain lyrics to prevent timestamp drift
			if diff > 15.0 && p != "" {
				matchedContent = p
				matchedSynced = false
			} else if s != "" {
				matchedContent = s
				matchedSynced = true
			} else if p != "" {
				matchedContent = p
				matchedSynced = false
			}
			if matchedContent != "" {
				if !matchedSynced {
					if directVid := trackVideoID(t); directVid != "" {
						ytContent, ytSynced, ytErr := m.fetchYouTubeMusicLyrics(ctx, directVid)
						if ytErr == nil && ytSynced && strings.TrimSpace(ytContent) != "" {
							return ytContent, true, "YouTube Music", "", nil
						}
					}
				}
				return matchedContent, matchedSynced, "LRCLIB", "", nil
			}
		}
		if recInstr {
			instr = true
		}
		if lrcErr == nil && qErr != nil {
			lrcErr = qErr
		}
	}
	if instr {
		missStatus = "instrumental"
	}
	err = lrcErr

	// 2a. Fallback: YouTube Music InnerTube direct track ID
	directVid := trackVideoID(t)
	if directVid != "" {
		ytContent, ytSynced, ytErr := m.fetchYouTubeMusicLyrics(ctx, directVid)
		if ytErr == nil && strings.TrimSpace(ytContent) != "" {
			return ytContent, ytSynced, "YouTube Music", "", nil
		}
	}

	// 2b. Fallback: YouTube Music InnerTube official Songs search (handles MVs / local files)
	if searchVid := m.searchYouTubeMusicSongID(ctx, primary.title, primary.primaryArtist, t.Duration); searchVid != "" && searchVid != directVid {
		ytContent, ytSynced, ytErr := m.fetchYouTubeMusicLyrics(ctx, searchVid)
		if ytErr == nil && strings.TrimSpace(ytContent) != "" {
			return ytContent, ytSynced, "YouTube Music", "", nil
		}
	}

	// 3. Fallback: NetEase Cloud Music (strong coverage for J-Pop, C-Pop, K-Pop, anime, indie)
	if neContent, neSynced, neErr := m.fetchNeteaseLyrics(ctx, primary.title, primary.primaryArtist, t.Duration); neErr == nil && strings.TrimSpace(neContent) != "" {
		return neContent, neSynced, "NetEase", "", nil
	}

	// 4. Fallback: lyrics.ovh (plain lyrics for Western/pop/rock)
	if primary.primaryArtist != "" && primary.title != "" {
		if ovhContent, ovhErr := m.fetchLyricsOvh(ctx, primary.primaryArtist, primary.title); ovhErr == nil && strings.TrimSpace(ovhContent) != "" {
			return ovhContent, false, "lyrics.ovh", "", nil
		}
	}

	if err != nil && missStatus == "" {
		// Only propagate hard error if LRCLIB errored; if LRCLIB simply didn't match, err is nil
		return "", false, "", missStatus, err
	}
	return "", false, "", missStatus, nil
}

func (m *LyricsManager) lrclibRequest(ctx context.Context, rawURL string) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("User-Agent", "VibeMusic/0.8.1 (https://github.com/vibemusic)")
	req.Header.Set("Accept", "application/json")
	resp, err := m.client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	return resp.StatusCode, body, err
}

func (m *LyricsManager) queryLRCLIBGet(ctx context.Context, title, artist, album string, duration float64) (*lrclibRecord, bool, error) {
	q := url.Values{}
	q.Set("track_name", title)
	q.Set("artist_name", artist)
	if album != "" {
		q.Set("album_name", album)
	}
	if duration > 1 {
		q.Set("duration", fmt.Sprintf("%d", int(math.Round(duration))))
	}
	u := strings.TrimRight(m.lrclibBaseURL, "/") + "/api/get?" + q.Encode()
	code, body, err := m.lrclibRequest(ctx, u)
	if err != nil {
		return nil, false, err
	}
	if code == http.StatusNotFound {
		return nil, false, nil
	}
	if code < 200 || code >= 300 {
		return nil, false, fmt.Errorf("lrclib HTTP %d", code)
	}
	var rec lrclibRecord
	if err := json.Unmarshal(body, &rec); err != nil {
		return nil, false, err
	}
	if strings.TrimSpace(rec.SyncedLyrics) == "" && strings.TrimSpace(rec.PlainLyrics) == "" {
		return nil, rec.Instrumental, nil
	}
	if duration > 1 && rec.Duration > 1 && math.Abs(duration-rec.Duration) > 25.0 {
		return nil, false, nil
	}
	if strings.TrimSpace(rec.TrackName) != "" {
		normWantTitle := normSongText(stripTitleDecorations(title))
		if normWantTitle == "" {
			normWantTitle = normSongText(title)
		}
		normCandTitle := normSongText(stripTitleDecorations(rec.TrackName))
		if normCandTitle == "" {
			normCandTitle = normSongText(rec.TrackName)
		}
		titleScore := lyricsTitleSimilarity(normWantTitle, normCandTitle)
		if titleScore < 0.60 {
			return nil, false, nil
		}
		if artist != "" && strings.TrimSpace(rec.ArtistName) != "" {
			cleanedWantArt := stripArtistChannelNoise(artist)
			if cleanedWantArt == "" {
				cleanedWantArt = artist
			}
			cleanedCandArt := stripArtistChannelNoise(rec.ArtistName)
			if cleanedCandArt == "" {
				cleanedCandArt = rec.ArtistName
			}
			artistScore := lyricsArtistSimilarity(buildRawArtistSet(cleanedWantArt), buildRawArtistSet(cleanedCandArt), normSongText(cleanedWantArt), normSongText(cleanedCandArt))
			if artistScore < 0.4 {
				hasBothDur := duration > 1 && rec.Duration > 1
				diff := 0.0
				if hasBothDur {
					diff = math.Abs(duration - rec.Duration)
				}
				if !allowCrossScriptOrUploaderArtistRescue(artist, rec.ArtistName, normWantTitle, titleScore, hasBothDur, diff) {
					return nil, false, nil
				}
			}
		}
	}
	return &rec, false, nil
}

func (m *LyricsManager) queryLRCLIBSearch(ctx context.Context, title, artist string, duration float64, useGenericQ bool, titleOnly ...bool) (*lrclibRecord, error) {
	isTitleOnly := len(titleOnly) > 0 && titleOnly[0]
	q := url.Values{}
	if useGenericQ {
		combined := strings.TrimSpace(artist + " " + title)
		if combined == "" {
			return nil, nil
		}
		q.Set("q", combined)
	} else {
		q.Set("track_name", title)
		if !isTitleOnly && artist != "" {
			q.Set("artist_name", artist)
		}
	}
	u := strings.TrimRight(m.lrclibBaseURL, "/") + "/api/search?" + q.Encode()
	code, body, err := m.lrclibRequest(ctx, u)
	if err != nil {
		return nil, err
	}
	if code == http.StatusNotFound {
		return nil, nil
	}
	if code < 200 || code >= 300 {
		return nil, fmt.Errorf("lrclib search HTTP %d", code)
	}
	var list []lrclibRecord
	if err := json.Unmarshal(body, &list); err != nil {
		return nil, err
	}
	best := pickBestLRCLIBCandidate(list, title, artist, duration)
	return best, nil
}

var (
	uploaderNoiseRe = regexp.MustCompile(`(?i)\b(?:vevo|official|channel|records|music|tv|ost|soundtrack|anime|lyrics|amv|nightcore|topic|uploads|entertainment|studio)\b`)
	artistStopwords = map[string]bool{
		"the": true, "and": true, "for": true, "you": true, "with": true,
		"feat": true, "ft": true, "music": true, "band": true, "official": true,
		"records": true, "sound": true, "audio": true, "project": true, "studio": true,
		"new": true, "big": true, "lil": true, "dj": true, "mc": true,
	}
)

func allowCrossScriptOrUploaderArtistRescue(wantArtist, candArtist, normWantTitle string, titleScore float64, hasBothDur bool, diff float64) bool {
	if !hasBothDur || diff > 5.0 || titleScore < 0.92 {
		return false
	}
	runeCount := utf8.RuneCountInString(normWantTitle)
	wordCount := len(strings.Fields(normWantTitle))

	// Cross-script artist pair (e.g. Kenshi Yonezu vs 米津玄師)
	if strings.TrimSpace(wantArtist) != "" && strings.TrimSpace(candArtist) != "" &&
		lineHasNonLatin(wantArtist) != lineHasNonLatin(candArtist) {
		return runeCount >= 4 || wordCount >= 2
	}

	// Uploader/channel noise or empty artist metadata
	if strings.TrimSpace(wantArtist) == "" || uploaderNoiseRe.MatchString(wantArtist) || strings.TrimSpace(stripArtistChannelNoise(wantArtist)) == "" {
		return runeCount >= 5 || wordCount >= 2
	}

	return false
}

func pickBestLRCLIBCandidate(list []lrclibRecord, wantTitle, wantArtist string, wantDuration float64) *lrclibRecord {
	normWantTitle := normSongText(stripTitleDecorations(wantTitle))
	if normWantTitle == "" {
		normWantTitle = normSongText(wantTitle)
	}
	cleanedWantArtist := stripArtistChannelNoise(wantArtist)
	if cleanedWantArtist == "" {
		cleanedWantArtist = wantArtist
	}
	wantArtists := buildRawArtistSet(cleanedWantArtist)
	normWantArtist := normSongText(cleanedWantArtist)

	var best *lrclibRecord
	bestScore := -1.0

	for i := range list {
		c := &list[i]
		hasSynced := strings.TrimSpace(c.SyncedLyrics) != ""
		hasPlain := strings.TrimSpace(c.PlainLyrics) != ""
		if !hasSynced && !hasPlain {
			continue
		}

		diff := 0.0
		hasBothDur := wantDuration > 1 && c.Duration > 1
		if hasBothDur {
			diff = math.Abs(wantDuration - c.Duration)
			if diff > 45.0 {
				continue
			}
		}

		candTitle := normSongText(stripTitleDecorations(c.TrackName))
		if candTitle == "" {
			candTitle = normSongText(c.TrackName)
		}
		titleScore := lyricsTitleSimilarity(normWantTitle, candTitle)
		if titleScore < 0.65 {
			continue
		}

		artistScore := 0.5 // neutral if track has no artist metadata
		if normWantArtist != "" && len(wantArtists) > 0 {
			cleanedCandArt := stripArtistChannelNoise(c.ArtistName)
			if cleanedCandArt == "" {
				cleanedCandArt = c.ArtistName
			}
			candArtists := buildRawArtistSet(cleanedCandArt)
			artistScore = lyricsArtistSimilarity(wantArtists, candArtists, normWantArtist, normSongText(cleanedCandArt))
			if artistScore < 0.4 {
				if !allowCrossScriptOrUploaderArtistRescue(wantArtist, c.ArtistName, normWantTitle, titleScore, hasBothDur, diff) {
					continue
				}
				artistScore = 0.45
			}
		}

		if hasBothDur && diff > 15.0 && !(titleScore >= 0.85 && artistScore >= 0.70) {
			continue
		}

		score := titleScore*0.58 + artistScore*0.26
		if hasBothDur {
			switch {
			case diff <= 6.0:
				score += (1.0 - diff/6.0) * 0.16
			case diff <= 15.0:
				score += (1.0 - (diff-6.0)/9.0) * 0.08
			}
		}
		if hasSynced {
			if !hasBothDur || diff <= 6.0 {
				score += 0.10
			} else if diff <= 15.0 {
				score += 0.05
			}
		}
		if score > bestScore {
			bestScore = score
			best = c
		}
	}
	return best
}

func runeBigramDice(a, b string) float64 {
	ra := []rune(strings.ReplaceAll(a, " ", ""))
	rb := []rune(strings.ReplaceAll(b, " ", ""))
	if len(ra) < 2 || len(rb) < 2 {
		return 0
	}
	bgA := make(map[string]int, len(ra)-1)
	for i := 0; i < len(ra)-1; i++ {
		bgA[string(ra[i:i+2])]++
	}
	shared := 0
	for i := 0; i < len(rb)-1; i++ {
		bg := string(rb[i : i+2])
		if bgA[bg] > 0 {
			bgA[bg]--
			shared++
		}
	}
	return (2.0 * float64(shared)) / float64((len(ra)-1)+(len(rb)-1))
}

func lyricsTitleSimilarity(a, b string) float64 {
	if a == "" || b == "" {
		return 0
	}
	if a == b {
		return 1.0
	}
	if strings.Contains(a, b) || strings.Contains(b, a) {
		minLen := utf8.RuneCountInString(a)
		maxLen := utf8.RuneCountInString(b)
		if minLen > maxLen {
			minLen, maxLen = maxLen, minLen
		}
		if maxLen > 0 && float64(minLen)/float64(maxLen) >= 0.55 {
			return 0.85
		}
	}
	af := strings.Fields(a)
	bf := strings.Fields(b)
	if len(af) == 1 && len(bf) == 1 {
		return runeBigramDice(a, b)
	}
	if len(af) == 0 || len(bf) == 0 {
		return 0
	}
	bSet := map[string]bool{}
	for _, w := range bf {
		bSet[w] = true
	}
	shared := 0
	for _, w := range af {
		if bSet[w] {
			shared++
		}
	}
	union := len(af) + len(bf) - shared
	if union == 0 {
		return 0
	}
	jaccard := float64(shared) / float64(union)
	if dice := runeBigramDice(a, b); dice > jaccard {
		return dice * 0.92
	}
	return jaccard
}

func lyricsArtistSimilarity(wantSet, candSet map[string]bool, normWant, normCand string) float64 {
	if normWant == "" || normCand == "" {
		return 0
	}
	if normWant == normCand {
		return 1.0
	}
	for k := range wantSet {
		if candSet[k] {
			return 0.95
		}
	}
	if strings.Contains(normCand, normWant) || strings.Contains(normWant, normCand) {
		return 0.80
	}
	wf := strings.Fields(normWant)
	cf := strings.Fields(normCand)
	if len(wf) == 0 || len(cf) == 0 {
		return 0
	}
	cSet := map[string]bool{}
	for _, w := range cf {
		cSet[w] = true
	}
	for _, w := range wf {
		if len(w) >= 3 && !artistStopwords[w] && cSet[w] {
			return 0.70
		}
	}
	return 0
}

// ---------- YouTube Music InnerTube lyrics & song search fallback ----------

func (m *LyricsManager) searchYouTubeMusicSongID(ctx context.Context, title, artist string, duration float64) string {
	query := strings.TrimSpace(artist + " " + title)
	if query == "" {
		return ""
	}
	base := strings.TrimRight(m.ytmBaseURL, "/")
	payload := map[string]any{
		"context": map[string]any{
			"client": map[string]any{
				"clientName":    "WEB_REMIX",
				"clientVersion": "1.20241118.01.00",
				"hl":            "en",
			},
		},
		"query":  query,
		"params": "EgWKAQIIAWoKEAkQBRAKEAMQBA%3D%3D", // Songs filter
	}
	root, err := postYouTubeMusicInnerTube(ctx, m.client, base+"/youtubei/v1/search?prettyPrint=false", payload)
	if err != nil || root == nil {
		return ""
	}
	type ytmSongHit struct {
		videoID  string
		title    string
		subtitle string
		duration float64
	}
	var hits []ytmSongHit
	var walk func(node any)
	walk = func(node any) {
		switch x := node.(type) {
		case map[string]any:
			if item, ok := x["musicResponsiveListItemRenderer"].(map[string]any); ok {
				var vid string
				if pd, ok := item["playlistItemData"].(map[string]any); ok {
					vid, _ = pd["videoId"].(string)
				}
				if vid == "" {
					vid = findYtmWatchVideoID(item)
				}
				if ytIDRe.MatchString(vid) {
					var colTexts []string
					if cols, ok := item["flexColumns"].([]any); ok {
						for _, c := range cols {
							cm, _ := c.(map[string]any)
							rc, _ := cm["musicResponsiveListItemFlexColumnRenderer"].(map[string]any)
							txt, _ := rc["text"].(map[string]any)
							if s := strings.TrimSpace(extractRunsText(txt)); s != "" {
								colTexts = append(colTexts, s)
							}
						}
					}
					hit := ytmSongHit{videoID: vid}
					if len(colTexts) > 0 {
						hit.title = colTexts[0]
					}
					if len(colTexts) > 1 {
						hit.subtitle = colTexts[1]
					}
					hits = append(hits, hit)
				}
			}
			for _, v := range x {
				walk(v)
			}
		case []any:
			for _, v := range x {
				walk(v)
			}
		}
	}
	walk(root)

	wantNorm := normSongText(stripTitleDecorations(title))
	cleanedWantArt := stripArtistChannelNoise(artist)
	if cleanedWantArt == "" {
		cleanedWantArt = artist
	}
	wantArtNorm := normSongText(cleanedWantArt)
	wantArtSet := buildRawArtistSet(cleanedWantArt)
	bestID := ""
	bestScore := 0.0
	for i, h := range hits {
		if i >= 5 {
			break
		}
		candNorm := normSongText(stripTitleDecorations(h.title))
		sc := lyricsTitleSimilarity(wantNorm, candNorm)
		if sc < 0.70 {
			continue
		}
		if wantArtNorm != "" {
			candArtist := strings.TrimSpace(strings.Split(strings.ReplaceAll(h.subtitle, " · ", " • "), " • ")[0])
			if candArtist == "" {
				candArtist = h.subtitle
			}
			cleanedCandArt := stripArtistChannelNoise(candArtist)
			if cleanedCandArt == "" {
				cleanedCandArt = candArtist
			}
			candArtNorm := normSongText(cleanedCandArt)
			artistScore := lyricsArtistSimilarity(wantArtSet, buildRawArtistSet(cleanedCandArt), wantArtNorm, candArtNorm)
			if artistScore < 0.4 {
				subNorm := normSongText(h.subtitle)
				if !strings.Contains(subNorm, wantArtNorm) {
					if !allowCrossScriptOrUploaderArtistRescue(artist, candArtist, wantNorm, sc, false, 0) {
						continue
					}
					artistScore = 0.45
				} else {
					artistScore = 0.80
				}
			}
			sc = sc*0.75 + artistScore*0.25
		}
		if sc > bestScore {
			bestScore = sc
			bestID = h.videoID
		}
	}
	return bestID
}

func findYtmWatchVideoID(node any) string {
	switch x := node.(type) {
	case map[string]any:
		if we, ok := x["watchEndpoint"].(map[string]any); ok {
			if vid, _ := we["videoId"].(string); ytIDRe.MatchString(vid) {
				return vid
			}
		}
		for _, v := range x {
			if s := findYtmWatchVideoID(v); s != "" {
				return s
			}
		}
	case []any:
		for _, v := range x {
			if s := findYtmWatchVideoID(v); s != "" {
				return s
			}
		}
	}
	return ""
}

// ---------- NetEase Cloud Music & lyrics.ovh fallbacks ----------

func (m *LyricsManager) fetchNeteaseLyrics(ctx context.Context, title, artist string, duration float64) (string, bool, error) {
	qStr := strings.TrimSpace(artist + " " + title)
	if qStr == "" {
		return "", false, nil
	}
	base := strings.TrimRight(m.neteaseBaseURL, "/")
	form := url.Values{}
	form.Set("s", qStr)
	form.Set("type", "1")
	form.Set("limit", "5")
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/api/search/get/web", strings.NewReader(form.Encode()))
	if err != nil {
		return "", false, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Referer", "https://music.163.com")
	req.Header.Set("User-Agent", "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36")
	resp, err := m.client.Do(req)
	if err != nil {
		return "", false, err
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", false, fmt.Errorf("netease search HTTP %d", resp.StatusCode)
	}
	var sr struct {
		Result struct {
			Songs []struct {
				ID       int64  `json:"id"`
				Name     string `json:"name"`
				Duration int64  `json:"duration"`
				Artists  []struct {
					Name string `json:"name"`
				} `json:"artists"`
			} `json:"songs"`
		} `json:"result"`
	}
	if err := json.Unmarshal(body, &sr); err != nil || len(sr.Result.Songs) == 0 {
		return "", false, nil
	}

	wantTitle := normSongText(stripTitleDecorations(title))
	wantArtist := normSongText(stripArtistChannelNoise(artist))
	wantArtists := buildRawArtistSet(stripArtistChannelNoise(artist))
	var bestID int64
	bestScore := 0.0
	for _, s := range sr.Result.Songs {
		candTitle := normSongText(stripTitleDecorations(s.Name))
		tScore := lyricsTitleSimilarity(wantTitle, candTitle)
		if tScore < 0.70 {
			continue
		}
		durSec := float64(s.Duration) / 1000.0
		if duration > 1 && durSec > 1 && math.Abs(duration-durSec) > 15.0 {
			continue
		}
		aScore := 0.5
		if wantArtist != "" {
			var names []string
			for _, a := range s.Artists {
				names = append(names, a.Name)
			}
			joined := strings.Join(names, ", ")
			aScore = lyricsArtistSimilarity(wantArtists, buildRawArtistSet(joined), wantArtist, normSongText(joined))
			if aScore < 0.4 {
				hasBothDur := duration > 1 && durSec > 1
				diff := 0.0
				if hasBothDur {
					diff = math.Abs(duration - durSec)
				}
				if !allowCrossScriptOrUploaderArtistRescue(artist, joined, wantTitle, tScore, hasBothDur, diff) {
					continue
				}
				aScore = 0.45
			}
		}
		sc := tScore*0.65 + aScore*0.35
		if sc > bestScore {
			bestScore = sc
			bestID = s.ID
		}
	}
	if bestID == 0 {
		return "", false, nil
	}

	lReq, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("%s/api/song/lyric?id=%d&lv=1&kv=1&tv=-1", base, bestID), nil)
	if err != nil {
		return "", false, err
	}
	lReq.Header.Set("Referer", "https://music.163.com")
	lReq.Header.Set("User-Agent", "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36")
	lResp, err := m.client.Do(lReq)
	if err != nil {
		return "", false, err
	}
	lBody, _ := io.ReadAll(io.LimitReader(lResp.Body, 2<<20))
	lResp.Body.Close()
	if lResp.StatusCode < 200 || lResp.StatusCode >= 300 {
		return "", false, nil
	}
	var lr struct {
		Lrc struct {
			Lyric string `json:"lyric"`
		} `json:"lrc"`
	}
	if err := json.Unmarshal(lBody, &lr); err != nil {
		return "", false, nil
	}
	lyric := strings.TrimSpace(lr.Lrc.Lyric)
	if lyric == "" {
		return "", false, nil
	}
	return lyric, lrcRe.MatchString(lyric), nil
}

func (m *LyricsManager) fetchLyricsOvh(ctx context.Context, artist, title string) (string, error) {
	base := strings.TrimRight(m.lyricsOvhBase, "/")
	u := fmt.Sprintf("%s/v1/%s/%s", base, url.PathEscape(artist), url.PathEscape(title))
	reqCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, u, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "VibeMusic/0.8.1 (https://github.com/vibemusic)")
	resp, err := m.client.Do(req)
	if err != nil {
		return "", err
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", nil
	}
	var out struct {
		Lyrics string `json:"lyrics"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return "", nil
	}
	txt := strings.ReplaceAll(strings.TrimSpace(out.Lyrics), "\r\n", "\n")
	if strings.HasPrefix(txt, "Paroles de la chanson ") {
		if nl := strings.IndexByte(txt, '\n'); nl >= 0 {
			txt = strings.TrimSpace(txt[nl+1:])
		}
	}
	if txt == "" {
		return "", nil
	}
	return txt, nil
}

func (m *LyricsManager) fetchYouTubeMusicLyrics(ctx context.Context, videoID string) (string, bool, error) {
	videoID = strings.TrimSpace(videoID)
	if !ytIDRe.MatchString(videoID) {
		return "", false, fmt.Errorf("invalid video id")
	}
	base := strings.TrimRight(m.ytmBaseURL, "/")
	nextPayload := map[string]any{
		"context": map[string]any{
			"client": map[string]any{
				"clientName":    "WEB_REMIX",
				"clientVersion": "1.20241118.01.00",
				"hl":            "en",
			},
		},
		"videoId": videoID,
	}
	root, err := postYouTubeMusicInnerTube(ctx, m.client, base+"/youtubei/v1/next?prettyPrint=false", nextPayload)
	if err != nil {
		return "", false, err
	}
	browseID := findYouTubeMusicLyricsBrowseID(root)
	if browseID == "" {
		return "", false, nil
	}
	browsePayload := map[string]any{
		"context": map[string]any{
			"client": map[string]any{
				"clientName":    "WEB_REMIX",
				"clientVersion": "1.20241118.01.00",
				"hl":            "en",
			},
		},
		"browseId": browseID,
	}
	browseRoot, err := postYouTubeMusicInnerTube(ctx, m.client, base+"/youtubei/v1/browse?prettyPrint=false", browsePayload)
	if err != nil {
		return "", false, err
	}
	text, synced := parseYouTubeMusicLyricsBrowse(browseRoot)
	return text, synced, nil
}

func findYouTubeMusicLyricsBrowseID(node any) string {
	switch x := node.(type) {
	case map[string]any:
		if tab, ok := x["tabRenderer"].(map[string]any); ok {
			title, _ := tab["title"].(string)
			if ep, ok := tab["endpoint"].(map[string]any); ok {
				if be, ok := ep["browseEndpoint"].(map[string]any); ok {
					if bid, _ := be["browseId"].(string); bid != "" {
						if strings.EqualFold(strings.TrimSpace(title), "Lyrics") || strings.HasPrefix(bid, "MPLYt") {
							return bid
						}
					}
				}
			}
		}
		if bid, _ := x["browseId"].(string); strings.HasPrefix(bid, "MPLYt") {
			return bid
		}
		for _, v := range x {
			if found := findYouTubeMusicLyricsBrowseID(v); found != "" {
				return found
			}
		}
	case []any:
		for _, v := range x {
			if found := findYouTubeMusicLyricsBrowseID(v); found != "" {
				return found
			}
		}
	}
	return ""
}

func parseYouTubeMusicLyricsBrowse(root any) (string, bool) {
	// 1. Prefer timedLyricsData if present
	if synced := extractYtmTimedLyrics(root); synced != "" {
		return synced, true
	}
	// 2. Fallback to plain musicDescriptionShelfRenderer.description
	if plain := extractYtmPlainLyrics(root); plain != "" {
		return plain, false
	}
	return "", false
}

func extractYtmTimedLyrics(node any) string {
	switch x := node.(type) {
	case map[string]any:
		if arr, ok := x["timedLyricsData"].([]any); ok && len(arr) > 0 {
			var lines []string
			for _, item := range arr {
				obj, ok := item.(map[string]any)
				if !ok {
					continue
				}
				lyricLine, _ := obj["lyricLine"].(string)
				cue, _ := obj["cueRange"].(map[string]any)
				if cue == nil {
					continue
				}
				msVal := anyToFloat(cue["startTimeMilliseconds"])
				if msVal < 0 {
					continue
				}
				secTotal := msVal / 1000.0
				mins := int(secTotal) / 60
				secs := secTotal - float64(mins*60)
				lines = append(lines, fmt.Sprintf("[%02d:%05.2f] %s", mins, secs, strings.TrimSpace(lyricLine)))
			}
			if len(lines) > 0 {
				return strings.Join(lines, "\n")
			}
		}
		for _, v := range x {
			if s := extractYtmTimedLyrics(v); s != "" {
				return s
			}
		}
	case []any:
		for _, v := range x {
			if s := extractYtmTimedLyrics(v); s != "" {
				return s
			}
		}
	}
	return ""
}

func extractYtmPlainLyrics(node any) string {
	switch x := node.(type) {
	case map[string]any:
		if shelf, ok := x["musicDescriptionShelfRenderer"].(map[string]any); ok {
			if desc, ok := shelf["description"].(map[string]any); ok {
				if text := extractRunsText(desc); strings.TrimSpace(text) != "" {
					return strings.TrimSpace(text)
				}
			}
		}
		for _, v := range x {
			if s := extractYtmPlainLyrics(v); s != "" {
				return s
			}
		}
	case []any:
		for _, v := range x {
			if s := extractYtmPlainLyrics(v); s != "" {
				return s
			}
		}
	}
	return ""
}

func anyToFloat(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case int:
		return float64(x)
	case string:
		var f float64
		_, _ = fmt.Sscanf(x, "%f", &f)
		return f
	}
	return -1
}

// ---------- atomic .lrc write ----------

func writeLrcAtomic(audioPath, content string) error {
	if audioPath == "" {
		return fmt.Errorf("empty audio path")
	}
	base := strings.TrimSuffix(audioPath, filepath.Ext(audioPath))
	dst := base + ".lrc"
	tmp := base + ".lrc.tmp"
	content = strings.ReplaceAll(content, "\r\n", "\n")
	if !strings.HasSuffix(content, "\n") {
		content += "\n"
	}
	if err := os.WriteFile(tmp, []byte(content), 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}
