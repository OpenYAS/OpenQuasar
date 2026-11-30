<script lang="ts">
  import {onMount} from 'svelte';
  import {RefreshCw} from '@lucide/svelte';
  import {APIError, client, errorText} from './api';
  import MediaRadio from './MediaRadio.svelte';
  import type {Device, DeviceState, PlaybackCommand, SpotifyPlayback, SpotifyStatus} from './types';

  let {key, report}: {key: string; report: (error: unknown) => void} = $props();
  let devices = $state<Device[]>([]);
  let selected = $state('');
  let snapshot = $state<DeviceState>();
  let volume = $state<number>();
  let busy = $state(false);
  let notice = $state('');
  let error = $state('');
  let active: AbortController | undefined;
  let spotify = $state<SpotifyStatus>();
  let spotifyError = $state('');
  const current = $derived(devices.find(device => device.id === selected));
  const deviceState = $derived(snapshot?.state);
  const track = $derived(typeof deviceState?.track === 'object' ? deviceState.track : undefined);
  const title = $derived(track?.title || (typeof deviceState?.track === 'string' ? deviceState.track : deviceState?.title));
  const online = $derived(current?.online === true && snapshot?.online === true);
  const runtimeLabels: Record<string, string> = {
    external:'Внешний процесс', missing:'Исполняемый файл отсутствует', starting:'Запускается',
    running:'Процесс запущен', blocked:'Запуск заблокирован', expired:'Срок действия сборки истёк',
    backoff:'Ожидает повторного запуска', failed:'Попытки запуска исчерпаны', stopped:'Остановлен',
  };
  const actions: Array<[PlaybackCommand, string]> = [
    ['playback.prev', 'Предыдущий'], ['playback.play', 'Играть / продолжить'], ['playback.pause', 'Пауза'],
    ['playback.stop', 'Стоп'], ['playback.next', 'Следующий'],
  ];
  const spotifyActions: Array<[SpotifyPlayback, string]> = [
    ['spotify.prev', 'Предыдущий'], ['spotify.play', 'Продолжить'], ['spotify.pause', 'Пауза'], ['spotify.next', 'Следующий'],
  ];
  const playbackLabels: Record<string, string> = {idle:'Ожидание', playing:'Воспроизводится', paused:'Пауза', buffering:'Буферизация'};

  function request() {
    active?.abort();
    active = new AbortController();
    return active.signal;
  }

  function failed(reason: unknown) {
    if (reason instanceof APIError && reason.status === 401) report(reason);
    else error = errorText(reason);
  }

  async function readState(id: string, signal: AbortSignal) {
    const result = await client(key).state(id, signal);
    if (signal.aborted) return;
    snapshot = result;
    volume = result.state?.volume;
    return result;
  }

  async function refresh(id?: string) {
    const signal = request();
    busy = true;
    notice = '';
    error = '';
    snapshot = undefined;
    volume = undefined;
    spotify = undefined;
    spotifyError = '';
    try {
      if (id === undefined) {
        const list = await client(key).devices(signal);
        if (signal.aborted) return;
        devices = list;
        id = list.some(device => device.id === selected) ? selected : (list.find(device => device.online) ?? list[0])?.id;
      }
      selected = id ?? '';
      if (id) {
        const state = await readState(id, signal);
        if (!signal.aborted && state?.online && devices.some(device => device.id === id && device.capabilities?.['spotify.status'])) {
          try {
            const status = await client(key).spotifyStatus(id, signal);
            if (!signal.aborted) spotify = status;
          } catch (reason) {
            if (!signal.aborted) {
              if (reason instanceof APIError && reason.status === 401) report(reason);
              else spotifyError = errorText(reason);
            }
          }
        }
      }
    } catch (reason) {
      if (!signal.aborted) failed(reason);
    } finally {
      if (!signal.aborted) busy = false;
    }
  }

  async function control(command: PlaybackCommand | 'volume.set') {
    if (!selected || !online || busy) return;
    if (command === 'volume.set' && (volume === undefined || !Number.isInteger(volume) || volume < 0 || volume > 100)) return;
    const signal = request();
    const id = selected;
    busy = true;
    error = '';
    notice = '';
    try {
      await client(key).playback(id, command, volume, signal);
      if (!signal.aborted) notice = 'Устройство подтвердило команду.';
      await readState(id, signal);
    } catch (reason) {
      if (!signal.aborted) failed(reason);
    } finally {
      if (!signal.aborted) busy = false;
    }
  }

  async function controlSpotify(command: SpotifyPlayback) {
    if (!selected || !online || busy || !spotify?.connected || !spotify.logged_in ||
        !spotify.available_actions.includes(command)) return;
    const signal = request();
    const id = selected;
    busy = true;
    spotifyError = '';
    notice = '';
    try {
      const api = client(key);
      await api.spotifyPlayback(id, command, signal);
      if (!signal.aborted) notice = 'Client отправил команду Soloist.';
      const status = await api.spotifyStatus(id, signal);
      if (!signal.aborted) spotify = status;
    } catch (reason) {
      if (!signal.aborted) {
        if (reason instanceof APIError && reason.status === 401) report(reason);
        else spotifyError = errorText(reason);
      }
    } finally {
      if (!signal.aborted) busy = false;
    }
  }

  onMount(() => {
    void refresh();
    return () => active?.abort();
  });
</script>

<div class="heading">
  <h1>Музыка</h1>
  <button class="button" onclick={() => refresh()} disabled={busy}><RefreshCw size={16} aria-hidden="true" /> Обновить</button>
</div>
{#if error}<p class="alert error" role="alert">{error}</p>{/if}
{#if notice}<p class="alert" role="status">{notice}</p>{/if}
<section class="card grid gap-3">
  <label for="music-device">Устройство</label>
  <select id="music-device" value={selected} disabled={!devices.length || busy} onchange={event => refresh(event.currentTarget.value)}>
    {#if !devices.length}<option value="">Нет устройств</option>{/if}
    {#each devices as device (device.id)}
      <option value={device.id}>{device.name || device.id}{device.online ? '' : ' (офлайн)'}</option>
    {/each}
  </select>
  {#if selected && snapshot}
    <div>
      <h2>{title || 'Трек не указан'}</h2>
      <p class="muted">{track?.artist || deviceState?.artist || 'Исполнитель не указан'}</p>
      <p class="muted">{track?.provider || deviceState?.provider || deviceState?.media_player || 'Источник не указан'}</p>
    </div>
    <p>{!online ? 'Устройство отключено.' : deviceState?.playing === true ? 'Воспроизводится' : deviceState?.playing === false ? 'Воспроизведение приостановлено или остановлено' : 'Состояние воспроизведения неизвестно'}</p>
    {#if deviceState?.muted !== undefined}
      <p><span class="badge" class:warn={deviceState.muted}>{deviceState.muted ? 'Динамик заглушён (Mute)' : 'Динамик активен'}</span></p>
    {/if}
    {#if online && current?.capabilities?.['audio.playback'] !== true}
      <p class="alert" role="status">Станция не поддерживает capability <code>audio.playback</code> — управление воспроизведением отключено.</p>
    {/if}
    <div class="actions" aria-label="Управление воспроизведением">
      {#each actions as [command, label]}
        <button class="button" disabled={busy || !online || current?.capabilities?.['audio.playback'] !== true} onclick={() => control(command)}>{label}</button>
      {/each}
    </div>
    {#if online && current?.capabilities?.['audio.volume'] !== true}
      <p class="alert" role="status">Станция не поддерживает capability <code>audio.volume</code> — управление громкостью отключено.</p>
    {/if}
    <form class="actions" onsubmit={event => {event.preventDefault(); void control('volume.set');}}>
      <label for="music-volume">Громкость</label>
      <input id="music-volume" type="number" min="0" max="100" step="1" required bind:value={volume}
        disabled={busy || !online || deviceState?.volume === undefined || current?.capabilities?.['audio.volume'] !== true} />
      <button class="button" disabled={busy || !online || deviceState?.volume === undefined || volume === undefined || current?.capabilities?.['audio.volume'] !== true}>Установить</button>
    </form>
  {/if}
  {#if busy}<p class="muted" role="status">Ожидание ответа…</p>{/if}
</section>
{#if selected}
  <MediaRadio
    {key}
    deviceId={selected}
    {online}
    canPlay={current?.capabilities?.['audio.playback'] === true}
    {report}
    onPlayed={() => void refresh(selected)}
  />
{/if}
{#if spotify || spotifyError}
  <section class="card grid gap-2 mt-4" aria-label="Spotify Soloist">
    <h2>Spotify Soloist</h2>
    {#if spotifyError}<p class="error" role="alert">{spotifyError}</p>{/if}
    {#if spotify}
      <p>{!spotify.connected ? 'WebSocket отключён' : spotify.logged_in ? 'Connect авторизован' : 'WebSocket подключён, ожидается авторизация Connect'}</p>
      {#if spotify.runtime}
        <p>{runtimeLabels[spotify.runtime.state] ?? spotify.runtime.state}{spotify.runtime.pid ? ' · PID ' + spotify.runtime.pid : ''}</p>
        <p class="muted">Перезапусков {spotify.runtime.restarts}{spotify.runtime.last_exit === undefined ? '' : ' · Код выхода ' + spotify.runtime.last_exit}</p>
      {/if}
      {#if spotify.title}<p>{spotify.title}{spotify.artist ? ' · ' + spotify.artist : ''}</p>{/if}
      {#if spotify.connected && spotify.logged_in}
        <p>{playbackLabels[spotify.status] ?? spotify.status}</p>
        <div class="actions" aria-label="Управление Spotify">
          {#each spotifyActions as [command,label]}
            {#if spotify.available_actions.includes(command)}
              <button class="button" disabled={busy || !online} onclick={() => controlSpotify(command)}>{label}</button>
            {/if}
          {/each}
        </div>
      {/if}
    {/if}
  </section>
{/if}
