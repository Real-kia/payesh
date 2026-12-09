<script lang="ts">
  import { onMount } from 'svelte';
  import { formatBytes } from './lib/format';
  import { formatNetworkRate } from './network';
  import uPlot from 'uplot';
  import 'uplot/dist/uPlot.min.css';
  import { chartColors, areaFill, hoverValues, withAlpha } from './lib/chart';
  import { chartTimeLabels } from './lib/chart-time';

  type NetworkData = { timestamps: number[]; networkRx?: (number | null)[]; networkTx?: (number | null)[] };

  let { data, liveData, timezone = 'UTC', fleetMode, daily = true, bucketSeconds = 3600, coverage, compareAt, compareLabel = 'earlier' }: {
    data: NetworkData;
    liveData?: Required<NetworkData>;
    timezone?: string;
    daily?: boolean;
    bucketSeconds?: number;
    fleetMode?: 'bandwidth' | 'traffic';
    coverage?: (timestamp: number) => string | undefined;
    /** Download and upload of the earlier window lined up with each chart time. */
    compareAt?: (timestamp: number) => [number | null, number | null];
    compareLabel?: string;
  } = $props();
  let host: HTMLDivElement;
  let coverageText = $state<HTMLDivElement>();
  let plot: uPlot | undefined;

  const chartData = $derived.by((): uPlot.AlignedData => {
    const aligned = alignedData();
    if (!compareAt) return aligned;
    // Sampled on the chart's own times so hovering any point shows both windows.
    const earlier = Array.from(aligned[0] as ArrayLike<number>, (timestamp) => compareAt(timestamp));
    return [aligned[0], ...aligned.slice(1), earlier.map(([rx]) => rx), earlier.map(([, tx]) => tx)] as uPlot.AlignedData;
  });

  function alignedData(): uPlot.AlignedData {
    const { timestamps } = data;
    const blanks = timestamps.map(() => null);
    const rx = data.networkRx ?? blanks;
    const tx = data.networkTx ?? blanks;
    if (fleetMode !== 'bandwidth') return [timestamps, rx, tx];

    if (!liveData) return [timestamps, rx, tx, blanks, blanks];

    return uPlot.join([
      [timestamps, rx, tx],
      [liveData.timestamps, liveData.networkRx, liveData.networkTx]
    ]);
  }

  $effect(() => {
    const updated = chartData;
    plot?.setData(updated);
  });

  onMount(() => {
    if (!chartData[0].length) return;
    const showBytes = fleetMode === 'traffic';
    const dailyBuckets = showBytes && daily;
    const chartTimezone = dailyBuckets ? 'UTC' : timezone;
    // Mark points only while they stay distinguishable, e.g. not 1,440 one-minute points.
    const bandwidthPoints = bucketSeconds < 3600 && chartData[0].length <= 300 ? { points: { show: true, size: 3 } } : {};
    const padding = (dailyBuckets ? 86400 : bucketSeconds) / 2;
    const livePadding = fleetMode === 'bandwidth' ? 12 : 0;
    const { muted, line, surface, read } = chartColors(host);
    const accent = read('--accent', '#2f6bd8');
    const secondary = read('--muted', '#66666e');
    const bars = (align: -1 | 1) => uPlot.paths.bars?.({ align, size: [0.4, 14], gap: 1 });
    const value = (_u: uPlot, raw: number | null) => raw == null || !Number.isFinite(raw) ? '—' : showBytes ? formatBytes(raw) : formatNetworkRate(raw);
    const formatTime = new Intl.DateTimeFormat(undefined, dailyBuckets
      ? { dateStyle: 'medium', timeZone: chartTimezone }
      : { dateStyle: 'medium', timeStyle: 'medium', timeZone: chartTimezone });
    const liveSeries = (label: string, stroke: string): uPlot.Series => ({
      label,
      stroke,
      width: 1.5,
      dash: [4, 3],
      points: {
        show: true, size: 8, width: 2, stroke, fill: surface,
        filter: (chart, index) => chart.data[index].at(-1) == null ? [] : [chart.data[0].length - 1]
      },
      value
    });
    const compareSeries = (label: string, stroke: string): uPlot.Series => ({
      label: `${label} · ${compareLabel}`,
      stroke: withAlpha(stroke, 0.75),
      width: 1.5,
      dash: [1, 3],
      cap: 'round',
      points: dailyBuckets ? { show: true, size: 5, width: 1.5, stroke, fill: surface } : { show: false },
      value
    });
    plot = new uPlot({
      width: Math.max(240, host.clientWidth),
      height: 240,
      plugins: fleetMode ? [] : [hoverValues(chartTimezone)],
      hooks: coverage ? { setCursor: [(chart) => {
        const { idx } = chart.cursor;
        const timestamp = idx == null ? undefined : chart.data[0][idx];
        if (coverageText) coverageText.textContent = timestamp === undefined ? '' : coverage?.(timestamp) ?? '';
      }] } : undefined,
      tzDate: (timestamp) => uPlot.tzDate(new Date(timestamp * 1000), chartTimezone),
      scales: {
        x: fleetMode
          ? { time: true, range: (_u, min, max) => [min - padding, max + (liveData ? Math.max(1, (max - min) * livePadding / _u.width) : padding)] }
          : { time: true },
        ...(fleetMode ? { y: { range: (_u: uPlot, _min: number, max: number) => [0, max > 0 ? max * 1.1 : showBytes ? 1 : 125000] as [number, number] } } : {})
      },
      axes: [
        {
          stroke: muted,
          space: 60,
          size: 50,
          ...(fleetMode ? {
            incrs: dailyBuckets ? [86400, 172800, 345600, 604800, 1209600, 2419200] : [300, 600, 900, 1800, 3600, 7200, 10800, 21600, 43200, 86400, 172800, 345600, 604800],
          } : {}),
          grid: { stroke: line, width: 1 },
          ticks: { show: false },
          font: '11px system-ui, -apple-system, Segoe UI, sans-serif',
          values: (_u, values) => chartTimeLabels(values, chartTimezone, dailyBuckets || (fleetMode === 'bandwidth' && daily))
        },
        {
          stroke: muted,
          size: showBytes ? 65 : 90,
          grid: { stroke: line, width: 1 },
          ticks: { show: false },
          font: '11px system-ui, -apple-system, Segoe UI, sans-serif',
          values: (_u, values) => values.map((v) => v === 0 ? '0' : showBytes ? formatBytes(v) : formatNetworkRate(v))
        }
      ],
      cursor: {
        ...(fleetMode ? { dataIdx: (_chart: uPlot, _series: number, index: number) => index } : { focus: { prox: 30 } }),
        points: {
          show: !showBytes,
          size: 6,
          width: 1.5,
          fill: surface
        }
      },
      series: [
        fleetMode ? { value: (_u, timestamp) => timestamp == null ? '—' : formatTime.format(timestamp * 1000) } : {},
        {
          label: fleetMode === 'bandwidth' ? 'Avg. download' : 'Download',
          stroke: accent,
          width: showBytes ? 0 : 1.5,
          fill: showBytes ? accent : areaFill(accent),
          ...(showBytes ? { paths: bars(-1), points: { show: false } } : bandwidthPoints),
          value
        },
        {
          label: fleetMode === 'bandwidth' ? 'Avg. upload' : 'Upload',
          stroke: secondary,
          width: showBytes ? 0 : 1.5,
          ...(showBytes ? { paths: bars(1), fill: secondary, points: { show: false } } : bandwidthPoints),
          value
        },
        ...(fleetMode === 'bandwidth' ? [liveSeries('Live download', accent), liveSeries('Live upload', secondary)] : []),
        ...(compareAt ? [compareSeries('Download', accent), compareSeries('Upload', secondary)] : [])
      ]
    }, chartData, host);
    const resize = new ResizeObserver(([entry]) => plot?.setSize({ width: Math.max(240, entry.contentRect.width), height: 240 }));
    resize.observe(host);
    return () => { resize.disconnect(); plot?.destroy(); };
  });
</script>

<div bind:this={host} class="chart-host" role="img" aria-label={fleetMode === 'traffic' ? `Fleet download and upload bytes per ${daily ? 'day' : bucketSeconds < 3600 ? 'recorded interval' : 'hour'}` : 'Network download and upload rate history'}></div>
{#if fleetMode && coverage}<div bind:this={coverageText} class="coverage muted"></div>{/if}

<style>
  .chart-host { min-height: 240px; width: 100%; }
  .chart-host :global(.uplot) { background: transparent; font-family: inherit; }
  .chart-host :global(.u-axis) { color: var(--muted); }
  .chart-host :global(.u-cursor-x), .chart-host :global(.u-cursor-y) { border-color: var(--muted); opacity: 0.45; }
  .chart-host :global(.u-legend) { margin-top: 6px; color: var(--muted); font-size: 12px; }
  .chart-host :global(.u-legend .u-marker) { width: 9px; height: 9px; border-radius: 50%; }
  .chart-host :global(.u-legend th) { font-weight: 500; }
  .chart-host :global(.u-legend .u-value) { color: var(--ink); font-variant-numeric: tabular-nums; }
  .coverage { min-height: 18px; font-size: 12px; text-align: center; }
</style>
