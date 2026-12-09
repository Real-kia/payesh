<script lang="ts">
  import { ApiError, apiClient, type FleetTrafficHistory, type FleetTrafficHour } from '../api';
  import { PREVIEW_MODE } from '../lib/env';
  import { recentFleetBandwidth } from '../lib/fleet-bandwidth';
  import { compareDays, compareHourTotal, compareRate, compareTotals, formatChange, hourlyIndex, type ComparePoint } from '../lib/fleet-compare';
  import { formatBytes, sumNetworkRate } from '../lib/format';
  import { formatNetworkRate } from '../network';
  import type { PreviewServer } from '../preview/fixtures';

  let { servers, updatedAt, timezone, theme, onAuthExpired, onOpenStorage, tag, label, visible = true,
    onHistory, mode, range, compareHours = 0, compareLabel = '' }: {
    servers: PreviewServer[];
    updatedAt: number | null;
    timezone: string;
    theme: string;
    onAuthExpired: () => void;
    onOpenStorage?: () => void;
    tag: string;
    label?: string;
    visible?: boolean;
    onHistory?: (history: FleetTrafficHistory) => void;
    mode: 'Bandwidth' | 'Traffic';
    range: number;
    /** Hours back to the window drawn for comparison; 0 is off. */
    compareHours?: number;
    compareLabel?: string;
  } = $props();

  const loadChart = () => import('../TrafficChart.svelte');
  const hour = 3600000;
  const scopedServers = $derived(tag ? servers.filter((server) => server.tags?.some((label) => label.toLowerCase() === tag)) : servers);
  const liveDownload = $derived(sumNetworkRate(scopedServers, 'download'));
  const liveUpload = $derived(sumNetworkRate(scopedServers, 'upload'));
  let history = $state<FleetTrafficHistory | null>(null);
  let error = $state('');
  let retry = $state(0);

  // Multi-day bandwidth draws the 7-day five-minute tier; one request covers every such range.
  const midHours = $derived(range > 24 && mode === 'Bandwidth' ? 168 : 0);

  $effect(() => {
    if (PREVIEW_MODE) return;
    const selectedTag = tag;
    const selectedMidHours = midHours;
    const controller = new AbortController();
    error = '';
    async function load() {
      try {
        const result = await apiClient.getFleetTraffic(controller.signal, selectedTag, selectedMidHours);
        if (controller.signal.aborted) return;
        history = result;
        onHistory?.(result);
        error = '';
      } catch (cause) {
        if (controller.signal.aborted) return;
        if (cause instanceof ApiError && cause.authExpired) onAuthExpired();
        error = cause instanceof ApiError ? cause.message : 'Fleet traffic history could not be loaded.';
      }
    }
    void retry;
    void load();
    const timer = window.setInterval(() => void load(), 60000);
    return () => { controller.abort(); window.clearInterval(timer); };
  });

  const hasSavedTraffic = $derived(!!history && (!!history.five_minutes?.length || history.hours.some((entry) => entry.download_bytes !== null || entry.upload_bytes !== null)));

  const daily = $derived(range > 24);
  // Traffic totals per detailed interval and per hour differ in size, so comparing switches Traffic to hours.
  const useMid = $derived(daily && mode === 'Bandwidth' && !!history?.mid_end && !!history.mid?.length);
  const fiveMinute = $derived(useMid || ((range < 24 || (mode === 'Bandwidth' && !daily)) && !(mode === 'Traffic' && compareHours) && !!history?.five_minute_end && !!history.five_minutes?.length));
  const fineStep = $derived(useMid ? 300000 : (history?.fine_seconds ?? 300) * 1000);
  const interval = $derived(fiveMinute ? fineStep : hour);
  const fineLabel = (duration: number) => duration === hour ? 'Hourly' : duration < 60000 ? `${duration / 1000}-second` : `${duration / 60000}-minute`;
  function bucketCoverage(timestamp: number): string | undefined {
    return view.coverage.get(timestamp);
  }

  const view = $derived.by(() => {
    const end = Date.parse((fiveMinute ? (useMid ? history?.mid_end : history?.five_minute_end) : history?.end) ?? '');
    const windowStart = end - range * hour;
    const hourlyPoints = new Map(history?.hours.map((entry) => [Date.parse(entry.start), entry]));
    const finePoints = new Map((useMid ? history?.mid : history?.five_minutes)?.map((entry) => [Date.parse(entry.start), entry]));
    const buckets: { start: number; duration: number; entry?: FleetTrafficHour }[] = [];
    if (Number.isFinite(end)) {
      // Keep complete hourly buckets until the first fine-resolution record.
      // An hour that overlaps any five-minute buckets would double-count bytes.
      const fineStart = fiveMinute
        ? Math.max(windowStart, Math.min(...finePoints.keys()))
        : end;
      for (let start = Math.ceil(windowStart / hour) * hour; start + hour <= fineStart; start += hour) {
        buckets.push({ start, duration: hour, entry: hourlyPoints.get(start) });
      }
      if (fiveMinute) {
        // Saved points keep their own length after the detail setting changes.
        for (let start = fineStart; start < end;) {
          const entry = finePoints.get(start);
          const duration = (entry?.seconds ?? 300) * 1000;
          buckets.push({ start, duration: entry ? duration : interval, entry });
          start += entry ? duration : interval;
        }
      }
    }
    const coverage = new Map<number, string>();
    const timestamps: number[] = [];
    const networkRx: (number | null)[] = [];
    const networkTx: (number | null)[] = [];
    const days = new Map<number, { download: bigint | null; upload: bigint | null }>();
    const calendar = new Intl.DateTimeFormat('en', { timeZone: timezone, year: 'numeric', month: 'numeric', day: 'numeric' });
    let download = 0n;
    let upload = 0n;
    let recorded = 0;
    let complete = 0;
    let recordedHours = 0;
    let recordedFiveMinutes = 0;
    let savedLength = 0;
    let latest: FleetTrafficHour | undefined;
    let recordedTime = 0;
    for (const { start, duration, entry } of buckets) {
      const rx = entry?.download_bytes ?? null;
      const tx = entry?.upload_bytes ?? null;
      if (mode === 'Bandwidth' || !daily) {
        const divisor = mode === 'Bandwidth' ? duration / 1000 : 1;
        const timestamp = (start + (fiveMinute || mode === 'Bandwidth' ? duration : 0)) / 1000;
        timestamps.push(timestamp);
        if (entry && (rx !== null || tx !== null)) {
          const measure = mode === 'Bandwidth' ? 'average' : 'total';
          const resolution = fiveMinute ? `${fineLabel(duration)} ${measure} · ` : '';
          coverage.set(timestamp, `${resolution}Servers recorded · In ${entry.download_servers}/${entry.server_count} · Out ${entry.upload_servers}/${entry.server_count}`);
        }
        networkRx.push(rx === null ? null : Number(rx) / divisor);
        networkTx.push(tx === null ? null : Number(tx) / divisor);
      } else {
        const parts = calendar.formatToParts(start);
        const year = Number(parts.find((part) => part.type === 'year')?.value);
        const month = Number(parts.find((part) => part.type === 'month')?.value);
        const day = Number(parts.find((part) => part.type === 'day')?.value);
        // Encode local calendar dates at UTC midnight for evenly spaced day labels.
        const date = Date.UTC(year, month - 1, day) / 1000;
        const totals = days.get(date) ?? { download: null, upload: null };
        if (rx !== null) totals.download = (totals.download ?? 0n) + BigInt(rx);
        if (tx !== null) totals.upload = (totals.upload ?? 0n) + BigInt(tx);
        days.set(date, totals);
      }
      if (rx !== null) download += BigInt(rx);
      if (tx !== null) upload += BigInt(tx);
      if (rx !== null || tx !== null) {
        latest = entry;
        savedLength = timestamps.length;
        recorded++;
        recordedTime += duration;
        if (duration === hour) recordedHours++;
        else recordedFiveMinutes++;
      }
      if (entry && rx !== null && tx !== null && entry.download_servers === entry.server_count && entry.upload_servers === entry.server_count) complete++;
    }
    // Hourly bandwidth stops at the last whole hour. Average the detailed records
    // since then into one point so the line reaches the live rates.
    if (mode === 'Bandwidth' && !fiveMinute && timestamps.length) {
      let rxBytes = 0, txBytes = 0, rxSeconds = 0, txSeconds = 0, last = end, records = 0;
      for (const entry of history?.five_minutes ?? []) {
        const start = Date.parse(entry.start);
        if (!(start >= end)) continue;
        const seconds = entry.seconds ?? 300;
        if (entry.download_bytes !== null) { rxBytes += Number(entry.download_bytes); rxSeconds += seconds; }
        if (entry.upload_bytes !== null) { txBytes += Number(entry.upload_bytes); txSeconds += seconds; }
        if (entry.download_bytes !== null || entry.upload_bytes !== null) { last = Math.max(last, start + seconds * 1000); records++; }
      }
      if (records) {
        const timestamp = last / 1000;
        timestamps.push(timestamp);
        networkRx.push(rxSeconds ? rxBytes / rxSeconds : null);
        networkTx.push(txSeconds ? txBytes / txSeconds : null);
        coverage.set(timestamp, `Current hour so far · average of ${records} detailed records`);
        savedLength = timestamps.length;
      }
    }
    for (const [date, totals] of days) {
      timestamps.push(date);
      networkRx.push(totals.download === null ? null : Number(totals.download));
      networkTx.push(totals.upload === null ? null : Number(totals.upload));
    }
    const lengths = new Set(buckets.filter(({ duration, entry }) => duration !== hour && entry).map(({ duration }) => duration));
    const fineLengths = lengths.size > 1 ? [...lengths].sort((a, b) => a - b).map(fineLabel).join(' and ') : fineLabel(lengths.values().next().value ?? interval);
    return { data: { timestamps, networkRx, networkTx }, coverage, fineLengths, from: buckets[0]?.start ?? end, end,
      recordedShare: buckets.length ? recordedTime / (end - (buckets[0]?.start ?? end)) : 0, recorded, complete, recordedHours, recordedFiveMinutes, latest, savedLength,
      download: networkRx.some((value) => value !== null) ? download : null,
      upload: networkTx.some((value) => value !== null) ? upload : null };
  });

  const liveData = $derived.by(() => {
    if (mode !== 'Bandwidth' || updatedAt === null) return undefined;
    const recordedThrough = view.data.timestamps[view.savedLength - 1] ?? -Infinity;
    const recent = recentFleetBandwidth(scopedServers, recordedThrough, (updatedAt - range * hour) / 1000);
    return recent.networkRx.some((value) => value !== null) || recent.networkTx.some((value) => value !== null) ? recent : undefined;
  });

  // The earlier window, read from hourly records and lined up with the current one.
  const comparison = $derived.by(() => {
    if (!compareHours || !history || !Number.isFinite(view.end)) return undefined;
    const index = hourlyIndex(history.hours);
    const offset = compareHours;
    let at: (timestamp: number) => ComparePoint;
    if (mode === 'Bandwidth') at = (timestamp) => compareRate(index, timestamp, offset);
    else if (!daily) at = (timestamp) => compareHourTotal(index, timestamp, offset);
    else {
      const days = compareDays(index, view.from, view.end, offset, timezone);
      at = (timestamp) => days.get(timestamp) ?? [null, null];
    }
    const totals = compareTotals(index, view.from, view.end, offset);
    // A partly recorded window on either side would make any change look dramatic.
    const comparable = totals.coverage >= 0.9 && view.recordedShare >= 0.9;
    return {
      at,
      totals,
      comparable,
      download: comparable ? formatChange(view.download === null ? null : Number(view.download), totals.download) : null,
      upload: comparable ? formatChange(view.upload === null ? null : Number(view.upload), totals.upload) : null,
      total: comparable ? formatChange(view.download === null && view.upload === null ? null : Number((view.download ?? 0n) + (view.upload ?? 0n)), totals.download === null && totals.upload === null ? null : (totals.download ?? 0) + (totals.upload ?? 0)) : null
    };
  });

  // Live samples may fill the chart while recording is enabled, but never when it is off.
  const chartLiveData = $derived(history?.enabled ? liveData : undefined);

  // Incoming samples take over after the last recorded interval with data.
  const chartData = $derived(chartLiveData ? {
    timestamps: view.data.timestamps.slice(0, view.savedLength),
    networkRx: view.data.networkRx.slice(0, view.savedLength),
    networkTx: view.data.networkTx.slice(0, view.savedLength)
  } : view.data);
</script>

{#snippet change(text: string | null | undefined, previous: number | null | undefined)}
  {#if text && previous != null}<small class="change" title={`${compareLabel}: ${formatBytes(previous)}`}>{text} <span>vs {compareLabel}</span></small>{/if}
{/snippet}

{#if visible}
  <section class:tagged={!!label} aria-label={label}>
    {#if label}<h3>{label}</h3>{/if}
    {#if scopedServers.length}
      <dl class="totals">
        <div><dt>Live download rate</dt><dd class="tabular">{formatNetworkRate(liveDownload)}</dd></div>
        <div><dt>Live upload rate</dt><dd class="tabular">{formatNetworkRate(liveUpload)}</dd></div>
      </dl>
    {/if}
    {#if PREVIEW_MODE}
      <p class="muted">Fleet traffic history is available on the hub.</p>
    {:else if error}
      <p role="alert">{error} <button class="button ghost small" type="button" onclick={() => retry++}>Retry</button></p>
    {:else if !history}
      <p class="muted" role="status">Loading fleet traffic history…</p>
    {:else}
      {#if !history.enabled}
        <div class="recording-status">
          <span class="muted">Traffic recording is disabled.</span>
          {#if onOpenStorage}
            <button class="button ghost small" type="button" onclick={onOpenStorage}>Open storage settings</button>
          {/if}
        </div>
      {/if}
      {#if view.recorded || chartLiveData}
        {#if view.recorded && (mode === 'Bandwidth' || range < 24)}
          {@const measure = mode === 'Bandwidth' ? 'averages' : 'totals'}
          <p class="muted resolution">{#if fiveMinute}{view.recordedHours ? 'Hourly and detailed' : view.fineLengths} {measure} · Times mark the end of each interval{:else if !daily}Hourly {measure} · Detailed records appear as they are collected{:else}Hourly {measure}{/if}</p>
          {#if view.latest && (view.latest.download_servers < view.latest.server_count || view.latest.upload_servers < view.latest.server_count)}
            <p class="muted resolution">Latest recorded interval has partial coverage. Download includes {view.latest.download_servers}/{view.latest.server_count} servers and upload includes {view.latest.upload_servers}/{view.latest.server_count}.</p>
          {/if}
        {/if}
        {#if view.recorded}
          <dl class="totals">
            <div><dt>Recorded download</dt><dd class="tabular">{view.download === null ? 'Unavailable' : formatBytes(view.download)}{@render change(comparison?.download, comparison?.totals.download)}</dd></div>
            <div><dt>Recorded upload</dt><dd class="tabular">{view.upload === null ? 'Unavailable' : formatBytes(view.upload)}{@render change(comparison?.upload, comparison?.totals.upload)}</dd></div>
            <div><dt>Total recorded</dt><dd class="tabular">{formatBytes((view.download ?? 0n) + (view.upload ?? 0n))}{@render change(comparison?.total, comparison && (comparison.totals.download ?? 0) + (comparison.totals.upload ?? 0))}</dd></div>
          </dl>
          {#if comparison && !comparison.comparable}<p class="muted resolution">{view.recordedShare < 0.9 ? `Only ${Math.round(view.recordedShare * 100)}% of this range is recorded` : `Only ${Math.round(comparison.totals.coverage * 100)}% of the ${compareLabel} is recorded`}, so totals are not compared.</p>{/if}
        {:else}
          <p class="muted resolution">Showing live rates. No recorded history is available for this range.</p>
        {/if}
        {#if chartLiveData}<p class="muted resolution">{view.recorded ? 'Solid lines show recorded averages. ' : ''}Dashed lines and end markers show live rates from connected servers.{comparison ? ` Dotted lines show the ${compareLabel}.` : ''}</p>
        {:else if comparison}<p class="muted resolution">Dotted lines show the same time on the {compareLabel}, from hourly records.</p>{/if}
        {#key `${mode}-${range}-${timezone}-${theme}-${interval}-${compareHours}`}
          {#await loadChart() then { default: TrafficChart }}
            <TrafficChart data={chartData} liveData={chartLiveData} {timezone} fleetMode={mode === 'Traffic' ? 'traffic' : 'bandwidth'} {daily}
              bucketSeconds={interval / 1000} coverage={mode === 'Bandwidth' || !daily ? bucketCoverage : undefined}
              compareAt={comparison?.at} {compareLabel} />
          {:catch}
            <p role="alert">Could not load the chart. Reload the page to try again.</p>
          {/await}
        {/key}
        {#if view.recorded}<p class="muted">{#if fiveMinute && (view.recordedHours || view.fineLengths.includes(' and '))}{view.recordedHours ? `${view.recordedHours} hourly and ` : ''}{view.recordedFiveMinutes} detailed intervals have recorded data.{:else}{view.recorded} of {range * hour / interval} {fiveMinute ? `${fineLabel(interval).replace('-', ' ')} intervals` : 'hours'} have recorded data.{/if} {view.complete} of those include download and upload from every {tag ? 'server with this tag' : 'server'} at the time of recording.</p>{/if}
      {:else if tag && (history.enabled || hasSavedTraffic)}
        <p class="muted">No traffic recorded for this tag in this range.</p>
      {:else if history.enabled}
        <p class="muted">No traffic data is available for this range.</p>
      {:else if hasSavedTraffic}
        <p class="muted">No saved traffic in this range.</p>
      {:else}
        <p class="muted">No traffic history is available for this range. Turn on recording to build the chart.</p>
      {/if}
    {/if}
  </section>
{/if}

<style>
  section { min-width: 0; }
  .tagged { border-top: 1px solid var(--line); padding-top: 16px; margin-top: 16px; }
  h3 { margin: 0 0 12px; font-size: 14px; }
  .recording-status { display: flex; align-items: center; flex-wrap: wrap; gap: 8px 12px; margin: 10px 0 16px; }
  .recording-status:last-child { margin-bottom: 0; }
  .totals { display: flex; flex-wrap: wrap; gap: 12px 32px; margin: 0 0 16px; }
  dt { color: var(--muted); font-size: 12px; }
  dd { margin: 3px 0 0; font-size: 17px; font-weight: 600; }
  p { margin: 10px 0 0; }
  .resolution { margin-bottom: 10px; }
  .change { display: block; margin-top: 2px; color: var(--ink-secondary); font-size: 12px; font-weight: 500; }
  .change span { color: var(--muted); font-weight: 400; }
</style>
