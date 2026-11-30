<script lang="ts">
  import {onMount} from 'svelte';
  import {Mic, RefreshCw} from '@lucide/svelte';
  import {APIError, client, errorText} from './api';
  import SettingForm from './SettingForm.svelte';
  import {formatBatteryState, formatSpeechTelemetry, formatVoiceTurnTelemetry} from './telemetry';
  import type {
    ASRCapabilities, Device, DeviceState, Scalar, SkillsStatus, Snapshot, SpeechHealthResponse, TTSCapabilities,
  } from './types';

  let {key, report}: {key: string; report: (error: unknown) => void} = $props();
  let devices = $state<Device[]>([]);
  let selected = $state('');
  let deviceState = $state<DeviceState>();
  let snapshot = $state<Snapshot>();
  let snapshotEpoch = $state(0);
  let asr = $state<ASRCapabilities>();
  let asrStatus = $state('');
  let tts = $state<TTSCapabilities>();
  let ttsStatus = $state('');
  let speechHealth = $state<SpeechHealthResponse>();
  let skillsState = $state<SkillsStatus>();
  let shopInput = $state('');
  let noteInput = $state('');
  let phraseTrigger = $state('');
  let phraseReply = $state('');
  let busy = $state(false);
  let saving = $state(false);
  let notice = $state('');
  let error = $state('');
  let settingsNotice = $state('');
  let active: AbortController | undefined;

  const current = $derived(devices.find(device => device.id === selected));
  const extra = $derived(deviceState?.state?.extra);
  const voiceSettings = $derived(
    (snapshot?.settings ?? []).filter(item =>
      item.id.startsWith('spotter.') || item.id.startsWith('voice.') ||
      item.id.startsWith('assistant.') || item.id.startsWith('alice.') ||
      item.id.startsWith('wakeword.') || item.id.startsWith('media.') ||
      item.id.startsWith('plugins.skills.') || item.id.startsWith('plugins.media.'),
    ),
  );
  const batteryText = $derived(formatBatteryState(deviceState?.state));
  const voiceTurnText = $derived(formatVoiceTurnTelemetry(extra));
  const voiceProfiles = [
    {id: 'local-fast', label: 'Local Fast (Vosk + Piper)', mode: 'local_commands', ttsPolicy: 'gateway', backendHint: 'vosk_local', config: 'client-local-fast.yaml'},
    {id: 'local-whisper-cpu', label: 'Local Whisper CPU + Piper', mode: 'local_commands', ttsPolicy: 'gateway', backendHint: 'whisper_cpp', config: 'client-local-whisper-cpu.yaml'},
    {id: 'local-whisper-gpu', label: 'Local Whisper GPU CUDA + Piper', mode: 'local_commands', ttsPolicy: 'gateway', backendHint: 'whisper_cpp', config: 'client-local-whisper-gpu.yaml'},
    {id: 'original-alice', label: 'Original Alice (UniProxy)', mode: 'original_alice', ttsPolicy: 'none', backendHint: 'uniproxy', config: 'client-original-alice.yaml'},
    {id: 'custom-ai', label: 'Custom AI Gateway', mode: 'custom_ai', ttsPolicy: 'gateway', backendHint: 'ai', config: 'client-custom-ai.yaml'},
  ] as const;

  function canApplyMode(mode: string): boolean {
    const setting = snapshot?.settings.find(item => item.id === 'assistant.mode');
    return !!setting && setting.writable && (!setting.options?.length || setting.options.includes(mode));
  }

  async function applyProfilePreset(mode: string, ttsPolicy: string, label: string) {
    if (!selected || !snapshot || !active || saving) return;
    saving = true;
    error = '';
    notice = '';
    try {
      const api = client(key);
      const {signal} = active;
      let rev = snapshot.revision;
      if (canApplyMode(mode)) {
        const r1 = await api.apply(selected, rev, 'assistant.mode', mode, signal);
        rev = r1.revision;
      }
      const ttsSet = snapshot.settings.find(item => item.id === 'assistant.tts_policy');
      if (ttsSet?.writable) {
        await api.apply(selected, rev, 'assistant.tts_policy', ttsPolicy, signal);
      }
      const snap = await api.settings(selected, signal);
      if (!signal.aborted) {
        snapshot = snap;
        snapshotEpoch++;
        notice = `Профиль «${label}» (assistant.mode=${mode}) применён.`;
      }
    } catch (err) {
      if (err instanceof APIError && err.status === 401) report(err);
      else error = errorText(err);
    } finally {
      saving = false;
    }
  }

  function request() {
    active?.abort();
    active = new AbortController();
    return active.signal;
  }

  function hasCap(cap: string): boolean {
    return current?.capabilities?.[cap] === true;
  }

  async function refresh(id?: string) {
    const signal = request();
    busy = true;
    error = '';
    notice = '';
    settingsNotice = '';
    try {
      const api = client(key);
      if (id === undefined) {
        const [list, asrRes, ttsRes, healthRes] = await Promise.all([
          api.devices(signal),
          api.asrCapabilities(signal).then(value => ({value, err: undefined})).catch(err => ({value: undefined, err})),
          api.ttsCapabilities(signal).then(value => ({value, err: undefined})).catch(err => ({value: undefined, err})),
          api.speechHealth(signal).then(value => ({value, err: undefined})).catch(() => ({value: undefined, err: undefined})),
        ]);
        if (signal.aborted) return;
        devices = list;
        asr = asrRes.value;
        asrStatus = asrRes.err ? errorText(asrRes.err) : '';
        tts = ttsRes.value;
        ttsStatus = ttsRes.err ? errorText(ttsRes.err) : '';
        speechHealth = healthRes.value;
        id = list.some(device => device.id === selected) ? selected : (list.find(device => device.online) ?? list[0])?.id;
      }
      selected = id ?? '';
      snapshot = undefined;
      deviceState = undefined;
      if (!id) return;

      const stateRes = await api.state(id, signal);
      if (signal.aborted) return;
      deviceState = stateRes;
      const target = devices.find(device => device.id === id);
      if (target?.online && target.capabilities?.['settings.v1.get']) {
        try {
          const snap = await api.settings(id, signal);
          if (signal.aborted) return;
          snapshot = snap;
          snapshotEpoch++;
          if (snap.plugins.some(p => p.id === 'skills' && p.commands.includes('skills.status'))) {
            skillsState = await api.skillsStatus(id, signal).catch(() => undefined);
          } else {
            skillsState = undefined;
          }
        } catch (err) {
          if (signal.aborted) return;
          if (err instanceof APIError && err.status === 401) throw err;
          settingsNotice = errorText(err);
        }
      } else {
        settingsNotice = target?.online
          ? 'Клиент не поддерживает удалённые настройки Wire (settings.v1.get).'
          : 'Устройство офлайн.';
      }
    } catch (err) {
      if (signal.aborted) return;
      if (err instanceof APIError && err.status === 401) report(err);
      else error = errorText(err);
    } finally {
      if (!signal.aborted) busy = false;
    }
  }

  async function save(id: string, value: Scalar) {
    if (!selected || !snapshot || !active || saving) return;
    const api = client(key);
    const {signal} = active;
    saving = true;
    notice = '';
    error = '';
    try {
      const result = await api.apply(selected, snapshot.revision, id, value, signal);
      if (!signal.aborted) notice = result.pending_restart ? 'Сохранено. Ожидается перезапуск.' : 'Параметр голоса/Spotter применён.';
      const snap = await api.settings(selected, signal);
      if (!signal.aborted) {
        snapshot = snap;
        snapshotEpoch++;
      }
    } catch (err) {
      if (signal.aborted) return;
      if (err instanceof APIError && err.status === 401) report(err);
      else error = errorText(err);
    } finally {
      if (!signal.aborted) saving = false;
    }
  }

  async function addShopItem(e: SubmitEvent) {
    e.preventDefault();
    if (!selected || !shopInput.trim() || saving) return;
    saving = true;
    try {
      await client(key).skillsShopping(selected, 'add', shopInput.trim());
      shopInput = '';
      skillsState = await client(key).skillsStatus(selected);
    } catch (err) {
      if (err instanceof APIError && err.status === 401) report(err);
      else error = errorText(err);
    } finally {
      saving = false;
    }
  }

  async function addNoteItem(e: SubmitEvent) {
    e.preventDefault();
    if (!selected || !noteInput.trim() || saving) return;
    saving = true;
    try {
      await client(key).skillsNotes(selected, 'add', noteInput.trim());
      noteInput = '';
      skillsState = await client(key).skillsStatus(selected);
    } catch (err) {
      if (err instanceof APIError && err.status === 401) report(err);
      else error = errorText(err);
    } finally {
      saving = false;
    }
  }

  async function addCustomPhrase(e: SubmitEvent) {
    e.preventDefault();
    if (!selected || !phraseTrigger.trim() || !phraseReply.trim() || saving) return;
    saving = true;
    try {
      await client(key).skillsPhrases(selected, 'set', phraseTrigger.trim(), phraseReply.trim());
      phraseTrigger = '';
      phraseReply = '';
      skillsState = await client(key).skillsStatus(selected);
    } catch (err) {
      if (err instanceof APIError && err.status === 401) report(err);
      else error = errorText(err);
    } finally {
      saving = false;
    }
  }

  onMount(() => {
    void refresh();
    return () => active?.abort();
  });
</script>

<div class="heading">
  <div><h1>Голос и Spotter</h1><p class="muted">Состояние речевого тракта сервера (ASR/TTS), AEC, Mic Mute и runtime-настройки станций.</p></div>
  <button class="button" onclick={() => refresh()} disabled={busy || saving}><RefreshCw size={16} aria-hidden="true" /> Обновить</button>
</div>

{#if error}<p class="alert error" role="alert">{error}</p>{/if}
{#if notice}<p class="alert" role="status">{notice}</p>{/if}

<div class="hw-stack">
  <div class="stats">
    <section class="card">
      <p>Серверный ASR</p>
      <strong>{speechHealth?.asr ? (speechHealth.asr.available ? 'Доступен' : speechHealth.asr.configured ? 'Недоступен' : 'Отключён') : asr ? (asr.recognize ? 'Настроен' : 'Выключен') : 'Неизвестно'}</strong>
      <small>{asr ? `Формат: ${asr.format}${asr.backend ? ` · backend: ${asr.backend}` : ''}${speechHealth?.asr?.status ? ` · health: ${speechHealth.asr.status}` : ''}${asr.streaming ? ' · stream: да' : ' · stream: нет'}${asr.streaming_partials ? ' · partials: да' : ' · partials: нет'}${asr.max_audio_bytes ? ` · до ${Math.round(asr.max_audio_bytes / 1024)} KiB` : ''}${asr.model ? ` · ${asr.model}` : ''}${asr.language ? ` (${asr.language})` : ''}${asr.default_profile ? ` · профиль: ${asr.default_profile}` : ''}` : (asrStatus || 'Ожидание ответа сервера')}</small>
      {#if asr?.recognize}<small class="muted">{formatSpeechTelemetry(asr.telemetry)}</small>{/if}
    </section>
    <section class="card">
      <p>Серверный TTS</p>
      <strong>{speechHealth?.tts ? (speechHealth.tts.available ? 'Доступен' : speechHealth.tts.configured ? 'Недоступен' : 'Отключён') : tts ? (tts.synthesize ? 'Настроен' : 'Выключен') : 'Неизвестно'}</strong>
      <small>{tts ? `Форматы: ${tts.formats.join(', ')}${speechHealth?.tts?.status ? ` · health: ${speechHealth.tts.status}` : ''}${tts.streaming ? ' · streaming: да' : ' · streaming: нет'}${tts.model ? ` · ${tts.model}` : ''}${tts.voice ? ` (${tts.voice})` : ''}${tts.default_profile ? ` · профиль: ${tts.default_profile}` : ''}` : (ttsStatus || 'Ожидание ответа сервера')}</small>
      {#if tts?.synthesize}<small class="muted">{formatSpeechTelemetry(tts.telemetry)}</small>{/if}
    </section>
  </div>

  {#if devices.length}
    <section class="card grid gap-3">
      <div class="plugin-heading">
        <h2><Mic size={17} aria-hidden="true" /> Станция и телеметрия тракта</h2>
        <select aria-label="Станция для настройки голоса" value={selected} disabled={busy || saving} onchange={event => void refresh(event.currentTarget.value)}>
          {#each devices as item (item.id)}
            <option value={item.id}>{item.name || item.id} ({item.model || item.platform || item.id})</option>
          {/each}
        </select>
      </div>
      {#if current}
        <div class="caps-grid">
          <span class="badge" class:online={current.online} class:warn={!current.online}>{current.online ? 'Онлайн' : 'Офлайн'}</span>
          <span class="badge" class:online={hasCap('audio.capture')} class:warn={!hasCap('audio.capture')}>audio.capture: {hasCap('audio.capture') ? 'да' : 'нет'}</span>
          <span class="badge" class:online={hasCap('audio.aec_reference')} class:warn={!hasCap('audio.aec_reference')}>audio.aec_reference: {hasCap('audio.aec_reference') ? 'да' : 'нет'}</span>
          <span class="badge" class:online={hasCap('input.mic_switch')} class:warn={!hasCap('input.mic_switch')}>input.mic_switch: {hasCap('input.mic_switch') ? 'да' : 'нет'}</span>
        </div>
        <div class="device-meta" style="margin-bottom:0">
          <p>Аппаратный Mic Mute <strong>{extra?.mic_muted === 'true' ? 'Mute' : extra?.mic_muted === 'false' ? 'Активен' : 'Неизвестно'}</strong></p>
          <p>Эхоподавление (AEC) <strong>{extra?.aec_active === 'true' ? 'Активен' : extra?.aec_active === 'false' ? 'Выкл' : '—'}</strong></p>
          <p>Голос / ASR / TTS <strong>{[extra?.voice_provider, extra?.assistant_mode, extra?.asr_provider, extra?.tts_provider].filter(Boolean).join(' / ') || '—'}</strong></p>
          {#if voiceTurnText}<p>Последний голосовой ход (8 стадий) <strong>{voiceTurnText}</strong></p>{/if}
          {#if batteryText !== '—'}<p>Батарея <strong>{batteryText}</strong></p>{/if}
          {#if extra?.multiroom_role}
            <p>Multiroom (experimental) <strong>{extra.multiroom_role} · PCM bridge: {extra.multiroom_pcm_bridge === 'true' ? 'да' : 'нет'} · {extra.multiroom_payload_encrypted === 'true' ? 'AES-256-GCM' : 'plaintext'} · HW: не проверено</strong></p>
          {/if}
          <p>Модель / платформа <strong>{current.model || current.platform || '—'}</strong></p>
          {#if extra?.yass_sdk_version}<p>YASS SDK <strong>{extra.yass_sdk_version}</strong></p>{/if}
        </div>
        <div class="actions" role="group" aria-label="Готовые голосовые профили">
          {#each voiceProfiles as p (p.id)}
            <button
              type="button"
              class="button"
              aria-pressed={extra?.assistant_mode === p.mode}
              disabled={saving || busy || !canApplyMode(p.mode)}
              title={`Конфиг: deployments/voice-profiles/${p.config}`}
              onclick={() => void applyProfilePreset(p.mode, p.ttsPolicy, p.label)}
            >
              {p.label}
            </button>
          {/each}
        </div>
        <small class="muted">Статические YAML-профили для полной изоляции без облака: <code>deployments/voice-profiles/</code> (Local Intent работает без LLM).</small>
      {/if}
    </section>

    <section class="card settings-list">
      <h2>Настройки Spotter и голосового ассистента</h2>
      {#if settingsNotice}<p class="alert" role="status">{settingsNotice}</p>{/if}
      {#if snapshot}
        {#key snapshotEpoch}
          {#each voiceSettings as setting (setting.id)}
            <SettingForm {setting} busy={saving || busy} {save} />
          {:else}<p class="muted">Голосовые настройки не объявлены этим клиентом.</p>{/each}
        {/key}
      {/if}
    </section>

    {#if skillsState}
      <section class="card grid gap-3">
        <div class="plugin-heading">
          <h2>Встроенные навыки: покупки, заметки и фразы</h2>
          <span class="badge">погода: {skillsState.weather.enabled ? (skillsState.weather.city || 'вкл') : 'выкл'}</span>
        </div>
        <div class="grid gap-3">
          <form class="actions" onsubmit={addShopItem}>
            <input aria-label="Новый пункт покупок" type="text" placeholder="Добавить в список покупок..." bind:value={shopInput} disabled={saving} />
            <button class="button" disabled={saving || !shopInput.trim()}>Добавить покупку</button>
          </form>
          {#if skillsState.shopping.length}
            <small>Покупки ({skillsState.shopping.length}): {skillsState.shopping.map(x => x.text).join(', ')}</small>
          {/if}
          <form class="actions" onsubmit={addNoteItem}>
            <input aria-label="Новая заметка" type="text" placeholder="Новая заметка..." bind:value={noteInput} disabled={saving} />
            <button class="button" disabled={saving || !noteInput.trim()}>Сохранить заметку</button>
          </form>
          {#if skillsState.notes.length}
            <small>Заметки ({skillsState.notes.length}): {skillsState.notes.map(x => x.text).join(' · ')}</small>
          {/if}
          <form class="actions" onsubmit={addCustomPhrase}>
            <input aria-label="Триггер фразы" type="text" placeholder="Когда скажу..." bind:value={phraseTrigger} disabled={saving} />
            <input aria-label="Ответ колонки" type="text" placeholder="Отвечай..." bind:value={phraseReply} disabled={saving} />
            <button class="button" disabled={saving || !phraseTrigger.trim() || !phraseReply.trim()}>Задать фразу</button>
          </form>
          {#if skillsState.phrases.length}
            <small>Пользовательские фразы: {skillsState.phrases.map(x => `«${x.phrase}» → «${x.reply}»`).join('; ')}</small>
          {/if}
        </div>
      </section>
    {/if}

    {#if snapshot?.plugins.length}
      <section class="card grid gap-3">
        <h2>Плагины устройства и поддерживаемые команды</h2>
        <div class="grid gap-3">
          {#each snapshot.plugins as plugin (plugin.id)}
            <div class="card">
              <div class="plugin-heading"><strong>{plugin.name || plugin.id}</strong><span class="badge">{plugin.status}</span></div>
              <small>{plugin.id} · v{plugin.version} · команды: {plugin.commands.join(', ') || 'нет'}</small>
            </div>
          {/each}
        </div>
      </section>
    {/if}
  {:else if !busy}
    <p class="card muted">Нет зарегистрированных устройств для настройки голоса.</p>
  {/if}
</div>
