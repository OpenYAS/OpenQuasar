import {test, expect} from '@playwright/test';
import type {Snapshot} from '../src/lib/types';

test('mobile login, revision conflicts, escaped text and responsive device control', async ({page}) => {
  let snap:Snapshot = {
    version:1, revision:'r1', plugins:[],
    settings:[{id:'audio.volume_step',type:'integer',description:'<img data-literal-marker>',value:3,effective:3,
      secret:false,writable:true,runtime:true,restart_required:false,pending_restart:false,min:1,max:25}],
  };
  let writes = 0;
  await page.setViewportSize({width:390,height:844});
  await page.route('**/api/v1/**', async route => {
    const req = route.request();
    const path = new URL(req.url()).pathname;
    if (req.headers().authorization !== 'Bearer fixture') {
      await route.fulfill({status:401,json:{error:'auth required'}}); return;
    }
    if (path.endsWith('/system/stats')) {
      await route.fulfill({json:{server_version:'test',devices_online:1,devices_total:1,mem_alloc_mb:1,ws_sessions:1,
        wire_version:1,uptime_seconds:1,goroutines:2,ai_enabled:false}}); return;
    }
    const device = {id:'lite',name:'Тестовая колонка',online:true,capabilities:{'settings.v1.get':true}};
    if (path.endsWith('/devices')) {await route.fulfill({json:[device]}); return;}
    if (path.endsWith('/devices/lite')) {await route.fulfill({json:device}); return;}
    if (path.endsWith('/state')) {await route.fulfill({json:{device_id:'lite',online:true,state:{volume:15}}}); return;}
    if (path.endsWith('/events')) {await route.fulfill({json:[]}); return;}
    if (path.endsWith('/settings') && req.method() === 'PUT') {
      expect(req.postDataJSON()).toEqual({id:'audio.volume_step',if_revision:'r1',value:5});
      writes++;
      snap = {...snap,revision:'r2',settings:[{...snap.settings[0],value:4,effective:4}]};
      await route.fulfill({status:409,json:{code:'settings_revision_conflict',error:'stale'}});
      return;
    }
    await route.fulfill({json:snap});
  });
  await page.goto('/');
  await page.getByLabel('Ключ администратора').fill('fixture');
  await page.getByRole('button',{name:'Войти'}).click();
  await page.getByRole('link',{name:'Устройства',exact:true}).click();
  await page.getByRole('link',{name:/Тестовая колонка/}).click();
  await page.getByLabel('audio.volume_step').fill('5');
  await page.getByRole('button',{name:'Применить'}).click();
  await expect(page.getByRole('alert')).toContainText('Ревизия изменилась');
  await expect(page.locator('[data-effective]')).toHaveText('Действует: 4');
  await expect(page.locator('[data-literal-marker]')).toHaveCount(0);
  expect(writes).toBe(1);
  for (const width of [390,768,1024,1440,1920]) {
    await page.setViewportSize({width,height:854});
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(width);
  }
  await page.getByRole('button',{name:'Выйти'}).click();
  await expect(page.getByLabel('Ключ администратора')).toHaveValue('');
  expect(await page.evaluate(() => sessionStorage.getItem('openquasar_admin_key'))).toBeNull();
});

test('timers countdown ticks locally without polling, displays snooze+recurring, timezone and missed alerts', async ({page}) => {
  let listCalls = 0;
  let alarmPayload: Record<string, unknown> | null = null;
  let missedDismissed = false;

  await page.route('**/api/v1/**', async route => {
    const req = route.request();
    const path = new URL(req.url()).pathname;
    if (req.headers().authorization !== 'Bearer fixture') {
      await route.fulfill({status: 401, json: {error: 'auth required'}});
      return;
    }
    const device = {
      id: 'midi-1',
      name: 'Station Midi',
      online: true,
      capabilities: {'device.timers': true},
    };
    if (path.endsWith('/devices')) { await route.fulfill({json: [device]}); return; }
    if (path.endsWith('/devices/midi-1')) { await route.fulfill({json: device}); return; }
    if (path.endsWith('/devices/midi-1/state')) {
      await route.fulfill({json: {device_id: 'midi-1', online: true, state: {extra: {timers_active: '2', alarm_ringing: 'false'}}}});
      return;
    }
    if (path.endsWith('/events')) { await route.fulfill({json: []}); return; }
    if (path.endsWith('/devices/midi-1/commands') && req.method() === 'POST') {
      const body = req.postDataJSON() as {command: string; payload: Record<string, unknown>};
      if (body.command === 'timers.list') {
        listCalls++;
        await route.fulfill({
          json: {
            request_id: 'l1',
            status: 'ok',
            result: {
              ringing: false,
              missed_alerts: missedDismissed ? [] : [{id: 'timer_old', kind: 'timer', label: 'Тосты', expired_at: '2026-11-26T00:00:00Z'}],
              items: [
                {id: 'snooze_1', kind: 'timer', duration: 600, remaining: 95, label: 'Отложенный: Подъём', currently_playing: false},
                {id: 'alarm_rec_1', kind: 'alarm', duration: 3600, remaining: 3600, label: 'Подъём', days_of_week: [1, 2, 3, 4, 5], timezone: 'Asia/Novosibirsk', currently_playing: false},
              ],
            },
          },
        });
        return;
      }
      if (body.command === 'alarms.set') {
        alarmPayload = body.payload;
        await route.fulfill({json: {request_id: 'a1', status: 'ok', result: {id: 'alarm_rec_2'}}});
        return;
      }
      if (body.command === 'timers.control' && body.payload?.action === 'dismiss_missed') {
        missedDismissed = true;
        await route.fulfill({json: {request_id: 'd1', status: 'ok', result: {action: 'dismiss_missed', dismissed: 1}}});
        return;
      }
    }
    await route.fulfill({json: {}});
  });

  await page.goto('/');
  await page.getByLabel('Ключ администратора').fill('fixture');
  await page.getByRole('button', {name: 'Войти'}).click();
  await page.getByRole('link', {name: 'Устройства', exact: true}).click();
  await page.getByRole('link', {name: /Station Midi/}).click();
  await page.getByRole('button', {name: 'Будильники и таймеры'}).click();

  await expect(page.locator('[data-countdown-id="snooze_1"]')).toContainText(/^1:3[45]$/);
  await expect(page.getByText('Будильник: Подъём')).toBeVisible();
  await expect(page.getByText('Пропущены оповещения во время выключения (1)')).toBeVisible();

  const callsBeforeWait = listCalls;
  await page.waitForTimeout(2300);
  await expect(page.locator('[data-countdown-id="snooze_1"]')).toContainText(/^1:3[0123]$/);
  expect(listCalls).toBe(callsBeforeWait);

  await page.getByRole('button', {name: 'Очистить пропущенные'}).click();
  await expect(page.getByText('Пропущены оповещения')).toHaveCount(0);

  await page.getByLabel('Часовой пояс').fill('Europe/Moscow');
  await page.getByRole('button', {name: 'Поставить будильник'}).click();
  expect(alarmPayload).toMatchObject({timezone: 'Europe/Moscow'});
});

test('group batch commands, saved groups and Home Assistant config YAML render cleanly in Svelte panel', async ({page}) => {
  let batchBody: {device_ids?: string[]; command?: string} | null = null;
  let savedGroups: Array<Record<string, unknown>> = [];
  await page.route('**/api/v1/**', async route => {
    const req = route.request();
    const path = new URL(req.url()).pathname;
    if (req.headers().authorization !== 'Bearer fixture') {
      await route.fulfill({status: 401, json: {error: 'auth required'}});
      return;
    }
    if (path.endsWith('/system/stats')) {
      await route.fulfill({json: {server_version: '1.0', devices_online: 1, devices_total: 2, mem_alloc_mb: 4, ws_sessions: 1, wire_version: 1, uptime_seconds: 10, goroutines: 4, ai_enabled: false}});
      return;
    }
    if (path.endsWith('/devices')) {
      await route.fulfill({json: [
        {id: 'midi-1', name: 'Station Midi', online: true, capabilities: {'audio.playback': true}},
        {id: 'lite-1', name: 'Station Lite', online: false, capabilities: {'audio.playback': true}},
      ]});
      return;
    }
    if (path.endsWith('/groups') && req.method() === 'GET') {
      await route.fulfill({json: {groups: savedGroups}});
      return;
    }
    if (path.endsWith('/groups') && req.method() === 'POST') {
      const body = req.postDataJSON() as {name: string; device_ids: string[]};
      const created = {id: 'living-room', name: body.name, device_ids: body.device_ids, member_count: body.device_ids.length, online_count: 1};
      savedGroups = [created];
      await route.fulfill({status: 201, json: created});
      return;
    }
    if (path.endsWith('/groups/living-room/commands') && req.method() === 'POST') {
      const body = req.postDataJSON() as {command: string};
      await route.fulfill({json: {group_id: 'living-room', command: body.command, results: [{device_id: 'midi-1', status: 'ok', http_status: 200}]}});
      return;
    }
    if (path.endsWith('/commands/batch') && req.method() === 'POST') {
      batchBody = req.postDataJSON() as {device_ids?: string[]; command?: string};
      await route.fulfill({json: {
        command: batchBody.command,
        results: [
          {device_id: 'midi-1', status: 'ok', http_status: 200},
          {device_id: 'lite-1', status: 'error', http_status: 409, error_code: 'device_offline', error: 'device is offline'},
        ],
      }});
      return;
    }
    if (path.endsWith('/settings')) {
      await route.fulfill({json: {
        server: {version: '1.0', listen: ':8080', database_path: 'db', hello_timeout_sec: 10, shutdown_grace_sec: 5, event_history: 100},
        heartbeat: {interval_sec: 30, timeout_sec: 90},
        command: {default_timeout_sec: 5, max_dedup_entries: 100},
        limits: {},
        auth: {open_registration: false, preissued_devices_count: 2},
        ai: {enabled: false, providers_count: 0, profiles_count: 0},
        plugins: {sandbox: 'disabled'},
        wire: {protocol: 'openquasar.v1', version: 1},
      }});
      return;
    }
    if (path.endsWith('/integrations/homeassistant')) {
      await route.fulfill({json: {
        integration: 'openquasar_rest',
        protocol: 'openquasar.v1',
        command_url: '/api/v1/devices/{id}/commands',
        batch_url: '/api/v1/commands/batch',
        state_poll_url: '/api/v1/integrations/homeassistant',
        events_stream_url: '/api/v1/integrations/homeassistant/events',
        supported_batch: ['playback.pause'],
        devices: [
          {id: 'midi-1', name: 'Station Midi', model: 'station-midi', online: true, state: {volume: 40, timers_active: 1, alarm_ringing: false}, entities: [{domain: 'media_player', object_id: 'midi-1_player', name: 'Station Midi', availability: 'online'}]},
        ],
      }});
      return;
    }
    if (path.endsWith('/integrations/homeassistant/config')) {
      await route.fulfill({json: {format: 'yaml', yaml: 'rest:\n  - resource: "<OPENQUASAR_SERVER_URL>/api/v1/integrations/homeassistant"', device_count: 1, group_count: 0}});
      return;
    }
    if (path.endsWith('/devices/midi-1')) {
      await route.fulfill({json: {id: 'midi-1', name: 'Station Midi', online: true, capabilities: {'audio.playback': true, 'audio.volume': true}}});
      return;
    }
    if (path.endsWith('/devices/midi-1/state')) {
      await route.fulfill({json: {device_id: 'midi-1', online: true, state: {volume: 40, playing: false}}});
      return;
    }
    if (path.endsWith('/devices/midi-1/commands') && req.method() === 'POST') {
      const body = req.postDataJSON() as {command: string; payload?: Record<string, unknown>};
      if (body.command === 'media.status') {
        await route.fulfill({json: {request_id: 'm0', status: 'ok', result: {state: 'idle', stations: [{id: 'jazz', name: 'Jazz FM', url: 'https://example.org/jazz.mp3'}]}}});
        return;
      }
      if (body.command === 'media.play_url') {
        await route.fulfill({json: {request_id: 'm1', status: 'ok', result: {state: 'playing'}}});
        return;
      }
    }
    await route.fulfill({json: []});
  });

  await page.goto('/');
  await page.getByLabel('Ключ администратора').fill('fixture');
  await page.getByRole('button', {name: 'Войти'}).click();

  await page.getByRole('link', {name: 'Устройства', exact: true}).click();
  await expect(page.getByText('Групповые команды (opt-in)')).toBeVisible();
  await page.getByRole('button', {name: /Station Midi \(онлайн\)/}).click();
  await page.getByRole('button', {name: /Station Lite \(офлайн\)/}).click();
  await page.getByRole('button', {name: /Выполнить для 2 устр\./}).click();
  await expect(page.getByText('lite-1 · error')).toBeVisible();
  expect(batchBody).toMatchObject({device_ids: ['midi-1', 'lite-1'], command: 'playback.pause'});

  await page.getByLabel('Название новой группы устройств').fill('Гостиная');
  await page.getByRole('button', {name: 'Сохранить группу'}).click();
  await expect(page.getByRole('button', {name: 'Гостиная (1/2)'})).toBeVisible();

  await page.getByRole('link', {name: 'Музыка'}).click();
  await expect(page.getByText('Интернет-радио и потоки URL')).toBeVisible();
  await expect(page.getByText('Jazz FM')).toBeVisible();
  await page.getByLabel('Воспроизвести URL (.mp3 / .wav / .m3u / .pls)').fill('https://example.org/live.m3u');
  await page.getByRole('button', {name: 'Играть URL'}).click();
  await expect(page.getByText('Запущено воспроизведение потока.')).toBeVisible();

  await page.getByRole('link', {name: 'Настройки сервера'}).click();
  await expect(page.getByText('Интеграция Home Assistant (REST Discovery)')).toBeVisible();
  await expect(page.getByText(/entities: media_player/)).toBeVisible();
  await page.getByRole('button', {name: 'Показать YAML для Home Assistant'}).click();
  await expect(page.getByText(/<OPENQUASAR_SERVER_URL>/)).toBeVisible();
});

test('rejected credentials keep the panel locked', async ({page}) => {
  await page.route('**/api/v1/**', route =>
    route.fulfill({status:401,json:{error:'auth required'}}));
  await page.goto('/');
  await page.getByLabel('Ключ администратора').fill('invalid-fixture');
  await page.getByRole('button',{name:'Войти'}).click();
  await expect(page.getByRole('alert')).toContainText('Ключ администратора отклонён');
  await expect(page.getByRole('heading',{name:'Вход в админ-панель'})).toBeVisible();
  expect(await page.evaluate(() => sessionStorage.getItem('openquasar_admin_key'))).toBeNull();
});
