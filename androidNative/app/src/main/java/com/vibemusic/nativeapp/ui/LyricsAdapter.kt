package com.vibemusic.nativeapp.ui

import android.graphics.Color
import android.graphics.Typeface
import android.util.TypedValue
import android.view.LayoutInflater
import android.view.View
import android.view.ViewGroup
import android.view.animation.DecelerateInterpolator
import android.widget.TextView
import androidx.recyclerview.widget.RecyclerView
import com.vibemusic.nativeapp.R
import com.vibemusic.nativeapp.data.LyricLine

class LyricsAdapter(
    private val onLineClick: (LyricLine) -> Unit
) : RecyclerView.Adapter<LyricsAdapter.ViewHolder>() {

    companion object {
        private const val PAYLOAD_ACTIVE_CHANGED = "active_changed"
        private val LINE_INTERPOLATOR = DecelerateInterpolator(1.6f)
    }

    private val lines = mutableListOf<LyricLine>()
    private var activeIndex = -1
    private var synced = true
    private var showRomanized = false
    private var karaokeMode = false

    fun submitLyrics(newLines: List<LyricLine>, isSynced: Boolean, romanized: Boolean) {
        lines.clear()
        lines.addAll(newLines)
        synced = isSynced
        showRomanized = romanized
        activeIndex = -1
        notifyDataSetChanged()
    }

    fun setRomanized(enabled: Boolean) {
        if (showRomanized != enabled) {
            showRomanized = enabled
            notifyDataSetChanged()
        }
    }

    fun setKaraokeMode(enabled: Boolean) {
        if (karaokeMode != enabled) {
            karaokeMode = enabled
            notifyDataSetChanged()
        }
    }

    fun updateCurrentTime(currentPosMs: Long): Int {
        if (!synced || lines.isEmpty()) return -1
        var newActive = -1
        for (i in lines.indices) {
            if (lines[i].timeMs <= currentPosMs + 150L) {
                newActive = i
            } else {
                break
            }
        }
        if (newActive != activeIndex) {
            val old = activeIndex
            activeIndex = newActive
            if (newActive < 0) {
                if (old >= 0) {
                    notifyItemRangeChanged(0, (old + 1).coerceAtMost(lines.size), PAYLOAD_ACTIVE_CHANGED)
                }
            } else {
                val start = if (old < 0) 0 else minOf(old, newActive).coerceAtLeast(0)
                val end = maxOf(old, newActive).coerceAtMost(lines.lastIndex)
                if (end >= start) {
                    notifyItemRangeChanged(start, end - start + 1, PAYLOAD_ACTIVE_CHANGED)
                }
            }
        }
        return activeIndex
    }

    override fun onCreateViewHolder(parent: ViewGroup, viewType: Int): ViewHolder {
        val view = LayoutInflater.from(parent.context).inflate(R.layout.item_lyric_line, parent, false)
        return ViewHolder(view)
    }

    override fun onBindViewHolder(holder: ViewHolder, position: Int, payloads: MutableList<Any>) {
        if (payloads.contains(PAYLOAD_ACTIVE_CHANGED)) {
            applyLineState(holder, position, animate = true)
            return
        }
        super.onBindViewHolder(holder, position, payloads)
    }

    override fun onBindViewHolder(holder: ViewHolder, position: Int) {
        holder.itemView.animate().cancel()
        holder.text.animate().cancel()
        holder.origText.animate().cancel()

        val line = lines[position]
        val hasRom = showRomanized && line.rom.isNotBlank() && line.rom != line.text
        val primaryText = when {
            hasRom -> line.rom
            line.text.isNotEmpty() -> line.text
            synced -> "♪"
            else -> ""
        }
        holder.text.text = primaryText
        holder.text.setTextColor(Color.WHITE)
        holder.text.typeface = Typeface.DEFAULT_BOLD

        if (hasRom) {
            holder.origText.text = line.text
            holder.origText.setTextColor(0xFFB3FFFFFF.toInt())
            holder.origText.visibility = View.VISIBLE
        } else {
            holder.origText.text = ""
            holder.origText.visibility = View.GONE
        }

        if (!synced) {
            holder.itemView.isClickable = false
            holder.itemView.setOnClickListener(null)
        } else {
            holder.itemView.isClickable = true
            holder.itemView.setOnClickListener { onLineClick(line) }
        }

        applyLineState(holder, position, animate = false)
    }

    private fun applyLineState(holder: ViewHolder, position: Int, animate: Boolean) {
        val primarySizeSp = when {
            !synced -> if (karaokeMode) 21f else 20f
            karaokeMode -> 26f
            else -> 24f
        }
        val origSizeSp = if (karaokeMode) 15f else 14f
        holder.text.setTextSize(TypedValue.COMPLEX_UNIT_SP, primarySizeSp)
        holder.origText.setTextSize(TypedValue.COMPLEX_UNIT_SP, origSizeSp)

        val targetAlpha: Float
        val targetScale: Float
        val targetOrigAlpha: Float
        when {
            !synced -> {
                targetAlpha = 0.90f
                targetScale = 1.0f
                targetOrigAlpha = 0.65f
            }
            position == activeIndex -> {
                targetAlpha = 1.0f
                targetScale = if (karaokeMode) 1.06f else 1.04f
                targetOrigAlpha = 0.80f
            }
            activeIndex >= 0 && position < activeIndex -> {
                targetAlpha = 0.62f
                targetScale = 1.0f
                targetOrigAlpha = 0.45f
            }
            else -> {
                targetAlpha = 0.34f
                targetScale = 1.0f
                targetOrigAlpha = 0.25f
            }
        }

        holder.text.pivotX = 0f
        holder.text.pivotY = if (holder.text.height > 0) holder.text.height / 2f else 24f

        if (animate) {
            holder.text.animate()
                .alpha(targetAlpha)
                .scaleX(targetScale)
                .scaleY(targetScale)
                .setDuration(260L)
                .setInterpolator(LINE_INTERPOLATOR)
                .start()
            if (holder.origText.visibility == View.VISIBLE) {
                holder.origText.animate()
                    .alpha(targetOrigAlpha)
                    .setDuration(260L)
                    .setInterpolator(LINE_INTERPOLATOR)
                    .start()
            } else {
                holder.origText.alpha = targetOrigAlpha
            }
        } else {
            holder.text.animate().cancel()
            holder.origText.animate().cancel()
            holder.text.alpha = targetAlpha
            holder.text.scaleX = targetScale
            holder.text.scaleY = targetScale
            holder.origText.alpha = targetOrigAlpha
        }
    }

    override fun getItemCount(): Int = lines.size

    class ViewHolder(view: View) : RecyclerView.ViewHolder(view) {
        val text: TextView = view.findViewById(R.id.lyric_line_text)
        val origText: TextView = view.findViewById(R.id.lyric_line_orig)
    }
}
