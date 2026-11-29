package com.vibemusic.nativeapp.scanner

import android.util.Log
import com.vibemusic.nativeapp.VibeApplication
import com.vibemusic.nativeapp.data.LyricLine
import com.vibemusic.nativeapp.data.Lyrics
import com.vibemusic.nativeapp.data.Track
import com.vibemusic.nativeapp.data.VibeStore
import java.io.File
import java.security.MessageDigest
import java.util.regex.Pattern

object LyricsHelper {

    private val TIME_TAG_RE = Pattern.compile("\\[(\\d+):(\\d+(?:\\.\\d+)?)\\]")

    private fun fallbackLrcFile(audioPath: String): File? {
        if (audioPath.isBlank()) return null
        return try {
            val cacheDir = File(VibeApplication.instance.filesDir, "lyrics_cache")
            val digest = MessageDigest.getInstance("SHA-256")
                .digest(File(audioPath).absolutePath.toByteArray(Charsets.UTF_8))
            val hex = digest.joinToString("") { "%02x".format(it) }
            File(cacheDir, "$hex.lrc")
        } catch (_: Throwable) {
            null
        }
    }

    fun sidecarLrcFile(audioPath: String): File? {
        if (audioPath.isBlank()) return null
        val audioFile = File(audioPath)
        val parent = audioFile.parentFile
        if (parent != null) {
            val base = audioFile.nameWithoutExtension
            for (ext in arrayOf(".lrc", ".LRC")) {
                val f = File(parent, "$base$ext")
                if (f.exists() && f.isFile && f.length() > 0L) return f
            }
        }
        val fb = fallbackLrcFile(audioPath)
        if (fb != null && fb.exists() && fb.isFile && fb.length() > 0L) return fb
        return null
    }

    fun writeLrcFile(audioPath: String, content: String): Boolean {
        if (audioPath.isBlank()) return false
        var normalized = content.replace("\r\n", "\n")
        if (!normalized.endsWith("\n")) normalized += "\n"

        // 1. Try writing sidecar .lrc next to audio using a short temp name (prevents ENAMETOOLONG).
        val audioFile = File(audioPath)
        val parent = audioFile.parentFile
        if (parent != null) {
            try {
                if (!parent.exists()) parent.mkdirs()
                val base = audioFile.nameWithoutExtension
                val dst = File(parent, "$base.lrc")
                val tmp = File(parent, ".vibe_lrc_${System.nanoTime()}.tmp")
                try {
                    tmp.writeText(normalized, Charsets.UTF_8)
                    if (dst.exists()) dst.delete()
                    if (!tmp.renameTo(dst)) {
                        tmp.copyTo(dst, overwrite = true)
                        tmp.delete()
                    }
                    fallbackLrcFile(audioPath)?.let { if (it.exists()) it.delete() }
                    return true
                } catch (tmpErr: Exception) {
                    tmp.delete()
                    // Fallback to direct write if temp rename was blocked
                    dst.writeText(normalized, Charsets.UTF_8)
                    fallbackLrcFile(audioPath)?.let { if (it.exists()) it.delete() }
                    return true
                }
            } catch (e: Exception) {
                Log.w("LyricsHelper", "Sidecar .lrc write failed for $audioPath, falling back to app storage", e)
            }
        }

        // 2. Fallback to app-private storage (always writable even under Android Scoped Storage).
        val fb = fallbackLrcFile(audioPath) ?: return false
        return try {
            fb.parentFile?.let { if (!it.exists()) it.mkdirs() }
            val tmp = File(fb.parentFile, ".vibe_fb_${System.nanoTime()}.tmp")
            tmp.writeText(normalized, Charsets.UTF_8)
            if (fb.exists()) fb.delete()
            if (!tmp.renameTo(fb)) {
                tmp.copyTo(fb, overwrite = true)
                tmp.delete()
            }
            true
        } catch (e: Exception) {
            Log.e("LyricsHelper", "Fallback .lrc write failed for $audioPath", e)
            false
        }
    }

    fun hasLyricsOnDisk(audioPath: String): Pair<Boolean, Boolean> {
        val f = sidecarLrcFile(audioPath) ?: return false to false
        return try {
            val raw = f.readText().trim()
            if (raw.isEmpty()) false to false
            else true to TIME_TAG_RE.matcher(raw).find()
        } catch (_: Exception) {
            false to false
        }
    }

    fun getLyrics(track: Track): Lyrics {
        val path = track.resolvedPath
        if (path.isEmpty()) return Lyrics(track.id, false, emptyList(), "")

        val lrcFile = sidecarLrcFile(path)
        if (lrcFile != null) {
            try {
                val content = lrcFile.readText()
                val parsed = parseLrc(track.id, content)
                if (parsed != null) return parsed
            } catch (_: Exception) {}
        }

        return Lyrics(track.id, false, emptyList(), "")
    }

    fun getLyricsRomanized(track: Track, store: VibeStore?): Lyrics {
        val base = getLyrics(track)
        if (!base.hasNonLatin || base.lines.isEmpty()) return base
        val romLines = LyricsRomanizer.romanizeLines(store, base.lines, base.script)
        return base.copy(lines = romLines)
    }

    fun parseLrc(trackId: String, lrcText: String): Lyrics? {
        if (lrcText.isBlank()) return null
        val normalized = lrcText.replace("\r\n", "\n")

        if (TIME_TAG_RE.matcher(normalized).find()) {
            val syncedLines = mutableListOf<LyricLine>()
            for (rawLine in normalized.lines()) {
                val matcher = TIME_TAG_RE.matcher(rawLine)
                val timestamps = mutableListOf<Long>()
                var lastEnd = 0
                while (matcher.find()) {
                    val min = matcher.group(1)?.toLongOrNull() ?: 0L
                    val secDouble = matcher.group(2)?.toDoubleOrNull() ?: 0.0
                    val timeMs = ((min * 60.0 + secDouble) * 1000.0).toLong()
                    timestamps.add(timeMs)
                    lastEnd = matcher.end()
                }
                if (timestamps.isEmpty()) continue
                val text = TIME_TAG_RE.matcher(rawLine).replaceAll("").trim()
                for (ts in timestamps) {
                    syncedLines.add(LyricLine(ts, text))
                }
            }
            if (syncedLines.isNotEmpty()) {
                syncedLines.sortBy { it.timeMs }
                val (script, hasNonLatin) = LyricsRomanizer.detectLyricsScript(syncedLines)
                return Lyrics(
                    trackId = trackId,
                    isSynced = true,
                    lines = syncedLines,
                    raw = lrcText,
                    hasNonLatin = hasNonLatin,
                    script = script
                )
            }
        }

        // Plain (unsynced) lyrics fallback
        val plainLines = normalized.trim().lines().map { LyricLine(-1L, it.trimEnd()) }
        if (plainLines.isEmpty() || (plainLines.size == 1 && plainLines[0].text.isBlank())) {
            return null
        }
        val (script, hasNonLatin) = LyricsRomanizer.detectLyricsScript(plainLines)
        return Lyrics(
            trackId = trackId,
            isSynced = false,
            lines = plainLines,
            raw = lrcText,
            hasNonLatin = hasNonLatin,
            script = script
        )
    }
}
