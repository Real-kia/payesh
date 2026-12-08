<script lang="ts">
  import { ApiError, apiClient, type FleetTrafficSettings } from '../../api';
  import { PREVIEW_MODE } from '../../lib/env';

  let { isOwner, onAuthExpired }: { isOwner: boolean; onAuthExpired: () => void } = $props();
  let settings = $state<FleetTrafficSettings | null>(null);
  const enabled = $derived(settings?.enabled ?? null);
  let busy = $state(false);
  let error = $state('');
  let retry = $state(0);

  function showError(cause: unknown) {
    if (cause instanceof ApiError && cause.authExpired) onAuthExpired();
    error = cause instanceof ApiError ? cause.message : 'Fleet traffic settings could not be updated.';
  }

  $effect(() => {
    if (PREVIEW_MODE) return;
    const controller = new AbortController();
    function load(attempt: number) {
      if (attempt) error = '';
      void apiClient.getFleetTrafficSettings(controller.signal).then(
        (result) => { if (!controller.signal.aborted) settings = result; },
        (cause) => { if (!controller.signal.aborted) showError(cause); }
      );
    }
    load(retry);
    return () => controller.abort();
  });

  async function save(change: { enabled?: boolean; fine_seconds?: number }) {
    busy = true;
    error = '';
    try {
      settings = await apiClient.saveFleetTrafficSettings(change);
    } catch (cause) {
      showError(cause);
    } finally {
      busy = false;
    }
  }
</script>

<article class="panel">
  <div class="panel-heading">
    <div>
      <h2>Fleet traffic history</h2>
      <span class="muted">Keep detailed records for 24 hours and hourly totals for 30 days. Turning saving off leaves existing records available until they expire.</span>
    </div>
    {#if !PREVIEW_MODE && enabled !== null}
      <button class="button ghost small" type="button" role="switch" aria-checked={enabled} disabled={!isOwner || busy} onclick={() => void save({ enabled: !enabled })}>
        Save fleet traffic history <strong>{enabled ? 'On' : 'Off'}</strong>
      </button>
    {/if}
  </div>
  {#if settings?.enabled}
    <label class="detail">Detailed records every
      <select value={settings.fine_seconds} disabled={!isOwner || busy} onchange={(event) => void save({ fine_seconds: Number(event.currentTarget.value) })}>
        <option value={300}>5 minutes</option>
        <option value={60}>1 minute</option>
        <option value={30}>30 seconds</option>
        <option value={20}>20 seconds</option>
        <option value={15}>15 seconds</option>
      </select>
    </label>
    {#if settings.fine_seconds < 300}<p class="muted">Uses about {Math.round(180 / settings.fine_seconds)} MB for the last 24 hours. {settings.fine_seconds < 60 ? `Needs a sampling interval of ${settings.fine_seconds} seconds or less.` : 'Needs a sampling interval well under a minute.'}</p>{/if}
  {/if}
  {#if PREVIEW_MODE}
    <p class="muted">Available on the hub.</p>
  {:else if error}
    <p role="alert">{error} {#if enabled === null}<button class="button ghost small" type="button" onclick={() => retry++}>Retry</button>{/if}</p>
  {:else if enabled === null}
    <p class="muted" role="status">Loading fleet traffic settings…</p>
  {:else if !isOwner}
    <p class="muted">The hub owner can change this setting.</p>
  {/if}
</article>

<style>
  .panel { margin-bottom: 16px; }
  .panel-heading { flex-wrap: wrap; gap: 12px; }
  .button strong { margin-left: 4px; }
  .detail { display: flex; align-items: center; flex-wrap: wrap; gap: 8px; margin-top: 12px; }
  .detail select { width: auto; }
</style>
