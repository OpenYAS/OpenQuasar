import {describe, expect, it, vi} from 'vitest';
import {client, errorText} from '../src/lib/api';
import {parseSetting} from '../src/lib/settings';
import {formatBatteryState, formatSpeechTelemetry, formatVoiceTurnTelemetry} from '../src/lib/telemetry';
import type {Setting} from '../src/lib/types';

const item:Setting = {
  id:'audio.volume_step', type:'integer', description:'test', secret:false, writable:true,
  runtime:true, restart_required:false, pending_restart:false, min:1, max:25,
};

describe('settings edits', () => {
  it('accepts the inclusive range and rejects blanks, fractions, unsafe integers and secrets', () => {
    expect(parseSetting(item,'1')).toBe(1);
    expect(parseSetting(item,'25')).toBe(25);
    for (const value of ['0','26','1.5','','9007199254740993','Infinity']) {
      expect(() => parseSetting(item,value)).toThrow();
    }
    expect(() => parseSetting({...item, secret:true},'2')).toThrow();
    expect(() => parseSetting({...item, write_only:true},'2')).toThrow();
  });

  it('encodes device IDs and compares against the snapshot revision', async () => {
    const fetcher = vi.fn<typeof fetch>().mockResolvedValue(new Response(JSON.stringify({
      code:'settings_revision_conflict',error:'stale',
    }), {status:409}));
    const result = client('fixture',fetcher).apply('one/two','rev-1',item.id,3);
    await expect(result).rejects.toMatchObject({status:409,code:'settings_revision_conflict'});
    await expect(result.catch(errorText)).resolves.toContain('Ревизия изменилась');
    const [path, init] = fetcher.mock.calls[0];
    expect(path).toBe('/api/v1/devices/one%2Ftwo/settings');
    expect(init?.method).toBe('PUT');
    expect(init?.redirect).toBe('error');
    expect(JSON.parse(init?.body as string)).toEqual({id:item.id,value:3,if_revision:'rev-1'});
  });

  it('dispatches audio.setMute, LED/Display Wire commands and reads AI/Speech capabilities', async () => {
    const fetcher = vi.fn<typeof fetch>()
      .mockResolvedValueOnce(new Response(JSON.stringify({request_id:'0',status:'ok',result:{muted:true}})))
      .mockResolvedValueOnce(new Response(JSON.stringify({request_id:'1',status:'ok',result:{text:'12:34'}})))
      .mockResolvedValueOnce(new Response(JSON.stringify({request_id:'2',status:'ok',error_code:'',result:{cleared:true,mode:'auto'}})))
      .mockResolvedValueOnce(new Response(JSON.stringify({request_id:'3',status:'error',error_code:'busy',error:'muted'})))
      .mockResolvedValueOnce(new Response(JSON.stringify({recognize:true,format:'pcm_s16le_16khz_mono',max_audio_bytes:327680})))
      .mockResolvedValueOnce(new Response(JSON.stringify({providers:[{id:'openai',type:'openai',name:'OpenAI',capabilities:{chat:true,streaming:true,list_models:true,tools:false},healthy:true}]})));
    const api = client('fixture', fetcher);
    await api.audioSetMute('orion-1', true);
    await api.displaySetText('orion-1', '12:34');
    await api.displayClear('orion-1', 'auto');
    const busyCall = api.ledSetRGB('orion-1', 1, 2, 3);
    await expect(busyCall).rejects.toMatchObject({code:'busy'});
    await expect(busyCall.catch(errorText)).resolves.toContain('Mic Mute');
    await expect(api.asrCapabilities()).resolves.toMatchObject({recognize:true,format:'pcm_s16le_16khz_mono'});
    await expect(api.aiProviders()).resolves.toMatchObject({providers:[{id:'openai',healthy:true}]});
    expect(JSON.parse(fetcher.mock.calls[0][1]?.body as string)).toEqual({command:'audio.setMute',payload:{muted:true}});
    expect(JSON.parse(fetcher.mock.calls[1][1]?.body as string)).toEqual({command:'display.setText',payload:{text:'12:34'}});
    expect(JSON.parse(fetcher.mock.calls[2][1]?.body as string)).toEqual({command:'display.clear',payload:{mode:'auto'}});
    expect(JSON.parse(fetcher.mock.calls[3][1]?.body as string)).toEqual({command:'led.setRGB',payload:{r:1,g:2,b:3}});
  });

  it('dispatches Timers & Alarms Wire commands and fetches server settings/traces', async () => {
    const fetcher = vi.fn<typeof fetch>()
      .mockResolvedValueOnce(new Response(JSON.stringify({request_id:'t1',status:'ok',result:{id:'timer_1',duration_sec:60,label:'Tea'}})))
      .mockResolvedValueOnce(new Response(JSON.stringify({request_id:'t2',status:'ok',result:{id:'alarm_1',hours:7,minutes:30}})))
      .mockResolvedValueOnce(new Response(JSON.stringify({request_id:'t3',status:'ok',result:{ringing:false,items:[{id:'timer_1',kind:'timer',duration:60,remaining:59,currently_playing:false}],missed_alerts:[{id:'timer_0',kind:'timer',label:'Eggs',expired_at:'2026-11-26T00:00:00Z'}]}})))
      .mockResolvedValueOnce(new Response(JSON.stringify({request_id:'t4',status:'ok',result:{action:'pause',id:'timer_1',ok:true}})))
      .mockResolvedValueOnce(new Response(JSON.stringify({traces:[{request_id:'req_1',privacy_route:'local',total_duration_ms:12,usage:{prompt_tokens:1,completion_tokens:2,total_tokens:3},status:'ok'}]})))
      .mockResolvedValueOnce(new Response(JSON.stringify({command:'playback.pause',results:[{device_id:'orion-1',status:'ok',http_status:200}]})))
      .mockResolvedValueOnce(new Response(JSON.stringify({integration:'openquasar_rest',protocol:'openquasar.v1',command_url:'/api/v1/devices/{id}/commands',batch_url:'/api/v1/commands/batch',state_poll_url:'/api/v1/integrations/homeassistant',devices:[],supported_batch:['playback.pause']})));
    const api = client('fixture', fetcher);
    await api.timerSet('orion-1', 60, 'Tea');
    await api.alarmSet('orion-1', 7, 30, [1, 3], 'Morning', 'Europe/Moscow');
    await expect(api.timersList('orion-1')).resolves.toMatchObject({ringing:false,items:[{id:'timer_1',kind:'timer'}],missed_alerts:[{id:'timer_0',kind:'timer'}]});
    await api.timerControl('orion-1', 'pause', 'timer_1');
    await expect(api.aiTraces(25)).resolves.toMatchObject({traces:[{request_id:'req_1',status:'ok'}]});
    await expect(api.batchCommand(['orion-1'], 'playback.pause', {})).resolves.toMatchObject({command:'playback.pause',results:[{device_id:'orion-1',status:'ok'}]});
    await expect(api.homeAssistant()).resolves.toMatchObject({integration:'openquasar_rest'});
    expect(JSON.parse(fetcher.mock.calls[0][1]?.body as string)).toEqual({command:'timers.set',payload:{duration_sec:60,label:'Tea'}});
    expect(JSON.parse(fetcher.mock.calls[1][1]?.body as string)).toEqual({command:'alarms.set',payload:{hours:7,minutes:30,days_of_week:[1,3],label:'Morning',timezone:'Europe/Moscow'}});
    expect(JSON.parse(fetcher.mock.calls[3][1]?.body as string)).toEqual({command:'timers.control',payload:{action:'pause',id:'timer_1'}});
    expect(fetcher.mock.calls[5][1]?.method).toBe('POST');
    expect(JSON.parse(fetcher.mock.calls[5][1]?.body as string)).toEqual({device_ids:['orion-1'],command:'playback.pause',payload:{}});
    expect(fetcher.mock.calls[6][1]?.method).toBe('GET');
  });

  it('supports device groups, Home Assistant YAML config, and media radio plugin commands', async () => {
    const fetcher = vi.fn<typeof fetch>()
      .mockResolvedValueOnce(new Response(JSON.stringify({groups: [{id: 'room', name: 'Room', device_ids: ['d1'], member_count: 1, online_count: 1}]})))
      .mockResolvedValueOnce(new Response(JSON.stringify({id: 'room', name: 'Room', device_ids: ['d1'], member_count: 1, online_count: 1})))
      .mockResolvedValueOnce(new Response(JSON.stringify({command: 'volume.set', group_id: 'room', results: [{device_id: 'd1', status: 'ok', http_status: 200}]})))
      .mockResolvedValueOnce(new Response(JSON.stringify({format: 'yaml', yaml: 'rest:\n  - resource: ...', device_count: 1, group_count: 1})))
      .mockResolvedValueOnce(new Response(JSON.stringify({request_id: 'm1', status: 'ok', result: {state: 'playing'}})))
      .mockResolvedValueOnce(new Response(JSON.stringify({request_id: 'm2', status: 'ok', result: {stations: [{id: 'jazz', name: 'Jazz', url: 'https://example.org/jazz.mp3'}]}})));
    const api = client('fixture', fetcher);
    await expect(api.groups()).resolves.toHaveLength(1);
    await expect(api.createGroup({name: 'Room', device_ids: ['d1']})).resolves.toMatchObject({id: 'room'});
    await expect(api.groupCommand('room', 'volume.set', {volume: 30})).resolves.toMatchObject({group_id: 'room'});
    await expect(api.homeAssistantConfig()).resolves.toMatchObject({format: 'yaml'});
    await api.mediaPlayURL('d1', 'https://example.org/stream.mp3', 'Stream');
    await expect(api.mediaStations('d1', 'add', {name: 'Jazz', url: 'https://example.org/jazz.mp3'})).resolves.toHaveLength(1);
    expect(fetcher.mock.calls[2][0]).toBe('/api/v1/groups/room/commands');
    expect(fetcher.mock.calls[3][0]).toBe('/api/v1/integrations/homeassistant/config?format=json');
    expect(JSON.parse(fetcher.mock.calls[4][1]?.body as string)).toEqual({command: 'media.play_url', payload: {url: 'https://example.org/stream.mp3', title: 'Stream'}});
  });

  it('supports Stage D/E media, audiobooks, skills, group prune, MQTT discovery, and smarthome endpoints', async () => {
    const fetcher = vi.fn<typeof fetch>()
      .mockResolvedValueOnce(new Response(JSON.stringify({pruned_ids: ['d2'], group: {id: 'room', name: 'Room', device_ids: ['d1'], member_count: 1, online_count: 1}})))
      .mockResolvedValueOnce(new Response(JSON.stringify({prefix: 'homeassistant', count: 1, entries: []})))
      .mockResolvedValueOnce(new Response(JSON.stringify({enabled: true, entities: [{entity_id: 'light.kitchen', state: 'on'}]})))
      .mockResolvedValueOnce(new Response(JSON.stringify({request_id: 's1', status: 'ok', result: {state: 'Playing'}})))
      .mockResolvedValueOnce(new Response(JSON.stringify({request_id: 's2', status: 'ok', result: {books: [], progress: {}, bookmarks: [], sleep_timer_sec: 0}})))
      .mockResolvedValueOnce(new Response(JSON.stringify({request_id: 's3', status: 'ok', result: {weather: {enabled: false}, shopping_count: 0, notes_count: 0, phrases_count: 0, shopping: [], notes: [], phrases: []}})));
    const api = client('fixture', fetcher);
    await expect(api.pruneGroupOffline('room')).resolves.toMatchObject({pruned_ids: ['d2']});
    await expect(api.homeAssistantMQTT()).resolves.toMatchObject({prefix: 'homeassistant', count: 1});
    await expect(api.smartHomeEntities()).resolves.toMatchObject({enabled: true});
    await api.mediaSeek('d1', 42);
    await expect(api.audiobookLibrary('d1')).resolves.toMatchObject({sleep_timer_sec: 0});
    await expect(api.skillsStatus('d1')).resolves.toMatchObject({shopping_count: 0});
    expect(fetcher.mock.calls[0][0]).toBe('/api/v1/groups/room/prune-offline');
    expect(fetcher.mock.calls[1][0]).toBe('/api/v1/integrations/homeassistant/mqtt');
    expect(fetcher.mock.calls[2][0]).toBe('/api/v1/smarthome/entities');
    expect(JSON.parse(fetcher.mock.calls[3][1]?.body as string)).toEqual({command: 'media.seek', payload: {position_sec: 42}});
  });

  it('formats real battery and speech telemetry without fabricating values', () => {
    expect(formatBatteryState(null)).toBe('—');
    expect(formatBatteryState({extra: {}})).toBe('—');
    expect(formatBatteryState({battery: {capacity_percent: 72, status: 'Discharging'}})).toBe('72% (Discharging)');
    expect(formatBatteryState({extra: {battery_percent: '91', battery_status: 'Charging'}})).toBe('91% (Charging)');
    expect(formatBatteryState({
      battery: {capacity_percent: 88, status: 'Charging', health_percent: 97, cycle_count: 42, is_pd: true, pd_protocol: 'USB_PD'},
    })).toBe('88% (Charging) · SOH 97% · 42 циклов · PD USB_PD');
    expect(formatVoiceTurnTelemetry({
      voice_last_turn_outcome: 'ok',
      voice_last_turn_vad_reason: 'silence',
      voice_last_turn_speech_ms: '1420.0',
      voice_last_turn_post_speech_ms: '215.4',
    })).toContain('Post-speech: 215.4 мс');
    expect(formatSpeechTelemetry(undefined)).toContain('пока нет выполненных запросов');
    expect(formatSpeechTelemetry({
      requests: 3, errors: 0, last_latency_ms: 25.1, avg_latency_ms: 31.4,
      last_mode: 'stream', last_stream_partials: 4, warmed_up: true, warmup_latency_ms: 140.2,
    })).toBe('warmup: 140.2 мс · last: 25.1 мс · avg: 31.4 мс · запросов: 3 · stream · partials: 4');
  });

  it('fetches speech health and dispatches multiroom group lifecycle endpoints', async () => {
    const fetcher = vi.fn<typeof fetch>()
      .mockResolvedValueOnce(new Response(JSON.stringify({ai: {enabled: false, streaming: false}, asr: {configured: true, available: true, status: 'available'}, tts: {configured: true, available: true, status: 'available'}})))
      .mockResolvedValueOnce(new Response(JSON.stringify({experimental: true, physical_hw_verified: false, active: false, members: [], unsupported_sources: ['spotify', 'bluetooth_capture']})))
      .mockResolvedValueOnce(new Response(JSON.stringify({experimental: true})))
      .mockResolvedValueOnce(new Response(JSON.stringify({experimental: true})))
      .mockResolvedValueOnce(new Response(JSON.stringify({command: 'playback.pause', results: []})))
      .mockResolvedValueOnce(new Response(JSON.stringify({stopped: true})));
    const api = client('fixture', fetcher);
    await expect(api.speechHealth()).resolves.toMatchObject({asr: {available: true}});
    await expect(api.groupMultiroom('living-room')).resolves.toMatchObject({experimental: true});
    await api.configureGroupMultiroom('living-room', {master_id: 'd1', slave_ids: ['d2'], experimental_pcm: true, encrypt_payload: true});
    await api.playGroupMultiroom('living-room', {url: 'http://127.0.0.1/stream.wav'});
    await api.pauseGroupMultiroom('living-room');
    await api.stopGroupMultiroom('living-room');
    expect(fetcher.mock.calls[0][0]).toBe('/api/v1/speech/health');
    expect(fetcher.mock.calls[1][0]).toBe('/api/v1/groups/living-room/multiroom');
    expect(fetcher.mock.calls[2][1]?.method).toBe('POST');
    expect(fetcher.mock.calls[3][0]).toBe('/api/v1/groups/living-room/multiroom/play');
    expect(fetcher.mock.calls[4][0]).toBe('/api/v1/groups/living-room/multiroom/pause');
    expect(fetcher.mock.calls[5][0]).toBe('/api/v1/groups/living-room/multiroom/stop');
  });
});
