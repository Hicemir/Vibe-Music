package com.vibemusic.nativeapp.scanner

import com.vibemusic.nativeapp.data.CanonicalKey
import com.vibemusic.nativeapp.data.Track
import com.vibemusic.nativeapp.data.VibeStore
import com.vibemusic.nativeapp.ytdlp.YtMusicAuthManager
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.channels.Channel
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.SharedFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asSharedFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.isActive
import kotlinx.coroutines.joinAll
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import org.json.JSONArray
import org.json.JSONObject
import java.io.BufferedReader
import java.io.File
import java.io.InputStreamReader
import java.io.OutputStreamWriter
import java.net.HttpURLConnection
import java.net.URL
import java.net.URLEncoder
import java.util.Locale
import java.util.concurrent.atomic.AtomicInteger
import java.util.concurrent.atomic.AtomicLong
import kotlin.math.abs
import kotlin.math.min
import kotlin.math.roundToInt

data class LyricsFetchStatus(
    val running: Boolean = false,
    val done: Int = 0,
    val total: Int = 0,
    val found: Int = 0,
    val syncedFound: Int = 0,
    val plainFound: Int = 0,
    val notFound: Int = 0,
    val withLyrics: Int = 0,
    val missedCount: Int = 0,
    val libraryTotal: Int = 0,
    val message: String = "",
    val error: String = ""
)

data class TrackLyricsResult(
    val found: Boolean,
    val synced: Boolean,
    val source: String,
    val message: String
)

class LyricsFetcher(
    private val store: VibeStore,
    private val authManager: YtMusicAuthManager
) {
    private val scope = CoroutineScope(Dispatchers.IO + SupervisorJob())
    private var batchJob: Job? = null

    private val _status = MutableStateFlow(LyricsFetchStatus())
    val status: StateFlow<LyricsFetchStatus> = _status.asStateFlow()

    private val _lyricsUpdated = MutableSharedFlow<String>(extraBufferCapacity = 64)
    val lyricsUpdated: SharedFlow<String> = _lyricsUpdated.asSharedFlow()

    private data class LrclibRecord(
        val id: Int,
        val trackName: String,
        val artistName: String,
        val albumName: String,
        val duration: Double,
        val instrumental: Boolean,
        val plainLyrics: String,
        val syncedLyrics: String
    )

    private data class LyricsQuery(
        val title: String,
        val artist: String,
        val primaryArtist: String,
        val album: String
    )

    private val channelNoiseRe = Regex("""(?i)\b(?:vevo|official\s*(?:channel|music|artist)?|channel|records|music)\b""")
    private val uploaderNoiseRe = Regex("""(?i)\b(?:vevo|official|channel|records|music|tv|ost|soundtrack|anime|lyrics|amv|nightcore|topic|uploads|entertainment|studio)\b""")
    private val artistStopwords = setOf(
        "the", "and", "for", "you", "with", "feat", "ft", "music", "band", "official",
        "records", "sound", "audio", "project", "studio", "new", "big", "lil", "dj", "mc"
    )
    private val timeTagRe = Regex("""\[(\d+):(\d+(?:\.\d+)?)\]""")

    private fun allowCrossScriptOrUploaderArtistRescue(
        wantArtist: String,
        candArtist: String,
        normWantTitle: String,
        titleScore: Double,
        hasBothDur: Boolean,
        diff: Double
    ): Boolean {
        if (!hasBothDur || diff > 5.0 || titleScore < 0.92) return false
        val wordCount = normWantTitle.split(' ').count { it.isNotEmpty() }
        val runeCount = normWantTitle.length

        if (wantArtist.isNotBlank() && candArtist.isNotBlank() &&
            LyricsRomanizer.lineHasNonLatin(wantArtist) != LyricsRomanizer.lineHasNonLatin(candArtist)
        ) {
            return runeCount >= 4 || wordCount >= 2
        }

        if (wantArtist.isBlank() || uploaderNoiseRe.containsMatchIn(wantArtist) || stripArtistChannelNoise(wantArtist).isBlank()) {
            return runeCount >= 5 || wordCount >= 2
        }

        return false
    }

    fun refreshStatus(): LyricsFetchStatus {
        val tracks = store.getAllTracks(includeHidden = false)
        val missCache = store.loadLyricsMissCache()
        var withLyrics = 0
        var missed = 0
        for (t in tracks) {
            if (LyricsHelper.hasLyricsOnDisk(t.resolvedPath).first) {
                withLyrics++
            } else if (missCache.containsKey(t.id)) {
                missed++
            }
        }
        val cur = _status.value
        val next = cur.copy(
            withLyrics = withLyrics,
            missedCount = missed,
            libraryTotal = tracks.size
        )
        _status.value = next
        return next
    }

    fun notifyLyricsUpdated(trackId: String) {
        if (trackId.isNotBlank()) {
            _lyricsUpdated.tryEmit(trackId)
        }
        refreshStatus()
    }

    fun cancel() {
        batchJob?.cancel()
    }

    fun startBatch(retryMissed: Boolean): String {
        if (batchJob?.isActive == true) {
            return "Lyrics fetch is already running"
        }
        val allTracks = store.getAllTracks(includeHidden = false)
        val missCache = store.loadLyricsMissCache()
        val targets = allTracks.filter { t ->
            t.resolvedPath.isNotBlank() &&
                !LyricsHelper.hasLyricsOnDisk(t.resolvedPath).first &&
                (retryMissed || !missCache.containsKey(t.id))
        }
        if (targets.isEmpty()) {
            val refreshed = refreshStatus()
            _status.value = refreshed.copy(
                message = "All eligible tracks already have lyrics",
                error = ""
            )
            return ""
        }

        val initial = refreshStatus()
        _status.value = initial.copy(
            running = true,
            done = 0,
            total = targets.size,
            found = 0,
            syncedFound = 0,
            plainFound = 0,
            notFound = 0,
            message = "Fetching lyrics for ${targets.size} tracks...",
            error = ""
        )

        batchJob = scope.launch {
            runBatch(targets, missCache)
        }
        return ""
    }

    private suspend fun runBatch(
        targets: List<Track>,
        missCache: MutableMap<String, VibeStore.LyricsMissEntry>
    ) {
        val cacheLock = Any()
        val doneCount = AtomicInteger(0)
        val foundCount = AtomicInteger(0)
        val syncedCount = AtomicInteger(0)
        val plainCount = AtomicInteger(0)
        val notFoundCount = AtomicInteger(0)
        val lastEmit = AtomicLong(0L)

        val channel = Channel<Track>(Channel.UNLIMITED)
        for (t in targets) channel.trySend(t)
        channel.close()

        var wasCancelled = false
        try {
            val workerCount = min(3, targets.size)
            val workers = (0 until workerCount).map {
                scope.launch {
                    for (t in channel) {
                        if (!isActive) break
                        val res = fetchLyricsForTrack(t)
                        if (!isActive) break
                        var wrote = false
                        if (res.error == null && res.content.isNotBlank()) {
                            if (writeLrcAtomic(t.resolvedPath, res.content)) {
                                wrote = true
                                synchronized(cacheLock) {
                                    missCache.remove(t.id)
                                }
                                _lyricsUpdated.tryEmit(t.id)
                            }
                        } else if (res.error == null) {
                            val st = res.missStatus.ifBlank { "not_found" }
                            synchronized(cacheLock) {
                                missCache[t.id] = VibeStore.LyricsMissEntry(st, System.currentTimeMillis() / 1000L)
                            }
                        }

                        val d = doneCount.incrementAndGet()
                        val f = if (wrote) {
                            if (res.synced) syncedCount.incrementAndGet() else plainCount.incrementAndGet()
                            foundCount.incrementAndGet()
                        } else {
                            notFoundCount.incrementAndGet()
                            foundCount.get()
                        }

                        val now = System.currentTimeMillis()
                        val prev = lastEmit.get()
                        if (now - prev >= 200L && lastEmit.compareAndSet(prev, now)) {
                            _status.value = _status.value.copy(
                                done = d,
                                found = f,
                                syncedFound = syncedCount.get(),
                                plainFound = plainCount.get(),
                                notFound = notFoundCount.get(),
                                message = "Fetching lyrics ($d/${targets.size})... $f found"
                            )
                        }
                    }
                }
            }
            workers.joinAll()
        } catch (_: CancellationException) {
            wasCancelled = true
        } finally {
            synchronized(cacheLock) {
                store.saveLyricsMissCache(missCache)
            }
            val refreshed = refreshStatus()
            val d = doneCount.get()
            val f = foundCount.get()
            val s = syncedCount.get()
            val p = plainCount.get()
            val nf = notFoundCount.get()
            val msg = if (wasCancelled) {
                "Stopped ($d/${targets.size} checked, $f found)"
            } else {
                "Done: $f found ($s synced, $p plain), $nf not found"
            }
            _status.value = refreshed.copy(
                running = false,
                done = d,
                total = targets.size,
                found = f,
                syncedFound = s,
                plainFound = p,
                notFound = nf,
                message = msg
            )
        }
    }

    suspend fun fetchTrack(track: Track, overwrite: Boolean): TrackLyricsResult = withContext(Dispatchers.IO) {
        if (track.resolvedPath.isBlank()) {
            return@withContext TrackLyricsResult(false, false, "", "Track file missing")
        }
        if (!overwrite) {
            val (exists, synced) = LyricsHelper.hasLyricsOnDisk(track.resolvedPath)
            if (exists) {
                return@withContext TrackLyricsResult(true, synced, "local", "Lyrics already exist")
            }
        }

        val res = fetchLyricsForTrack(track)
        if (res.error != null) {
            return@withContext TrackLyricsResult(false, false, "", "Failed to fetch lyrics: ${res.error}")
        }
        if (res.content.isBlank()) {
            val missCache = store.loadLyricsMissCache()
            val st = res.missStatus.ifBlank { "not_found" }
            missCache[track.id] = VibeStore.LyricsMissEntry(st, System.currentTimeMillis() / 1000L)
            store.saveLyricsMissCache(missCache)
            refreshStatus()
            val msg = if (st == "instrumental") "Track appears to be instrumental" else "No lyrics found for this track"
            return@withContext TrackLyricsResult(false, false, "", msg)
        }

        if (!writeLrcAtomic(track.resolvedPath, res.content)) {
            return@withContext TrackLyricsResult(false, false, "", "Could not save .lrc file")
        }
        val missCache = store.loadLyricsMissCache()
        if (missCache.remove(track.id) != null) {
            store.saveLyricsMissCache(missCache)
        }
        _lyricsUpdated.tryEmit(track.id)
        refreshStatus()
        val kind = if (res.synced) "synced" else "plain"
        TrackLyricsResult(true, res.synced, res.source, "Saved $kind lyrics (${res.source})")
    }

    fun autoFetchForTracks(tracks: List<Track>) {
        if (tracks.isEmpty()) return
        scope.launch {
            if (!store.loadSettings().autoFetchLyrics) return@launch
            val missCache = store.loadLyricsMissCache()
            var dirty = false
            val seen = HashSet<String>()
            for (t in tracks) {
                if (!store.loadSettings().autoFetchLyrics) break
                if (t.resolvedPath.isBlank() || !seen.add(t.id)) continue
                if (LyricsHelper.hasLyricsOnDisk(t.resolvedPath).first) continue
                val res = fetchLyricsForTrack(t)
                if (res.error != null) continue
                if (res.content.isNotBlank()) {
                    if (writeLrcAtomic(t.resolvedPath, res.content)) {
                        if (missCache.remove(t.id) != null) dirty = true
                        _lyricsUpdated.tryEmit(t.id)
                    }
                } else {
                    val st = res.missStatus.ifBlank { "not_found" }
                    missCache[t.id] = VibeStore.LyricsMissEntry(st, System.currentTimeMillis() / 1000L)
                    dirty = true
                }
            }
            if (dirty) store.saveLyricsMissCache(missCache)
            refreshStatus()
        }
    }

    private data class FetchOutcome(
        val content: String = "",
        val synced: Boolean = false,
        val source: String = "",
        val missStatus: String = "",
        val error: String? = null
    )

    private fun cleanLyricsArtist(raw: String): String {
        val trimmed = raw.trim()
        if (trimmed.equals("Unknown Artist", ignoreCase = true)) return ""
        val cleaned = CanonicalKey.cleanArtistString(trimmed)
        return if (cleaned.equals("Unknown Artist", ignoreCase = true)) "" else cleaned
    }

    private fun stripArtistChannelNoise(raw: String): String {
        var s = CanonicalKey.TOPIC_RE.matcher(raw.trim()).replaceAll("")
        s = channelNoiseRe.replace(s, " ")
        return s.trim().split(Regex("\\s+")).filter { it.isNotEmpty() }.joinToString(" ")
    }

    private fun buildLyricsQueries(t: Track): List<LyricsQuery> {
        var rawTitle = t.title.trim()
        if (rawTitle.isEmpty() && t.resolvedPath.isNotBlank()) {
            rawTitle = File(t.resolvedPath).nameWithoutExtension
        }
        var baseTitle = CanonicalKey.stripTitleNoise(rawTitle).trim()
        if (baseTitle.isEmpty()) baseTitle = rawTitle

        var rawArtist = t.artist.trim()
        if (rawArtist.equals("Unknown Artist", ignoreCase = true)) rawArtist = ""
        if (rawArtist.isEmpty() && baseTitle.contains(" - ")) {
            val idx = baseTitle.indexOf(" - ")
            if (idx > 0) {
                rawArtist = baseTitle.substring(0, idx).trim()
                baseTitle = CanonicalKey.stripTitleNoise(baseTitle.substring(idx + 3)).trim()
            }
        }

        var album = t.album.trim()
        if (album.equals("Unknown Album", ignoreCase = true) || album.equals(baseTitle, ignoreCase = true)) {
            album = ""
        }

        val out = ArrayList<LyricsQuery>()
        val seen = HashSet<String>()
        fun add(ttRaw: String, artRaw: String, alb: String) {
            val tt = CanonicalKey.stripTitleNoise(ttRaw).trim()
            if (tt.isEmpty()) return
            val art = cleanLyricsArtist(artRaw)
            val prim = if (art.isNotEmpty()) CanonicalKey.splitArtists(art).firstOrNull() ?: art else ""
            val key = "${tt.lowercase(Locale.ROOT)}\u0000${art.lowercase(Locale.ROOT)}"
            if (seen.add(key)) {
                out.add(LyricsQuery(tt, art, prim, alb))
            }
        }

        var primaryTitle = baseTitle
        if (rawArtist.isNotEmpty()) {
            val idx = baseTitle.indexOf(" - ")
            if (idx > 0 && baseTitle.substring(0, idx).trim().equals(cleanLyricsArtist(rawArtist), ignoreCase = true)) {
                primaryTitle = baseTitle.substring(idx + 3).trim()
            }
        }
        add(primaryTitle, rawArtist, album)

        for (m in CanonicalKey.QUOTED_JA_RE.findAll(rawTitle)) {
            add(m.groupValues[1], rawArtist, "")
        }
        for (m in CanonicalKey.QUOTED_ASCII_RE.findAll(rawTitle)) {
            add(m.groupValues[1], rawArtist, "")
        }

        for (sep in listOf(" - ", " — ", " – ", " ― ")) {
            val idx = baseTitle.indexOf(sep)
            if (idx > 0) {
                val left = baseTitle.substring(0, idx).trim()
                val right = baseTitle.substring(idx + sep.length).trim()
                if (left.isNotEmpty() && right.isNotEmpty()) {
                    add(right, left, "")
                    if (rawArtist.isNotEmpty() && !left.equals(cleanLyricsArtist(rawArtist), ignoreCase = true)) {
                        add(left, rawArtist, "")
                    }
                }
                break
            }
        }

        for (sep in listOf(" / ", " | ", "｜")) {
            if (primaryTitle.contains(sep)) {
                for (part in primaryTitle.split(sep)) {
                    val p = part.trim()
                    if (p.length >= 2) add(p, rawArtist, "")
                }
            }
        }

        add(baseTitle, rawArtist, album)
        return out
    }

    private fun fetchLyricsForTrack(t: Track): FetchOutcome {
        val queries = buildLyricsQueries(t)
        if (queries.isEmpty()) return FetchOutcome()
        val primary = queries[0]

        var lrcErr: String? = null
        var instr = false

        for (qi in 0 until min(3, queries.size)) {
            val q = queries[qi]
            var rec: LrclibRecord? = null
            var recInstr = false
            var qErr: String? = null

            if (q.artist.isNotEmpty()) {
                val (r1, i1, e1) = queryLrclibGet(q.title, q.artist, q.album, t.duration)
                rec = r1; recInstr = i1; qErr = e1
                if (rec == null && !recInstr && qErr == null && q.album.isNotEmpty()) {
                    val (r2, i2, e2) = queryLrclibGet(q.title, q.artist, "", t.duration)
                    rec = r2; recInstr = i2; qErr = e2
                }
                if (rec == null && !recInstr && qErr == null && q.primaryArtist.isNotEmpty() && !q.primaryArtist.equals(q.artist, ignoreCase = true)) {
                    val (r3, i3, e3) = queryLrclibGet(q.title, q.primaryArtist, "", t.duration)
                    rec = r3; recInstr = i3; qErr = e3
                }
            }
            if (rec == null && !recInstr) {
                var sRec: LrclibRecord? = null
                var sErr: String? = null
                if (q.primaryArtist.isNotEmpty()) {
                    val (r, e) = queryLrclibSearch(q.title, q.primaryArtist, t.duration, useGenericQ = false, titleOnly = false)
                    sRec = r; sErr = e
                }
                if (sRec == null && sErr == null) {
                    val (r, e) = queryLrclibSearch(q.title, q.artist, t.duration, useGenericQ = true, titleOnly = false)
                    sRec = r; sErr = e
                }
                if (sRec == null && sErr == null && q.title.length >= 3) {
                    val (r, e) = queryLrclibSearch(q.title, q.artist, t.duration, useGenericQ = false, titleOnly = true)
                    sRec = r; sErr = e
                }
                if (sRec != null) {
                    rec = sRec
                    qErr = null
                } else if (qErr == null) {
                    qErr = sErr
                }
            }

            if (rec != null) {
                val diff = if (t.duration > 1.0 && rec.duration > 1.0) abs(t.duration - rec.duration) else 0.0
                val s = rec.syncedLyrics.trim()
                val p = rec.plainLyrics.trim()
                if (diff > 15.0 && p.isNotEmpty()) {
                    val directVid = resolveYtId(t)
                    if (directVid.isNotEmpty()) {
                        val yt = fetchYouTubeMusicLyrics(directVid)
                        if (yt != null && yt.second && yt.first.isNotBlank()) {
                            return FetchOutcome(yt.first, true, "YouTube Music")
                        }
                    }
                    return FetchOutcome(p, false, "LRCLIB")
                } else if (s.isNotEmpty()) {
                    return FetchOutcome(s, true, "LRCLIB")
                } else if (p.isNotEmpty()) {
                    val directVid = resolveYtId(t)
                    if (directVid.isNotEmpty()) {
                        val yt = fetchYouTubeMusicLyrics(directVid)
                        if (yt != null && yt.second && yt.first.isNotBlank()) {
                            return FetchOutcome(yt.first, true, "YouTube Music")
                        }
                    }
                    return FetchOutcome(p, false, "LRCLIB")
                }
            }
            if (recInstr) instr = true
            if (lrcErr == null && qErr != null) lrcErr = qErr
        }

        val missStatus = if (instr) "instrumental" else ""

        // 2a. YouTube Music direct ytId
        val directVid = resolveYtId(t)
        if (directVid.isNotEmpty()) {
            val yt = fetchYouTubeMusicLyrics(directVid)
            if (yt != null && yt.first.isNotBlank()) {
                return FetchOutcome(yt.first, yt.second, "YouTube Music")
            }
        }

        // 2b. YouTube Music official Songs search
        val searchVid = searchYouTubeMusicSongId(primary.title, primary.primaryArtist)
        if (searchVid.isNotEmpty() && searchVid != directVid) {
            val yt = fetchYouTubeMusicLyrics(searchVid)
            if (yt != null && yt.first.isNotBlank()) {
                return FetchOutcome(yt.first, yt.second, "YouTube Music")
            }
        }

        // 3. NetEase Cloud Music fallback
        val ne = fetchNeteaseLyrics(primary.title, primary.primaryArtist, t.duration)
        if (ne != null && ne.first.isNotBlank()) {
            return FetchOutcome(ne.first, ne.second, "NetEase")
        }

        // 4. lyrics.ovh fallback
        if (primary.primaryArtist.isNotEmpty() && primary.title.isNotEmpty()) {
            val ovh = fetchLyricsOvh(primary.primaryArtist, primary.title)
            if (!ovh.isNullOrBlank()) {
                return FetchOutcome(ovh, false, "lyrics.ovh")
            }
        }

        return FetchOutcome(missStatus = missStatus, error = if (missStatus.isEmpty()) lrcErr else null)
    }

    private fun resolveYtId(t: Track): String {
        val raw = t.ytId.orEmpty().trim()
        if (CanonicalKey.isValidYtId(raw)) return raw
        if (t.id.startsWith("yt:")) {
            val sub = t.id.removePrefix("yt:")
            if (CanonicalKey.isValidYtId(sub)) return sub
        }
        return CanonicalKey.ytIdFromName(t.relPath) ?: CanonicalKey.ytIdFromName(t.resolvedPath) ?: ""
    }

    private fun httpGet(urlStr: String, timeoutMs: Int = 12_000, headers: Map<String, String> = emptyMap()): Pair<Int, String?> {
        var conn: HttpURLConnection? = null
        return try {
            conn = (URL(urlStr).openConnection() as HttpURLConnection).apply {
                requestMethod = "GET"
                connectTimeout = timeoutMs
                readTimeout = timeoutMs
                setRequestProperty("User-Agent", "VibeMusic/0.8.1 (https://github.com/vibemusic)")
                setRequestProperty("Accept", "application/json")
                for ((k, v) in headers) setRequestProperty(k, v)
            }
            val code = conn.responseCode
            val stream = if (code in 200..299) conn.inputStream else conn.errorStream
            val body = stream?.let { BufferedReader(InputStreamReader(it, Charsets.UTF_8)).use { br -> br.readText() } }
            code to body
        } catch (_: Exception) {
            0 to null
        } finally {
            conn?.disconnect()
        }
    }

    private fun queryLrclibGet(title: String, artist: String, album: String, duration: Double): Triple<LrclibRecord?, Boolean, String?> {
        val params = ArrayList<String>()
        params.add("track_name=${URLEncoder.encode(title, "UTF-8")}")
        params.add("artist_name=${URLEncoder.encode(artist, "UTF-8")}")
        if (album.isNotEmpty()) params.add("album_name=${URLEncoder.encode(album, "UTF-8")}")
        if (duration > 1.0) params.add("duration=${duration.roundToInt()}")
        val (code, body) = httpGet("https://lrclib.net/api/get?${params.joinToString("&")}")
        if (code == 0 || body == null) return Triple(null, false, "Network error")
        if (code == 404) return Triple(null, false, null)
        if (code !in 200..299) return Triple(null, false, "LRCLIB HTTP $code")
        return try {
            val obj = JSONObject(body)
            val rec = parseLrclibJson(obj)
            if (rec.syncedLyrics.isBlank() && rec.plainLyrics.isBlank()) {
                return Triple(null, rec.instrumental, null)
            }
            if (duration > 1.0 && rec.duration > 1.0 && abs(duration - rec.duration) > 25.0) {
                return Triple(null, false, null)
            }
            if (rec.trackName.isNotBlank()) {
                val normWantTitle = CanonicalKey.normSongText(CanonicalKey.stripTitleNoise(title))
                    .ifEmpty { CanonicalKey.normSongText(title) }
                val normCandTitle = CanonicalKey.normSongText(CanonicalKey.stripTitleNoise(rec.trackName))
                    .ifEmpty { CanonicalKey.normSongText(rec.trackName) }
                val titleScore = lyricsTitleSimilarity(normWantTitle, normCandTitle)
                if (titleScore < 0.60) {
                    return Triple(null, false, null)
                }
                if (artist.isNotBlank() && rec.artistName.isNotBlank()) {
                    val cleanedWantArt = stripArtistChannelNoise(artist).ifEmpty { artist }
                    val cleanedCandArt = stripArtistChannelNoise(rec.artistName).ifEmpty { rec.artistName }
                    val artistScore = lyricsArtistSimilarity(
                        CanonicalKey.buildRawArtistSet(cleanedWantArt),
                        CanonicalKey.buildRawArtistSet(cleanedCandArt),
                        CanonicalKey.normSongText(cleanedWantArt),
                        CanonicalKey.normSongText(cleanedCandArt)
                    )
                    if (artistScore < 0.4) {
                        val hasBothDur = duration > 1.0 && rec.duration > 1.0
                        val diff = if (hasBothDur) abs(duration - rec.duration) else 0.0
                        if (!allowCrossScriptOrUploaderArtistRescue(artist, rec.artistName, normWantTitle, titleScore, hasBothDur, diff)) {
                            return Triple(null, false, null)
                        }
                    }
                }
            }
            Triple(rec, false, null)
        } catch (e: Exception) {
            Triple(null, false, e.message)
        }
    }

    private fun queryLrclibSearch(
        title: String,
        artist: String,
        duration: Double,
        useGenericQ: Boolean,
        titleOnly: Boolean
    ): Pair<LrclibRecord?, String?> {
        val params = ArrayList<String>()
        if (useGenericQ) {
            val combined = "$artist $title".trim()
            if (combined.isEmpty()) return null to null
            params.add("q=${URLEncoder.encode(combined, "UTF-8")}")
        } else {
            params.add("track_name=${URLEncoder.encode(title, "UTF-8")}")
            if (!titleOnly && artist.isNotEmpty()) {
                params.add("artist_name=${URLEncoder.encode(artist, "UTF-8")}")
            }
        }
        val (code, body) = httpGet("https://lrclib.net/api/search?${params.joinToString("&")}")
        if (code == 0 || body == null) return null to "Network error"
        if (code == 404) return null to null
        if (code !in 200..299) return null to "LRCLIB search HTTP $code"
        return try {
            val arr = JSONArray(body)
            val list = ArrayList<LrclibRecord>(arr.length())
            for (i in 0 until arr.length()) {
                arr.optJSONObject(i)?.let { list.add(parseLrclibJson(it)) }
            }
            pickBestLrclibCandidate(list, title, artist, duration) to null
        } catch (e: Exception) {
            null to e.message
        }
    }

    private fun parseLrclibJson(o: JSONObject): LrclibRecord {
        return LrclibRecord(
            id = o.optInt("id", 0),
            trackName = o.optString("trackName", ""),
            artistName = o.optString("artistName", ""),
            albumName = o.optString("albumName", ""),
            duration = o.optDouble("duration", 0.0),
            instrumental = o.optBoolean("instrumental", false),
            plainLyrics = o.optString("plainLyrics", "").let { if (it == "null") "" else it },
            syncedLyrics = o.optString("syncedLyrics", "").let { if (it == "null") "" else it }
        )
    }

    private fun pickBestLrclibCandidate(
        list: List<LrclibRecord>,
        wantTitle: String,
        wantArtist: String,
        wantDuration: Double
    ): LrclibRecord? {
        val normWantTitle = CanonicalKey.normSongText(CanonicalKey.stripTitleNoise(wantTitle))
            .ifEmpty { CanonicalKey.normSongText(wantTitle) }
        val cleanedWantArt = stripArtistChannelNoise(wantArtist).ifEmpty { wantArtist }
        val wantArtists = CanonicalKey.buildRawArtistSet(cleanedWantArt)
        val normWantArtist = CanonicalKey.normSongText(cleanedWantArt)

        var best: LrclibRecord? = null
        var bestScore = -1.0

        for (c in list) {
            val hasSynced = c.syncedLyrics.isNotBlank()
            val hasPlain = c.plainLyrics.isNotBlank()
            if (!hasSynced && !hasPlain) continue

            val hasBothDur = wantDuration > 1.0 && c.duration > 1.0
            val diff = if (hasBothDur) abs(wantDuration - c.duration) else 0.0
            if (hasBothDur && diff > 45.0) continue

            val candTitle = CanonicalKey.normSongText(CanonicalKey.stripTitleNoise(c.trackName))
                .ifEmpty { CanonicalKey.normSongText(c.trackName) }
            val titleScore = lyricsTitleSimilarity(normWantTitle, candTitle)
            if (titleScore < 0.65) continue

            var artistScore = 0.5
            if (normWantArtist.isNotEmpty() && wantArtists.isNotEmpty()) {
                val cleanedCandArt = stripArtistChannelNoise(c.artistName).ifEmpty { c.artistName }
                val candArtists = CanonicalKey.buildRawArtistSet(cleanedCandArt)
                artistScore = lyricsArtistSimilarity(wantArtists, candArtists, normWantArtist, CanonicalKey.normSongText(cleanedCandArt))
                if (artistScore < 0.4) {
                    if (!allowCrossScriptOrUploaderArtistRescue(wantArtist, c.artistName, normWantTitle, titleScore, hasBothDur, diff)) {
                        continue
                    }
                    artistScore = 0.45
                }
            }

            if (hasBothDur && diff > 15.0 && !(titleScore >= 0.85 && artistScore >= 0.70)) {
                continue
            }

            var score = titleScore * 0.58 + artistScore * 0.26
            if (hasBothDur) {
                if (diff <= 6.0) score += (1.0 - diff / 6.0) * 0.16
                else if (diff <= 15.0) score += (1.0 - (diff - 6.0) / 9.0) * 0.08
            }
            if (hasSynced) {
                score += if (!hasBothDur || diff <= 6.0) 0.10 else if (diff <= 15.0) 0.05 else 0.0
            }
            if (score > bestScore) {
                bestScore = score
                best = c
            }
        }
        return best
    }

    private fun bigramDice(a: String, b: String): Double {
        val sa = a.replace(" ", "")
        val sb = b.replace(" ", "")
        if (sa.length < 2 || sb.length < 2) return 0.0
        val bgA = HashMap<String, Int>()
        for (i in 0 until sa.length - 1) {
            val g = sa.substring(i, i + 2)
            bgA[g] = (bgA[g] ?: 0) + 1
        }
        var shared = 0
        for (i in 0 until sb.length - 1) {
            val g = sb.substring(i, i + 2)
            val cnt = bgA[g] ?: 0
            if (cnt > 0) {
                bgA[g] = cnt - 1
                shared++
            }
        }
        return (2.0 * shared) / ((sa.length - 1) + (sb.length - 1)).toDouble()
    }

    private fun lyricsTitleSimilarity(a: String, b: String): Double {
        if (a.isEmpty() || b.isEmpty()) return 0.0
        if (a == b) return 1.0
        if (a.contains(b) || b.contains(a)) {
            val minLen = min(a.length, b.length)
            val maxLen = maxOf(a.length, b.length)
            if (maxLen > 0 && minLen.toDouble() / maxLen.toDouble() >= 0.55) return 0.85
        }
        val af = a.split(' ').filter { it.isNotEmpty() }
        val bf = b.split(' ').filter { it.isNotEmpty() }
        if (af.size == 1 && bf.size == 1) return bigramDice(a, b)
        if (af.isEmpty() || bf.isEmpty()) return 0.0
        val bSet = bf.toHashSet()
        var shared = 0
        for (w in af) if (bSet.contains(w)) shared++
        val union = af.size + bf.size - shared
        val jaccard = if (union == 0) 0.0 else shared.toDouble() / union.toDouble()
        val dice = bigramDice(a, b)
        return if (dice > jaccard) dice * 0.92 else jaccard
    }

    private fun lyricsArtistSimilarity(wantSet: Set<String>, candSet: Set<String>, normWant: String, normCand: String): Double {
        if (normWant.isEmpty() || normCand.isEmpty()) return 0.0
        if (normWant == normCand) return 1.0
        for (k in wantSet) if (candSet.contains(k)) return 0.95
        if (normCand.contains(normWant) || normWant.contains(normCand)) return 0.80
        val wf = normWant.split(' ').filter { it.isNotEmpty() }
        val cf = normCand.split(' ').filter { it.isNotEmpty() }.toHashSet()
        for (w in wf) if (w.length >= 3 && !artistStopwords.contains(w) && cf.contains(w)) return 0.70
        return 0.0
    }

    // ---------- YouTube Music InnerTube ----------

    private fun postYtmInnerTube(endpoint: String, payload: JSONObject): JSONObject? {
        var conn: HttpURLConnection? = null
        return try {
            conn = (URL(endpoint).openConnection() as HttpURLConnection).apply {
                requestMethod = "POST"
                connectTimeout = 10_000
                readTimeout = 12_000
                doOutput = true
                setRequestProperty("Content-Type", "application/json")
                setRequestProperty("Accept", "application/json")
                setRequestProperty("Origin", "https://music.youtube.com")
                setRequestProperty("Referer", "https://music.youtube.com/")
                setRequestProperty("X-Origin", "https://music.youtube.com")
                setRequestProperty("X-Youtube-Client-Name", "67")
                setRequestProperty("X-Youtube-Client-Version", "1.20241118.01.00")
                setRequestProperty("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36")
                val cookie = authManager.getCookieHeader()
                if (cookie.isNotBlank()) {
                    setRequestProperty("Cookie", cookie)
                    authManager.buildSapisidHashHeader("https://music.youtube.com")?.let { auth ->
                        setRequestProperty("Authorization", auth)
                        setRequestProperty("X-Goog-AuthUser", "0")
                    }
                }
            }
            OutputStreamWriter(conn.outputStream, Charsets.UTF_8).use { it.write(payload.toString()) }
            if (conn.responseCode !in 200..299) return null
            val text = BufferedReader(InputStreamReader(conn.inputStream, Charsets.UTF_8)).use { it.readText() }
            JSONObject(text)
        } catch (_: Exception) {
            null
        } finally {
            conn?.disconnect()
        }
    }

    private fun ytmContext(): JSONObject = JSONObject().put(
        "client",
        JSONObject()
            .put("clientName", "WEB_REMIX")
            .put("clientVersion", "1.20241118.01.00")
            .put("hl", "en")
    )

    private fun fetchYouTubeMusicLyrics(videoId: String): Pair<String, Boolean>? {
        if (!CanonicalKey.isValidYtId(videoId)) return null
        val nextPayload = JSONObject().put("context", ytmContext()).put("videoId", videoId)
        val nextRoot = postYtmInnerTube("https://music.youtube.com/youtubei/v1/next?prettyPrint=false", nextPayload) ?: return null
        val browseId = findLyricsBrowseId(nextRoot) ?: return null

        val browsePayload = JSONObject().put("context", ytmContext()).put("browseId", browseId)
        val browseRoot = postYtmInnerTube("https://music.youtube.com/youtubei/v1/browse?prettyPrint=false", browsePayload) ?: return null

        val timed = extractYtmTimedLyrics(browseRoot)
        if (!timed.isNullOrBlank()) return timed to true
        val plain = extractYtmPlainLyrics(browseRoot)
        if (!plain.isNullOrBlank()) return plain to false
        return null
    }

    private fun searchYouTubeMusicSongId(title: String, artist: String): String {
        val query = "$artist $title".trim()
        if (query.isEmpty()) return ""
        val payload = JSONObject()
            .put("context", ytmContext())
            .put("query", query)
            .put("params", "EgWKAQIIAWoKEAkQBRAKEAMQBA%3D%3D")
        val root = postYtmInnerTube("https://music.youtube.com/youtubei/v1/search?prettyPrint=false", payload) ?: return ""

        val hits = ArrayList<Triple<String, String, String>>()
        fun walk(node: Any?) {
            when (node) {
                is JSONObject -> {
                    val item = node.optJSONObject("musicResponsiveListItemRenderer")
                    if (item != null) {
                        var vid = item.optJSONObject("playlistItemData")?.optString("videoId", "").orEmpty()
                        if (vid.isEmpty()) vid = findWatchVideoId(item).orEmpty()
                        if (CanonicalKey.isValidYtId(vid)) {
                            val cols = item.optJSONArray("flexColumns")
                            val colTexts = ArrayList<String>()
                            if (cols != null) {
                                for (i in 0 until cols.length()) {
                                    val txt = cols.optJSONObject(i)
                                        ?.optJSONObject("musicResponsiveListItemFlexColumnRenderer")
                                        ?.optJSONObject("text")
                                    val s = extractRunsText(txt).trim()
                                    if (s.isNotEmpty()) colTexts.add(s)
                                }
                            }
                            hits.add(Triple(vid, colTexts.getOrElse(0) { "" }, colTexts.getOrElse(1) { "" }))
                        }
                    }
                    val keys = node.keys()
                    while (keys.hasNext()) walk(node.opt(keys.next()))
                }
                is JSONArray -> {
                    for (i in 0 until node.length()) walk(node.opt(i))
                }
            }
        }
        walk(root)

        val wantNorm = CanonicalKey.normSongText(CanonicalKey.stripTitleNoise(title))
        val cleanedWantArt = stripArtistChannelNoise(artist).ifEmpty { artist }
        val wantArt = CanonicalKey.normSongText(cleanedWantArt)
        val wantArtSet = CanonicalKey.buildRawArtistSet(cleanedWantArt)
        var bestId = ""
        var bestScore = 0.0
        for (i in 0 until min(5, hits.size)) {
            val (vid, candTitle, sub) = hits[i]
            val candNorm = CanonicalKey.normSongText(CanonicalKey.stripTitleNoise(candTitle))
            var sc = lyricsTitleSimilarity(wantNorm, candNorm)
            if (sc < 0.70) continue
            if (wantArt.isNotEmpty()) {
                val candArtist = sub.replace(" · ", " • ").substringBefore(" • ").trim().ifEmpty { sub }
                val cleanedCandArt = stripArtistChannelNoise(candArtist).ifEmpty { candArtist }
                val candArtNorm = CanonicalKey.normSongText(cleanedCandArt)
                var artistScore = lyricsArtistSimilarity(
                    wantArtSet,
                    CanonicalKey.buildRawArtistSet(cleanedCandArt),
                    wantArt,
                    candArtNorm
                )
                if (artistScore < 0.4) {
                    val subNorm = CanonicalKey.normSongText(sub)
                    if (subNorm.contains(wantArt)) {
                        artistScore = 0.80
                    } else if (allowCrossScriptOrUploaderArtistRescue(artist, candArtist, wantNorm, sc, false, 0.0)) {
                        artistScore = 0.45
                    } else {
                        continue
                    }
                }
                sc = sc * 0.75 + artistScore * 0.25
            }
            if (sc > bestScore) {
                bestScore = sc
                bestId = vid
            }
        }
        return bestId
    }

    private fun findLyricsBrowseId(node: Any?): String? {
        when (node) {
            is JSONObject -> {
                val tab = node.optJSONObject("tabRenderer")
                if (tab != null) {
                    val title = tab.optString("title", "")
                    val bid = tab.optJSONObject("endpoint")?.optJSONObject("browseEndpoint")?.optString("browseId", "").orEmpty()
                    if (bid.isNotEmpty() && (title.equals("Lyrics", ignoreCase = true) || bid.startsWith("MPLYt"))) {
                        return bid
                    }
                }
                val directBid = node.optString("browseId", "")
                if (directBid.startsWith("MPLYt")) return directBid
                val keys = node.keys()
                while (keys.hasNext()) {
                    findLyricsBrowseId(node.opt(keys.next()))?.let { return it }
                }
            }
            is JSONArray -> {
                for (i in 0 until node.length()) {
                    findLyricsBrowseId(node.opt(i))?.let { return it }
                }
            }
        }
        return null
    }

    private fun findWatchVideoId(node: Any?): String? {
        when (node) {
            is JSONObject -> {
                val vid = node.optJSONObject("watchEndpoint")?.optString("videoId", "").orEmpty()
                if (CanonicalKey.isValidYtId(vid)) return vid
                val keys = node.keys()
                while (keys.hasNext()) findWatchVideoId(node.opt(keys.next()))?.let { return it }
            }
            is JSONArray -> {
                for (i in 0 until node.length()) findWatchVideoId(node.opt(i))?.let { return it }
            }
        }
        return null
    }

    private fun extractYtmTimedLyrics(node: Any?): String? {
        when (node) {
            is JSONObject -> {
                val arr = node.optJSONArray("timedLyricsData")
                if (arr != null && arr.length() > 0) {
                    val lines = ArrayList<String>(arr.length())
                    for (i in 0 until arr.length()) {
                        val obj = arr.optJSONObject(i) ?: continue
                        val text = obj.optString("lyricLine", "").trim()
                        val ms = obj.optJSONObject("cueRange")?.optDouble("startTimeMilliseconds", -1.0) ?: -1.0
                        if (ms >= 0.0) {
                            val secTotal = ms / 1000.0
                            val mins = (secTotal / 60.0).toInt()
                            val secs = secTotal - mins * 60.0
                            lines.add(String.format(Locale.US, "[%02d:%05.2f] %s", mins, secs, text))
                        }
                    }
                    if (lines.isNotEmpty()) return lines.joinToString("\n")
                }
                val keys = node.keys()
                while (keys.hasNext()) extractYtmTimedLyrics(node.opt(keys.next()))?.let { return it }
            }
            is JSONArray -> {
                for (i in 0 until node.length()) extractYtmTimedLyrics(node.opt(i))?.let { return it }
            }
        }
        return null
    }

    private fun extractYtmPlainLyrics(node: Any?): String? {
        when (node) {
            is JSONObject -> {
                val shelf = node.optJSONObject("musicDescriptionShelfRenderer")
                if (shelf != null) {
                    val desc = shelf.optJSONObject("description")
                    val text = extractRunsText(desc).trim()
                    if (text.isNotEmpty()) return text
                }
                val keys = node.keys()
                while (keys.hasNext()) extractYtmPlainLyrics(node.opt(keys.next()))?.let { return it }
            }
            is JSONArray -> {
                for (i in 0 until node.length()) extractYtmPlainLyrics(node.opt(i))?.let { return it }
            }
        }
        return null
    }

    private fun extractRunsText(obj: JSONObject?): String {
        if (obj == null) return ""
        val runs = obj.optJSONArray("runs")
        if (runs != null && runs.length() > 0) {
            val sb = StringBuilder()
            for (i in 0 until runs.length()) {
                sb.append(runs.optJSONObject(i)?.optString("text", "").orEmpty())
            }
            return sb.toString()
        }
        return obj.optString("simpleText", "")
    }

    // ---------- NetEase & lyrics.ovh fallbacks ----------

    private fun fetchNeteaseLyrics(title: String, artist: String, duration: Double): Pair<String, Boolean>? {
        val qStr = "$artist $title".trim()
        if (qStr.isEmpty()) return null
        var conn: HttpURLConnection? = null
        val searchBody = try {
            conn = (URL("https://music.163.com/api/search/get/web").openConnection() as HttpURLConnection).apply {
                requestMethod = "POST"
                connectTimeout = 8_000
                readTimeout = 10_000
                doOutput = true
                setRequestProperty("Content-Type", "application/x-www-form-urlencoded")
                setRequestProperty("Referer", "https://music.163.com")
                setRequestProperty("User-Agent", "Mozilla/5.0 (Linux; Android 14) AppleWebKit/537.36 Chrome/131.0.0.0 Mobile Safari/537.36")
            }
            val form = "s=${URLEncoder.encode(qStr, "UTF-8")}&type=1&limit=5"
            OutputStreamWriter(conn.outputStream, Charsets.UTF_8).use { it.write(form) }
            if (conn.responseCode !in 200..299) null
            else BufferedReader(InputStreamReader(conn.inputStream, Charsets.UTF_8)).use { it.readText() }
        } catch (_: Exception) {
            null
        } finally {
            conn?.disconnect()
        } ?: return null

        val songs = try {
            JSONObject(searchBody).optJSONObject("result")?.optJSONArray("songs")
        } catch (_: Exception) {
            null
        } ?: return null

        val wantTitle = CanonicalKey.normSongText(CanonicalKey.stripTitleNoise(title))
        val wantArtist = CanonicalKey.normSongText(stripArtistChannelNoise(artist))
        val wantArtists = CanonicalKey.buildRawArtistSet(stripArtistChannelNoise(artist))
        var bestId = 0L
        var bestScore = 0.0

        for (i in 0 until songs.length()) {
            val s = songs.optJSONObject(i) ?: continue
            val candTitle = CanonicalKey.normSongText(CanonicalKey.stripTitleNoise(s.optString("name", "")))
            val tScore = lyricsTitleSimilarity(wantTitle, candTitle)
            if (tScore < 0.70) continue
            val durSec = s.optLong("duration", 0L) / 1000.0
            if (duration > 1.0 && durSec > 1.0 && abs(duration - durSec) > 15.0) continue

            var aScore = 0.5
            if (wantArtist.isNotEmpty()) {
                val arr = s.optJSONArray("artists")
                val names = ArrayList<String>()
                if (arr != null) {
                    for (j in 0 until arr.length()) {
                        val n = arr.optJSONObject(j)?.optString("name", "").orEmpty()
                        if (n.isNotEmpty()) names.add(n)
                    }
                }
                val joined = names.joinToString(", ")
                aScore = lyricsArtistSimilarity(wantArtists, CanonicalKey.buildRawArtistSet(joined), wantArtist, CanonicalKey.normSongText(joined))
                if (aScore < 0.4) {
                    val hasBothDur = duration > 1.0 && durSec > 1.0
                    val diff = if (hasBothDur) abs(duration - durSec) else 0.0
                    if (!allowCrossScriptOrUploaderArtistRescue(artist, joined, wantTitle, tScore, hasBothDur, diff)) continue
                    aScore = 0.45
                }
            }
            val sc = tScore * 0.65 + aScore * 0.35
            if (sc > bestScore) {
                bestScore = sc
                bestId = s.optLong("id", 0L)
            }
        }
        if (bestId == 0L) return null

        val (lCode, lBody) = httpGet(
            "https://music.163.com/api/song/lyric?id=$bestId&lv=1&kv=1&tv=-1",
            timeoutMs = 8_000,
            headers = mapOf("Referer" to "https://music.163.com")
        )
        if (lCode !in 200..299 || lBody == null) return null
        return try {
            val lyric = JSONObject(lBody).optJSONObject("lrc")?.optString("lyric", "").orEmpty().trim()
            if (lyric.isEmpty()) null else lyric to timeTagRe.containsMatchIn(lyric)
        } catch (_: Exception) {
            null
        }
    }

    private fun fetchLyricsOvh(artist: String, title: String): String? {
        val encArtist = URLEncoder.encode(artist, "UTF-8").replace("+", "%20")
        val encTitle = URLEncoder.encode(title, "UTF-8").replace("+", "%20")
        val (code, body) = httpGet("https://api.lyrics.ovh/v1/$encArtist/$encTitle", timeoutMs = 6_000)
        if (code !in 200..299 || body == null) return null
        return try {
            var txt = JSONObject(body).optString("lyrics", "").replace("\r\n", "\n").trim()
            if (txt.startsWith("Paroles de la chanson ")) {
                val nl = txt.indexOf('\n')
                if (nl >= 0) txt = txt.substring(nl + 1).trim()
            }
            txt.ifEmpty { null }
        } catch (_: Exception) {
            null
        }
    }

    private fun writeLrcAtomic(audioPath: String, content: String): Boolean {
        return LyricsHelper.writeLrcFile(audioPath, content)
    }
}
