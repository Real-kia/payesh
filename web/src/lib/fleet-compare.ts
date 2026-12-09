import type { FleetTrafficHour } from '../api';

// Comparing fleet traffic with an earlier window. Detailed records only cover
// the last 24 hours, so the earlier window always reads the hourly records,
// which the hub keeps for 30 days.

const HOUR = 3_600_000;
export const HOURLY_RETENTION_HOURS = 720;

/** Download and upload at one chart position; null where nothing was recorded. */
export type ComparePoint = [download: number | null, upload: number | null];
/** Bytes in the earlier window and the share of it that has records (0..1). */
export type CompareTotals = { download: number | null; upload: number | null; coverage: number };

/** Hours before the current window; -1 means the window just before it. */
export const compareChoices = [[24, 'day before'], [48, '2 days before'], [168, 'week before'], [-1, 'previous period']] as const;

/** Offset in hours, or 0 when the earlier window would reach past the hourly history. */
export function compareOffsetHours(choice: number, range: number): number {
  const offset = choice === -1 ? range : choice;
  return offset > 0 && offset + range <= HOURLY_RETENTION_HOURS ? offset : 0;
}

export function hourlyIndex(hours: readonly FleetTrafficHour[]): Map<number, FleetTrafficHour> {
  return new Map(hours.map((entry) => [Date.parse(entry.start), entry]));
}

const bytes = (value: string | null | undefined): number | null => value == null ? null : Number(value);
const point = (entry: FleetTrafficHour | undefined, divisor = 1): ComparePoint => {
  const download = bytes(entry?.download_bytes);
  const upload = bytes(entry?.upload_bytes);
  return [download === null ? null : download / divisor, upload === null ? null : upload / divisor];
};

/** Average rate of the earlier hour that held the interval ending at `timestamp` (seconds). */
export function compareRate(index: Map<number, FleetTrafficHour>, timestamp: number, offsetHours: number): ComparePoint {
  const at = timestamp * 1000 - offsetHours * HOUR - 1;
  return point(index.get(Math.floor(at / HOUR) * HOUR), 3600);
}

/** Bytes of the earlier hour that lines up with the hour starting at `timestamp` (seconds). */
export function compareHourTotal(index: Map<number, FleetTrafficHour>, timestamp: number, offsetHours: number): ComparePoint {
  return point(index.get(timestamp * 1000 - offsetHours * HOUR));
}

/** Local calendar day of `ms`, encoded at UTC midnight like the daily chart. */
export function localDay(ms: number, calendar: Intl.DateTimeFormat): number {
  const parts = calendar.formatToParts(ms);
  const value = (type: string) => Number(parts.find((part) => part.type === type)?.value);
  return Date.UTC(value('year'), value('month') - 1, value('day')) / 1000;
}

/**
 * Daily totals of the earlier window [from, to) − offset, keyed by the day of
 * the current window they line up with. Only whole hours count, as in the chart.
 */
export function compareDays(index: Map<number, FleetTrafficHour>, from: number, to: number, offsetHours: number, timezone: string): Map<number, ComparePoint> {
  const calendar = new Intl.DateTimeFormat('en', { timeZone: timezone, year: 'numeric', month: 'numeric', day: 'numeric' });
  const shift = offsetHours * HOUR;
  const days = new Map<number, ComparePoint>();
  for (let start = Math.ceil((from - shift) / HOUR) * HOUR; start + HOUR <= to - shift; start += HOUR) {
    const [download, upload] = point(index.get(start));
    // Read the label at the matching current time so the day lines up across DST.
    const day = localDay(start + shift, calendar);
    const totals = days.get(day) ?? [null, null];
    days.set(day, [download === null ? totals[0] : (totals[0] ?? 0) + download, upload === null ? totals[1] : (totals[1] ?? 0) + upload]);
  }
  return days;
}

/** Bytes recorded in [from, to) − offset, with partly covered hours prorated. */
export function compareTotals(index: Map<number, FleetTrafficHour>, from: number, to: number, offsetHours: number): CompareTotals {
  const shift = offsetHours * HOUR;
  const start = from - shift;
  const end = to - shift;
  let download: number | null = null;
  let upload: number | null = null;
  let recorded = 0;
  for (let hour = Math.floor(start / HOUR) * HOUR; hour < end; hour += HOUR) {
    const share = (Math.min(hour + HOUR, end) - Math.max(hour, start)) / HOUR;
    const [rx, tx] = point(index.get(hour));
    if (rx !== null) download = (download ?? 0) + rx * share;
    if (tx !== null) upload = (upload ?? 0) + tx * share;
    if (rx !== null || tx !== null) recorded += share;
  }
  return { download, upload, coverage: end > start ? Math.min(1, recorded / ((end - start) / HOUR)) : 0 };
}

/** "▲ 14%", "▼ 3%" or "≈ same"; null when there is nothing to compare against. */
export function formatChange(current: number | null, previous: number | null): string | null {
  if (current === null || previous === null || previous <= 0) return null;
  const change = (current - previous) / previous * 100;
  if (Math.abs(change) < 0.5) return '≈ same';
  const size = Math.abs(change);
  return `${change > 0 ? '▲' : '▼'} ${size >= 10 ? Math.round(size) : size.toFixed(1)}%`;
}
