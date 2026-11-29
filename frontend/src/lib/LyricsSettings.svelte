<script lang="ts">
  import Icon from './Icon.svelte'
  import { core, Go } from './store.svelte'
  import type { Settings } from './types'

  const s = $derived(core.settings)
  const ls = $derived(core.lyricsStatus)
  const totalCount = $derived(ls.libraryTotal || core.tracks.length)
  const pct = $derived(ls.total > 0 ? Math.min(100, Math.round((ls.done * 100) / ls.total)) : 0)

  async function save(patch: Partial<Settings>) {
    if (!core.settings) return
    const next = { ...core.settings, ...patch }
    core.settings = next
    const res = (await Go.SaveSettings(next as never)) as unknown as Settings
    core.settings = res
  }

  async function startFetch(retryMissed: boolean) {
    const err = await Go.StartLyricsFetch(retryMissed)
    if (err) core.toast(err)
  }
</script>

{#if s}
  <div class="set-group">
    <h3>Lyrics</h3>
    <div class="hint">
      Lyrics are saved as portable <b>.lrc</b> files next to each song (synced timestamps when available, or plain lyrics like YouTube Music). They sync automatically across devices via LAN Sync.
    </div>

    <div class="ai-subbox">
      <div class="ai-stats-row">
        <span class="ai-stat-pill"><b>{ls.withLyrics}</b> / {totalCount} songs have lyrics</span>
        {#if ls.missedCount > 0}
          <span class="ai-stat-pill"><b>{ls.missedCount}</b> not found</span>
        {/if}
      </div>

      {#if ls.running}
        <div class="ai-progress-row">
          <div style="flex:1;display:flex;flex-direction:column;gap:6px">
            <div class="hint">
              {ls.message || 'Fetching lyrics'}{ls.total > 0 ? ` (${pct}%)` : ''}
            </div>
            <div class="bar"><i style="width:{ls.total > 0 ? pct : 25}%"></i></div>
          </div>
          <button class="btn ghost" onclick={() => Go.CancelLyricsFetch()} style="display:inline-flex;align-items:center;gap:6px">
            <Icon name="stop" size={16} /> Cancel
          </button>
        </div>
      {:else if ls.error}
        <div class="ai-status-err">{ls.error}</div>
      {:else if ls.message}
        <div class="hint">{ls.message}</div>
      {/if}
    </div>

    <div class="set-row">
      <div class="lbl">
        Auto-fetch lyrics when downloading
        <div class="d">Automatically looks up synced or plain lyrics from LRCLIB &amp; YouTube Music after each download finishes.</div>
      </div>
      <button
        class="switch"
        class:on={s.autoFetchLyrics}
        onclick={() => save({ autoFetchLyrics: !s.autoFetchLyrics })}
        aria-label="Toggle auto-fetch lyrics on download"
        aria-pressed={s.autoFetchLyrics}
      ></button>
    </div>

    <div class="set-row">
      <div class="lbl">
        Romanize non-Latin lyrics by default (Romaji / Pinyin)
        <div class="d">Shows Latin alphabet pronunciation for Japanese, Chinese, Korean, and other non-Latin lyrics in the lyrics &amp; karaoke views.</div>
      </div>
      <button
        class="switch"
        class:on={s.romanizeLyrics}
        onclick={() => save({ romanizeLyrics: !s.romanizeLyrics })}
        aria-label="Toggle default lyrics romanization"
        aria-pressed={s.romanizeLyrics}
      ></button>
    </div>

    <div class="ai-actions">
      <button class="btn primary" disabled={ls.running} onclick={() => startFetch(false)}>
        Fetch missing lyrics
      </button>
      {#if ls.missedCount > 0}
        <button class="btn ghost" disabled={ls.running} onclick={() => startFetch(true)}>
          Retry not found ({ls.missedCount})
        </button>
      {/if}
    </div>
  </div>
{/if}
