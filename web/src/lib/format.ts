import type { DisplayState, PreviewServer } from '../preview/fixtures';
// Explicit extension so node's unit tests can load this module directly.
import { PREVIEW_MODE } from './env.ts';

/** Formats a decimal byte count kept as a string, number, or bigint in SI units. */
export function formatBytes(value: string | number | bigint | null | undefined): string {
  if (value == null || value === '') return '—';
  try {
    const bytes = typeof value === 'bigint' ? value : typeof value === 'number' ? BigInt(Math.round(value)) : BigInt(value);
    const units = ['B', 'KB', 'MB', 'GB', 'TB', 'PB'];
    let scaled = Number(bytes);
    let unit = 0;
    while (scaled >= 1000 && unit < units.length - 1) {
      scaled /= 1000;
      unit += 1;
    }
    return `${scaled >= 100 ? scaled.toFixed(0) : scaled.toFixed(1)} ${units[unit]}`;
  } catch {
    return '—';
  }
}

/** Integer percentage of counted/allowance, clamped to 0..100. */
export function percentage(counted: string, allowance: string): number {
  try {
    const result = (BigInt(counted) * 100n) / BigInt(allowance);
    return Math.max(0, Math.min(100, Number(result)));
  } catch {
    return 0;
  }
}

export function stateLabel(state: DisplayState): string {
  return state.replace('-', ' ');
}

/** Whole percent, with one decimal below 10% where the extra digit still means something. */
export function metricValue(value: number | null): string {
  if (value === null || !Number.isFinite(value)) return '—';
  return value < 10 ? `${Number(value.toFixed(1))}%` : `${Math.round(value)}%`;
}

export function clampPercent(value: number | null | undefined): number {
  return Math.max(0, Math.min(100, value ?? 0));
}

/** Resource severity used for colouring gauges and bars. */
export function resourceLevel(value: number | null | undefined): 'normal' | 'warning' | 'critical' {
  if (value == null) return 'normal';
  return value >= 90 ? 'critical' : value >= 75 ? 'warning' : 'normal';
}

// Hub time minus browser time, from the last overview. Sample ages are measured
// against the hub's clock so a browser clock that runs ahead cannot age them.
let hubClockOffset = 0;

export function setHubClockOffset(generatedAt: string | undefined, receivedAt = Date.now()): void {
  const hubTime = Date.parse(generatedAt ?? '');
  if (Number.isFinite(hubTime)) hubClockOffset = hubTime - receivedAt;
}

export function hubNow(): number {
  return Date.now() + hubClockOffset;
}

/**
 * How old a sample may be and still count as current: a few sampling intervals,
 * at least 90 seconds, at most 10 minutes, judged from the last few gaps. Hubs in storage-saving mode sample
 * every minute or slower, so a fixed 90 seconds would hide every rate.
 */
export function maxSampleAge(timestamps: readonly number[]): number {
  const gaps: number[] = [];
  for (let i = timestamps.length - 1; i > 0 && gaps.length < 6; i--) {
    const gap = timestamps[i] - timestamps[i - 1];
    if (gap > 0) gaps.push(gap);
  }
  // Too few samples to tell slow sampling from an interruption.
  if (gaps.length < 3) return 90;
  gaps.sort((a, b) => a - b);
  return Math.min(600, Math.max(90, gaps[Math.floor(gaps.length / 2)] * 2.5));
}

/** Latest bandwidth from the 15 minute history, or null when it is not current. */
export function currentNetworkRate(server: PreviewServer, direction: 'download' | 'upload'): number | null {
  if (server.freshnessState !== 'fresh') return null;
  const history = server.metricHistory?.ranges['15m'];
  const timestamps = history?.timestamps;
  const series = direction === 'download' ? history?.networkRx : history?.networkTx;
  if (!timestamps?.length || !series?.length) return null;
  const cutoff = PREVIEW_MODE ? -Infinity : hubNow() / 1000 - maxSampleAge(timestamps);
  for (let i = Math.min(timestamps.length, series.length) - 1; i >= 0; i--) {
    if (timestamps[i] < cutoff) break;
    const value = series[i];
    if (value != null && Number.isFinite(value)) return value;
  }
  return null;
}

export function sumNetworkRate(fleet: PreviewServer[], direction: 'download' | 'upload'): number | null {
  const rates = fleet
    .filter((server) => server.connectionState === 'connected')
    .map((server) => currentNetworkRate(server, direction))
    .filter((rate): rate is number => rate !== null);
  return rates.length ? rates.reduce((sum, rate) => sum + rate, 0) : null;
}

export function sampleAge(server: PreviewServer): string {
  if (!server.latestMetricAt) return 'awaiting sample';
  const seconds = Math.max(0, Math.round((hubNow() - Date.parse(server.latestMetricAt)) / 1000));
  return seconds < 5 ? 'live now' : seconds < 60 ? `${seconds}s ago` : `${Math.floor(seconds / 60)}m ago`;
}

/** Every known address: the configured one first, then those the node reports. */
export function allAddresses(server: PreviewServer): string[] {
  return [...new Set([server.address, ...(server.addresses ?? [])].filter((value): value is string => !!value))];
}

export function displayAddress(server: PreviewServer): string {
  const first = allAddresses(server)[0];
  if (first) return first;
  if (!PREVIEW_MODE && (server.role === 'standalone' || server.role === 'hub') && typeof window !== 'undefined') return window.location.hostname;
  return 'Address unavailable';
}

export function roleLabel(role: PreviewServer['role']): string {
  return role === 'node' ? 'Node' : role === 'cli-only' ? 'CLI' : 'Master';
}

/** The node agent's own version. Agents report it as a capability; older ones only report the release they came from. */
export function nodeVersionOf(server: PreviewServer): string {
  const reported = server.capabilities.find((capability) => capability.startsWith('node-version:'));
  return (server.agentVersion || reported?.slice('node-version:'.length) || server.version).replace(/^v/, '');
}
