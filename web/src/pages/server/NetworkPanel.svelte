<script lang="ts">
  import { onDestroy } from 'svelte';
  import TrafficChart from '../../TrafficChart.svelte';
  import ConnectionsPanel from '../../components/ConnectionsPanel.svelte';
  import StatusPill from '../../components/StatusPill.svelte';
  import { ApiError, apiClient, type IPTrafficResponse, type TrafficUsage } from '../../api';
  import { formatNetworkRate } from '../../network';
  import { formatDateTimeInTz } from '../../timezone';
  import { currentNetworkRate, formatBytes, percentage } from '../../lib/format';
  import { PREVIEW_MODE } from '../../lib/env';
  import type { PreviewChartData, PreviewChartRange, PreviewServer } from '../../preview/fixtures';

  let { server, chartData, range = $bindable(), timezone, theme, loading = false, error = '', onAuthExpired }: {
    server: PreviewServer;
    chartData: PreviewChartData | null;
    range: PreviewChartRange;
    timezone: string;
    theme: string;
    loading?: boolean;
    error?: string;
    onAuthExpired: () => void;
  } = $props();

  // Traffic used in a date range. Inputs are completed UTC hours.
  const defaultEnd = new Date(Math.floor(Date.now() / 3600000) * 3600000);
  let trafficFrom = $state(new Date(defaultEnd.getTime() - 86400000).toISOString().slice(0, 16));
  let trafficTo = $state(defaultEnd.toISOString().slice(0, 16));
  let usage = $state<TrafficUsage | null>(null);
  let usageBusy = $state(false);
  let usageError = $state('');
  let controller: AbortController | null = null;

  let ipSort = $state<'bytes' | 'rate'>('bytes');
  let ipTraffic = $state<IPTrafficResponse | null>(null);
  let ipBusy = $state(false);
  let ipError = $state('');
  let ipController: AbortController | null = null;

  const hasRates = $derived(!!chartData && (chartData.networkRx?.some((v) => v !== null) || chartData.networkTx?.some((v) => v !== null)));
  const used = $derived(percentage(server.traffic.countedBytes, server.traffic.allowanceBytes));

  function preset(hours: number) {
    const end = new Date(Math.floor(Date.now() / 3600000) * 3600000);
    trafficTo = end.toISOString().slice(0, 16);
    trafficFrom = new Date(end.getTime() - hours * 3600000).toISOString().slice(0, 16);
    void loadUsage();
  }

  async function loadUsage(): Promise<void> {
    usage = null;
    usageError = '';
    const from = new Date(trafficFrom + 'Z');
    const to = new Date(trafficTo + 'Z');
    if (!Number.isFinite(from.getTime()) || !Number.isFinite(to.getTime()) || to <= from || to.getTime() - from.getTime() > 90 * 86400000 || from.getTime() % 3600000 || to.getTime() % 3600000 || to.getTime() > Math.floor(Date.now() / 3600000) * 3600000) {
      usageError = 'Choose completed UTC hours, from before to, spanning at most 90 days.';
      return;
    }
    if (PREVIEW_MODE) { usageError = 'Traffic history is read from the hub and is unavailable in the fixture preview.'; return; }
    const id = server.id;
    const current = new AbortController();
    controller?.abort();
    controller = current;
    usageBusy = true;
    const timeout = window.setTimeout(() => current.abort(), 15000);
    try {
      const result = await apiClient.queryTrafficUsage(id, { from: from.toISOString(), to: to.toISOString(), signal: current.signal });
      if (controller === current && !current.signal.aborted && server.id === id) usage = result;
    } catch (error) {
      if (controller === current && server.id === id) usageError = error instanceof ApiError ? error.message : 'Traffic history could not be loaded. Please retry.';
      if (error instanceof ApiError && error.authExpired) onAuthExpired();
    } finally {
      window.clearTimeout(timeout);
      if (controller === current) usageBusy = false;
    }
  }

  async function loadIPTraffic(): Promise<void> {
    if (PREVIEW_MODE) {
      ipTraffic = null;
      ipError = '';
      return;
    }
    const id = server.id;
    const current = new AbortController();
    ipController?.abort();
    ipController = current;
    ipBusy = true;
    ipError = '';
    const timeout = window.setTimeout(() => current.abort(), 15000);
    try {
      const result = await apiClient.queryIPTraffic(id, { sort: ipSort, signal: current.signal });
      if (ipController === current && !current.signal.aborted && server.id === id) ipTraffic = result;
    } catch (err) {
      if (ipController === current && server.id === id) {
        ipError = err instanceof ApiError ? err.message : 'Per-IP traffic could not be loaded.';
      }
      if (err instanceof ApiError && err.authExpired) onAuthExpired();
    } finally {
      window.clearTimeout(timeout);
      if (ipController === current) ipBusy = false;
    }
  }

  $effect(() => {
    void server.id;
    void ipSort;
    void loadIPTraffic();
  });

  onDestroy(() => {
    controller?.abort();
    ipController?.abort();
  });
</script>

<div class="rates">
  <div class="rate-card"><span class="muted">Download now</span><strong class="tabular">{formatNetworkRate(currentNetworkRate(server, 'download'))}</strong></div>
  <div class="rate-card"><span class="muted">Upload now</span><strong class="tabular">{formatNetworkRate(currentNetworkRate(server, 'upload'))}</strong></div>
</div>

<article class="panel">
  <div class="panel-heading">
    <div><h2>Download & upload bandwidth</h2><span class="muted">{timezone}</span></div>
    <div class="segmented" role="group" aria-label="Traffic chart time range">
      {#each [['15m', '15 min'], ['1h', '1 hour'], ['24h', '24 hours']] as [id, label] (id)}
        <button type="button" aria-pressed={range === id} onclick={() => (range = id as PreviewChartRange)}>{label}</button>
      {/each}
    </div>
  </div>
  {#if chartData && hasRates}
    <div class="legend"><span><i class="legend-dot accent"></i> Download</span><span><i class="legend-dot muted-dot"></i> Upload</span></div>
    {#key `${range}-${theme}-${server.id}-${timezone}-traffic`}
      <TrafficChart data={chartData} {timezone} />
    {/key}
    {#if chartData.missingNetworkTiming}<p class="muted">Some older summaries lack timing data and are omitted from this rate chart. Recorded traffic totals remain available below.</p>{/if}
  {:else if loading}
    <div class="unavailable-panel" role="status"><strong>Loading bandwidth history…</strong><span>Fetching the selected time range.</span></div>
  {:else if error}
    <p class="error-text" role="alert">{error}</p>
  {:else if chartData?.missingNetworkTiming}
    <div class="unavailable-panel"><strong>Historical bandwidth timing unavailable</strong><span>Older summaries lack the timing needed to calculate rates. Try a recent range; recorded traffic totals remain available below.</span></div>
  {:else}
    <div class="unavailable-panel"><strong>Waiting for network samples</strong><span>At least two consecutive network counter samples are needed to calculate bandwidth rate.</span></div>
  {/if}
</article>

<article class="panel">
  <div class="panel-heading"><div><h2>Traffic used in a date range</h2><span class="muted">Completed hours, UTC</span></div></div>
  <div class="presets" role="group" aria-label="Quick ranges">
    {#each [[24, 'Last 24 hours'], [24 * 7, 'Last 7 days'], [24 * 30, 'Last 30 days']] as [hours, label] (hours)}
      <button class="button ghost small" type="button" disabled={usageBusy} onclick={() => preset(Number(hours))}>{label}</button>
    {/each}
  </div>
  <form class="range-form" onsubmit={(event) => { event.preventDefault(); void loadUsage(); }}>
    <label>From<input type="datetime-local" step="3600" required bind:value={trafficFrom} disabled={usageBusy} /></label>
    <label>To<input type="datetime-local" step="3600" required bind:value={trafficTo} disabled={usageBusy} /></label>
    <button class="button primary" type="submit" disabled={usageBusy}>{#if usageBusy}<span class="version-spinner" aria-hidden="true"></span>Calculating…{:else}Calculate usage{/if}</button>
  </form>
  {#if usageError}<p class="error-text" role="alert">{usageError}</p>{/if}
  {#if usage}
    <p class="muted period">{formatDateTimeInTz(usage.from, timezone)} → {formatDateTimeInTz(usage.to, timezone)}</p>
    <div class="usage" aria-live="polite">
      <div><span class="muted">Download</span><strong class="tabular">{usage.download_bytes === null ? 'Unavailable' : formatBytes(usage.download_bytes)}</strong><small class="muted">{usage.download_hours}/{usage.requested_hours} hours recorded</small></div>
      <div><span class="muted">Upload</span><strong class="tabular">{usage.upload_bytes === null ? 'Unavailable' : formatBytes(usage.upload_bytes)}</strong><small class="muted">{usage.upload_hours}/{usage.requested_hours} hours recorded</small></div>
      <div><span class="muted">Total recorded</span><strong class="tabular">{usage.total_bytes === null ? 'Unavailable' : formatBytes(usage.total_bytes)}</strong></div>
    </div>
    {#if usage.download_hours < usage.requested_hours || usage.upload_hours < usage.requested_hours}
      <p class="warning-text" role="status">Partial history: download has {usage.download_hours} of {usage.requested_hours} hours recorded; upload has {usage.upload_hours} of {usage.requested_hours}. Totals include only reliable recorded hours. Earlier monitoring data, outages, and counter resets can leave gaps.</p>
    {/if}
  {/if}
</article>

{#if server.traffic.from}
  <article class="panel">
    <div class="panel-heading">
      <div><h2 class="capitalize">{server.traffic.scope} billing window</h2><span class="muted mono">{server.traffic.from.slice(0, 10)} → {server.traffic.to.slice(0, 10)}</span></div>
      <StatusPill state={server.traffic.continuity === 'complete' ? 'healthy' : 'stale'} label={server.traffic.continuity} />
    </div>
    <div class="billing">
      <div><strong class="tabular big">{formatBytes(server.traffic.countedBytes)}</strong><span class="muted">of {formatBytes(server.traffic.allowanceBytes)} allowance</span></div>
      <span class="share tabular" class:warn={used >= 75} class:crit={used >= 90}>{used}%</span>
    </div>
    <div class="progress" class:warn={used >= 75} class:crit={used >= 90}><span style:width={`${used}%`}></span></div>
    <div class="details">
      <div><span>Direction</span><strong class="capitalize">{server.traffic.direction}</strong></div>
      <div><span>Timezone</span><strong>{server.traffic.timezone}</strong></div>
      <div><span>Continuity</span><strong class="capitalize">{server.traffic.continuity}</strong></div>
    </div>
  </article>
{:else}
  <div class="unavailable-panel"><strong>Traffic allowance not configured</strong><span>Bandwidth monitoring is active. Configure an allowance to enable quota tracking.</span></div>
{/if}

<article class="panel">
  <div class="panel-heading">
    <div>
      <h2>Traffic & bandwidth by IP</h2>
      <span class="muted">Real host IPs ranked by {ipSort === 'rate' ? 'live bandwidth' : 'total traffic'}</span>
    </div>
    <div class="ip-controls">
      <div class="segmented" role="group" aria-label="Sort per-IP traffic">
        <button type="button" aria-pressed={ipSort === 'bytes'} onclick={() => (ipSort = 'bytes')}>Total traffic</button>
        <button type="button" aria-pressed={ipSort === 'rate'} onclick={() => (ipSort = 'rate')}>Live bandwidth</button>
      </div>
      <button type="button" class="btn-secondary btn-sm" disabled={ipBusy || PREVIEW_MODE} onclick={() => void loadIPTraffic()}>{ipBusy ? 'Refreshing…' : 'Refresh'}</button>
    </div>
  </div>

  {#if ipError}
    <p class="error-text" role="alert">{ipError}</p>
  {:else if ipBusy && !ipTraffic}
    <div class="unavailable-panel" role="status"><strong>Loading per-IP traffic…</strong><span>Reading kernel counter observations.</span></div>
  {:else if ipTraffic && ipTraffic.items.length > 0}
    <div class="ip-summary">
      <div><span class="muted">Tracked IPs</span><strong class="tabular">{ipTraffic.items.length}</strong></div>
      <div><span class="muted">Total Download</span><strong class="tabular">{formatBytes(ipTraffic.total_rx_bytes)}</strong><small class="muted tabular">{formatNetworkRate(ipTraffic.total_rx_bps)}</small></div>
      <div><span class="muted">Total Upload</span><strong class="tabular">{formatBytes(ipTraffic.total_tx_bytes)}</strong><small class="muted tabular">{formatNetworkRate(ipTraffic.total_tx_bps)}</small></div>
    </div>
    <div class="ip-list">
      {#each ipTraffic.items as item, idx (item.ip)}
        <div class="ip-row">
          <div class="ip-main">
            <div class="ip-identity">
              <span class="ip-rank tabular">#{idx + 1}</span>
              <strong class="mono">{item.ip}</strong>
              <span class="ip-family">{item.family.toUpperCase()}</span>
              {#if item.continuity === 'reset'}
                <StatusPill state="stale" label="reset" />
              {/if}
            </div>
            <div class="ip-share">
              <div class="ip-bar" aria-hidden="true"><span style:width={`${Math.min(100, Math.max(2, item.share_percent))}%`}></span></div>
              <span class="tabular muted">{item.share_percent.toFixed(1)}%</span>
            </div>
          </div>
          <div class="ip-metrics">
            <div><span class="muted">Download</span><strong class="tabular">{formatBytes(item.rx_bytes)}</strong><small class="muted tabular">{formatNetworkRate(item.rx_bps)}</small></div>
            <div><span class="muted">Upload</span><strong class="tabular">{formatBytes(item.tx_bytes)}</strong><small class="muted tabular">{formatNetworkRate(item.tx_bps)}</small></div>
            <div><span class="muted">Total</span><strong class="tabular">{formatBytes(item.total_bytes)}</strong><small class="muted tabular">{formatNetworkRate(item.total_bps)}</small></div>
          </div>
        </div>
      {/each}
    </div>
  {:else}
    <div class="unavailable-panel">
      <strong>Per-IP traffic not active yet</strong>
      <span>Install and enable the <strong>IP Traffic</strong> package to track RX/TX totals and live bandwidth for each real IP on this server.</span>
    </div>
  {/if}
</article>

<ConnectionsPanel serverId={server.id} {timezone} {onAuthExpired} />

<style>
  .rates { display: grid; grid-template-columns: 1fr 1fr; margin-bottom: var(--gap); border: 1px solid var(--line); border-radius: var(--radius-lg); background: var(--surface); }
  .rate-card { display: grid; gap: 4px; padding: var(--card-pad) 20px; font-size: 12.5px; }
  .rate-card + .rate-card { border-left: 1px solid var(--line); }
  .rate-card strong { font-size: 22px; font-weight: 600; letter-spacing: -0.02em; }
  .legend :global(.muted-dot) { background: var(--muted); }

  .presets { display: flex; flex-wrap: wrap; gap: 8px; margin-bottom: 14px; }
  .range-form { display: flex; flex-wrap: wrap; align-items: flex-end; gap: 12px; margin-bottom: 8px; }
  .range-form label { display: grid; flex: 1 1 200px; gap: 7px; min-width: 0; font-size: 13px; font-weight: 550; }
  .range-form input { width: 100%; }
  .period { margin: 16px 0 10px; font-size: 12.5px; }
  .usage { display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 10px; }
  .usage > div { display: grid; gap: 4px; padding: 14px; border: 1px solid var(--line-light); border-radius: var(--radius-md); font-size: 12.5px; }
  .usage strong { font-size: 18px; font-weight: 600; letter-spacing: -0.02em; }
  .usage small { font-size: 12px; }

  .billing { display: flex; align-items: flex-end; justify-content: space-between; gap: 12px; margin-bottom: 12px; }
  .billing > div { display: grid; gap: 2px; }
  .big { font-size: 24px; font-weight: 600; letter-spacing: -0.02em; }
  .share { color: var(--ink-secondary); font-weight: 600; }
  .share.warn { color: var(--warning); }
  .share.crit { color: var(--danger); }
  .progress.warn span { background: var(--warning); }
  .progress.crit span { background: var(--danger); }
  .details { display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 12px; margin-top: 18px; }
  .details span { display: block; color: var(--muted); font-size: 12px; }
  .details strong { display: block; margin-top: 3px; font-size: 13px; }

  .ip-controls { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
  .btn-sm { padding: 6px 10px; font-size: 12.5px; }
  .ip-summary { display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 10px; margin-bottom: 14px; }
  .ip-summary > div { display: grid; gap: 3px; padding: 12px 14px; border: 1px solid var(--line-light); border-radius: var(--radius-md); font-size: 12.5px; }
  .ip-summary strong { font-size: 17px; font-weight: 600; letter-spacing: -0.02em; }
  .ip-summary small { font-size: 12px; }
  .ip-list { display: grid; gap: 10px; }
  .ip-row { display: grid; gap: 12px; padding: 14px; border: 1px solid var(--line-light); border-radius: var(--radius-md); background: var(--surface); }
  .ip-main { display: flex; align-items: center; justify-content: space-between; gap: 12px; flex-wrap: wrap; }
  .ip-identity { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
  .ip-rank { color: var(--muted); font-size: 12px; font-weight: 600; min-width: 24px; }
  .ip-family { padding: 2px 7px; border-radius: 999px; background: var(--surface-alt, rgba(127, 127, 127, 0.12)); color: var(--muted); font-size: 11px; font-weight: 600; }
  .ip-share { display: flex; align-items: center; gap: 8px; min-width: 140px; flex: 0 1 200px; }
  .ip-bar { flex: 1; height: 6px; border-radius: 999px; background: var(--line-light); overflow: hidden; }
  .ip-bar span { display: block; height: 100%; border-radius: 999px; background: var(--accent); }
  .ip-metrics { display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 10px; }
  .ip-metrics > div { display: grid; gap: 2px; font-size: 12.5px; }
  .ip-metrics strong { font-size: 14.5px; font-weight: 600; }
  .ip-metrics small { font-size: 12px; }

  @media (max-width: 640px) {
    .rates, .usage, .details, .ip-summary, .ip-metrics { grid-template-columns: 1fr; }
    .rate-card + .rate-card { border-left: 0; border-top: 1px solid var(--line); }
    .panel-heading { flex-wrap: wrap; }
  }
</style>
