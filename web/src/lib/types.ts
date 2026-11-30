export type Scalar = boolean | number | string;
export type SettingType = 'boolean' | 'integer' | 'float' | 'string';
export interface Setting {
  id: string;
  plugin_id?: string;
  type: SettingType;
  description: string;
  min?: number;
  max?: number;
  min_float?: number;
  max_float?: number;
  options?: string[];
  value?: Scalar;
  effective?: Scalar;
  secret: boolean;
  write_only?: boolean;
  writable: boolean;
  runtime: boolean;
  restart_required: boolean;
  pending_restart: boolean;
}
export interface Plugin {
  id: string;
  name: string;
  version: string;
  api_version: number;
  status: string;
  enabled: boolean;
  failure_stage?: string;
  commands: string[];
}
export interface Snapshot {
  version: 1;
  revision: string;
  settings: Setting[];
  plugins: Plugin[];
}
export interface ApplyResult {
  version: 1;
  id: string;
  revision: string;
  pending_restart: boolean;
  changed: boolean;
}
export interface Device {
  id: string;
  name?: string;
  model?: string;
  platform?: string;
  firmware?: string;
  online: boolean;
  capabilities?: Record<string, boolean>;
  last_seen?: string;
}
export interface BatteryState {
  capacity_percent?: number;
  status?: string;
  health_percent?: number;
  cycle_count?: number;
  is_pd?: boolean;
  pd_protocol?: string;
}
export interface DeviceState {
  device_id: string;
  online: boolean;
  state: {
    volume?: number; muted?: boolean; playing?: boolean;
    track?: Record<string, string> | string; title?: string; artist?: string; provider?: string; media_player?: string;
    battery?: BatteryState;
    extra?: Record<string, string>;
  } | null;
}
export type PlaybackCommand = 'playback.play' | 'playback.pause' | 'playback.stop' | 'playback.next' | 'playback.prev';
export type LEDStateName = 'listening' | 'thinking' | 'speaking' | 'volume' | 'muted' | 'off';
export type DisplayClearMode = 'auto' | 'blank';
export interface CommandHistoryRow {
  request_id: string;
  command: string;
  status: string;
  error?: string;
  error_code?: string;
  created_at?: string | number;
}
export interface CommandResult {
  request_id: string;
  status: string;
  error?: string;
  error_code?: string;
  result?: unknown;
}
export interface SpotifyStatus {
  connected: boolean;
  logged_in: boolean;
  status: string;
  title?: string;
  artist?: string;
  available_actions: string[];
  runtime?: {state: string; pid?: number; restarts: number; last_exit?: number};
}
export type SpotifyPlayback = 'spotify.play' | 'spotify.pause' | 'spotify.next' | 'spotify.prev';
export interface Stats {
  server_version: string;
  uptime_seconds: number;
  wire_version: number;
  devices_online: number;
  devices_total: number;
  ws_sessions: number;
  ai_enabled: boolean;
  goroutines: number;
  mem_alloc_mb: number;
}
export interface EventRow {
  seq: number;
  time: string | number;
  type: string;
  device_id: string;
  data?: unknown;
}
export interface SpeechTelemetry {
  requests: number;
  errors: number;
  last_latency_ms?: number;
  avg_latency_ms?: number;
  last_mode?: string;
  last_stream_partials?: number;
  warmed_up?: boolean;
  warmup_latency_ms?: number;
  warmup_error?: string;
  updated_at?: string;
}
export interface SpeechHealthStatus {
  configured: boolean;
  available: boolean;
  status: string;
  backend?: string;
  model?: string;
  voice?: string;
  language?: string;
  streaming?: boolean;
  streaming_partials?: boolean;
  detail?: string;
  checked_at?: string;
  telemetry?: SpeechTelemetry;
}
export interface SpeechHealthResponse {
  ai: { enabled: boolean; streaming: boolean; default_profile?: string };
  asr: SpeechHealthStatus;
  tts: SpeechHealthStatus;
}
export interface GroupMultiroomSession {
  group_id: string;
  session_id: string;
  master_id: string;
  slave_ids: string[];
  experimental_pcm: boolean;
  encrypt_payload: boolean;
  source?: string;
  updated_at: string;
}
export interface GroupMultiroomMember {
  device_id: string;
  name?: string;
  online: boolean;
  multiroom_capable: boolean;
  role: string;
  experimental: boolean;
  payload_encrypted: boolean;
  experimental_pcm?: boolean;
  sync_converged: boolean;
  sync_offset_us?: string;
  pcm_frames_sent?: string;
  output_delay_ms?: string;
}
export interface GroupMultiroomStatus {
  experimental: boolean;
  physical_hw_verified: boolean;
  active: boolean;
  session?: GroupMultiroomSession;
  members: GroupMultiroomMember[];
  unsupported_sources: string[];
}
export interface ASRCapabilities {
  recognize: boolean;
  streaming?: boolean;
  streaming_partials?: boolean;
  format: string;
  max_audio_bytes?: number;
  backend?: string;
  model?: string;
  language?: string;
  default_profile?: string;
  telemetry?: SpeechTelemetry;
}
export interface TTSCapabilities {
  synthesize: boolean;
  formats: string[];
  streaming: boolean;
  model?: string;
  voice?: string;
  default_profile?: string;
  telemetry?: SpeechTelemetry;
}
export interface MediaStation {
  id: string;
  name: string;
  url: string;
}
export interface MediaStatus {
  state: string;
  track?: {title?: string; artist?: string; album?: string; url?: string; type?: string; duration?: number; position?: number};
  queue_len?: number;
  queue_index?: number;
  shuffle?: boolean;
  repeat?: 'off' | 'one' | 'all' | string;
  local_media_root?: string;
  local_queue_saved?: boolean;
  local_queue_can_save?: boolean;
  favorites_count?: number;
  history_count?: number;
  stations?: MediaStation[];
}
export interface AudiobookChapter {
  index: number;
  title: string;
  local_path?: string;
  url?: string;
  duration_sec?: number;
}
export interface Audiobook {
  id: string;
  title: string;
  author?: string;
  chapters: AudiobookChapter[];
}
export interface AudiobookStatus {
  active_book_id?: string;
  books: Audiobook[];
  progress: Record<string, {book_id: string; chapter_idx: number; position_sec: number}>;
  bookmarks: Array<{id: string; book_id: string; chapter_idx: number; position_sec: number; note?: string}>;
  sleep_timer_sec: number;
}
export interface SkillsStatus {
  weather: {enabled: boolean; city?: string; has_coords?: boolean};
  shopping_count: number;
  notes_count: number;
  phrases_count: number;
  shopping: Array<{id: string; text: string; checked?: boolean}>;
  notes: Array<{id: string; text: string}>;
  phrases: Array<{phrase: string; reply: string}>;
}
export interface DeviceGroup {
  id: string;
  name: string;
  description?: string;
  device_ids: string[];
  member_count: number;
  online_count: number;
  created_at?: string;
  updated_at?: string;
}
export interface AIProviderSummary {
  id: string;
  type: string;
  name: string;
  capabilities: {
    chat: boolean;
    streaming: boolean;
    list_models: boolean;
    tools: boolean;
  };
  healthy: boolean;
  health_error?: string;
}
export interface AIModelInfo {
  id: string;
  name: string;
  provider: string;
  context_window?: number;
  supports_streaming: boolean;
}
export interface AIProfile {
  id: string;
  name: string;
  description?: string;
  provider_id: string;
  model_id: string;
  system_prompt?: string;
  temperature?: number;
  max_tokens?: number;
  context_retention?: number;
  routing_mode?: string;
  preferred_asr?: string;
  preferred_tts?: string;
  streaming: boolean;
  is_default: boolean;
}
export interface TimerItem {
  id: string;
  kind?: 'timer' | 'alarm' | string;
  duration: number;
  remaining: number;
  label?: string;
  paused?: boolean;
  currently_playing: boolean;
  target_time?: string;
  days_of_week?: number[];
  timezone?: string;
}
export interface MissedAlert {
  id: string;
  kind: 'timer' | 'alarm' | string;
  label?: string;
  expired_at: string;
}
export interface TimersListResult {
  ringing: boolean;
  items: TimerItem[];
  missed_alerts?: MissedAlert[];
  persist_error?: string;
}
export interface AITrace {
  request_id: string;
  device_id?: string;
  session_id?: string;
  profile_id?: string;
  provider_id?: string;
  provider_type?: string;
  model_id?: string;
  privacy_route: string;
  start_time: string;
  first_token_latency_ms?: number;
  total_duration_ms: number;
  usage: {
    prompt_tokens: number;
    completion_tokens: number;
    total_tokens: number;
  };
  status: string;
  error_message?: string;
}
export interface ServerPluginInfo {
  manifest: {
    id: string;
    name: string;
    version: string;
    type: string;
    description?: string;
    author?: string;
    requested_permissions: string[];
  };
  state: string;
  approved: boolean;
}
export interface ServerSettingsSnapshot {
  server: {
    version: string;
    listen: string;
    database_path: string;
    hello_timeout_sec: number;
    shutdown_grace_sec: number;
    event_history: number;
    compat_listen?: string;
    compat_mode?: string;
  };
  heartbeat: { interval_sec: number; timeout_sec: number };
  command: { default_timeout_sec: number; max_dedup_entries: number };
  limits: Record<string, unknown>;
  auth: { open_registration: boolean; preissued_devices_count: number };
  ai: { enabled: boolean; default_profile?: string; providers_count: number; profiles_count: number };
  plugins: { sandbox: string };
  wire: { protocol: string; version: number };
  smarthome?: {
    enabled: boolean;
    provider?: string;
    allow_security_devices: boolean;
    allowed_domains?: string[];
    allowed_entities_count?: number;
    device_permissions_count?: number;
    device_requests_per_minute?: number;
  };
}
export interface BatchCommandResult {
  device_id: string;
  status: 'ok' | 'error' | 'skipped_offline' | 'skipped_unsupported' | string;
  request_id?: string;
  http_status: number;
  result?: unknown;
  error_code?: string;
  error?: string;
}
export interface BatchCommandResponse {
  command: string;
  results: BatchCommandResult[];
  summary?: {
    total: number;
    dispatched: number;
    succeeded: number;
    failed: number;
    skipped_offline: number;
    skipped_unsupported: number;
    partial_failure: boolean;
  };
}
export interface HAMQTTDiscovery {
  prefix: string;
  count: number;
  entries: Array<{component: string; discovery_topic: string; payload: Record<string, unknown>}>;
}
export interface SmartHomeEntity {
  entity_id: string;
  state: string;
  domain?: string;
  name?: string;
}
export interface HAEntityDescriptor {
  domain: string;
  object_id: string;
  name: string;
  command?: string;
  state_path?: string;
  availability: string;
}
export interface HADeviceDescriptor {
  id: string;
  name: string;
  model?: string;
  platform?: string;
  online: boolean;
  state: {
    volume?: number;
    muted?: boolean;
    playing?: boolean;
    mic_muted?: boolean;
    timers_active: number;
    alarm_ringing: boolean;
    missed_alerts?: number;
    display_mode?: string;
    battery_percent?: number;
    battery_status?: string;
    battery_charging?: boolean;
    battery_health_percent?: number;
    battery_cycle_count?: number;
    battery_is_pd?: boolean;
    battery_pd_protocol?: string;
    media_source?: string;
    voice_mode?: string;
    asr_status?: string;
    tts_status?: string;
    multiroom_role?: string;
    multiroom_encrypted?: boolean;
    track?: Record<string, string>;
  };
  entities: HAEntityDescriptor[];
}
export interface HAGroupDescriptor {
  id: string;
  name: string;
  device_ids: string[];
  command_url: string;
}
export interface HomeAssistantDiscovery {
  integration: string;
  protocol: string;
  command_url: string;
  batch_url: string;
  state_poll_url: string;
  events_stream_url?: string;
  config_yaml_url?: string;
  devices: HADeviceDescriptor[];
  groups?: HAGroupDescriptor[];
  supported_batch: string[];
}
