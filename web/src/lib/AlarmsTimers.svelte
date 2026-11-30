<script lang="ts">
  import {onMount} from 'svelte';
  import {AlarmClock, BellOff, Pause, Play, RefreshCw, Timer, Trash2} from '@lucide/svelte';
  import {APIError, client, errorText} from './api';
  import type {Device, DeviceState, MissedAlert, TimerItem} from './types';

  let {
    key,
    device,
    deviceState,
    onStateRefresh,
    report,
  }: {
    key: string;
    device: Device;
    deviceState?: DeviceState;
    onStateRefresh: () => Promise<void> | void;
    report: (error: unknown) => void;
  } = $props();

  let items = $state<TimerItem[]>([]);
  let missedAlerts = $state<MissedAlert[]>([]);
  let persistError = $state('');
  let ringing = $state(false);
  let busy = $state(false);
  let loading = $state(false);
  let error = $state('');
  let notice = $state('');
  let timerSec = $state(60);
  let timerLabel = $state('Чай');
  let alarmTime = $state('07:30');
  let alarmLabel = $state('Будильник');
  let alarmDays = $state<number[]>([]);
  let alarmTimezone = $state(Intl.DateTimeFormat().resolvedOptions().timeZone || 'UTC');
  let timezoneTouched = $state(false);
  let fetchedAtMs = $state(Date.now());
  let nowMs = $state(Date.now());
  let zeroSynced = $state(false);
  let lastExternalSig = $state('');
  let active: AbortController | undefined;

  const weekdays: Array<[number, string]> = [
    [1, 'Пн'], [2, 'Вт'], [3, 'Ср'], [4, 'Чт'], [5, 'Пт'], [6, 'Сб'], [7, 'Вс'],
  ];
  const hasTimers = $derived(device.capabilities?.['device.timers'] === true);
  const canControl = $derived(device.online && hasTimers);
  const hasRunningCountdown = $derived(
    canControl && items.some(item => !item.paused && !item.currently_playing && item.remaining > 0),
  );
  const externalSig = $derived(
    `${device.id}|${device.online}|${deviceState?.state?.extra?.timers_active ?? ''}|${
      deviceState?.state?.extra?.alarm_ringing ?? ''
    }|${deviceState?.state?.extra?.missed_alerts ?? ''}|${deviceState?.state?.extra?.timers_persist_error ?? ''}`,
  );
  const effectivePersistError = $derived(persistError || deviceState?.state?.extra?.timers_persist_error || '');

  function request() {
    active?.abort();
    active = new AbortController();
    return active.signal;
  }

  function applyTimersSnapshot(res: {
    ringing: boolean;
    items: TimerItem[];
    missed_alerts?: MissedAlert[];
    persist_error?: string;
  }) {
    items = res.items;
    ringing = res.ringing;
    missedAlerts = res.missed_alerts ?? [];
    persistError = res.persist_error ?? '';
    fetchedAtMs = Date.now();
    nowMs = fetchedAtMs;
    zeroSynced = false;
    if (!timezoneTouched) {
      const serverTZ = res.items.find(i => i.timezone)?.timezone;
      if (serverTZ) {
        alarmTimezone = serverTZ;
      }
    }
  }

  function displayRemaining(item: TimerItem): number {
    if (item.currently_playing) return 0;
    if (item.paused) return item.remaining;
    const elapsedSec = Math.max(0, Math.floor((nowMs - fetchedAtMs) / 1000));
    return Math.max(0, item.remaining - elapsedSec);
  }

  function formatRemaining(sec: number): string {
    const s = Math.max(0, Math.floor(sec));
    const h = Math.floor(s / 3600);
    const m = Math.floor((s % 3600) / 60);
    const r = s % 60;
    const pad = (n: number) => String(n).padStart(2, '0');
    return h > 0 ? `${h}:${pad(m)}:${pad(r)}` : `${m}:${pad(r)}`;
  }

  function toggleDay(day: number) {
    if (alarmDays.includes(day)) {
      alarmDays = alarmDays.filter(d => d !== day);
    } else {
      alarmDays = [...alarmDays, day].sort((a, b) => a - b);
    }
  }

  export async function refresh() {
    if (!canControl) {
      items = [];
      missedAlerts = [];
      ringing = deviceState?.state?.extra?.alarm_ringing === 'true';
      return;
    }
    const signal = request();
    loading = true;
    error = '';
    try {
      const res = await client(key).timersList(device.id, signal);
      if (signal.aborted) return;
      applyTimersSnapshot(res);
    } catch (err) {
      if (signal.aborted) return;
      if (err instanceof APIError && err.status === 401) report(err);
      else error = errorText(err);
    } finally {
      if (!signal.aborted) loading = false;
    }
  }

  async function runAction(fn: (signal: AbortSignal) => Promise<unknown>, okMsg: string) {
    if (!canControl || busy) return;
    const signal = request();
    busy = true;
    error = '';
    notice = '';
    try {
      await fn(signal);
      if (signal.aborted) return;
      notice = okMsg;
      const res = await client(key).timersList(device.id, signal);
      if (signal.aborted) return;
      applyTimersSnapshot(res);
      await onStateRefresh();
    } catch (err) {
      if (signal.aborted) return;
      if (err instanceof APIError && err.status === 401) report(err);
      else error = errorText(err);
    } finally {
      if (!signal.aborted) busy = false;
    }
  }

  function createTimer(e: SubmitEvent) {
    e.preventDefault();
    if (!Number.isFinite(timerSec) || timerSec < 1) return;
    void runAction(
      s => client(key).timerSet(device.id, Math.round(timerSec), timerLabel.trim(), s),
      `Таймер на ${Math.round(timerSec)} с запущен.`,
    );
  }

  function createAlarm(e: SubmitEvent) {
    e.preventDefault();
    const parts = alarmTime.split(':').map(Number);
    if (parts.length !== 2 || Number.isNaN(parts[0]) || Number.isNaN(parts[1])) return;
    const [h, m] = parts;
    void runAction(
      s => client(key).alarmSet(device.id, h, m, alarmDays, alarmLabel.trim() || 'Будильник', alarmTimezone.trim(), s),
      `Будильник на ${alarmTime} установлен.`,
    );
  }

  $effect(() => {
    if (!hasRunningCountdown) return;
    const intervalId = window.setInterval(() => {
      nowMs = Date.now();
    }, 1000);
    return () => window.clearInterval(intervalId);
  });

  $effect(() => {
    if (!canControl || loading || busy || ringing || zeroSynced) return;
    const reachedZero = items.some(item => !item.paused && !item.currently_playing && item.remaining > 0 && displayRemaining(item) === 0);
    if (!reachedZero) return;
    zeroSynced = true;
    const timeoutId = window.setTimeout(() => {
      void refresh();
    }, 1100);
    return () => window.clearTimeout(timeoutId);
  });

  $effect(() => {
    const sig = externalSig;
    if (lastExternalSig === '') {
      lastExternalSig = sig;
      return;
    }
    if (sig !== lastExternalSig) {
      lastExternalSig = sig;
      void refresh();
    }
  });

  onMount(() => {
    lastExternalSig = externalSig;
    void refresh();
    return () => active?.abort();
  });
</script>

<div class="hw-stack">
  {#if error}<p class="alert error" role="alert">{error}</p>{/if}
  {#if effectivePersistError}<p class="alert error" role="alert">Ошибка сохранения таймеров: {effectivePersistError}</p>{/if}
  {#if notice}<p class="alert" role="status">{notice}</p>{/if}

  {#if missedAlerts.length}
    <section class="card alert" style="margin-bottom:0">
      <div class="plugin-heading">
        <div>
          <strong>Пропущены оповещения во время выключения ({missedAlerts.length})</strong>
          <small style="display:block">
            {missedAlerts.map(m => `${m.kind === 'alarm' ? 'Будильник' : 'Таймер'}: ${m.label || m.id} (${m.expired_at})`).join(' · ')}
          </small>
        </div>
        <button class="button" disabled={!canControl || busy}
          onclick={() => void runAction(s => client(key).timerControl(device.id, 'dismiss_missed', undefined, undefined, s), 'Уведомления о пропущенных сигналах очищены.')}>
          Очистить пропущенные
        </button>
      </div>
    </section>
  {/if}

  {#if ringing || deviceState?.state?.extra?.alarm_ringing === 'true'}
    <section class="card alert error" style="margin-bottom:0">
      <div class="plugin-heading">
        <strong>Сейчас звучит будильник или таймер</strong>
        <div class="actions">
          <button class="button primary" disabled={!canControl || busy}
            onclick={() => void runAction(s => client(key).timerControl(device.id, 'stop_ringing', undefined, undefined, s), 'Звуковой сигнал остановлен.')}>
            <BellOff size={16} aria-hidden="true" /> Остановить звонок
          </button>
          <button class="button" disabled={!canControl || busy}
            onclick={() => void runAction(s => client(key).timerControl(device.id, 'snooze', undefined, 600, s), 'Сигнал отложен на 10 минут.')}>
            Отложить на 10 мин
          </button>
        </div>
      </div>
    </section>
  {/if}

  {#if !device.online || !hasTimers}
    <p class="alert">{device.online ? 'Клиент не объявляет capability device.timers.' : 'Устройство офлайн.'}</p>
  {/if}

  <div class="stats">
    <section class="card grid gap-3">
      <div class="plugin-heading">
        <h2><Timer size={17} aria-hidden="true" /> Новый таймер</h2>
      </div>
      <form class="grid gap-3" onsubmit={createTimer}>
        <div class="actions">
          <label for="timer-sec">Секунды</label>
          <input id="timer-sec" type="number" min="1" max="604800" step="1" bind:value={timerSec} disabled={!canControl || busy} />
          <button type="button" class="button" disabled={!canControl || busy} onclick={() => timerSec = 60}>1 мин</button>
          <button type="button" class="button" disabled={!canControl || busy} onclick={() => timerSec = 300}>5 мин</button>
          <button type="button" class="button" disabled={!canControl || busy} onclick={() => timerSec = 600}>10 мин</button>
        </div>
        <div class="actions">
          <label for="timer-label">Подпись</label>
          <input id="timer-label" type="text" maxlength="48" placeholder="Чай" bind:value={timerLabel} disabled={!canControl || busy} />
          <button class="button primary" disabled={!canControl || busy}>Запустить таймер</button>
        </div>
      </form>
    </section>

    <section class="card grid gap-3">
      <div class="plugin-heading">
        <h2><AlarmClock size={17} aria-hidden="true" /> Новый будильник</h2>
      </div>
      <form class="grid gap-3" onsubmit={createAlarm}>
        <div class="actions">
          <label for="alarm-time">Время</label>
          <input id="alarm-time" type="time" bind:value={alarmTime} required disabled={!canControl || busy} />
          <label for="alarm-label">Название</label>
          <input id="alarm-label" type="text" maxlength="48" placeholder="Подъём" bind:value={alarmLabel} disabled={!canControl || busy} />
          <label for="alarm-tz">Часовой пояс</label>
          <input id="alarm-tz" type="text" maxlength="64" placeholder="Europe/Moscow" bind:value={alarmTimezone}
            oninput={() => timezoneTouched = true} disabled={!canControl || busy} />
        </div>
        <div class="actions">
          {#each weekdays as [dayNum, dayName]}
            <button type="button" class="button" aria-pressed={alarmDays.includes(dayNum)} disabled={!canControl || busy}
              onclick={() => toggleDay(dayNum)}>{dayName}</button>
          {/each}
          <button class="button primary" disabled={!canControl || busy}>Поставить будильник</button>
        </div>
      </form>
    </section>
  </div>

  <section class="card grid gap-3">
    <div class="plugin-heading">
      <h2>Активные таймеры и будильники ({items.length})</h2>
      <div class="actions">
        <button class="button" disabled={!canControl || loading || busy} onclick={() => void refresh()}>
          <RefreshCw size={15} aria-hidden="true" /> Обновить список
        </button>
        {#if items.length}
          <button class="button" disabled={!canControl || busy}
            onclick={() => void runAction(s => client(key).timerControl(device.id, 'cancel_all', undefined, undefined, s), 'Все таймеры и будильники отменены.')}>
            <Trash2 size={15} aria-hidden="true" /> Отменить все
          </button>
        {/if}
      </div>
    </div>

    {#if items.length}
      <div class="events" style="margin-top:0">
        <ul>
          {#each items as item (item.id)}
            {@const rem = displayRemaining(item)}
            <li>
              <div>
                <strong>{item.kind === 'alarm' ? 'Будильник' : 'Таймер'}: {item.label || item.id}</strong>
                <span class="badge" class:online={!item.paused && !item.currently_playing} class:warn={item.currently_playing} data-countdown-id={item.id}>
                  {item.currently_playing ? 'Звенит' : item.paused ? 'На паузе' : formatRemaining(rem)}
                </span>
                <small>
                  ID: {item.id}
                  {item.days_of_week?.length ? ` · Дни: ${item.days_of_week.join(',')}` : ''}
                  {item.timezone ? ` · ${item.timezone}` : ''}
                  {item.target_time ? ` · ${item.target_time}` : ''}
                </small>
              </div>
              <div class="actions">
                {#if item.currently_playing}
                  <button class="button primary" disabled={!canControl || busy}
                    onclick={() => void runAction(s => client(key).timerControl(device.id, 'stop_ringing', undefined, undefined, s), 'Звуковой сигнал остановлен.')}>
                    Остановить
                  </button>
                  <button class="button" disabled={!canControl || busy}
                    onclick={() => void runAction(s => client(key).timerControl(device.id, 'snooze', item.id, 600, s), 'Сигнал отложен на 10 минут.')}>
                    Отложить 10м
                  </button>
                {/if}
                {#if item.kind !== 'alarm'}
                  {#if item.paused}
                    <button class="button" disabled={!canControl || busy}
                      onclick={() => void runAction(s => client(key).timerControl(device.id, 'resume', item.id, undefined, s), 'Таймер возобновлён.')}>
                      <Play size={14} aria-hidden="true" /> Продолжить
                    </button>
                  {:else}
                    <button class="button" disabled={!canControl || busy}
                      onclick={() => void runAction(s => client(key).timerControl(device.id, 'pause', item.id, undefined, s), 'Таймер на паузе.')}>
                      <Pause size={14} aria-hidden="true" /> Пауза
                    </button>
                  {/if}
                {/if}
                <button class="button" disabled={!canControl || busy}
                  onclick={() => void runAction(s => client(key).timerControl(device.id, 'cancel', item.id, undefined, s), 'Элемент отменён.')}>
                  Отменить
                </button>
              </div>
            </li>
          {/each}
        </ul>
      </div>
    {:else if !loading}
      <p class="muted">Нет активных таймеров или будильников.</p>
    {/if}
  </section>
</div>
