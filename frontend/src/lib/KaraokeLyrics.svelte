<script lang="ts">
  import { onMount } from 'svelte'
  import Icon from './Icon.svelte'
  import Cover from './Cover.svelte'
  import Slider from './Slider.svelte'
  import { core, Go } from './store.svelte'
  import { clamp, fmtTime, smoothScroll, splitArtists } from './util'
  import type { Lyrics, Settings } from './types'

  let dialogEl: HTMLDivElement | undefined = $state()
  let stageEl: HTMLDivElement | undefined = $state()

  let lyrics = $state<Lyrics>({ synced: false, lines: [], hasNonLatin: false, script: '' })
  let loadedFor = ''
  let loadedRev = -1
  let loadedRom = false
  let loadingRom = $state(false)
  let fetchingTrack = $state(false)
  let manualPaused = $state(false)
  let manualTimer: ReturnType<typeof setTimeout> | undefined
  let programmaticScroll = false
  let reqSeq = 0

  const p = $derived(core.player)
  const t = $derived(core.current)
  const trackId = $derived(p.trackId)
  const romanizeOn = $derived(!!core.settings?.romanizeLyrics)

  onMount(() => {
    const prevFocus = document.activeElement as HTMLElement | null
    dialogEl?.focus()
    return () => {
      clearTimeout(manualTimer)
      prevFocus?.focus?.()
    }
  })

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
      if (id !== loadedFor) {
        manualPaused = false
        clearTimeout(manualTimer)
      }
      loadedFor = id
      loadedRev = rev
      loadedRom = wantRom
      loadLyrics(id, wantRom)
    }
  })

  const lines = $derived(lyrics.lines ?? [])
  const active = $derived.by(() => {
    if (!lyrics.synced) return -1
    let a = -1
    for (let i = 0; i < lines.length; i++) if (lines[i].time <= core.position + 0.15) a = i
    return a
  })

  function scrollToActive(behavior: ScrollBehavior = 'smooth') {
    if (active < 0 || !stageEl) return
    const el = stageEl.querySelector<HTMLElement>(`[data-ki="${active}"]`)
    if (!el) return
    programmaticScroll = true
    el.scrollIntoView({ block: 'center', behavior })
    setTimeout(() => {
      programmaticScroll = false
    }, 450)
  }

  $effect(() => {
    if (active >= 0 && !manualPaused && stageEl) {
      const reduced = window.matchMedia('(prefers-reduced-motion: reduce)').matches
      scrollToActive(reduced ? 'auto' : 'smooth')
    }
  })

  function onUserInteractScroll() {
    if (!lyrics.synced || programmaticScroll) return
    manualPaused = true
    clearTimeout(manualTimer)
    manualTimer = setTimeout(() => {
      manualPaused = false
    }, 3500)
  }

  function resumeSync() {
    manualPaused = false
    clearTimeout(manualTimer)
    const reduced = window.matchMedia('(prefers-reduced-motion: reduce)').matches
    scrollToActive(reduced ? 'auto' : 'smooth')
  }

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
        loadedRev = -1
        await loadLyrics(trackId, romanizeOn)
      }
    } finally {
      fetchingTrack = false
    }
  }

  let lastVol = 0
  function volInput(v: number) {
    const n = performance.now()
    if (n - lastVol > 60) {
      lastVol = n
      Go.SetVolume(Math.round(v))
    }
  }

  function onSeekWheel(e: WheelEvent) {
    if (!p.loaded && !p.trackId) return
    const delta = Math.abs(e.deltaY) >= Math.abs(e.deltaX) ? -e.deltaY : e.deltaX
    if (delta === 0) return
    e.preventDefault()
    Go.Seek(clamp(core.position + (delta > 0 ? 5 : -5), 0, core.duration || 0))
  }

  function onVolWheel(e: WheelEvent) {
    const delta = Math.abs(e.deltaY) >= Math.abs(e.deltaX) ? -e.deltaY : e.deltaX
    if (delta === 0) return
    e.preventDefault()
    const base = p.muted ? 0 : p.volume
    Go.SetVolume(clamp(Math.round(base + (delta > 0 ? 5 : -5)), 0, 100))
  }
</script>

<div
  bind:this={dialogEl}
  class="karaoke-overlay"
  role="dialog"
  aria-modal="true"
  aria-label="Karaoke lyrics"
  tabindex="-1"
>
  {#if t?.hasCover}
    <img
      src={`/cover/${encodeURIComponent(t.id)}?s=300`}
      alt=""
      aria-hidden="true"
      class="karaoke-bg-img"
    />
  {/if}
  <div class="karaoke-bg-scrim" aria-hidden="true"></div>

  <!-- svelte-ignore a11y_no_static_element_interactions -->
  <header
    class="karaoke-head"
    onmousedown={(e) => {
      if (e.button === 0 && !(e.target as HTMLElement).closest('button,a')) Go.ArmWindowDrag()
    }}
    ondblclick={(e) => {
      if (!(e.target as HTMLElement).closest('button,a')) Go.ToggleMaximiseWindow()
    }}
  >
    <div class="karaoke-track">
      {#if t}
        <Cover id={t.hasCover ? t.id : ''} class="karaoke-cover" size={128} />
        <div class="karaoke-meta">
          <h1 class="karaoke-title">{t.title}</h1>
          <div class="karaoke-artist">
            {#each splitArtists(t.artist) as a, ai}
              {#if ai > 0}, {/if}
              <!-- svelte-ignore a11y_click_events_have_key_events, a11y_no_static_element_interactions, a11y_missing_attribute -->
              <a
                onclick={() => {
                  core.lyricsFullscreen = false
                  core.go({ name: 'artist', id: a })
                }}>{a}</a
              >
            {/each}
            {#if lines.length > 0}
              <span class="karaoke-badge">{lyrics.synced ? 'Synced' : 'Unsynced'}</span>
            {/if}
          </div>
        </div>
      {:else}
        <h1 class="karaoke-title">Karaoke Lyrics</h1>
      {/if}
    </div>

    <div class="karaoke-actions">
      {#if t && lyrics.hasNonLatin}
        <button
          class="rom-pill lg"
          class:on={romanizeOn}
          onclick={toggleRomanize}
          aria-pressed={romanizeOn}
          title="Toggle Latin alphabet pronunciation (Romaji / Pinyin)"
        >
          {loadingRom ? 'Converting…' : 'Romaji / Latin'}
        </button>
      {/if}
      {#if t}
        <button
          class="btn ghost"
          disabled={fetchingTrack}
          onclick={() => fetchCurrentTrackLyrics(true)}
          title="Refetch lyrics"
          style="display:inline-flex;align-items:center;gap:6px;padding:7px 14px"
        >
          <Icon name="refresh" size={16} />
          {fetchingTrack ? 'Fetching…' : 'Refetch'}
        </button>
      {/if}
      <button
        class="icon-btn karaoke-close-btn"
        onclick={() => (core.lyricsFullscreen = false)}
        title="Exit fullscreen (Esc / K)"
        aria-label="Exit fullscreen karaoke"
      >
        <Icon name="compress" size={22} />
      </button>
    </div>
  </header>

  <div class="karaoke-stage-wrap">
    <!-- svelte-ignore a11y_no_static_element_interactions -->
    <div
      class="karaoke-stage"
      bind:this={stageEl}
      use:smoothScroll
      onwheel={onUserInteractScroll}
      ontouchmove={onUserInteractScroll}
    >
      {#if !t}
        <div class="karaoke-empty">
          <div class="big">Play a song to start karaoke</div>
          <p class="hint">Select any track from your library.</p>
        </div>
      {:else if lines.length === 0}
        <div class="karaoke-empty">
          <div class="big">No lyrics found for this track</div>
          <p class="hint" style="margin-bottom:16px">Fetch lyrics online or place a <b>.lrc</b> file next to the audio file.</p>
          <button class="btn primary" disabled={fetchingTrack} onclick={() => fetchCurrentTrackLyrics(true)}>
            {fetchingTrack ? 'Fetching lyrics…' : 'Fetch lyrics'}
          </button>
        </div>
      {:else if lyrics.synced}
        <div class="karaoke-lines synced-mode">
          {#each lines as l, i}
            <button
              type="button"
              class="k-line synced"
              class:active={i === active}
              class:past={i < active}
              data-ki={i}
              onclick={() => {
                manualPaused = false
                Go.Seek(l.time)
              }}
            >
              {#if romanizeOn && l.rom && l.rom !== l.text}
                <span class="k-rom">{l.rom}</span>
                <span class="k-orig">{l.text}</span>
              {:else}
                <span class="k-main">{l.text || '♪'}</span>
              {/if}
            </button>
          {/each}
        </div>
      {:else}
        <div class="karaoke-lines plain-mode">
          {#each lines as l}
            {#if romanizeOn && l.rom && l.rom !== l.text}
              <div class="k-line plain">
                <div class="k-rom">{l.rom}</div>
                <div class="k-orig">{l.text}</div>
              </div>
            {:else}
              <div class="k-line plain">{l.text || '\u00a0'}</div>
            {/if}
          {/each}
        </div>
      {/if}
    </div>

    {#if lyrics.synced && manualPaused && active >= 0}
      <button class="btn primary karaoke-resume" onclick={resumeSync}>
        Resume sync
      </button>
    {/if}
  </div>

  <footer class="karaoke-bar">
    <div class="karaoke-seek" onwheel={onSeekWheel}>
      <span class="tm l">{fmtTime(core.position)}</span>
      <Slider value={core.position} max={core.duration || 1} disabled={!p.loaded && !p.trackId} onchange={(v) => Go.Seek(v)} />
      <span class="tm r">{fmtTime(core.duration)}</span>
    </div>
    <div class="karaoke-controls">
      <div class="karaoke-ctrl-left">
        {#if t}
          <button
            class="icon-btn"
            class:on={t.liked}
            onclick={() => core.toggleLike(t.id)}
            aria-label={t.liked ? 'Remove from Liked Songs' : 'Like'}
            aria-pressed={t.liked}
            title="Like (L)"
            style={t.liked ? 'color:var(--accent)' : ''}
          >
            <Icon name={t.liked ? 'heart-fill' : 'heart'} size={20} />
          </button>
        {/if}
      </div>
      <div class="karaoke-ctrl-center">
        <button
          class="icon-btn"
          class:on={p.shuffle}
          onclick={() => Go.SetShuffle(!p.shuffle)}
          aria-label="Shuffle"
          aria-pressed={p.shuffle}
          title="Shuffle (S)"
        >
          <Icon name="shuffle" size={20} />
        </button>
        <button class="icon-btn" onclick={() => Go.Previous()} disabled={!t} aria-label="Previous" title="Previous">
          <Icon name="prev" size={26} />
        </button>
        <button class="main-play" onclick={() => core.toggle()} aria-label="Play or pause" title="Play / Pause (Space)">
          <Icon name={p.playing ? 'pause' : 'play'} size={26} />
        </button>
        <button class="icon-btn" onclick={() => Go.Next()} disabled={!t} aria-label="Next" title="Next">
          <Icon name="next" size={26} />
        </button>
        <button
          class="icon-btn"
          class:on={p.repeat !== 'off'}
          onclick={() => Go.SetRepeat(p.repeat === 'off' ? 'all' : p.repeat === 'all' ? 'one' : 'off')}
          aria-label="Repeat"
          aria-pressed={p.repeat !== 'off'}
          title="Repeat: {p.repeat} (R)"
        >
          <Icon name={p.repeat === 'one' ? 'repeat-one' : 'repeat'} size={20} />
        </button>
      </div>
      <div class="karaoke-ctrl-right vol" onwheel={onVolWheel}>
        <button class="icon-btn" onclick={() => Go.ToggleMute()} aria-label="Mute" title="Mute / Unmute (M)">
          <Icon name={p.muted || p.volume === 0 ? 'mute' : p.volume < 40 ? 'volume-low' : 'volume'} size={20} />
        </button>
        <div style="width:96px;display:flex">
          <Slider value={p.muted ? 0 : p.volume} max={100} onchange={(v) => Go.SetVolume(Math.round(v))} oninput={volInput} />
        </div>
      </div>
    </div>
  </footer>
</div>
