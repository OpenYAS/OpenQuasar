<script lang="ts">
  import {onMount} from 'svelte';
  import {MessageSquare, Plus, RefreshCw, Square, Trash2, Users} from '@lucide/svelte';
  import {APIError, client, errorText} from './api';
  import type {AIProfile, AIProviderSummary, AITrace} from './types';

  let {
    key,
    mode,
    report,
  }: {
    key: string;
    mode: 'profiles' | 'chat' | 'traces';
    report: (error: unknown) => void;
  } = $props();

  let providers = $state<AIProviderSummary[]>([]);
  let profiles = $state<AIProfile[]>([]);
  let traces = $state<AITrace[]>([]);
  let busy = $state(false);
  let streaming = $state(false);
  let error = $state('');
  let notice = $state('');
  let active: AbortController | undefined;

  // Profile editor state
  let editingId = $state('');
  let pId = $state('');
  let pName = $state('');
  let pProvider = $state('');
  let pModel = $state('');
  let pPrompt = $state('');
  let pRouting = $state('hybrid');
  let pDefault = $state(false);

  // Chat state
  let chatProfile = $state('');
  let chatInput = $state('');
  let chatMeta = $state('Готов к диалогу (SSE)');
  let messages = $state<Array<{role: 'user' | 'assistant'; content: string}>>([]);

  function request() {
    active?.abort();
    active = new AbortController();
    return active.signal;
  }

  function resetForm() {
    editingId = '';
    pId = '';
    pName = '';
    pProvider = providers[0]?.id ?? '';
    pModel = '';
    pPrompt = '';
    pRouting = 'hybrid';
    pDefault = false;
  }

  function startEdit(prof: AIProfile) {
    editingId = prof.id;
    pId = prof.id;
    pName = prof.name;
    pProvider = prof.provider_id;
    pModel = prof.model_id;
    pPrompt = prof.system_prompt ?? '';
    pRouting = prof.routing_mode ?? 'hybrid';
    pDefault = prof.is_default;
  }

  async function refresh() {
    const signal = request();
    busy = true;
    error = '';
    try {
      const api = client(key);
      if (mode === 'profiles') {
        const [provRes, profRes] = await Promise.all([api.aiProviders(signal), api.aiProfiles(signal)]);
        if (signal.aborted) return;
        providers = provRes.providers ?? [];
        profiles = profRes.profiles ?? [];
        if (!pProvider && providers.length) pProvider = providers[0].id;
      } else if (mode === 'chat') {
        const profRes = await api.aiProfiles(signal);
        if (signal.aborted) return;
        profiles = profRes.profiles ?? [];
        if (!chatProfile && profiles.length) {
          chatProfile = (profiles.find(p => p.is_default) ?? profiles[0]).id;
        }
      } else {
        const traceRes = await api.aiTraces(50, signal);
        if (signal.aborted) return;
        traces = traceRes.traces ?? [];
      }
    } catch (err) {
      if (signal.aborted) return;
      if (err instanceof APIError && err.status === 401) report(err);
      else error = errorText(err);
    } finally {
      if (!signal.aborted) busy = false;
    }
  }

  async function saveProfile(e: SubmitEvent) {
    e.preventDefault();
    if (busy) return;
    const signal = request();
    busy = true;
    error = '';
    notice = '';
    const body: Partial<AIProfile> = {
      id: pId.trim(),
      name: pName.trim(),
      provider_id: pProvider.trim(),
      model_id: pModel.trim(),
      system_prompt: pPrompt.trim() || undefined,
      routing_mode: pRouting,
      streaming: true,
      is_default: pDefault,
    };
    try {
      const api = client(key);
      if (editingId) {
        await api.aiUpdateProfile(editingId, body, signal);
        notice = `Профиль «${body.name}» обновлён.`;
      } else {
        await api.aiCreateProfile(body, signal);
        notice = `Профиль «${body.name}» создан.`;
      }
      resetForm();
      const profRes = await api.aiProfiles(signal);
      if (!signal.aborted) profiles = profRes.profiles ?? [];
    } catch (err) {
      if (signal.aborted) return;
      if (err instanceof APIError && err.status === 401) report(err);
      else error = errorText(err);
    } finally {
      if (!signal.aborted) busy = false;
    }
  }

  async function removeProfile(id: string) {
    if (busy) return;
    const signal = request();
    busy = true;
    error = '';
    notice = '';
    try {
      const api = client(key);
      await api.aiDeleteProfile(id, signal);
      notice = `Профиль ${id} удалён.`;
      const profRes = await api.aiProfiles(signal);
      if (!signal.aborted) profiles = profRes.profiles ?? [];
    } catch (err) {
      if (signal.aborted) return;
      if (err instanceof APIError && err.status === 401) report(err);
      else error = errorText(err);
    } finally {
      if (!signal.aborted) busy = false;
    }
  }

  async function sendChat(e: SubmitEvent) {
    e.preventDefault();
    const promptText = chatInput.trim();
    if (!promptText || streaming) return;
    const signal = request();
    chatInput = '';
    streaming = true;
    error = '';
    messages = [...messages, {role: 'user', content: promptText}, {role: 'assistant', content: ''}];
    const replyIdx = messages.length - 1;
    chatMeta = 'Генерация ответа...';
    try {
      const meta = await client(key).aiChatStream(
        {profile_id: chatProfile || undefined, messages: messages.slice(0, -1)},
        delta => {
          messages[replyIdx] = {role: 'assistant', content: messages[replyIdx].content + delta};
        },
        signal,
      );
      if (!signal.aborted) {
        chatMeta = `Готово${meta.total_tokens ? ` · ${meta.total_tokens} tok` : ''}${meta.finish_reason ? ` · ${meta.finish_reason}` : ''}`;
      }
    } catch (err) {
      if (!signal.aborted) {
        if (err instanceof APIError && err.status === 401) report(err);
        else {
          error = errorText(err);
          chatMeta = 'Ошибка генерации';
        }
      }
    } finally {
      streaming = false;
    }
  }

  $effect(() => {
    void mode;
    void refresh();
  });

  onMount(() => () => active?.abort());
</script>

{#if mode === 'profiles'}
  <div class="heading">
    <div><h1>Профили ассистентов</h1><p class="muted">Роли ассистента, выбор модели, системные промпты и маршрутизация речи.</p></div>
    <button class="button" onclick={() => void refresh()} disabled={busy}><RefreshCw size={16} aria-hidden="true" /> Обновить</button>
  </div>
  {#if error}<p class="alert error" role="alert">{error}</p>{/if}
  {#if notice}<p class="alert" role="status">{notice}</p>{/if}

  <div class="hw-stack">
    <section class="card grid gap-3">
      <h2><Plus size={17} aria-hidden="true" /> {editingId ? `Редактировать профиль ${editingId}` : 'Создать профиль'}</h2>
      <form class="grid gap-3" onsubmit={saveProfile}>
        <div class="actions">
          <input type="text" placeholder="ID (напр. home-fast)" bind:value={pId} required disabled={!!editingId || busy} />
          <input type="text" placeholder="Название" bind:value={pName} required disabled={busy} />
          {#if providers.length}
            <select aria-label="AI провайдер профиля" bind:value={pProvider} disabled={busy}>
              {#each providers as prov (prov.id)}
                <option value={prov.id}>{prov.name || prov.id}</option>
              {/each}
            </select>
          {:else}
            <input type="text" placeholder="Provider ID" bind:value={pProvider} required disabled={busy} />
          {/if}
          <input type="text" placeholder="Model ID" bind:value={pModel} required disabled={busy} />
          <select aria-label="Режим маршрутизации" bind:value={pRouting} disabled={busy}>
            <option value="hybrid">hybrid</option>
            <option value="custom_ai">custom_ai</option>
            <option value="original_alice">original_alice</option>
          </select>
        </div>
        <div class="actions">
          <input style="flex:1;min-width:220px" type="text" placeholder="Системный промпт (необязательно)" bind:value={pPrompt} disabled={busy} />
          <label class="actions" style="gap:6px"><input type="checkbox" bind:checked={pDefault} disabled={busy} /> По умолчанию</label>
          <button class="button primary" disabled={busy}>{editingId ? 'Сохранить профиль' : 'Создать профиль'}</button>
          {#if editingId}<button type="button" class="button" onclick={resetForm} disabled={busy}>Сбросить</button>{/if}
        </div>
      </form>
    </section>

    <section class="card grid gap-3">
      <h2><Users size={17} aria-hidden="true" /> Активные профили ({profiles.length})</h2>
      {#if profiles.length}
        <div class="device-grid">
          {#each profiles as prof (prof.id)}
            <div class="card">
              <div class="plugin-heading">
                <strong>{prof.name || prof.id}</strong>
                {#if prof.is_default}<span class="badge online">По умолчанию</span>{/if}
              </div>
              <small>{prof.id} · {prof.provider_id} / {prof.model_id} · {prof.routing_mode || 'hybrid'}</small>
              {#if prof.system_prompt}<p class="code-snippet">{prof.system_prompt}</p>{/if}
              <div class="actions" style="margin-top:10px">
                <button class="button" disabled={busy} onclick={() => startEdit(prof)}>Изменить</button>
                <button class="button" disabled={busy} onclick={() => void removeProfile(prof.id)}><Trash2 size={14} aria-hidden="true" /> Удалить</button>
              </div>
            </div>
          {/each}
        </div>
      {:else if !busy}
        <p class="muted">Профили не настроены.</p>
      {/if}
    </section>
  </div>
{:else if mode === 'chat'}
  <div class="heading">
    <div><h1>AI Chat Playground</h1><p class="muted">Тестирование потокового SSE-ответа через AI Gateway OpenQuasar.</p></div>
    <div class="actions">
      <select aria-label="Профиль чата" bind:value={chatProfile} disabled={streaming}>
        {#each profiles as prof (prof.id)}
          <option value={prof.id}>{prof.name || prof.id} ({prof.model_id})</option>
        {:else}<option value="">По умолчанию</option>{/each}
      </select>
      <button class="button" disabled={streaming} onclick={() => { messages = []; chatMeta = 'Чат очищен'; }}>Очистить чат</button>
    </div>
  </div>
  {#if error}<p class="alert error" role="alert">{error}</p>{/if}

  <section class="card grid gap-3">
    <div class="events" style="margin-top:0">
      {#if messages.length}
        <ul>
          {#each messages as msg, i (i)}
            <li>
              <div style="width:100%">
                <strong>{msg.role === 'user' ? 'Вы' : 'Ассистент'}</strong>
                <p style="margin-top:4px;white-space:pre-wrap">{msg.content || (streaming ? '…' : '')}</p>
              </div>
            </li>
          {/each}
        </ul>
      {:else}
        <p class="muted">Отправьте сообщение, чтобы проверить выбранный профиль ассистента.</p>
      {/if}
    </div>
    <small>{chatMeta}</small>
    <form class="actions" onsubmit={sendChat}>
      <input style="flex:1;min-width:220px" type="text" placeholder="Введите запрос..." bind:value={chatInput} disabled={streaming} />
      <button class="button primary" disabled={streaming || !chatInput.trim()}><MessageSquare size={15} aria-hidden="true" /> Отправить</button>
      {#if streaming}
        <button type="button" class="button" onclick={() => active?.abort()}><Square size={14} aria-hidden="true" /> Стоп</button>
      {/if}
    </form>
  </section>
{:else}
  <div class="heading">
    <div><h1>Request Inspector (Трассировка)</h1><p class="muted">Задержки TTFT, провайдеры, маршрутизация и статистика токенов AI Gateway.</p></div>
    <button class="button" onclick={() => void refresh()} disabled={busy}><RefreshCw size={16} aria-hidden="true" /> Обновить</button>
  </div>
  {#if error}<p class="alert error" role="alert">{error}</p>{/if}
  <section class="card events" style="margin-top:0">
    {#if traces.length}
      <ul>
        {#each traces as tr (tr.request_id)}
          <li>
            <div>
              <strong>{tr.model_id || tr.provider_id || tr.request_id}</strong>
              <span class="badge" class:online={tr.status === 'ok'} class:warn={tr.status !== 'ok'}>{tr.status}</span>
              <small>
                {tr.request_id} · {tr.device_id || 'Playground'} · маршрут: {tr.privacy_route}
                · TTFT: {tr.first_token_latency_ms ? `${tr.first_token_latency_ms} ms` : '—'}
                · всего: {tr.total_duration_ms} ms · {tr.usage?.total_tokens ?? 0} tok
              </small>
              {#if tr.error_message}<p class="error">{tr.error_message}</p>{/if}
            </div>
          </li>
        {/each}
      </ul>
    {:else if !busy}
      <p class="muted">Записей трассировки пока нет.</p>
    {/if}
  </section>
{/if}
