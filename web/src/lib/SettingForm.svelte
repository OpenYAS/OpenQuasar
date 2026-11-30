<script lang="ts">
  import { Switch } from 'bits-ui';
  import type {Scalar, Setting} from './types';
  import {editable, parseSetting} from './settings';

  let {setting, busy, save}: {setting: Setting; busy: boolean; save: (id: string, value: Scalar) => Promise<void>} = $props();
  let value = $state('');
  let checked = $state(false);
  let error = $state('');
  let selected = $derived(setting.value ?? setting.effective);

  $effect(() => {
    value = selected === undefined ? '' : String(selected);
    checked = selected === true;
    error = '';
  });

  async function submit(event: SubmitEvent) {
    event.preventDefault();
    error = '';
    try {
      await save(setting.id, parseSetting(setting, setting.type === 'boolean' ? checked : value));
    } catch (err) {
      error = err instanceof Error ? err.message : 'Не удалось проверить значение.';
    }
  }
</script>

<form class="setting" data-setting-id={setting.id} onsubmit={submit}>
  <div>
    <label for={'setting-' + setting.id}>{setting.id}</label>
    <p class="muted">{setting.description}</p>
    {#if setting.secret || setting.write_only}
      <p class="muted">Секретная настройка доступна через локальный SDK.</p>
    {:else}
      <p data-effective>Действует: {setting.effective ?? '—'}</p>
      {#if setting.pending_restart}
        <p class="pending" data-pending>Ожидает перезапуска: {String(selected)}</p>
      {:else if setting.restart_required}
        <p class="muted">Применяется после перезапуска.</p>
      {/if}
    {/if}
  </div>
  {#if editable(setting)}
    <div class="field-actions">
      {#if setting.type === 'boolean'}
        <Switch.Root id={'setting-' + setting.id} class="switch" aria-label={setting.id} bind:checked disabled={busy}>
          <Switch.Thumb class="switch-thumb" />
        </Switch.Root>
      {:else if setting.options?.length}
        <select id={'setting-' + setting.id} bind:value disabled={busy}>
          {#each setting.options as option}<option value={option}>{option}</option>{/each}
        </select>
      {:else if setting.type === 'integer' || setting.type === 'float'}
        <input id={'setting-' + setting.id} type="number" step={setting.type === 'integer' ? '1' : 'any'}
          min={setting.min_float ?? setting.min} max={setting.max_float ?? setting.max} value={value}
          oninput={e => value = e.currentTarget.value} required disabled={busy} />
      {:else}
        <input id={'setting-' + setting.id} bind:value disabled={busy} />
      {/if}
      <button class="button primary" type="submit" disabled={busy}>Применить</button>
    </div>
  {/if}
  {#if error}<p role="alert" class="error">{error}</p>{/if}
</form>
