import type {
  AIModelInfo, AIProfile, AIProviderSummary, AITrace, ASRCapabilities, ApplyResult, AudiobookStatus, BatchCommandResponse,
  CommandHistoryRow, CommandResult, Device, DeviceGroup, DeviceState, DisplayClearMode, EventRow, GroupMultiroomStatus, HAMQTTDiscovery,
  HomeAssistantDiscovery, LEDStateName, MediaStation, MediaStatus, MissedAlert, PlaybackCommand, Scalar, ServerPluginInfo,
  ServerSettingsSnapshot, SkillsStatus, SmartHomeEntity, Snapshot, SpeechHealthResponse, SpotifyPlayback, SpotifyStatus, Stats,
  TTSCapabilities, TimersListResult,
} from './types';

export const sessionKey = 'openquasar_admin_key';

export class APIError extends Error {
  constructor(readonly status: number, readonly code: string, message: string) {
    super(message);
    this.name = 'APIError';
  }
}

export function client(key: string, fetcher: typeof fetch = globalThis.fetch.bind(globalThis)) {
  async function json<T>(path: string, signal?: AbortSignal, value?: unknown, method = value === undefined ? 'GET' : 'PUT'): Promise<T> {
    const headers = new Headers({Accept: 'application/json', Authorization: 'Bearer ' + key});
    if (value !== undefined) headers.set('Content-Type', 'application/json');
    const timeout = AbortSignal.timeout(15000);
    const response = await fetcher('/api/v1' + path, {
      headers, signal: signal ? AbortSignal.any([signal, timeout]) : timeout,
      method,
      body: value === undefined ? undefined : JSON.stringify(value),
      cache: 'no-store', credentials: 'same-origin', redirect: 'error',
    });
    const body: unknown = await response.json().catch(() => undefined);
    if (!response.ok) {
      const error = body as {code?:unknown; error?:unknown} | undefined;
      throw new APIError(response.status, typeof error?.code === 'string' ? error.code : '',
        typeof error?.error === 'string' ? error.error : 'HTTP ' + response.status);
    }
    if (body === undefined) throw new APIError(response.status, 'invalid_response', 'Сервер вернул ответ без JSON.');
    return body as T;
  }
  const device = (id:string) => '/devices/' + encodeURIComponent(id);
  async function command(id: string, name: string, payload: object, signal?: AbortSignal) {
    const response = await json<CommandResult>(device(id) + '/commands', signal, {command: name, payload}, 'POST');
    if (response.status !== 'ok') {
      throw new APIError(422, response.error_code || 'command_failed', response.error || 'Устройство отклонило команду.');
    }
    return response;
  }
  return {
    stats: (s?:AbortSignal) => json<Stats>('/system/stats', s),
    events: (s?:AbortSignal) => json<EventRow[]>('/events', s),
    devices: (s?:AbortSignal) => json<Device[]>('/devices', s),
    device: (id:string, s?:AbortSignal) => json<Device>(device(id), s),
    state: (id:string, s?:AbortSignal) => json<DeviceState>(device(id) + '/state', s),
    commands: (id:string, s?:AbortSignal) => json<CommandHistoryRow[]>(device(id) + '/commands?limit=12', s),
    playback: (id: string, name: PlaybackCommand | 'volume.set', volume?: number, s?: AbortSignal) =>
      command(id, name, name === 'volume.set' ? {volume} : {}, s),
    audioSetMute: (id: string, muted: boolean, s?: AbortSignal) =>
      command(id, 'audio.setMute', {muted}, s),
    ledSetRGB: (id: string, r: number, g: number, b: number, s?: AbortSignal) =>
      command(id, 'led.setRGB', {r, g, b}, s),
    ledSetState: (id: string, state: LEDStateName, s?: AbortSignal) =>
      command(id, 'led.setState', {state}, s),
    displaySetText: (id: string, text: string, s?: AbortSignal) =>
      command(id, 'display.setText', {text}, s),
    displayClear: (id: string, mode: DisplayClearMode = 'auto', s?: AbortSignal) =>
      command(id, 'display.clear', {mode}, s),
    timersList: async (id: string, s?: AbortSignal): Promise<TimersListResult> => {
      const {result} = await command(id, 'timers.list', {}, s);
      const res = result as Partial<TimersListResult> | undefined;
      return {
        ringing: res?.ringing === true,
        items: Array.isArray(res?.items) ? res.items : [],
        missed_alerts: Array.isArray(res?.missed_alerts) ? (res.missed_alerts as MissedAlert[]) : [],
        persist_error: typeof res?.persist_error === 'string' ? res.persist_error : '',
      };
    },
    timerSet: (id: string, durationSec: number, label: string, s?: AbortSignal) =>
      command(id, 'timers.set', {duration_sec: durationSec, label}, s),
    alarmSet: (
      id: string,
      hours: number,
      minutes: number,
      daysOfWeek: number[],
      label: string,
      timezone?: string,
      s?: AbortSignal,
    ) => {
      const payload: Record<string, unknown> = {hours, minutes, days_of_week: daysOfWeek, label};
      if (timezone && timezone.trim() !== '') {
        payload.timezone = timezone.trim();
      }
      return command(id, 'alarms.set', payload, s);
    },
    timerControl: (
      id: string,
      action: 'pause' | 'resume' | 'cancel' | 'snooze' | 'cancel_all' | 'stop_ringing' | 'dismiss_missed',
      targetId?: string,
      snoozeSec?: number,
      s?: AbortSignal,
    ) => command(id, 'timers.control', {action, id: targetId, snooze_sec: snoozeSec}, s),
    asrCapabilities: (s?: AbortSignal) => json<ASRCapabilities>('/asr/capabilities', s),
    ttsCapabilities: (s?: AbortSignal) => json<TTSCapabilities>('/tts/capabilities', s),
    speechHealth: (s?: AbortSignal) => json<SpeechHealthResponse>('/speech/health', s),
    aiProviders: (s?: AbortSignal) => json<{providers: AIProviderSummary[]}>('/ai/providers', s),
    aiProviderHealth: (id: string, s?: AbortSignal) =>
      json<{status: string; provider_id: string}>('/ai/providers/' + encodeURIComponent(id) + '/health', s),
    aiProviderModels: (id: string, s?: AbortSignal) =>
      json<{provider_id: string; models: AIModelInfo[]}>('/ai/providers/' + encodeURIComponent(id) + '/models', s),
    aiProfiles: (s?: AbortSignal) => json<{profiles: AIProfile[]}>('/ai/profiles', s),
    aiCreateProfile: (profile: Partial<AIProfile>, s?: AbortSignal) =>
      json<AIProfile>('/ai/profiles', s, profile, 'POST'),
    aiUpdateProfile: (id: string, profile: Partial<AIProfile>, s?: AbortSignal) =>
      json<AIProfile>('/ai/profiles/' + encodeURIComponent(id), s, profile, 'PUT'),
    aiDeleteProfile: (id: string, s?: AbortSignal) =>
      json<{status: string; id: string}>('/ai/profiles/' + encodeURIComponent(id), s, undefined, 'DELETE'),
    aiTraces: (limit = 50, s?: AbortSignal) => json<{traces: AITrace[]}>('/ai/traces?limit=' + limit, s),
    serverPlugins: (s?: AbortSignal) =>
      json<{sandbox: string; status?: string; plugins: ServerPluginInfo[]}>('/plugins', s),
    validatePlugin: (manifest: unknown, s?: AbortSignal) =>
      json<{valid: boolean; plugin: string; version: string; type: string; sandbox: string}>('/plugins/validate', s, manifest, 'POST'),
    serverSettings: (s?: AbortSignal) => json<ServerSettingsSnapshot>('/settings', s),
    aiChatStream: async (
      req: {profile_id?: string; messages: Array<{role: string; content: string}>},
      onDelta: (delta: string) => void,
      s?: AbortSignal,
    ): Promise<{finish_reason?: string; request_id?: string; total_tokens?: number}> => {
      const headers = new Headers({Accept: 'text/event-stream', 'Content-Type': 'application/json', Authorization: 'Bearer ' + key});
      const response = await fetcher('/api/v1/ai/chat/stream', {
        headers, signal: s, method: 'POST', body: JSON.stringify(req),
        cache: 'no-store', credentials: 'same-origin', redirect: 'error',
      });
      if (!response.ok) {
        const body = await response.json().catch(() => undefined) as {code?: unknown; error?: unknown} | undefined;
        throw new APIError(response.status, typeof body?.code === 'string' ? body.code : '',
          typeof body?.error === 'string' ? body.error : 'HTTP ' + response.status);
      }
      if (!response.body) return {};
      const reader = response.body.getReader();
      const decoder = new TextDecoder();
      let buf = '';
      let evName = 'message';
      let doneMeta: {finish_reason?: string; request_id?: string; total_tokens?: number} = {};
      while (true) {
        const {done, value} = await reader.read();
        if (done) break;
        buf += decoder.decode(value, {stream: true});
        const lines = buf.split('\n');
        buf = lines.pop() ?? '';
        for (const rawLine of lines) {
          const line = rawLine.replace(/\r$/, '');
          if (line === '') {
            evName = 'message';
          } else if (line.startsWith('event:')) {
            evName = line.slice(6).trim();
          } else if (line.startsWith('data:')) {
            const payload = JSON.parse(line.slice(5).trim()) as Record<string, unknown>;
            if (evName === 'chunk' && typeof payload.delta === 'string') {
              onDelta(payload.delta);
            } else if (evName === 'error') {
              throw new APIError(502, 'AI_STREAM_ERROR', typeof payload.error === 'string' ? payload.error : 'Stream error');
            } else if (evName === 'done') {
              const usage = payload.usage as {total_tokens?: number} | undefined;
              doneMeta = {
                finish_reason: typeof payload.finish_reason === 'string' ? payload.finish_reason : undefined,
                request_id: typeof payload.request_id === 'string' ? payload.request_id : undefined,
                total_tokens: typeof usage?.total_tokens === 'number' ? usage.total_tokens : undefined,
              };
            }
          }
        }
      }
      return doneMeta;
    },
    spotifyPlayback: (id: string, name: SpotifyPlayback, s?: AbortSignal) =>
      command(id, name, {}, s),
    mediaStatus: async (id: string, s?: AbortSignal): Promise<MediaStatus> => {
      const {result} = await command(id, 'media.status', {}, s);
      const st = result as Partial<MediaStatus> | null | undefined;
      if (!st || typeof st.state !== 'string') {
        throw new APIError(502, 'invalid_media_status', 'Устройство вернуло неподдерживаемый статус медиа.');
      }
      return {
        state: st.state,
        track: st.track,
        queue_len: st.queue_len,
        queue_index: st.queue_index,
        shuffle: st.shuffle,
        repeat: st.repeat,
        local_media_root: st.local_media_root,
        local_queue_saved: st.local_queue_saved,
        local_queue_can_save: st.local_queue_can_save,
        favorites_count: st.favorites_count,
        history_count: st.history_count,
        stations: Array.isArray(st.stations) ? st.stations : [],
      };
    },
    mediaShuffle: (id: string, enabled?: boolean, s?: AbortSignal) =>
      command(id, 'media.shuffle', enabled === undefined ? {} : {enabled}, s),
    mediaRepeat: (id: string, mode: 'off' | 'one' | 'all', s?: AbortSignal) =>
      command(id, 'media.repeat', {mode}, s),
    mediaSeek: (id: string, positionSec: number, s?: AbortSignal) =>
      command(id, 'media.seek', {position_sec: positionSec}, s),
    mediaFavoriteAdd: (id: string, s?: AbortSignal) =>
      command(id, 'media.favorites', {action: 'add'}, s),
    mediaLocalQueue: (id: string, action: 'save_local' | 'resume_local', s?: AbortSignal) =>
      command(id, 'media.queue', {action}, s),
    mediaLocalPlaylist: (id: string, playlist: string, s?: AbortSignal) =>
      command(id, 'media.local', {action: 'play_m3u', playlist}, s),
    audiobookLibrary: async (id: string, s?: AbortSignal): Promise<AudiobookStatus> => {
      const {result} = await command(id, 'audiobook.library', {action: 'list'}, s);
      return result as AudiobookStatus;
    },
    audiobookPlay: (id: string, bookId: string, resume = true, s?: AbortSignal) =>
      command(id, 'audiobook.play', {book_id: bookId, resume}, s),
    audiobookChapterNext: (id: string, s?: AbortSignal) =>
      command(id, 'audiobook.chapter_next', {}, s),
    audiobookChapterPrev: (id: string, s?: AbortSignal) =>
      command(id, 'audiobook.chapter_prev', {}, s),
    audiobookBookmarkAdd: (id: string, note?: string, s?: AbortSignal) =>
      command(id, 'audiobook.bookmark_add', note ? {note} : {}, s),
    audiobookSleepTimer: (id: string, minutes: number, s?: AbortSignal) =>
      command(id, 'audiobook.sleep_timer', {minutes}, s),
    skillsStatus: async (id: string, s?: AbortSignal): Promise<SkillsStatus> => {
      const {result} = await command(id, 'skills.status', {}, s);
      return result as SkillsStatus;
    },
    skillsShopping: (id: string, action: 'list' | 'add' | 'remove' | 'clear', text?: string, s?: AbortSignal) =>
      command(id, 'skills.shopping', {action, ...(text ? {text} : {})}, s),
    skillsNotes: (id: string, action: 'list' | 'add' | 'remove', text?: string, s?: AbortSignal) =>
      command(id, 'skills.notes', {action, ...(text ? {text} : {})}, s),
    skillsPhrases: (id: string, action: 'list' | 'set' | 'remove', phrase?: string, reply?: string, s?: AbortSignal) =>
      command(id, 'skills.phrases', {action, ...(phrase ? {phrase} : {}), ...(reply ? {reply} : {})}, s),
    mediaPlayURL: (id: string, url: string, title?: string, artist?: string, s?: AbortSignal) =>
      command(id, 'media.play_url', {url, ...(title ? {title} : {}), ...(artist ? {artist} : {})}, s),
    mediaPlayStation: (id: string, stationId: string, s?: AbortSignal) =>
      command(id, 'media.play_station', {id: stationId}, s),
    mediaStations: async (
      id: string,
      action: 'list' | 'add' | 'remove',
      station?: {id?: string; name?: string; url?: string},
      s?: AbortSignal,
    ): Promise<MediaStation[]> => {
      const {result} = await command(id, 'media.stations', {action, ...station}, s);
      const res = result as {stations?: MediaStation[]} | undefined;
      return Array.isArray(res?.stations) ? res.stations : [];
    },
    spotifyStatus: async (id: string, s?: AbortSignal) => {
      const {result} = await command(id, 'spotify.status', {}, s);
      const status = result as Partial<SpotifyStatus> | null | undefined;
      if (!status || typeof status.connected !== 'boolean' || typeof status.logged_in !== 'boolean' ||
          typeof status.status !== 'string' || !Array.isArray(status.available_actions) ||
          !status.available_actions.every(action => typeof action === 'string') ||
          (status.runtime !== undefined && (!status.runtime || typeof status.runtime.state !== 'string' ||
            !Number.isInteger(status.runtime.restarts) || status.runtime.restarts < 0))) {
        throw new APIError(502, 'invalid_spotify_status', 'Устройство вернуло неподдерживаемый статус Spotify.');
      }
      return status as SpotifyStatus;
    },
    settings: async (id:string, s?:AbortSignal) => {
      const snapshot = await json<Snapshot>(device(id) + '/settings', s);
      if (snapshot?.version !== 1 || typeof snapshot.revision !== 'string' ||
          !Array.isArray(snapshot.settings) || !Array.isArray(snapshot.plugins)) {
        throw new APIError(502, 'invalid_snapshot', 'Сервер вернул неподдерживаемый снимок настроек.');
      }
      return snapshot;
    },
    apply: (id:string, revision:string, setting:string, value:Scalar, s?:AbortSignal) =>
      json<ApplyResult>(device(id) + '/settings', s, {id: setting, value, if_revision: revision}),
    batchCommand: (deviceIds: string[], cmd: string, payload: unknown, timeoutSec?: number, s?: AbortSignal) =>
      json<BatchCommandResponse>('/commands/batch', s, {
        device_ids: deviceIds,
        command: cmd,
        payload,
        ...(timeoutSec ? {timeout_sec: timeoutSec} : {}),
      }, 'POST'),
    groups: async (s?: AbortSignal): Promise<DeviceGroup[]> => {
      const res = await json<{groups?: DeviceGroup[]} | DeviceGroup[]>('/groups', s);
      if (Array.isArray(res)) return res;
      return Array.isArray(res?.groups) ? res.groups : [];
    },
    createGroup: (group: {id?: string; name: string; description?: string; device_ids: string[]}, s?: AbortSignal) =>
      json<DeviceGroup>('/groups', s, group, 'POST'),
    deleteGroup: (id: string, s?: AbortSignal) =>
      json<{deleted: boolean; id: string}>('/groups/' + encodeURIComponent(id), s, undefined, 'DELETE'),
    groupCommand: (groupId: string, cmd: string, payload: unknown, timeoutSec?: number, s?: AbortSignal) =>
      json<BatchCommandResponse & {group_id?: string; group_name?: string}>(
        '/groups/' + encodeURIComponent(groupId) + '/commands',
        s,
        {command: cmd, payload, ...(timeoutSec ? {timeout_sec: timeoutSec} : {})},
        'POST',
      ),
    pruneGroupOffline: (groupId: string, s?: AbortSignal) =>
      json<{pruned_ids?: string[]; group: DeviceGroup}>(
        '/groups/' + encodeURIComponent(groupId) + '/prune-offline',
        s,
        {},
        'POST',
      ),
    groupMultiroom: (groupId: string, s?: AbortSignal) =>
      json<GroupMultiroomStatus>('/groups/' + encodeURIComponent(groupId) + '/multiroom', s),
    configureGroupMultiroom: (
      groupId: string,
      cfg: {master_id: string; slave_ids?: string[]; experimental_pcm: boolean; encrypt_payload: boolean; source?: string},
      s?: AbortSignal,
    ) => json<Record<string, unknown>>('/groups/' + encodeURIComponent(groupId) + '/multiroom', s, cfg, 'POST'),
    playGroupMultiroom: (
      groupId: string,
      req: {url?: string; title?: string; artist?: string; source?: string},
      s?: AbortSignal,
    ) => json<Record<string, unknown>>('/groups/' + encodeURIComponent(groupId) + '/multiroom/play', s, req, 'POST'),
    pauseGroupMultiroom: (groupId: string, s?: AbortSignal) =>
      json<BatchCommandResponse>('/groups/' + encodeURIComponent(groupId) + '/multiroom/pause', s, {}, 'POST'),
    stopGroupMultiroom: (groupId: string, s?: AbortSignal) =>
      json<Record<string, unknown>>('/groups/' + encodeURIComponent(groupId) + '/multiroom/stop', s, {}, 'POST'),
    homeAssistant: (s?: AbortSignal) => json<HomeAssistantDiscovery>('/integrations/homeassistant', s),
    homeAssistantConfig: (s?: AbortSignal) =>
      json<{format: string; yaml: string; device_count: number; group_count: number}>('/integrations/homeassistant/config?format=json', s),
    homeAssistantMQTT: (s?: AbortSignal) =>
      json<HAMQTTDiscovery>('/integrations/homeassistant/mqtt', s),
    smartHomeEntities: (s?: AbortSignal) =>
      json<{enabled: boolean; allow_security_devices?: boolean; entities: SmartHomeEntity[]}>('/smarthome/entities', s),
  };
}

export function errorText(error: unknown): string {
  if (error instanceof APIError) {
    if (error.status === 401) return 'Ключ администратора отклонён.';
    if (error.status === 429) return 'Лимит попыток входа исчерпан. Повторите позже.';
    if (error.code === 'settings_revision_conflict') return 'Ревизия изменилась. Проверьте актуальные значения.';
    if (error.status === 422 && error.code === 'settings_capability_missing') return 'Этот клиент не объявляет поддержку настроек Wire.';
    if (error.code === 'command_unsupported') return 'Устройство не поддерживает эту команду или аппаратную функцию.';
    if (error.code === 'persistence_error') return 'Не удалось сохранить состояние на устройство (persistence error).';
    if (error.code === 'busy') return 'Оборудование занято или заблокировано переключателем Mic Mute.';
    if (error.code === 'device_offline') return 'Устройство отключено.';
    if (error.code === 'AI_GATEWAY_DISABLED') return 'AI Gateway отключён в конфигурации сервера.';
    if (error.code === 'TTS_DISABLED') return 'Синтез речи (TTS) не настроен на сервере.';
    return error.message;
  }
  if (error instanceof DOMException && error.name === 'TimeoutError') return 'Сервер не ответил вовремя.';
  return 'Не удалось связаться с сервером.';
}
