import type {DeviceState, SpeechTelemetry} from './types';

export function formatBatteryState(state: DeviceState['state'] | null | undefined): string {
  if (!state) return '—';
  const extra = state.extra;
  const pct = state.battery?.capacity_percent ??
    (extra?.battery_percent !== undefined && extra.battery_percent !== ''
      ? Number(extra.battery_percent)
      : undefined);
  const status = state.battery?.status || extra?.battery_status || '';
  const hasPct = pct !== undefined && Number.isFinite(pct);
  const base = hasPct && status ? `${pct}% (${status})` : hasPct ? `${pct}%` : status;
  const details: string[] = [];
  const soh = state.battery?.health_percent ??
    (extra?.battery_health_percent ? Number(extra.battery_health_percent) : undefined);
  if (soh !== undefined && Number.isFinite(soh)) details.push(`SOH ${soh}%`);
  const cycles = state.battery?.cycle_count ??
    (extra?.battery_cycle_count ? Number(extra.battery_cycle_count) : undefined);
  if (cycles !== undefined && Number.isFinite(cycles)) details.push(`${cycles} циклов`);
  const isPD = state.battery?.is_pd ??
    (extra?.battery_is_pd !== undefined ? extra.battery_is_pd === 'true' : undefined);
  const pdProto = state.battery?.pd_protocol || extra?.battery_pd_protocol || '';
  if (isPD === true) details.push(pdProto ? `PD ${pdProto}` : 'USB PD');
  if (!base && !details.length) return '—';
  return details.length ? `${base || 'Батарея'} · ${details.join(' · ')}` : base;
}

export function formatVoiceTurnTelemetry(extra?: Record<string, string>): string {
  if (!extra || !extra.voice_last_turn_outcome) return '';
  const stages: string[] = [];
  if (extra.voice_last_turn_speech_ms) stages.push(`Речь: ${extra.voice_last_turn_speech_ms} мс`);
  if (extra.voice_last_turn_vad_tail_ms) stages.push(`VAD tail: ${extra.voice_last_turn_vad_tail_ms} мс`);
  if (extra.voice_last_turn_asr_wait_ms) stages.push(`ASR: ${extra.voice_last_turn_asr_wait_ms} мс`);
  if (extra.voice_last_turn_intent_ms) stages.push(`Intent: ${extra.voice_last_turn_intent_ms} мс`);
  if (extra.voice_last_turn_tts_ms) stages.push(`TTS: ${extra.voice_last_turn_tts_ms} мс`);
  if (extra.voice_last_turn_playback_delay_ms) stages.push(`Play delay: ${extra.voice_last_turn_playback_delay_ms} мс`);
  if (extra.voice_last_turn_post_speech_ms) stages.push(`Post-speech: ${extra.voice_last_turn_post_speech_ms} мс`);
  if (extra.voice_last_turn_total_ms) stages.push(`Всего: ${extra.voice_last_turn_total_ms} мс`);
  const header = `Исход: ${extra.voice_last_turn_outcome}${extra.voice_last_turn_vad_reason ? ` (VAD: ${extra.voice_last_turn_vad_reason})` : ''}`;
  return stages.length ? `${header} · ${stages.join(' · ')}` : header;
}

export function formatSpeechTelemetry(telemetry?: SpeechTelemetry): string {
  if (!telemetry) return 'Замеры латентности: пока нет выполненных запросов';
  const parts: string[] = [];
  if (telemetry.warmed_up === true) {
    parts.push(
      telemetry.warmup_latency_ms !== undefined
        ? `warmup: ${telemetry.warmup_latency_ms.toFixed(1)} мс`
        : 'warmed up',
    );
  } else if (telemetry.warmed_up === false && telemetry.warmup_error) {
    parts.push(`warmup error: ${telemetry.warmup_error}`);
  }
  if (telemetry.requests > 0) {
    const base = telemetry.last_latency_ms !== undefined
      ? `last: ${telemetry.last_latency_ms.toFixed(1)} мс`
      : 'active';
    const avg = telemetry.avg_latency_ms !== undefined
      ? ` · avg: ${telemetry.avg_latency_ms.toFixed(1)} мс`
      : '';
    const mode = telemetry.last_mode ? ` · ${telemetry.last_mode}` : '';
    const partials = telemetry.last_stream_partials !== undefined
      ? ` · partials: ${telemetry.last_stream_partials}`
      : '';
    parts.push(`${base}${avg} · запросов: ${telemetry.requests}${telemetry.errors > 0 ? ` (ошибок: ${telemetry.errors})` : ''}${mode}${partials}`);
  }
  return parts.length ? parts.join(' · ') : 'Замеры латентности: пока нет выполненных запросов';
}
