<script lang="ts">
  import {onMount} from 'svelte';
  import {Home, Puzzle, RefreshCw, Settings2} from '@lucide/svelte';
  import {APIError, client, errorText} from './api';
  import type {HAMQTTDiscovery, HomeAssistantDiscovery, ServerPluginInfo, ServerSettingsSnapshot, SmartHomeEntity} from './types';

  let {
    key,
    mode,
    report,
  }: {
    key: string;
    mode: 'plugins' | 'settings';
    report: (error: unknown) => void;
  } = $props();

  let sandbox = $state('');
  let plugins = $state<ServerPluginInfo[]>([]);
  let settings = $state<ServerSettingsSnapshot>();
  let haDiscovery = $state<HomeAssistantDiscovery>();
  let haProblem = $state('');
  let haConfigYAML = $state('');
  let haMQTTPreview = $state('');
  let smartHomeEntities = $state<SmartHomeEntity[]>([]);
  let haCopied = $state(false);
  let manifestText = $state('{"id":"sample-skill","name":"Sample Skill","version":"0.1.0","type":"server","requested_permissions":["device.read"]}');
  let validationMsg = $state('');
  let busy = $state(false);
  let error = $state('');
  let active: AbortController | undefined;

  function request() {
    active?.abort();
    active = new AbortController();
    return active.signal;
  }

  async function refresh() {
    const signal = request();
    busy = true;
    error = '';
    try {
      const api = client(key);
      if (mode === 'plugins') {
        const res = await api.serverPlugins(signal);
        if (signal.aborted) return;
        sandbox = res.sandbox;
        plugins = res.plugins ?? [];
      } else {
        haProblem = '';
        const [res, haRes] = await Promise.all([
          api.serverSettings(signal),
          api.homeAssistant(signal).then(value => ({value, err: undefined})).catch(err => ({value: undefined, err})),
        ]);
        if (signal.aborted) return;
        settings = res;
        haDiscovery = haRes.value;
        if (res.smarthome?.enabled) {
          smartHomeEntities = await api.smartHomeEntities(signal).then(r => r.entities ?? []).catch(() => []);
        } else {
          smartHomeEntities = [];
        }
        if (haRes.err) {
          haProblem = errorText(haRes.err);
        }
      }
    } catch (err) {
      if (signal.aborted) return;
      if (err instanceof APIError && err.status === 401) report(err);
      else error = errorText(err);
    } finally {
      if (!signal.aborted) busy = false;
    }
  }

  async function validateManifest(e: SubmitEvent) {
    e.preventDefault();
    if (busy) return;
    const signal = request();
    busy = true;
    error = '';
    validationMsg = '';
    try {
      const parsed = JSON.parse(manifestText) as unknown;
      const res = await client(key).validatePlugin(parsed, signal);
      if (!signal.aborted) {
        validationMsg = `Манифест корректен: ${res.plugin} v${res.version} (${res.type})`;
      }
    } catch (err) {
      if (err instanceof SyntaxError) {
        error = 'Некорректный JSON манифеста: ' + err.message;
      } else if (!signal.aborted) {
        if (err instanceof APIError && err.status === 401) report(err);
        else error = errorText(err);
      }
    } finally {
      if (!signal.aborted) busy = false;
    }
  }

  async function loadHAConfig() {
    if (busy) return;
    const signal = request();
    busy = true;
    haProblem = '';
    haCopied = false;
    try {
      const cfg = await client(key).homeAssistantConfig(signal);
      if (!signal.aborted) {
        haConfigYAML = cfg.yaml;
      }
    } catch (err) {
      if (signal.aborted) return;
      if (err instanceof APIError && err.status === 401) report(err);
      else haProblem = errorText(err);
    } finally {
      if (!signal.aborted) busy = false;
    }
  }

  async function copyHAConfig() {
    if (!haConfigYAML || typeof navigator === 'undefined' || !navigator.clipboard) return;
    await navigator.clipboard.writeText(haConfigYAML);
    haCopied = true;
  }

  async function loadHAMQTT() {
    if (busy) return;
    const signal = request();
    busy = true;
    haProblem = '';
    try {
      const mqtt = await client(key).homeAssistantMQTT(signal);
      if (!signal.aborted) {
        haMQTTPreview = JSON.stringify(mqtt, null, 2);
      }
    } catch (err) {
      if (signal.aborted) return;
      if (err instanceof APIError && err.status === 401) report(err);
      else haProblem = errorText(err);
    } finally {
      if (!signal.aborted) busy = false;
    }
  }

  $effect(() => {
    void mode;
    void refresh();
  });

  onMount(() => () => active?.abort());
</script>

{#if mode === 'plugins'}
  <div class="heading">
    <div><h1>Серверные плагины и Skills</h1><p class="muted">Манифесты расширений OpenQuasar Server и проверка политик изоляции.</p></div>
    <button class="button" onclick={() => void refresh()} disabled={busy}><RefreshCw size={16} aria-hidden="true" /> Обновить</button>
  </div>
  {#if error}<p class="alert error" role="alert">{error}</p>{/if}
  {#if validationMsg}<p class="alert" role="status">{validationMsg}</p>{/if}

  <div class="hw-stack">
    <section class="card grid gap-3">
      <div class="plugin-heading">
        <h2><Puzzle size={17} aria-hidden="true" /> Зарегистрированные плагины ({plugins.length})</h2>
        <span class="badge warn">{sandbox || 'isolated_disabled'}</span>
      </div>
      {#if plugins.length}
        <div class="device-grid">
          {#each plugins as p (p.manifest.id)}
            <div class="card">
              <div class="plugin-heading">
                <strong>{p.manifest.name}</strong>
                <span class="badge" class:online={p.approved}>{p.state}</span>
              </div>
              <small>{p.manifest.id} · v{p.manifest.version} · {p.manifest.type}</small>
              {#if p.manifest.description}<p class="muted">{p.manifest.description}</p>{/if}
              <small>Права: {p.manifest.requested_permissions?.join(', ') || 'нет'}</small>
            </div>
          {/each}
        </div>
      {:else if !busy}
        <p class="muted">Серверные плагины не зарегистрированы.</p>
      {/if}
    </section>

    <section class="card grid gap-3">
      <h2>Валидация манифеста (JSON)</h2>
      <form class="grid gap-3" onsubmit={validateManifest}>
        <textarea aria-label="JSON манифест плагина" rows="4" bind:value={manifestText} disabled={busy}></textarea>
        <div>
          <button class="button primary" disabled={busy}>Проверить манифест</button>
        </div>
      </form>
    </section>
  </div>
{:else}
  <div class="heading">
    <div><h1>Настройки сервера</h1><p class="muted">Активная конфигурация OpenQuasar Server без раскрытия секретов и ключей.</p></div>
    <button class="button" onclick={() => void refresh()} disabled={busy}><RefreshCw size={16} aria-hidden="true" /> Обновить</button>
  </div>
  {#if error}<p class="alert error" role="alert">{error}</p>{/if}

  {#if settings}
    <div class="stats">
      <section class="card">
        <h2><Settings2 size={16} aria-hidden="true" /> Сеть и хранилище</h2>
        <p>Listen: <strong>{settings.server.listen}</strong></p>
        <small>Compat: {settings.server.compat_listen || 'выкл'} · DB: {settings.server.database_path}</small>
        <small>Wire: {settings.wire.protocol} (v{settings.wire.version}) · Ver: {settings.server.version || '—'}</small>
      </section>
      <section class="card">
        <h2>Таймауты и сессии</h2>
        <p>Hello: <strong>{settings.server.hello_timeout_sec} с</strong> · Heartbeat: <strong>{settings.heartbeat.interval_sec}/{settings.heartbeat.timeout_sec} с</strong></p>
        <small>Command timeout: {settings.command.default_timeout_sec} с · Max WS: {settings.limits.max_ws_sessions ?? '—'}</small>
        <small>Open registration: {settings.auth.open_registration ? 'вкл' : 'выкл'} · Devices: {settings.auth.preissued_devices_count}</small>
      </section>
      <section class="card">
        <h2>Подсистемы и Умный дом</h2>
        <p>AI Gateway: <strong>{settings.ai.enabled ? 'Включён' : 'Выключен'}</strong></p>
        <small>Провайдеры: {settings.ai.providers_count} · Профили: {settings.ai.profiles_count}</small>
        <small>Smart Home: {settings.smarthome?.enabled ? settings.smarthome.provider || 'homeassistant' : 'выкл'} · Sandbox: {settings.plugins.sandbox}</small>
        {#if settings.smarthome?.enabled && settings.smarthome.device_permissions_count !== undefined}
          <small>Разрешения выданы устройствам: {settings.smarthome.device_permissions_count} · Лимит: {settings.smarthome.device_requests_per_minute} запросов в минуту на устройство</small>
        {/if}
      </section>
    </div>

    <section class="card grid gap-3" style="margin-top:16px">
      <div class="plugin-heading">
        <h2><Home size={16} aria-hidden="true" /> Интеграция Home Assistant (REST Discovery)</h2>
        <span class="badge online">{haDiscovery?.integration || 'openquasar_rest'}</span>
      </div>
      {#if haProblem}
        <p class="muted">{haProblem}</p>
      {:else if haDiscovery}
        <small>
          State: <code>{haDiscovery.state_poll_url}</code> · SSE: <code>{haDiscovery.events_stream_url || '/api/v1/integrations/homeassistant/events'}</code> · Command: <code>{haDiscovery.command_url}</code> · Batch: <code>{haDiscovery.batch_url}</code>
        </small>
        <div class="actions">
          <button type="button" class="button" disabled={busy} onclick={() => void loadHAConfig()}>
            Показать YAML для Home Assistant
          </button>
          <button type="button" class="button" disabled={busy} onclick={() => void loadHAMQTT()}>
            Показать MQTT Discovery JSON
          </button>
          {#if haConfigYAML}
            <button type="button" class="button" onclick={() => void copyHAConfig()}>
              {haCopied ? 'Скопировано' : 'Копировать YAML'}
            </button>
          {/if}
        </div>
        {#if haConfigYAML}
          <pre class="alert" style="white-space:pre-wrap;overflow:auto;max-height:260px">{haConfigYAML}</pre>
        {/if}
        {#if haMQTTPreview}
          <pre class="alert" style="white-space:pre-wrap;overflow:auto;max-height:260px">{haMQTTPreview}</pre>
        {/if}
        {#if smartHomeEntities.length}
          <small>Доступные для голоса сущности Smart Home ({smartHomeEntities.length}): {smartHomeEntities.map(e => `${e.name || e.entity_id} [${e.state}]`).join(', ')}</small>
        {/if}
        {#if haDiscovery.groups?.length}
          <small>Группы устройств HA: {haDiscovery.groups.map(g => `${g.name} (${g.device_ids.length})`).join(', ')}</small>
        {/if}
        {#if haDiscovery.devices.length}
          <div class="events" style="margin-top:0">
            <ul>
              {#each haDiscovery.devices as dev (dev.id)}
                <li>
                  <span>
                    <strong>{dev.name || dev.id}</strong> ({dev.online ? 'online' : 'offline'}) ·
                    vol {dev.state.volume ?? '—'}% ·
                    entities: {dev.entities.map(e => e.domain).join(', ')}
                    {#if dev.state.track?.title} · ♪ {dev.state.track.title}{/if}
                  </span>
                  <small>{dev.model || dev.platform || dev.id}</small>
                </li>
              {/each}
            </ul>
          </div>
        {:else}
          <p class="muted">Нет зарегистрированных устройств для экспорта сущностей Home Assistant.</p>
        {/if}
      {/if}
    </section>
  {/if}
{/if}
