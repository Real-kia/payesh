import assert from 'node:assert/strict';
import { test } from 'node:test';
import { chartTimeLabels } from '../src/lib/chart-time.ts';

const timestamps = (...dates) => dates.map(date => Date.parse(date) / 1000);

test('uses an unambiguous 24-hour clock and marks the local midnight crossing', () => {
  assert.deepEqual(chartTimeLabels(timestamps('2026-11-29T14:30Z', '2026-11-29T17:30Z', '2026-11-29T20:30Z', '2026-11-29T23:30Z'), 'Asia/Tehran'),
    ['18:00\nNov 29', '21:00', '00:00\nNov 30', '03:00']);
});

test('preserves minute precision for short ranges and fractional timezone offsets', () => {
  assert.deepEqual(chartTimeLabels(timestamps('2026-11-30T00:00Z', '2026-11-30T00:05Z'), 'Asia/Kathmandu'), ['05:45\nNov 30', '05:50']);
});

test('daily buckets stay date-only and empty data stays empty', () => {
  assert.deepEqual(chartTimeLabels(timestamps('2026-11-29T00:00Z', '2026-11-30T00:00Z'), 'UTC', true), ['Nov 29', 'Nov 30']);
  assert.deepEqual(chartTimeLabels([], 'UTC'), []);
});

test('date-only labels fall back to times when ticks are under a day apart', () => {
  assert.deepEqual(chartTimeLabels(timestamps('2026-11-29T16:00Z', '2026-11-29T20:00Z', '2026-11-30T00:00Z'), 'UTC', true),
    ['16:00\nNov 29', '20:00', '00:00\nNov 30']);
});
