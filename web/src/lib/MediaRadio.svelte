<script lang="ts">
  import {BookOpen, Heart, Play, Plus, Radio, Repeat, Shuffle, Trash2} from '@lucide/svelte';
  import {onMount} from 'svelte';
  import {APIError, client, errorText} from './api';
  import type {AudiobookStatus, MediaStation, MediaStatus} from './types';

  let {
    key,
    deviceId,
    online,
    canPlay,
    report,
    onPlayed,
  }: {
    key: string;
    deviceId: string;
    online: boolean;
    canPlay: boolean;
    report: (error: unknown) => void;
    onPlayed?: () => void;
  } = $props();

  let stations = $state<MediaStation[]>([]);
  let mediaStatus = $state<MediaStatus>();
  let audiobooks = $state<AudiobookStatus>();
  let seekSec = $state(0);
  let sleepMins = $state(15);
  let localPlaylist = $state('');
  let supported = $state(false);
  let streamURL = $state('');
  let streamTitle = $state('');
  let stationName = $state('');
  let stationURL = $state('');
  let busy = $state(false);
  let error = $state('');
  let notice = $state('');
  let active: AbortController | undefined;

  function reqSignal() {
    active?.abort();
    active = new AbortController();
    return active.signal;
  }

  async function loadStations() {
    if (!deviceId || !online || !canPlay) {
      supported = false;
      stations = [];
      return;
    }
    const signal = reqSignal();
    try {
      const res = await client(key).mediaStatus(deviceId, signal);
      if (!signal.aborted) {
        supported = true;
        mediaStatus = res;
        stations = res.stations ?? [];
        audiobooks = await client(key).audiobookLibrary(deviceId, signal).catch(() => undefined);
      }
    } catch (err) {
      if (signal.aborted) return;
      if (err instanceof APIError && err.status === 401) {
        report(err);
      } else {
        supported = false;
        stations = [];
      }
    }
  }

  async function playCustomURL(e: SubmitEvent) {
    e.preventDefault();
    if (busy || !streamURL.trim() || !online || !canPlay) return;
    const signal = reqSignal();
    busy = true;
    error = '';
    notice = '';
    try {
      await client(key).mediaPlayURL(deviceId, streamURL.trim(), streamTitle.trim() || undefined, undefined, signal);
      if (!signal.aborted) {
        notice = 'Запущено воспроизведение потока.';
        onPlayed?.();
      }
    } catch (err) {
      if (signal.aborted) return;
      if (err instanceof APIError && err.status === 401) report(err);
      else error = errorText(err);
    } finally {
      if (!signal.aborted) busy = false;
    }
  }

  async function playStation(st: MediaStation) {
    if (busy || !online || !canPlay) return;
    const signal = reqSignal();
    busy = true;
    error = '';
    notice = '';
    try {
      await client(key).mediaPlayStation(deviceId, st.id, signal);
      if (!signal.aborted) {
        notice = `Радио «${st.name}» запущено.`;
        onPlayed?.();
      }
    } catch (err) {
      if (signal.aborted) return;
      if (err instanceof APIError && err.status === 401) report(err);
      else error = errorText(err);
    } finally {
      if (!signal.aborted) busy = false;
    }
  }

  async function addStation(e: SubmitEvent) {
    e.preventDefault();
    if (busy || !stationName.trim() || !stationURL.trim() || !online) return;
    const signal = reqSignal();
    busy = true;
    error = '';
    notice = '';
    try {
      const updated = await client(key).mediaStations(
        deviceId,
        'add',
        {name: stationName.trim(), url: stationURL.trim()},
        signal,
      );
      if (!signal.aborted) {
        stations = updated;
        stationName = '';
        stationURL = '';
        notice = 'Радиостанция сохранена.';
      }
    } catch (err) {
      if (signal.aborted) return;
      if (err instanceof APIError && err.status === 401) report(err);
      else error = errorText(err);
    } finally {
      if (!signal.aborted) busy = false;
    }
  }

  async function removeStation(id: string) {
    if (busy || !online) return;
    const signal = reqSignal();
    busy = true;
    error = '';
    notice = '';
    try {
      const updated = await client(key).mediaStations(deviceId, 'remove', {id}, signal);
      if (!signal.aborted) {
        stations = updated;
        notice = 'Станция удалена.';
      }
    } catch (err) {
      if (signal.aborted) return;
      if (err instanceof APIError && err.status === 401) report(err);
      else error = errorText(err);
    } finally {
      if (!signal.aborted) busy = false;
    }
  }

  async function toggleShuffle() {
    if (busy || !online || !canPlay) return;
    busy = true;
    error = '';
    try {
      await client(key).mediaShuffle(deviceId, !mediaStatus?.shuffle);
      await loadStations();
    } catch (err) {
      error = errorText(err);
    } finally {
      busy = false;
    }
  }

  async function cycleRepeat() {
    if (busy || !online || !canPlay) return;
    const cur = mediaStatus?.repeat || 'off';
    const next = cur === 'off' ? 'all' : cur === 'all' ? 'one' : 'off';
    busy = true;
    error = '';
    try {
      await client(key).mediaRepeat(deviceId, next);
      await loadStations();
    } catch (err) {
      error = errorText(err);
    } finally {
      busy = false;
    }
  }

  async function seekPosition(e: SubmitEvent) {
    e.preventDefault();
    if (busy || !online || !canPlay) return;
    busy = true;
    error = '';
    try {
      await client(key).mediaSeek(deviceId, Math.max(0, Math.round(seekSec)));
      notice = `Позиция установлена на ${Math.round(seekSec)} с.`;
      await loadStations();
    } catch (err) {
      error = errorText(err);
    } finally {
      busy = false;
    }
  }

  async function favoriteCurrent() {
    if (busy || !online) return;
    busy = true;
    error = '';
    try {
      await client(key).mediaFavoriteAdd(deviceId);
      notice = 'Трек добавлен в избранное.';
      await loadStations();
    } catch (err) {
      error = errorText(err);
    } finally {
      busy = false;
    }
  }

  async function localQueueAction(action: 'playlist' | 'save_local' | 'resume_local') {
    if (busy || !online || !canPlay) return;
    busy = true;
    error = '';
    notice = '';
    try {
      if (action === 'playlist') {
        await client(key).mediaLocalPlaylist(deviceId, localPlaylist.trim());
      } else {
        await client(key).mediaLocalQueue(deviceId, action);
      }
      if (action !== 'save_local') onPlayed?.();
      notice = action === 'save_local' ? 'Очередь и позиция сохранены.' : 'Воспроизведение запущено.';
      await loadStations();
    } catch (err) {
      if (err instanceof APIError && err.status === 401) report(err);
      else error = errorText(err);
    } finally {
      busy = false;
    }
  }

  async function playBook(bookId: string) {
    if (busy || !online || !canPlay) return;
    busy = true;
    error = '';
    try {
      await client(key).audiobookPlay(deviceId, bookId, true);
      notice = 'Аудиокнига запущена с сохранённой позиции.';
      await loadStations();
    } catch (err) {
      error = errorText(err);
    } finally {
      busy = false;
    }
  }

  $effect(() => {
    void deviceId;
    void online;
    void canPlay;
    void loadStations();
  });

  onMount(() => () => active?.abort());
</script>

{#if supported}
  <section class="card grid gap-3 mt-4" aria-label="Интернет-радио и URL-потоки">
    <div class="plugin-heading">
      <h2><Radio size={17} aria-hidden="true" /> Интернет-радио и потоки URL</h2>
      <span class="badge">{stations.length} станц.</span>
    </div>
    {#if error}<p class="alert error" role="alert">{error}</p>{/if}
    {#if notice}<p class="alert" role="status">{notice}</p>{/if}

    <form class="grid gap-2" onsubmit={playCustomURL}>
      <label for="media-stream-url">Воспроизвести URL (.mp3 / .wav / .m3u / .pls)</label>
      <div class="actions">
        <input
          id="media-stream-url"
          type="url"
          placeholder="https://example.org/stream.mp3"
          bind:value={streamURL}
          disabled={busy || !online || !canPlay}
        />
        <input
          aria-label="Название потока"
          type="text"
          placeholder="Название (опц.)"
          bind:value={streamTitle}
          disabled={busy || !online || !canPlay}
        />
        <button class="button primary" disabled={busy || !online || !canPlay || !streamURL.trim()}>
          <Play size={14} aria-hidden="true" /> Играть URL
        </button>
      </div>
      <small class="muted">Локальные адреса LAN/192.168.* блокируются SSRF-защитой до включения <code>plugins.media.allow_private_urls</code> в настройках устройства.</small>
    </form>

    {#if stations.length}
      <div class="events" style="margin-top:0">
        <ul>
          {#each stations as st (st.id)}
            <li>
              <span>
                <strong>{st.name}</strong>
                <small class="muted"> · {st.url}</small>
              </span>
              <span class="actions">
                <button type="button" class="button" disabled={busy || !online || !canPlay} onclick={() => void playStation(st)}>
                  <Play size={13} aria-hidden="true" /> Включить
                </button>
                <button type="button" class="button danger" disabled={busy || !online} onclick={() => void removeStation(st.id)} aria-label="Удалить станцию">
                  <Trash2 size={13} aria-hidden="true" />
                </button>
              </span>
            </li>
          {/each}
        </ul>
      </div>
    {:else}
      <p class="muted">Сохранённых радиостанций пока нет.</p>
    {/if}

    <form class="actions" onsubmit={addStation}>
      <input
        aria-label="Название новой радиостанции"
        type="text"
        placeholder="Название радиостанции"
        bind:value={stationName}
        disabled={busy || !online}
      />
      <input
        aria-label="URL радиостанции"
        type="url"
        placeholder="https://example.org/radio.m3u"
        bind:value={stationURL}
        disabled={busy || !online}
      />
      <button class="button" disabled={busy || !online || !stationName.trim() || !stationURL.trim()}>
        <Plus size={14} aria-hidden="true" /> Добавить станцию
      </button>
    </form>

    {#if mediaStatus}
      <div class="caps-grid">
        <span class="badge">Очередь: {mediaStatus.queue_len ?? 0} (поз. {(mediaStatus.queue_index ?? 0) + 1})</span>
        <span class="badge">Избранное: {mediaStatus.favorites_count ?? 0}</span>
        <span class="badge">История: {mediaStatus.history_count ?? 0}</span>
        {#if mediaStatus.local_media_root}<span class="badge online">Лок. корень: {mediaStatus.local_media_root}</span>{/if}
      </div>
      <div class="actions">
        <button type="button" class="button" aria-pressed={mediaStatus.shuffle === true} disabled={busy || !online || !canPlay} onclick={() => void toggleShuffle()}>
          <Shuffle size={14} aria-hidden="true" /> Перемешать: {mediaStatus.shuffle ? 'Вкл' : 'Выкл'}
        </button>
        <button type="button" class="button" disabled={busy || !online || !canPlay} onclick={() => void cycleRepeat()}>
          <Repeat size={14} aria-hidden="true" /> Повтор: {mediaStatus.repeat || 'off'}
        </button>
        <button type="button" class="button" disabled={busy || !online} onclick={() => void favoriteCurrent()}>
          <Heart size={14} aria-hidden="true" /> В избранное
        </button>
      </div>
      <form class="actions" onsubmit={seekPosition}>
        <label for="media-seek-sec">Перемотка (с)</label>
        <input id="media-seek-sec" type="number" min="0" step="1" bind:value={seekSec} disabled={busy || !online || !canPlay} />
        <button class="button" disabled={busy || !online || !canPlay}>Перемотать</button>
      </form>
      {#if mediaStatus.local_media_root}
        <form class="actions" onsubmit={(event) => { event.preventDefault(); void localQueueAction('playlist'); }}>
          <label for="media-local-playlist">Плейлист M3U или M3U8</label>
          <input id="media-local-playlist" placeholder="playlists/favorites.m3u8" bind:value={localPlaylist} disabled={busy || !online || !canPlay} />
          <button class="button" disabled={busy || !online || !canPlay || !localPlaylist.trim()}>Воспроизвести плейлист</button>
        </form>
        {#if mediaStatus.local_queue_saved !== undefined}
          <div class="actions">
            <button type="button" class="button" disabled={busy || !online || !mediaStatus.local_queue_can_save}
              onclick={() => void localQueueAction('save_local')}>Сохранить очередь и позицию</button>
            <button type="button" class="button" disabled={busy || !online || !canPlay || !mediaStatus.local_queue_saved}
              onclick={() => void localQueueAction('resume_local')}>Продолжить сохранённую очередь</button>
          </div>
        {/if}
      {/if}
    {/if}

    {#if audiobooks?.books?.length}
      <div class="card grid gap-2" style="margin-top:4px">
        <div class="plugin-heading">
          <strong><BookOpen size={15} aria-hidden="true" /> Аудиокниги ({audiobooks.books.length})</strong>
          {#if audiobooks.sleep_timer_sec > 0}<span class="badge warn">Таймер сна: {Math.ceil(audiobooks.sleep_timer_sec / 60)} мин</span>{/if}
        </div>
        {#each audiobooks.books as book (book.id)}
          {@const prog = audiobooks.progress?.[book.id]}
          <div class="actions">
            <span><strong>{book.title}</strong> ({book.chapters.length} гл.{prog ? `, гл. ${prog.chapter_idx + 1} · ${prog.position_sec}с` : ''})</span>
            <button type="button" class="button" disabled={busy || !online || !canPlay} onclick={() => void playBook(book.id)}>Продолжить</button>
          </div>
        {/each}
        <div class="actions">
          <button type="button" class="button" disabled={busy || !online} onclick={() => void client(key).audiobookChapterPrev(deviceId)}>Пред. глава</button>
          <button type="button" class="button" disabled={busy || !online} onclick={() => void client(key).audiobookChapterNext(deviceId)}>След. глава</button>
          <button type="button" class="button" disabled={busy || !online} onclick={() => void client(key).audiobookBookmarkAdd(deviceId)}>Закладка</button>
          <input aria-label="Минуты таймера сна" type="number" min="1" max="480" bind:value={sleepMins} disabled={busy || !online} />
          <button type="button" class="button" disabled={busy || !online} onclick={() => void client(key).audiobookSleepTimer(deviceId, sleepMins)}>Таймер сна</button>
        </div>
      </div>
    {/if}
  </section>
{/if}
