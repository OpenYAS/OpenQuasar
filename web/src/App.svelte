<script lang="ts">
  import { onMount } from 'svelte';
  import {
    Activity, AlarmClock, ArrowLeft, AudioLines, Bot, LayoutDashboard, MessageSquare,
    Mic, Music2, Puzzle, Radio, RefreshCw, Settings2, ShieldCheck, Users, Waypoints,
  } from '@lucide/svelte';
  import { APIError, client, errorText, sessionKey } from './lib/api';
  import SettingForm from './lib/SettingForm.svelte';
  import Music from './lib/Music.svelte';
  import VoiceSpotter from './lib/VoiceSpotter.svelte';
  import AlarmsTimers from './lib/AlarmsTimers.svelte';
  import AIWorkspace from './lib/AIWorkspace.svelte';
  import GroupCommands from './lib/GroupCommands.svelte';
  import ServerSystem from './lib/ServerSystem.svelte';
  import {editable} from './lib/settings';
  import {formatBatteryState} from './lib/telemetry';
  import type {
    AIModelInfo, AIProfile, AIProviderSummary, CommandHistoryRow, Device, DeviceState,
    DisplayClearMode, EventRow, LEDStateName, PlaybackCommand, Scalar, Snapshot, Stats,
  } from './lib/types';

  type Route =
    | {page:'dashboard'} | {page:'devices'} | {page:'device'; id:string}
    | {page:'music'} | {page:'voice'} | {page:'providers'}
    | {page:'profiles'} | {page:'chat'} | {page:'traces'}
    | {page:'plugins'} | {page:'events'} | {page:'settings'};
  type Theme = 'system'|'light'|'dark';
  let route = $state<Route>({page:'dashboard'});
  let theme = $state<Theme>('system');
  let key = $state('');
  let input = $state('');
  let active: AbortController | undefined;
  let loading = $state(false);
  let saving = $state(false);
  let problem = $state('');
  let notice = $state('');
  let settingsProblem = $state('');
  let aiProblem = $state('');
  let stats = $state<Stats>();
  let devices = $state<Device[]>([]);
  let events = $state<EventRow[]>([]);
  let providers = $state<AIProviderSummary[]>([]);
  let profiles = $state<AIProfile[]>([]);
  let providerModels = $state<Record<string, AIModelInfo[]>>({});
  let providerHealth = $state<Record<string, string>>({});
  let device = $state<Device>();
  let deviceState = $state<DeviceState>();
  let commandHistory = $state<CommandHistoryRow[]>([]);
  let snapshot = $state<Snapshot>();
  let snapshotEpoch = $state(0);
  let tab = $state<'settings'|'controls'|'timers'|'plugins'>('settings');
  let controlVolume = $state<number>(50);
  let ledColorHex = $state('#6432ff');
  let displayText = $state('12:34');
  const size = new Intl.NumberFormat('ru', {maximumFractionDigits:1});
  const hardwareCapabilities = [
    'audio.volume', 'audio.playback', 'audio.mute', 'audio.capture', 'audio.aec_reference',
    'input.mic_switch', 'input.buttons', 'led.rgb', 'led.ring', 'led.patterns', 'display.text',
    'device.timers', 'device.multiroom', 'system.stats',
  ];
  const ledStates: Array<[LEDStateName, string]> = [
    ['listening', 'Listening'], ['thinking', 'Thinking'], ['speaking', 'Speaking'],
    ['volume', 'Volume'], ['muted', 'Muted'], ['off', 'Выкл'],
  ];
  const playbackActions: Array<[PlaybackCommand, string]> = [
    ['playback.prev', 'Предыдущий'], ['playback.play', 'Играть'], ['playback.pause', 'Пауза'],
    ['playback.stop', 'Стоп'], ['playback.next', 'Следующий'],
  ];

  function readRoute(): Route {
    const hash = location.hash;
    if (hash === '#/devices') return {page:'devices'};
    if (hash === '#/music') return {page:'music'};
    if (hash === '#/voice') return {page:'voice'};
    if (hash === '#/providers') return {page:'providers'};
    if (hash === '#/profiles') return {page:'profiles'};
    if (hash === '#/chat') return {page:'chat'};
    if (hash === '#/traces') return {page:'traces'};
    if (hash === '#/plugins') return {page:'plugins'};
    if (hash === '#/events') return {page:'events'};
    if (hash === '#/settings') return {page:'settings'};
    if (hash.startsWith('#/devices/')) {
      try {
        const id = decodeURIComponent(hash.slice('#/devices/'.length));
        if (id) return {page:'device',id};
      } catch { /* Unknown hash uses the dashboard. */ }
    }
    return {page:'dashboard'};
  }

  function storeTheme(value: Theme) {
    theme = value;
    document.documentElement.dataset.theme = value;
    localStorage.setItem('oq_next_theme', value);
  }

  function resetData() {
    stats = undefined;
    devices = [];
    events = [];
    providers = [];
    profiles = [];
    providerModels = {};
    providerHealth = {};
    aiProblem = '';
    device = undefined;
    deviceState = undefined;
    commandHistory = [];
    snapshot = undefined;
    settingsProblem = '';
  }

  function hasCap(cap: string): boolean {
    return device?.capabilities?.[cap] === true;
  }

  function parseHexRGB(hex: string): [number, number, number] | undefined {
    const clean = hex.replace('#', '');
    if (clean.length !== 6) return undefined;
    const r = Number.parseInt(clean.slice(0, 2), 16);
    const g = Number.parseInt(clean.slice(2, 4), 16);
    const b = Number.parseInt(clean.slice(4, 6), 16);
    if (Number.isNaN(r) || Number.isNaN(g) || Number.isNaN(b)) return undefined;
    return [r, g, b];
  }

  function clearAuth(message = '') {
    active?.abort();
    key = '';
    input = '';
    loading = false;
    saving = false;
    notice = '';
    resetData();
    sessionStorage.removeItem(sessionKey);
    problem = message;
  }

  function report(error: unknown) {
    if (error instanceof APIError && error.status === 401) {
      clearAuth(errorText(error));
    } else {
      problem = errorText(error);
    }
  }

  async function readSettings(id: string, api: ReturnType<typeof client>, signal: AbortSignal) {
    try {
      const result = await api.settings(id, signal);
      if (signal.aborted) return;
      snapshot = result;
      snapshotEpoch++;
      settingsProblem = '';
    } catch (error) {
      if (signal.aborted) return;
      if (error instanceof APIError && error.status === 401) throw error;
      snapshot = undefined;
      settingsProblem = errorText(error);
    }
  }

  const selfManagedRoutes = new Set(['music', 'voice', 'profiles', 'chat', 'traces', 'plugins', 'settings']);

  async function load() {
    if (!key || selfManagedRoutes.has(route.page)) return;
    active?.abort();
    active = new AbortController();
    const {signal} = active;
    const destination = route;
    const api = client(key);
    loading = true;
    problem = '';
    aiProblem = '';
    try {
      if (destination.page === 'dashboard') {
        const [nextStats, nextEvents] = await Promise.all([api.stats(signal), api.events(signal)]);
        if (signal.aborted) return;
        stats = nextStats;
        events = nextEvents.slice(-8).reverse();
      } else if (destination.page === 'events') {
        const nextEvents = await api.events(signal);
        if (signal.aborted) return;
        events = [...nextEvents].reverse();
      } else if (destination.page === 'providers') {
        try {
          const [provRes, profRes] = await Promise.all([api.aiProviders(signal), api.aiProfiles(signal)]);
          if (signal.aborted) return;
          providers = provRes.providers ?? [];
          profiles = profRes.profiles ?? [];
        } catch (err) {
          if (signal.aborted) return;
          if (err instanceof APIError && err.status === 401) throw err;
          aiProblem = errorText(err);
        }
      } else if (destination.page === 'devices') {
        const result = await api.devices(signal);
        if (signal.aborted) return;
        devices = result;
      } else if (destination.page === 'device') {
        const [nextDevice, nextState] = await Promise.all([api.device(destination.id, signal), api.state(destination.id, signal)]);
        if (signal.aborted) return;
        device = nextDevice;
        deviceState = nextState;
        if (nextState.state?.volume !== undefined) controlVolume = nextState.state.volume;
        if (nextDevice.online && nextDevice.capabilities?.['settings.v1.get']) {
          await readSettings(destination.id, api, signal);
        } else {
          snapshot = undefined;
          settingsProblem = nextDevice.online ? 'Этот клиент не объявляет поддержку настроек Wire.' : 'Устройство отключено.';
          if (!nextDevice.capabilities?.['settings.v1.get'] && tab === 'settings') tab = 'controls';
        }
        try {
          const hist = await api.commands(destination.id, signal);
          if (!signal.aborted && Array.isArray(hist)) commandHistory = hist;
        } catch { /* Command history is optional diagnostics. */ }
      }
    } catch (error) {
      if (!signal.aborted) report(error);
    } finally {
      if (!signal.aborted) loading = false;
    }
  }

  function navigate() {
    active?.abort();
    loading = false;
    saving = false;
    resetData();
    notice = '';
    problem = '';
    tab = 'settings';
    route = readRoute();
    void load();
  }

  async function login(event: SubmitEvent) {
    event.preventDefault();
    if (loading || !input.trim()) return;
    const candidate = input.trim();
    input = '';
    active?.abort();
    active = new AbortController();
    const {signal} = active;
    loading = true;
    problem = '';
    try {
      await client(candidate).stats(signal);
      if (signal.aborted) return;
      sessionStorage.setItem(sessionKey, candidate);
      key = candidate;
      await load();
    } catch (error) {
      if (!signal.aborted) report(error);
    } finally {
      if (!signal.aborted) loading = false;
    }
  }

  async function save(id: string, value: Scalar) {
    if (route.page !== 'device' || !snapshot || !active || saving) return;
    const deviceID = route.id;
    const api = client(key);
    const {signal} = active;
    saving = true;
    notice = '';
    problem = '';
    try {
      const result = await api.apply(deviceID, snapshot.revision, id, value, signal);
      if (!signal.aborted) notice = result.pending_restart ? 'Сохранено. Ожидается перезапуск.' : 'Настройка применена.';
    } catch (error) {
      if (!signal.aborted) report(error);
    } finally {
      if (!signal.aborted) {
        try {
          await readSettings(deviceID, api, signal);
        } catch (error) {
          if (!signal.aborted) report(error);
        } finally {
          if (!signal.aborted) saving = false;
        }
      }
    }
  }

  async function runDeviceCommand(action: (api: ReturnType<typeof client>, id: string, signal: AbortSignal) => Promise<unknown>, okMsg: string) {
    if (route.page !== 'device' || !device || !active || saving) return;
    const deviceID = route.id;
    const api = client(key);
    const {signal} = active;
    saving = true;
    notice = '';
    problem = '';
    try {
      await action(api, deviceID, signal);
      if (!signal.aborted) {
        notice = okMsg;
        const [nextState, hist] = await Promise.all([
          api.state(deviceID, signal),
          api.commands(deviceID, signal).catch(() => undefined),
        ]);
        if (!signal.aborted) {
          deviceState = nextState;
          if (nextState.state?.volume !== undefined) controlVolume = nextState.state.volume;
          if (Array.isArray(hist)) commandHistory = hist;
        }
      }
    } catch (error) {
      if (!signal.aborted) report(error);
    } finally {
      if (!signal.aborted) saving = false;
    }
  }

  function applyLEDColor() {
    const rgb = parseHexRGB(ledColorHex);
    if (!rgb) return;
    void runDeviceCommand((api, id, s) => api.ledSetRGB(id, rgb[0], rgb[1], rgb[2], s), `Цвет LED RGB(${rgb.join(', ')}) установлен.`);
  }

  function applyDisplayText() {
    const text = displayText.trim();
    if (!text) return;
    void runDeviceCommand((api, id, s) => api.displaySetText(id, text, s), `Текст «${text}» выведен на дисплей.`);
  }

  function clearDisplayMode(mode: DisplayClearMode) {
    const label = mode === 'auto' ? 'Дисплей переключён в автоматический режим часов.' : 'Дисплей погашен.';
    void runDeviceCommand((api, id, s) => api.displayClear(id, mode, s), label);
  }

  async function refreshCurrentDeviceState() {
    if (route.page !== 'device' || !key) return;
    const id = route.id;
    const api = client(key);
    try {
      const [nextState, hist] = await Promise.all([api.state(id), api.commands(id).catch(() => undefined)]);
      deviceState = nextState;
      if (nextState.state?.volume !== undefined) controlVolume = nextState.state.volume;
      if (Array.isArray(hist)) commandHistory = hist;
    } catch { /* Non-fatal background refresh. */ }
  }

  async function checkProviderHealth(id: string) {
    if (!active || saving) return;
    const signal = active.signal;
    saving = true;
    notice = '';
    try {
      await client(key).aiProviderHealth(id, signal);
      if (!signal.aborted) providerHealth = {...providerHealth, [id]: 'Доступен (ok)'};
    } catch (err) {
      if (signal.aborted) return;
      if (err instanceof APIError && err.status === 401) report(err);
      else providerHealth = {...providerHealth, [id]: errorText(err)};
    } finally {
      if (!signal.aborted) saving = false;
    }
  }

  async function loadProviderModels(id: string) {
    if (!active || saving) return;
    const signal = active.signal;
    saving = true;
    problem = '';
    try {
      const res = await client(key).aiProviderModels(id, signal);
      if (!signal.aborted) providerModels = {...providerModels, [id]: res.models ?? []};
    } catch (err) {
      if (!signal.aborted) report(err);
    } finally {
      if (!signal.aborted) saving = false;
    }
  }

  onMount(() => {
    localStorage.removeItem(sessionKey);
    key = sessionStorage.getItem(sessionKey) ?? '';
    const saved = localStorage.getItem('oq_next_theme');
    storeTheme(saved === 'dark' || saved === 'light' ? saved : 'system');
    navigate();
    return () => active?.abort();
  });
</script>

<svelte:window onhashchange={navigate} />

{#if !key}
  <main class="login-page">
    <section class="card login">
      <div class="brand"><AudioLines size={25} aria-hidden="true" /> OpenQuasar</div>
      <h1>Вход в админ-панель</h1>
      <form class="grid gap-3" onsubmit={login}>
        <label for="admin-key">Ключ администратора</label>
        <input id="admin-key" type="password" bind:value={input} required autocomplete="off" />
        <button class="button primary" disabled={loading}>{loading ? 'Проверка…' : 'Войти'}</button>
      </form>
      {#if problem}<p role="alert" class="error">{problem}</p>{/if}
    </section>
  </main>
{:else}
  <div class="shell">
    <aside class="sidebar">
      <a class="brand" href="#/"><AudioLines size={24} aria-hidden="true" /> OpenQuasar</a>
      <nav aria-label="Основное меню">
        <a href="#/" aria-current={route.page === 'dashboard' ? 'page' : undefined}><LayoutDashboard size={17} aria-hidden="true" /> Обзор</a>
        <a href="#/devices" aria-current={route.page === 'devices' || route.page === 'device' ? 'page' : undefined}><Radio size={17} aria-hidden="true" /> Устройства</a>
        <a href="#/music" aria-current={route.page === 'music' ? 'page' : undefined}><Music2 size={17} aria-hidden="true" /> Музыка</a>
        <a href="#/voice" aria-current={route.page === 'voice' ? 'page' : undefined}><Mic size={17} aria-hidden="true" /> Голос и Spotter</a>
        <a href="#/providers" aria-current={route.page === 'providers' ? 'page' : undefined}><Bot size={17} aria-hidden="true" /> AI-провайдеры</a>
        <a href="#/profiles" aria-current={route.page === 'profiles' ? 'page' : undefined}><Users size={17} aria-hidden="true" /> Профили ИИ</a>
        <a href="#/chat" aria-current={route.page === 'chat' ? 'page' : undefined}><MessageSquare size={17} aria-hidden="true" /> AI-чат</a>
        <a href="#/traces" aria-current={route.page === 'traces' ? 'page' : undefined}><Waypoints size={17} aria-hidden="true" /> Трассировка</a>
        <a href="#/plugins" aria-current={route.page === 'plugins' ? 'page' : undefined}><Puzzle size={17} aria-hidden="true" /> Плагины сервера</a>
        <a href="#/events" aria-current={route.page === 'events' ? 'page' : undefined}><Activity size={17} aria-hidden="true" /> События</a>
        <a href="#/settings" aria-current={route.page === 'settings' ? 'page' : undefined}><Settings2 size={17} aria-hidden="true" /> Настройки сервера</a>
      </nav>
    </aside>
    <main class="workspace">
      <header class="topbar">
        <span class="connection"><ShieldCheck size={16} aria-hidden="true" /> Администрирование</span>
        <div class="actions">
          <select aria-label="Цветовая тема" value={theme} onchange={event => storeTheme(event.currentTarget.value as Theme)}>
            <option value="system">Системная тема</option><option value="light">Светлая</option><option value="dark">Тёмная</option>
          </select>
          <button class="button" onclick={() => clearAuth()}>Выйти</button>
        </div>
      </header>

      {#if problem}<p class="alert error" role="alert">{problem}</p>{/if}
      {#if notice}<p class="alert" role="status">{notice}</p>{/if}
      {#if route.page === 'dashboard'}
        <div class="heading">
          <div><h1>Обзор</h1><p class="muted">Состояние OpenQuasar Server и подключённых устройств.</p></div>
          <button class="button" onclick={load} disabled={loading}><RefreshCw size={16} aria-hidden="true" /> Обновить</button>
        </div>
        {#if stats}
          <div class="stats">
            <section class="card"><p>Устройства онлайн</p><strong>{stats.devices_online} / {stats.devices_total}</strong><small>Wire v{stats.wire_version}</small></section>
            <section class="card"><p>Сеансы WebSocket</p><strong>{stats.ws_sessions}</strong><small>{stats.goroutines} горутин</small></section>
            <section class="card"><p>Память Go heap</p><strong>{size.format(stats.mem_alloc_mb)} MiB</strong><small>Выделено объектам Go</small></section>
            <section class="card"><p>AI Gateway</p><strong>{stats.ai_enabled ? 'Включён' : 'Выключен'}</strong><small>{stats.server_version || 'Версия не указана'}</small></section>
          </div>
          <section class="card events">
            <h2><Activity size={17} aria-hidden="true" /> Последние события</h2>
            {#if events.length}
              <ul>{#each events as event (event.seq)}<li><span>{event.type}</span><small>{event.device_id || 'Server'}</small></li>{/each}</ul>
            {:else}<p class="muted">Событий пока нет.</p>{/if}
          </section>
        {/if}
      {:else if route.page === 'devices'}
        <div class="heading">
          <div><h1>Устройства</h1><p class="muted">Подключение, версия и настройки OpenQuasar Client.</p></div>
          <button class="button" onclick={load} disabled={loading}><RefreshCw size={16} aria-hidden="true" /> Обновить</button>
        </div>
        {#if !devices.length && !loading && !problem}<p class="card muted">Устройства ещё не зарегистрированы.</p>{/if}
        <div class="device-grid">
          {#each devices as item (item.id)}
            <a class="card device-item" href={'#/devices/' + encodeURIComponent(item.id)}>
              <span class="badge" class:online={item.online}>{item.online ? 'Онлайн' : 'Офлайн'}</span>
              <h2>{item.name || item.id}</h2><p class="muted">{item.model || item.platform || item.id}</p>
              {#if item.firmware}<small>Client {item.firmware}</small>{/if}
            </a>
          {/each}
        </div>
        <GroupCommands {key} {devices} {report} />
      {:else if route.page === 'music'}
        <Music {key} {report} />
      {:else if route.page === 'voice'}
        <VoiceSpotter {key} {report} />
      {:else if route.page === 'profiles' || route.page === 'chat' || route.page === 'traces'}
        <AIWorkspace {key} mode={route.page} {report} />
      {:else if route.page === 'plugins' || route.page === 'settings'}
        <ServerSystem {key} mode={route.page} {report} />
      {:else if route.page === 'providers'}
        <div class="heading">
          <div><h1>AI-провайдеры и профили</h1><p class="muted">Проверка доступности LLM-провайдеров, список моделей и маршрутизация ассистента.</p></div>
          <button class="button" onclick={load} disabled={loading || saving}><RefreshCw size={16} aria-hidden="true" /> Обновить</button>
        </div>
        {#if aiProblem}<p class="alert" role="status">{aiProblem}</p>{/if}
        <div class="hw-stack">
          <section class="card grid gap-3">
            <h2>Настроенные провайдеры</h2>
            {#if providers.length}
              <div class="device-grid">
                {#each providers as prov (prov.id)}
                  <div class="card">
                    <div class="plugin-heading">
                      <strong>{prov.name || prov.id}</strong>
                      <span class="badge" class:online={prov.healthy} class:warn={!prov.healthy}>{prov.healthy ? 'Healthy' : 'Ошибка'}</span>
                    </div>
                    <small>{prov.id} · {prov.type}</small>
                    {#if prov.health_error}<p class="error">{prov.health_error}</p>{/if}
                    <div class="caps-grid" style="margin-top:8px">
                      <span class="badge" class:online={prov.capabilities.chat}>chat</span>
                      <span class="badge" class:online={prov.capabilities.streaming}>streaming</span>
                      <span class="badge" class:online={prov.capabilities.tools}>tools</span>
                      <span class="badge" class:online={prov.capabilities.list_models}>models</span>
                    </div>
                    <div class="actions" style="margin-top:10px">
                      <button class="button" disabled={saving || loading} onclick={() => void checkProviderHealth(prov.id)}>Проверить health</button>
                      {#if prov.capabilities.list_models}
                        <button class="button" disabled={saving || loading} onclick={() => void loadProviderModels(prov.id)}>Модели</button>
                      {/if}
                    </div>
                    {#if providerHealth[prov.id]}
                      <small style="margin-top:6px;display:block">{providerHealth[prov.id]}</small>
                    {/if}
                    {#if providerModels[prov.id]}
                      <div class="events" style="margin-top:10px">
                        <ul>
                          {#each providerModels[prov.id].slice(0, 12) as model (model.id)}
                            <li><span>{model.name || model.id}</span><small>{model.context_window ? `${model.context_window} tok` : model.id}</small></li>
                          {:else}
                            <li class="muted">Модели не возвращены.</li>
                          {/each}
                        </ul>
                      </div>
                    {/if}
                  </div>
                {/each}
              </div>
            {:else if !loading && !aiProblem}
              <p class="muted">Провайдеры ИИ не настроены.</p>
            {/if}
          </section>

          {#if profiles.length}
            <section class="card grid gap-3">
              <h2>Профили ассистента</h2>
              <div class="device-grid">
                {#each profiles as prof (prof.id)}
                  <div class="card">
                    <div class="plugin-heading">
                      <strong>{prof.name || prof.id}</strong>
                      {#if prof.is_default}<span class="badge online">По умолчанию</span>{/if}
                    </div>
                    <small>{prof.provider_id} / {prof.model_id}</small>
                    {#if prof.description}<p class="muted">{prof.description}</p>{/if}
                    <small>Маршрутизация: {prof.routing_mode || '—'} · ASR: {prof.preferred_asr || '—'} · TTS: {prof.preferred_tts || '—'}</small>
                  </div>
                {/each}
              </div>
            </section>
          {/if}
        </div>
      {:else if route.page === 'events'}
        <div class="heading">
          <div><h1>Журнал событий</h1><p class="muted">События устройств, телеметрии и команд OpenQuasar Server.</p></div>
          <button class="button" onclick={load} disabled={loading}><RefreshCw size={16} aria-hidden="true" /> Обновить</button>
        </div>
        <section class="card events" style="margin-top:0">
          {#if events.length}
            <ul>
              {#each events as event (event.seq)}
                <li>
                  <div>
                    <strong>#{event.seq} · {event.type}</strong>
                    {#if event.data !== undefined && event.data !== null}
                      <span class="code-snippet">{typeof event.data === 'string' ? event.data : JSON.stringify(event.data)}</span>
                    {/if}
                  </div>
                  <small>{event.device_id || 'Server'} · {String(event.time)}</small>
                </li>
              {/each}
            </ul>
          {:else if !loading}
            <p class="muted">Журнал событий пуст.</p>
          {/if}
        </section>
      {:else}
        <a class="back" href="#/devices"><ArrowLeft size={16} aria-hidden="true" /> Все устройства</a>
        {#if device}
          <div class="heading">
            <div><h1>{device.name || device.id}</h1><p class="muted">{device.id} · {device.model || 'OpenQuasar Client'}</p></div>
            <span class="badge" class:online={device.online}>{device.online ? 'Онлайн' : 'Офлайн'}</span>
          </div>
          <section class="card device-meta">
            <p>Платформа <strong>{device.platform || '—'}</strong></p>
            <p>Громкость <strong>{deviceState?.state?.volume === undefined ? '—' : deviceState.state.volume + '%'}</strong></p>
            <p>Динамик <strong>{deviceState?.state?.muted === true ? 'Muted' : deviceState?.state?.muted === false ? 'Активен' : '—'}</strong></p>
            <p>Микрофон <strong>{deviceState?.state?.extra?.mic_muted === 'true' ? 'Mute' : deviceState?.state?.extra?.mic_muted === 'false' ? 'Активен' : '—'}</strong></p>
            {#if formatBatteryState(deviceState?.state) !== '—'}
              <p>Батарея <strong>{formatBatteryState(deviceState?.state)}</strong></p>
            {/if}
            <p>Таймеры <strong>{deviceState?.state?.extra?.timers_active ?? '—'}{deviceState?.state?.extra?.alarm_ringing === 'true' ? ' (Звенит!)' : ''}</strong></p>
            <p>Трек <strong>{(typeof deviceState?.state?.track === 'object' ? deviceState.state.track.title : deviceState?.state?.track) || '—'}</strong></p>
            <button class="button" onclick={load} disabled={loading || saving}><RefreshCw size={16} aria-hidden="true" /> Обновить</button>
          </section>
          <div class="tabs" aria-label="Раздел устройства">
            <button class="button" aria-pressed={tab === 'settings'} onclick={() => tab = 'settings'}>Настройки</button>
            <button class="button" aria-pressed={tab === 'controls'} onclick={() => tab = 'controls'}>Управление и железо</button>
            <button class="button" aria-pressed={tab === 'timers'} onclick={() => tab = 'timers'}><AlarmClock size={15} aria-hidden="true" /> Будильники и таймеры</button>
            <button class="button" aria-pressed={tab === 'plugins'} onclick={() => tab = 'plugins'}>Client Plugins</button>
          </div>
          {#if tab === 'timers'}
            <AlarmsTimers {key} {device} {deviceState} onStateRefresh={refreshCurrentDeviceState} {report} />
          {:else if tab === 'controls'}
            <div class="hw-stack">
              <section class="card grid gap-3">
                <h2>Возможности модели (HAL Capabilities)</h2>
                <div class="caps-grid">
                  {#each hardwareCapabilities as cap (cap)}
                    <span class="badge" class:online={hasCap(cap)} class:warn={!hasCap(cap)}>
                      {cap}: {hasCap(cap) ? 'да' : 'нет'}
                    </span>
                  {/each}
                </div>
                {#if deviceState?.state?.extra}
                  <p class="muted">
                    Режим дисплея: {deviceState.state.extra.display_mode || '—'} ·
                    Uptime: {deviceState.state.extra.uptime_sec ? deviceState.state.extra.uptime_sec + ' с' : '—'} ·
                    Load1: {deviceState.state.extra.load1 || '—'}
                    {deviceState.state.extra.aec_active ? ' · AEC: ' + deviceState.state.extra.aec_active : ''}
                    {deviceState.state.extra.voice_provider ? ' · Голос: ' + deviceState.state.extra.voice_provider : ''}
                    {deviceState.state.extra.asr_provider ? ' · ASR: ' + deviceState.state.extra.asr_provider : ''}
                    {deviceState.state.extra.tts_provider ? ' · TTS: ' + deviceState.state.extra.tts_provider : ''}
                  </p>
                  {#if deviceState.state.extra.multiroom_role}
                    <p class="muted">
                      Multiroom (experimental, {deviceState.state.extra.multiroom_payload_encrypted === 'true' ? 'AES-256-GCM' : 'plaintext PCM'}, NOT VERIFIED HW): role={deviceState.state.extra.multiroom_role}
                      · bridge={deviceState.state.extra.multiroom_pcm_bridge || 'false'}
                      · peers={deviceState.state.extra.multiroom_peers || '0'}
                      · pcm_peers={deviceState.state.extra.multiroom_pcm_peers || '0'}
                      · delay={deviceState.state.extra.multiroom_output_delay_ms || '0'} мс
                      {deviceState.state.extra.multiroom_sync_offset_us ? ' · skew_est=' + deviceState.state.extra.multiroom_sync_offset_us + ' мкс' : ''}
                    </p>
                  {/if}
                {/if}
              </section>

              <section class="card grid gap-3">
                <h2>Аудио и воспроизведение</h2>
                {#if !device.online || !hasCap('audio.volume')}
                  <p class="alert">{device.online ? 'Capability audio.volume отключён.' : 'Устройство офлайн.'}</p>
                {/if}
                <form class="actions" onsubmit={e => {e.preventDefault(); void runDeviceCommand((api, id, s) => api.playback(id, 'volume.set', controlVolume, s), `Громкость ${controlVolume}% установлена.`);}}>
                  <label for="dev-ctrl-vol">Громкость (%)</label>
                  <input id="dev-ctrl-vol" type="number" min="0" max="100" step="1" bind:value={controlVolume}
                    disabled={saving || !device.online || !hasCap('audio.volume')} />
                  <button class="button primary" disabled={saving || !device.online || !hasCap('audio.volume')}>Установить громкость</button>
                </form>
                {#if !device.online || !hasCap('audio.playback')}
                  <p class="alert">{device.online ? 'Capability audio.playback отключён.' : 'Устройство офлайн.'}</p>
                {/if}
                <div class="actions" aria-label="Управление воспроизведением">
                  {#each playbackActions as [cmd, label]}
                    <button class="button" disabled={saving || !device.online || !hasCap('audio.playback')}
                      onclick={() => void runDeviceCommand((api, id, s) => api.playback(id, cmd, undefined, s), `Команда ${cmd} выполнена.`)}>{label}</button>
                  {/each}
                </div>
                <div class="actions" aria-label="Управление Mute динамика">
                  <span>Mute динамика (<code>audio.setMute</code>): <strong>{deviceState?.state?.muted === true ? 'Muted' : deviceState?.state?.muted === false ? 'Активен' : '—'}</strong></span>
                  <button class="button" disabled={saving || !device.online || !hasCap('audio.mute')}
                    onclick={() => void runDeviceCommand((api, id, s) => api.audioSetMute(id, true, s), 'Звук динамика отключён (audio.setMute=true).')}>Выключить звук</button>
                  <button class="button" disabled={saving || !device.online || !hasCap('audio.mute')}
                    onclick={() => void runDeviceCommand((api, id, s) => api.audioSetMute(id, false, s), 'Звук динамика включён (audio.setMute=false).')}>Включить звук</button>
                </div>
              </section>

              <section class="card grid gap-3">
                <h2>LED-подсветка (led.rgb)</h2>
                {#if deviceState?.state?.extra?.mic_muted === 'true'}
                  <p class="alert error" role="status">Активен аппаратный Mic Mute — приоритетный красный индикатор блокирует изменение LED.</p>
                {/if}
                {#if !device.online || !hasCap('led.rgb')}
                  <p class="alert">{device.online ? 'Модель не поддерживает capability led.rgb.' : 'Устройство офлайн.'}</p>
                {/if}
                <div class="actions">
                  {#each ledStates as [stateName, label]}
                    <button class="button" disabled={saving || !device.online || !hasCap('led.rgb')}
                      onclick={() => void runDeviceCommand((api, id, s) => api.ledSetState(id, stateName, s), `Состояние LED «${label}» применено.`)}>{label}</button>
                  {/each}
                </div>
                <div class="actions">
                  <label for="dev-ctrl-rgb">Цвет RGB</label>
                  <input id="dev-ctrl-rgb" class="hw-color" type="color" bind:value={ledColorHex} disabled={saving || !device.online || !hasCap('led.rgb')} />
                  <button class="button primary" disabled={saving || !device.online || !hasCap('led.rgb')} onclick={applyLEDColor}>Установить цвет</button>
                </div>
              </section>

              <section class="card grid gap-3">
                <h2>Дисплей (display.text)</h2>
                {#if !device.online || !hasCap('display.text')}
                  <p class="alert">{device.online ? 'Модель не имеет активного текстового дисплея (display.text=false).' : 'Устройство офлайн.'}</p>
                {/if}
                <div class="actions">
                  <label for="dev-ctrl-display">Текст / часы</label>
                  <input id="dev-ctrl-display" type="text" maxlength="32" placeholder="12:34" bind:value={displayText} disabled={saving || !device.online || !hasCap('display.text')} />
                  <button class="button primary" disabled={saving || !device.online || !hasCap('display.text')} onclick={applyDisplayText}>Показать</button>
                  <button class="button" disabled={saving || !device.online || !hasCap('display.text')} onclick={() => clearDisplayMode('auto')}>Авто (часы)</button>
                  <button class="button" disabled={saving || !device.online || !hasCap('display.text')} onclick={() => clearDisplayMode('blank')}>Погасить</button>
                </div>
              </section>

              {#if commandHistory.length}
                <section class="card events">
                  <h2>Последние команды</h2>
                  <ul>
                    {#each commandHistory.slice(0, 8) as row (row.request_id)}
                      <li><span>{row.command} · {row.status}</span><small>{row.error || row.request_id}</small></li>
                    {/each}
                  </ul>
                </section>
              {/if}
            </div>
          {:else}
            {#if settingsProblem}<p class="alert" role="status">{settingsProblem}</p>{/if}
            {#if snapshot}
              {#if !snapshot.settings.some(editable)}
                <p class="alert">Удалённое изменение настроек недоступно.</p>
              {/if}
              {#key snapshotEpoch}
                {#if tab === 'settings'}
                  <section class="card settings-list">
                    {#each snapshot.settings.filter(item => !item.plugin_id) as setting (setting.id)}
                      <SettingForm {setting} busy={saving || loading} {save} />
                    {:else}<p class="muted">Настроек устройства нет.</p>{/each}
                  </section>
                {:else}
                  <div class="grid gap-4">
                    {#each snapshot.plugins as plugin (plugin.id)}
                      <section class="card settings-list" data-plugin-id={plugin.id}>
                        <div class="plugin-heading"><h2>{plugin.name || plugin.id}</h2><span class="badge">{plugin.status}</span></div>
                        <p class="muted">{plugin.id} · {plugin.version} · API v{plugin.api_version}</p>
                        {#if plugin.failure_stage}<p class="error">Этап отказа: {plugin.failure_stage}</p>{/if}
                        <p>{plugin.commands.join(', ') || 'Нет зарегистрированных команд.'}</p>
                        {#each snapshot.settings.filter(item => item.plugin_id === plugin.id) as setting (setting.id)}
                          <SettingForm {setting} busy={saving || loading} {save} />
                        {/each}
                      </section>
                    {:else}<p class="card muted">Клиентские плагины отсутствуют.</p>{/each}
                  </div>
                {/if}
              {/key}
            {/if}
          {/if}
        {/if}
      {/if}
      {#if loading}<p class="muted" role="status">Загрузка…</p>{/if}
    </main>
  </div>
{/if}
