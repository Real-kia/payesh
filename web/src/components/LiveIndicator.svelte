<script lang="ts">
  import Icon from '../Icon.svelte';

  // Shows that numbers refresh by themselves: a pulsing dot while live, a
  // spinning ring during a refresh, how old the data is, and a manual refresh trigger.
  let {
    refreshing = false,
    updatedAt = null,
    onRefresh
  }: {
    refreshing?: boolean;
    updatedAt?: number | null;
    onRefresh?: () => void;
  } = $props();

  let now = $state(Date.now());
  let manualSpin = $state(false);
  let justUpdated = $state(false);
  let lastUpdatedAt: number | null = null;
  let spinTimer: number | undefined;
  let pulseTimer: number | undefined;

  $effect(() => {
    const timer = window.setInterval(() => (now = Date.now()), 1000);
    return () => window.clearInterval(timer);
  });

  $effect(() => {
    if (updatedAt != null && updatedAt !== lastUpdatedAt) {
      const hadPrevious = lastUpdatedAt !== null;
      lastUpdatedAt = updatedAt;
      if (hadPrevious) {
        justUpdated = true;
        window.clearTimeout(pulseTimer);
        pulseTimer = window.setTimeout(() => (justUpdated = false), 700);
      }
    }
  });

  $effect(() => () => {
    window.clearTimeout(spinTimer);
    window.clearTimeout(pulseTimer);
  });

  function handleRefresh() {
    if (!onRefresh || refreshing) return;
    manualSpin = true;
    window.clearTimeout(spinTimer);
    spinTimer = window.setTimeout(() => (manualSpin = false), 550);
    onRefresh();
  }

  const age = $derived(updatedAt ? Math.max(0, Math.round((now - updatedAt) / 1000)) : null);
  const spinning = $derived(refreshing || manualSpin);
</script>

<div class="live-group">
  <span class="live" class:refreshing class:just-updated={justUpdated} role="status" aria-live="polite" title="Updates automatically">
    <span class="mark" aria-hidden="true"></span>
    {#if refreshing}Updating…{:else if age !== null}Live · {age < 2 ? 'just now' : `${age}s ago`}{:else}Loading…{/if}
  </span>
  {#if onRefresh}
    <button
      class="refresh-btn"
      class:spinning
      type="button"
      onclick={handleRefresh}
      disabled={refreshing}
      aria-label="Refresh live data"
      title="Refresh now"
    >
      <span class="refresh-icon" aria-hidden="true"><Icon name="refresh" size={13} /></span>
    </button>
  {/if}
</div>

<style>
  .live-group {
    display: inline-flex;
    align-items: center;
    gap: 8px;
    white-space: nowrap;
  }
  .live {
    display: inline-flex;
    align-items: center;
    gap: 7px;
    color: var(--muted);
    font-size: 12px;
    font-variant-numeric: tabular-nums;
    white-space: nowrap;
  }
  .mark {
    position: relative;
    width: 8px;
    height: 8px;
    border-radius: 50%;
    background: var(--success, #3fb950);
    transition: transform 0.25s ease, background-color 0.2s ease;
  }
  .mark::after {
    content: '';
    position: absolute;
    inset: -3px;
    border-radius: 50%;
    border: 1.5px solid var(--success, #3fb950);
    opacity: 0;
  }
  .just-updated .mark {
    transform: scale(1.18);
  }
  .just-updated .mark::after {
    animation: pulse 0.7s cubic-bezier(0.16, 1, 0.3, 1);
  }
  .refreshing .mark {
    background: transparent;
    border: 2px solid var(--line-strong, var(--line));
    border-top-color: var(--accent);
    animation: spin 0.8s linear infinite;
  }
  .refreshing .mark::after {
    display: none;
  }
  .refresh-btn {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    width: 26px;
    height: 26px;
    padding: 0;
    border: 1px solid var(--line);
    border-radius: var(--radius-sm, 6px);
    background: var(--surface);
    color: var(--muted);
    cursor: pointer;
    transition: color 0.16s ease, border-color 0.16s ease, background-color 0.16s ease, transform 0.12s ease;
  }
  .refresh-btn:hover:not(:disabled) {
    color: var(--ink);
    border-color: var(--line-strong, var(--line));
    background: var(--surface-hover, rgba(255, 255, 255, 0.05));
  }
  .refresh-btn:active:not(:disabled) {
    transform: scale(0.93);
  }
  .refresh-btn:disabled {
    cursor: default;
    opacity: 0.75;
  }
  .refresh-icon {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    transition: transform 0.22s ease;
  }
  .refresh-btn:hover:not(:disabled):not(.spinning) .refresh-icon {
    transform: rotate(35deg);
  }
  .refresh-btn.spinning .refresh-icon {
    color: var(--accent);
    animation: spin 0.75s cubic-bezier(0.4, 0, 0.2, 1) infinite;
  }
  @keyframes pulse {
    0% { transform: scale(0.7); opacity: 0.75; }
    100% { transform: scale(1.9); opacity: 0; }
  }
  @keyframes spin {
    to { transform: rotate(360deg); }
  }
  @media (prefers-reduced-motion: reduce) {
    .mark, .refresh-btn, .refresh-icon { transition: none; }
    .just-updated .mark::after, .refreshing .mark, .refresh-btn.spinning .refresh-icon { animation: none; }
  }
</style>
