<script lang="ts">
  import Icon from './Icon.svelte'
  import { core, Go } from './store.svelte'
  import { smoothScroll } from './util'
  import type { Lyrics, Settings } from './types'

  let lyrics = $state<Lyrics>({ synced: false, lines: [], hasNonLatin: false, script: '' })
  let loadedFor = ''
  let loadedRev = -1
  let loadedRom = false
  let loadingRom = $state(false)
  let fetchingTrack = $state(false)
  let body: HTMLDivElement | undefined = $state()
  let reqSeq = 0

  const romanizeOn = $derived(!!core.settings?.romanizeLyrics)
  const trackId = $derived(core.player.trackId)

  async function loadLyrics(id: string, wantRom: boolean) {
    const seq = ++reqSeq
    if (!id) {
      lyrics = { synced: false, lines: [], hasNonLatin: false, script: '' }
      return
    }
    if (wantRom) loadingRom = true
    try {
      const l = wantRom ? await Go.GetLyricsRomanized(id) : await Go.GetLyrics(id)
      if (seq !== reqSeq) return
      lyrics = {
        synced: !!l.synced,
        lines: l.lines ?? [],
        hasNonLatin: !!l.hasNonLatin,
        script: l.script ?? '',
      }
      // If romanization is enabled and track actually has non-Latin script, ensure romanized lines were fetched
      if (wantRom && lyrics.hasNonLatin && !(lyrics.lines ?? []).some((x) => x.rom)) {
        // Already returned from GetLyricsRomanized; nothing extra needed
      }
    } finally {
      if (seq === reqSeq) loadingRom = false
    }
  }

  $effect(() => {
    const id = trackId
    const rev = core.lyricsRevision
    const wantRom = romanizeOn
    if (!id) {
      loadedFor = ''
      lyrics = { synced: false, lines: [], hasNonLatin: false, script: '' }
      return
    }
    if (id !== loadedFor || rev !== loadedRev || wantRom !== loadedRom) {
      loadedFor = id
      loadedRev = rev
      loadedRom = wantRom
      loadLyrics(id, wantRom)
    }
  })

  async function toggleRomanize() {
    if (!core.settings) return
    const nextVal = !core.settings.romanizeLyrics
    const next = { ...core.settings, romanizeLyrics: nextVal }
    core.settings = next
    const res = (await Go.SaveSettings(next as never)) as unknown as Settings
    core.settings = res
  }

  async function fetchCurrentTrackLyrics(overwrite: boolean) {
    if (!trackId || fetchingTrack) return
    fetchingTrack = true
    try {
      const res = await Go.FetchTrackLyrics(trackId, overwrite)
      if (res?.message) core.toast(res.message)
      if (res?.found) {
        loadedRev = -1 // trigger reload even if event arrived first
        await loadLyrics(trackId, romanizeOn)
      }
    } finally {
      fetchingTrack = false
    }
  }

  const lines = $derived(lyrics.lines ?? [])
  const active = $derived.by(() => {
    if (!lyrics.synced) return -1
    let a = -1
    for (let i = 0; i < lines.length; i++) if (lines[i].time <= core.position + 0.15) a = i
    return a
  })

  $effect(() => {
    if (active >= 0 && body) {
      const el = body.querySelector<HTMLElement>(`[data-i="${active}"]`)
      el?.scrollIntoView({ block: 'center', behavior: 'smooth' })
    }
  })
</script>

<div class="panel">
  <!-- svelte-ignore a11y_no_static_element_interactions -->
  <div
    class="panel-head"
    onmousedown={(e) => {
      if (e.button === 0 && !(e.target as HTMLElement).closest('button')) Go.ArmWindowDrag()
    }}
    ondblclick={(e) => {
      if (!(e.target as HTMLElement).closest('button')) Go.ToggleMaximiseWindow()
    }}
  >
    <span>Lyrics</span>
    <div class="panel-head-actions">
      {#if core.current && lyrics.hasNonLatin}
        <button
          class="rom-pill"
          class:on={romanizeOn}
          onclick={toggleRomanize}
          aria-pressed={romanizeOn}
          title="Toggle Latin alphabet pronunciation (Romaji / Pinyin)"
        >
          {loadingRom ? '…' : 'Romaji'}
        </button>
      {/if}
      {#if core.current}
        <button
          class="icon-btn"
          disabled={fetchingTrack}
          onclick={() => fetchCurrentTrackLyrics(true)}
          title="Refetch lyrics"
          aria-label="Refetch lyrics"
        >
          <Icon name="refresh" size={18} />
        </button>
        <button
          class="icon-btn"
          onclick={() => (core.lyricsFullscreen = true)}
          title="Fullscreen karaoke mode (K)"
          aria-label="Fullscreen karaoke mode"
        >
          <Icon name="expand" size={18} />
        </button>
      {/if}
      <button class="icon-btn" onclick={() => (core.panel = 'none')} aria-label="Close"><Icon name="close" size={20} /></button>
    </div>
  </div>
  <div class="panel-body" bind:this={body} use:smoothScroll>
    {#if !core.current}
      <div class="empty">Play a song to see its lyrics.</div>
    {:else if lines.length === 0}
      <div class="empty">
        <div class="big">No lyrics found</div>
        <p style="margin-bottom:14px">Fetch lyrics online or place a <b>.lrc</b> file next to the song.</p>
        <button class="btn primary" disabled={fetchingTrack} onclick={() => fetchCurrentTrackLyrics(true)}>
          {fetchingTrack ? 'Fetching…' : 'Fetch lyrics'}
        </button>
      </div>
    {:else if lyrics.synced}
      <div class="lyrics-body">
        {#each lines as l, i}
          <button
            type="button"
            class="ln synced"
            class:active={i === active}
            class:past={i < active}
            data-i={i}
            onclick={() => Go.Seek(l.time)}
          >
            {#if romanizeOn && l.rom && l.rom !== l.text}
              <span class="ln-rom">{l.rom}</span>
              <span class="ln-orig">{l.text}</span>
            {:else}
              {l.text || '♪'}
            {/if}
          </button>
        {/each}
      </div>
    {:else}
      <div class="lyrics-body">
        {#each lines as l}
          {#if romanizeOn && l.rom && l.rom !== l.text}
            <div class="plain plain-rom">
              <div class="ln-rom">{l.rom}</div>
              <div class="ln-orig">{l.text}</div>
            </div>
          {:else}
            <div class="plain">{l.text || '\u00a0'}</div>
          {/if}
        {/each}
      </div>
    {/if}
  </div>
</div>
