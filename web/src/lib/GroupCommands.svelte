<script lang="ts">
  import {onMount} from 'svelte';
  import {BookmarkPlus, Layers, Play, Pause, RefreshCw, Send, Square, Trash2} from '@lucide/svelte';
  import {APIError, client, errorText} from './api';
  import type {BatchCommandResponse, Device, DeviceGroup, GroupMultiroomStatus} from './types';

  let {
    key,
    devices,
    report,
  }: {
    key: string;
    devices: Device[];
    report: (error: unknown) => void;
  } = $props();

  let selectedIds = $state<string[]>([]);
  let savedGroups = $state<DeviceGroup[]>([]);
  let activeGroupId = $state('');
  let newGroupName = $state('');
  let groupCommand = $state('playback.pause');
  let groupVolume = $state(30);
  let busy = $state(false);
  let error = $state('');
  let notice = $state('');
  let batchResponse = $state<BatchCommandResponse>();
  let mrMasterId = $state('');
  let mrExpPCM = $state(true);
  let mrEncryptPayload = $state(true);
  let mrPlayURL = $state('');
  let mrStatus = $state<GroupMultiroomStatus>();
  let active: AbortController | undefined;

  const groupActions: Array<[string, string]> = [
    ['playback.pause', 'Пауза воспроизведения (playback.pause)'],
    ['playback.play', 'Продолжить воспроизведение (playback.play)'],
    ['playback.stop', 'Стоп воспроизведения (playback.stop)'],
    ['volume.set', 'Установить громкость (%)'],
    ['mute_on', 'Выключить звук динамика'],
    ['mute_off', 'Включить звук динамика'],
    ['stop_ringing', 'Остановить звонящие будильники/таймеры'],
  ];

  async function loadGroups() {
    try {
      const list = await client(key).groups();
      savedGroups = list;
    } catch (err) {
      if (err instanceof APIError && err.status === 401) report(err);
    }
  }

  function toggleTarget(id: string) {
    activeGroupId = '';
    if (selectedIds.includes(id)) {
      selectedIds = selectedIds.filter(item => item !== id);
    } else {
      selectedIds = [...selectedIds, id];
    }
  }

  async function loadMultiroomStatus(groupId: string) {
    try {
      mrStatus = await client(key).groupMultiroom(groupId);
      if (mrStatus.session?.master_id) {
        mrMasterId = mrStatus.session.master_id;
        mrExpPCM = mrStatus.session.experimental_pcm;
        mrEncryptPayload = mrStatus.session.encrypt_payload;
      }
    } catch {
      mrStatus = undefined;
    }
  }

  function selectSavedGroup(g: DeviceGroup) {
    activeGroupId = g.id;
    selectedIds = [...g.device_ids];
    mrMasterId = g.device_ids[0] ?? '';
    batchResponse = undefined;
    notice = `Выбрана группа «${g.name}» (${g.device_ids.length} устр.).`;
    void loadMultiroomStatus(g.id);
  }

  function clearSelection() {
    selectedIds = [];
    activeGroupId = '';
    mrStatus = undefined;
    batchResponse = undefined;
    notice = '';
  }

  async function runMultiroomAction(fn: (api: ReturnType<typeof client>, groupId: string, s: AbortSignal) => Promise<void>, okMessage: string) {
    if (busy || !activeGroupId) return;
    active?.abort();
    active = new AbortController();
    const signal = active.signal;
    busy = true;
    error = '';
    notice = '';
    try {
      await fn(client(key), activeGroupId, signal);
      if (!signal.aborted) {
        await loadMultiroomStatus(activeGroupId);
        notice = okMessage;
      }
    } catch (err) {
      if (signal.aborted) return;
      if (err instanceof APIError && err.status === 401) report(err);
      else error = errorText(err);
    } finally {
      if (!signal.aborted) busy = false;
    }
  }

  async function saveGroup(e: SubmitEvent) {
    e.preventDefault();
    if (busy || !newGroupName.trim() || selectedIds.length === 0) return;
    active?.abort();
    active = new AbortController();
    const signal = active.signal;
    busy = true;
    error = '';
    notice = '';
    try {
      const created = await client(key).createGroup(
        {name: newGroupName.trim(), device_ids: selectedIds},
        signal,
      );
      if (!signal.aborted) {
        savedGroups = [...savedGroups.filter(item => item.id !== created.id), created];
        activeGroupId = created.id;
        newGroupName = '';
        notice = `Группа «${created.name}» сохранена.`;
      }
    } catch (err) {
      if (signal.aborted) return;
      if (err instanceof APIError && err.status === 401) report(err);
      else error = errorText(err);
    } finally {
      if (!signal.aborted) busy = false;
    }
  }

  async function removeSavedGroup(id: string) {
    if (busy) return;
    active?.abort();
    active = new AbortController();
    const signal = active.signal;
    busy = true;
    error = '';
    notice = '';
    try {
      await client(key).deleteGroup(id, signal);
      if (!signal.aborted) {
        savedGroups = savedGroups.filter(item => item.id !== id);
        if (activeGroupId === id) activeGroupId = '';
        notice = 'Группа удалена.';
      }
    } catch (err) {
      if (signal.aborted) return;
      if (err instanceof APIError && err.status === 401) report(err);
      else error = errorText(err);
    } finally {
      if (!signal.aborted) busy = false;
    }
  }

  async function pruneOffline() {
    if (busy || !activeGroupId) return;
    active?.abort();
    active = new AbortController();
    const signal = active.signal;
    busy = true;
    error = '';
    notice = '';
    try {
      const res = await client(key).pruneGroupOffline(activeGroupId, signal);
      if (!signal.aborted) {
        savedGroups = savedGroups.map(g => g.id === res.group.id ? res.group : g);
        selectedIds = [...res.group.device_ids];
        notice = res.pruned_ids?.length
          ? `Удалены офлайн-устройства: ${res.pruned_ids.join(', ')}`
          : 'Все участники группы онлайн.';
      }
    } catch (err) {
      if (signal.aborted) return;
      if (err instanceof APIError && err.status === 401) report(err);
      else error = errorText(err);
    } finally {
      if (!signal.aborted) busy = false;
    }
  }

  async function runGroup(e: SubmitEvent) {
    e.preventDefault();
    if (busy || selectedIds.length === 0) return;
    active?.abort();
    active = new AbortController();
    const signal = active.signal;
    busy = true;
    error = '';
    batchResponse = undefined;

    let cmd = groupCommand;
    let payload: Record<string, unknown> = {};
    if (cmd === 'volume.set') {
      payload = {volume: Math.max(0, Math.min(100, Math.round(groupVolume)))};
    } else if (cmd === 'mute_on') {
      cmd = 'audio.setMute';
      payload = {muted: true};
    } else if (cmd === 'mute_off') {
      cmd = 'audio.setMute';
      payload = {muted: false};
    } else if (cmd === 'stop_ringing') {
      cmd = 'timers.control';
      payload = {action: 'stop_ringing'};
    }

    try {
      const api = client(key);
      const res = activeGroupId
        ? await api.groupCommand(activeGroupId, cmd, payload, undefined, signal)
        : await api.batchCommand(selectedIds, cmd, payload, undefined, signal);
      if (!signal.aborted) {
        batchResponse = res;
      }
    } catch (err) {
      if (signal.aborted) return;
      if (err instanceof APIError && err.status === 401) report(err);
      else error = errorText(err);
    } finally {
      if (!signal.aborted) busy = false;
    }
  }

  onMount(() => {
    void loadGroups();
    return () => active?.abort();
  });
</script>

{#if devices.length}
  <section class="card grid gap-3" style="margin-top:16px">
    <div class="plugin-heading">
      <div>
        <h2><Layers size={17} aria-hidden="true" /> Групповые команды (opt-in)</h2>
        <small class="muted">Команда отправляется только явно выбранным колонкам или сохранённой группе (без авто-вещания на все устройства).</small>
      </div>
      {#if selectedIds.length}
        <span class="actions">
          {#if activeGroupId}
            <button type="button" class="button" disabled={busy} onclick={() => void pruneOffline()}>
              Убрать офлайн
            </button>
          {/if}
          <button type="button" class="button" disabled={busy} onclick={clearSelection}>
            Сбросить ({selectedIds.length})
          </button>
        </span>
      {/if}
    </div>

    {#if error}<p class="alert error" role="alert">{error}</p>{/if}
    {#if notice}<p class="alert" role="status">{notice}</p>{/if}

    {#if savedGroups.length}
      <div class="actions" role="group" aria-label="Сохранённые группы">
        {#each savedGroups as grp (grp.id)}
          <span class="actions">
            <button
              type="button"
              class="button"
              aria-pressed={activeGroupId === grp.id}
              disabled={busy}
              onclick={() => selectSavedGroup(grp)}
            >
              {grp.name} ({grp.online_count}/{grp.member_count})
            </button>
            <button
              type="button"
              class="button danger"
              aria-label={`Удалить группу ${grp.name}`}
              disabled={busy}
              onclick={() => void removeSavedGroup(grp.id)}
            >
              <Trash2 size={13} aria-hidden="true" />
            </button>
          </span>
        {/each}
      </div>
    {/if}

    <div class="actions" role="group" aria-label="Выбор целевых устройств">
      {#each devices as dev (dev.id)}
        <button
          type="button"
          class="button"
          aria-pressed={selectedIds.includes(dev.id)}
          disabled={busy}
          onclick={() => toggleTarget(dev.id)}
        >
          {dev.name || dev.id} ({dev.online ? 'онлайн' : 'офлайн'})
        </button>
      {/each}
    </div>

    <form class="actions" onsubmit={saveGroup}>
      <input
        aria-label="Название новой группы устройств"
        type="text"
        placeholder="Сохранить выбор как группу..."
        bind:value={newGroupName}
        disabled={busy || selectedIds.length === 0}
      />
      <button class="button" disabled={busy || selectedIds.length === 0 || !newGroupName.trim()}>
        <BookmarkPlus size={14} aria-hidden="true" /> Сохранить группу
      </button>
    </form>

    <form class="actions" onsubmit={runGroup}>
      <label for="group-cmd">Команда</label>
      <select id="group-cmd" bind:value={groupCommand} disabled={busy}>
        {#each groupActions as [val, label]}
          <option value={val}>{label}</option>
        {/each}
      </select>
      {#if groupCommand === 'volume.set'}
        <label for="group-vol">%</label>
        <input id="group-vol" type="number" min="0" max="100" step="1" bind:value={groupVolume} disabled={busy} />
      {/if}
      <button class="button primary" disabled={busy || selectedIds.length === 0}>
        <Send size={14} aria-hidden="true" /> Выполнить для {selectedIds.length} устр.
      </button>
    </form>

    {#if batchResponse}
      {#if batchResponse.summary}
        <p class="alert" role="status">
          Выполнено {batchResponse.summary.succeeded}/{batchResponse.summary.total} ·
          офлайн пропущено: {batchResponse.summary.skipped_offline} ·
          не поддержано: {batchResponse.summary.skipped_unsupported}
        </p>
      {/if}
      <div class="events" style="margin-top:0">
        <ul>
          {#each batchResponse.results as row (row.device_id)}
            <li>
              <span><strong>{row.device_id}</strong> · {row.status}</span>
              <small>{row.error || row.error_code || (row.request_id ? `req ${row.request_id}` : `HTTP ${row.http_status}`)}</small>
            </li>
          {/each}
        </ul>
      </div>
    {/if}

    {#if activeGroupId && selectedIds.length >= 2}
      <div class="grid gap-3" style="border-top:1px solid var(--border);padding-top:12px">
        <div class="plugin-heading">
          <div>
            <h3>Multiroom синхронизация (EXPERIMENTAL · HW не проверено)</h3>
            <small class="muted">Поддерживается только MediaPlayer/Radio поток; Spotify Connect и захват Bluetooth не поддерживаются (Unsupported).</small>
          </div>
          <button type="button" class="button" disabled={busy} onclick={() => void loadMultiroomStatus(activeGroupId)}>
            <RefreshCw size={14} aria-hidden="true" /> Телеметрия
          </button>
        </div>

        <div class="actions">
          <label for="mr-master">Master</label>
          <select id="mr-master" bind:value={mrMasterId} disabled={busy}>
            {#each selectedIds as id (id)}
              <option value={id}>{id}</option>
            {/each}
          </select>
          <label><input type="checkbox" bind:checked={mrExpPCM} disabled={busy} /> PCM bridge</label>
          <label><input type="checkbox" bind:checked={mrEncryptPayload} disabled={busy} /> AES-256-GCM</label>
          <button
            type="button"
            class="button primary"
            disabled={busy || !mrMasterId}
            onclick={() => void runMultiroomAction(
              async (api, gid, s) => {
                await api.configureGroupMultiroom(gid, {
                  master_id: mrMasterId,
                  slave_ids: selectedIds.filter(id => id !== mrMasterId),
                  experimental_pcm: mrExpPCM,
                  encrypt_payload: mrEncryptPayload,
                }, s);
              },
              `Multiroom сессия настроена (master=${mrMasterId}, AES-256-GCM=${mrEncryptPayload ? 'да' : 'нет'}).`,
            )}
          >
            Задать Master/Slaves
          </button>
        </div>

        <form class="actions" onsubmit={e => {
          e.preventDefault();
          void runMultiroomAction(
            async (api, gid, s) => {
              await api.playGroupMultiroom(gid, mrPlayURL.trim() ? {url: mrPlayURL.trim()} : {}, s);
            },
            'Воспроизведение в группе запущено.',
          );
        }}>
          <input aria-label="URL потока или радио для Multiroom" type="url" placeholder="http(s)://... поток для MediaPlayer" bind:value={mrPlayURL} disabled={busy} />
          <button class="button" disabled={busy}><Play size={14} aria-hidden="true" /> Играть</button>
          <button type="button" class="button" disabled={busy} onclick={() => void runMultiroomAction(async (api, gid, s) => { await api.pauseGroupMultiroom(gid, s); }, 'Multiroom на паузе.')}>
            <Pause size={14} aria-hidden="true" /> Пауза
          </button>
          <button type="button" class="button danger" disabled={busy} onclick={() => void runMultiroomAction(async (api, gid, s) => { await api.stopGroupMultiroom(gid, s); }, 'Multiroom остановлен и сброшен.')}>
            <Square size={14} aria-hidden="true" /> Стоп
          </button>
        </form>

        {#if mrStatus}
          <small class="muted">
            Статус: {mrStatus.active && mrStatus.session ? `активна (${mrStatus.session.session_id}, master=${mrStatus.session.master_id}, шифрование=${mrStatus.session.encrypt_payload ? 'AES-256-GCM' : 'нет'})` : 'не настроена'}
          </small>
          <div class="events" style="margin-top:0">
            <ul>
              {#each mrStatus.members as m (m.device_id)}
                <li>
                  <span><strong>{m.name || m.device_id}</strong> · роль={m.role} · cap={m.multiroom_capable ? 'да' : 'нет'}</span>
                  <small>enc={m.payload_encrypted ? 'AES-256-GCM' : 'нет'} · sync={m.sync_converged ? 'ок' : 'нет'}{m.sync_offset_us ? ` (${m.sync_offset_us} мкс)` : ''}{m.pcm_frames_sent ? ` · frames=${m.pcm_frames_sent}` : ''}</small>
                </li>
              {/each}
            </ul>
          </div>
        {/if}
      </div>
    {/if}
  </section>
{/if}
