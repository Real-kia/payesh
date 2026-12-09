import { test } from 'node:test';
import assert from 'node:assert/strict';
import { compareDays, compareHourTotal, compareOffsetHours, compareRate, compareTotals, formatChange, hourlyIndex } from '../src/lib/fleet-compare.ts';

const HOUR = 3_600_000;
const base = Date.UTC(2026, 11, 1);
const hour = (offset, download, upload = download) => ({ start: new Date(base + offset * HOUR).toISOString(), download_bytes: download === null ? null : String(download), upload_bytes: upload === null ? null : String(upload), download_servers: 1, upload_servers: 1, server_count: 1 });

test('offsets stay inside the 30 days of hourly history', () => {
  assert.equal(compareOffsetHours(24, 24), 24);
  assert.equal(compareOffsetHours(-1, 168), 168);
  assert.equal(compareOffsetHours(168, 720), 0);
  assert.equal(compareOffsetHours(-1, 720), 0);
  assert.equal(compareOffsetHours(0, 24), 0);
});

test('rates and hourly totals line up with the earlier hour', () => {
  const index = hourlyIndex([hour(0, 3600, 7200), hour(1, null, 360)]);
  const dayLater = (base + 24 * HOUR) / 1000;
  // An interval ending on the hour belongs to the hour before it.
  assert.deepEqual(compareRate(index, dayLater + 3600, 24), [1, 2]);
  // A detailed interval inside the second hour.
  assert.deepEqual(compareRate(index, dayLater + 3600 + 20, 24), [null, 0.1]);
  assert.deepEqual(compareRate(index, dayLater + 3 * 3600, 24), [null, null]);
  assert.deepEqual(compareHourTotal(index, dayLater, 24), [3600, 7200]);
});

test('totals prorate partly covered hours and report coverage', () => {
  const index = hourlyIndex([hour(0, 100), hour(1, 100), hour(2, 100)]);
  const totals = compareTotals(index, base + 24 * HOUR + HOUR / 2, base + 26 * HOUR + HOUR / 2, 24);
  assert.equal(totals.download, 200);
  assert.equal(totals.coverage, 1);
  assert.equal(compareTotals(index, base + 26 * HOUR, base + 30 * HOUR, 24).coverage, 0.25);
});

test('daily totals are keyed by the current day they line up with', () => {
  const index = hourlyIndex([hour(0, 10), hour(5, 20), hour(24, 30)]);
  const days = compareDays(index, base + 48 * HOUR, base + 96 * HOUR, 48, 'UTC');
  assert.deepEqual(days.get((base + 48 * HOUR) / 1000), [30, 30]);
  assert.deepEqual(days.get((base + 72 * HOUR) / 1000), [30, 30]);
});

test('change text', () => {
  assert.equal(formatChange(114, 100), '▲ 14%');
  assert.equal(formatChange(97, 100), '▼ 3.0%');
  assert.equal(formatChange(100.2, 100), '≈ same');
  assert.equal(formatChange(5, 0), null);
  assert.equal(formatChange(null, 5), null);
});
