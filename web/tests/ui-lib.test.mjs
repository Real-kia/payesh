import { test } from 'node:test';
import assert from 'node:assert/strict';
import { resolveLogLevel, generatePreviewFleetLogs } from '../src/lib/logs.ts';
import { formatBytes, percentage, resourceLevel, metricValue, currentNetworkRate, sumNetworkRate, nodeVersionOf, maxSampleAge, setHubClockOffset } from '../src/lib/format.ts';
import { withAlpha } from '../src/lib/chart.ts';

test('stored severities win and INFO text is checked for error and warning markers', () => {
  assert.equal(resolveLogLevel('err', 'fine'), 'ERROR');
  assert.equal(resolveLogLevel('Warning', ''), 'WARN');
  assert.equal(resolveLogLevel('DEBUG', 'panic: no'), 'DEBUG');
  assert.equal(resolveLogLevel('INFO', 'level=error msg="db"'), 'ERROR');
  assert.equal(resolveLogLevel(undefined, 'database is locked'), 'ERROR');
  assert.equal(resolveLogLevel('INFO', 'WARNING: disk almost full'), 'WARN');
  assert.equal(resolveLogLevel('', 'started'), 'INFO');
});

test('preview logs respect the server filter', () => {
  const servers = [{ id: 'a', name: 'A' }, { id: 'b', name: 'B' }];
  const all = generatePreviewFleetLogs(servers, 'all');
  const onlyB = generatePreviewFleetLogs(servers, 'b');
  assert.ok(all.length > onlyB.length && onlyB.length > 0);
  assert.ok(onlyB.every((entry) => entry.serverId === 'b'));
  assert.equal(new Set(all.map((entry) => entry.id)).size, all.length);
});

test('byte counters stay exact past the safe integer range', () => {
  assert.equal(formatBytes('0'), '0.0 B');
  assert.equal(formatBytes('1526000000000'), '1.5 TB');
  assert.equal(formatBytes('not-a-number'), '—');
  assert.equal(percentage('9007199254740993', '18014398509481986'), 50);
  assert.equal(percentage('5', '0'), 0);
  assert.equal(percentage('300', '100'), 100);
});

test('resource levels and metric text', () => {
  assert.equal(resourceLevel(null), 'normal');
  assert.equal(resourceLevel(74.9), 'normal');
  assert.equal(resourceLevel(75), 'warning');
  assert.equal(resourceLevel(90), 'critical');
  assert.equal(metricValue(null), '—');
  assert.equal(metricValue(12.345), '12%');
  assert.equal(metricValue(74), '74%');
  assert.equal(metricValue(4.04), '4%');
  assert.equal(metricValue(4.25), '4.3%');
});

test('fleet bandwidth sums reporting connected servers and bridges single-sample gaps', () => {
  const now = Date.now() / 1000;
  const server = (rate, state = 'connected') => ({ connectionState: state, freshnessState: 'fresh', metricHistory: { ranges: { '15m': { timestamps: [now], networkRx: [rate], networkTx: [rate] } } } });
  const gappedServer = { connectionState: 'connected', freshnessState: 'fresh', metricHistory: { ranges: { '15m': { timestamps: [now - 30, now - 15], networkRx: [12, null], networkTx: [7, null] } } } };
  const staleServer = { connectionState: 'connected', freshnessState: 'fresh', metricHistory: { ranges: { '15m': { timestamps: [now - 120], networkRx: [99], networkTx: [99] } } } };

  assert.equal(currentNetworkRate(gappedServer, 'download'), 12);
  assert.equal(currentNetworkRate(staleServer, 'download'), null);
  assert.equal(sumNetworkRate([server(10), server(5)], 'download'), 15);
  assert.equal(sumNetworkRate([server(10), server(null)], 'download'), 10);
  assert.equal(sumNetworkRate([server(10), gappedServer], 'download'), 22);
  assert.equal(sumNetworkRate([server(10), server(null, 'disconnected')], 'upload'), 10);
  assert.equal(sumNetworkRate([server(null), staleServer], 'download'), null);
  assert.equal(sumNetworkRate([], 'upload'), null);
});

test('rates stay current for a few sampling intervals and use the hub clock', () => {
  assert.equal(maxSampleAge([]), 90);
  assert.equal(maxSampleAge([0, 15, 30, 45]), 90);
  assert.equal(maxSampleAge([0, 60, 120, 180]), 150);
  assert.equal(maxSampleAge([0, 1000, 2000, 3000]), 600);
  assert.equal(maxSampleAge([0, 1000, 2000]), 90);
  const now = Date.now() / 1000;
  const slow = { connectionState: 'connected', freshnessState: 'fresh', metricHistory: { ranges: { '15m': { timestamps: [now - 360, now - 300, now - 240, now - 180, now - 120], networkRx: [1, 2, 3, 5, 8], networkTx: [1, 1, 1, 1, 2] } } } };
  assert.equal(currentNetworkRate(slow, 'download'), 8);
  const sample = { connectionState: 'connected', freshnessState: 'fresh', metricHistory: { ranges: { '15m': { timestamps: [now - 30], networkRx: [4], networkTx: [4] } } } };
  // A browser clock five minutes ahead of the hub would otherwise hide the rate.
  setHubClockOffset(new Date(Date.now() - 300_000).toISOString());
  assert.equal(currentNetworkRate({ ...sample, metricHistory: { ranges: { '15m': { timestamps: [now - 330], networkRx: [4], networkTx: [4] } } } }, 'download'), 4);
  setHubClockOffset(new Date().toISOString());
});

test('chart colours accept hex and rgb forms', () => {
  assert.equal(withAlpha('#2f6bd8', 0.5), 'rgba(47, 107, 216, 0.5)');
  assert.equal(withAlpha('#fff', 0.1), 'rgba(255, 255, 255, 0.1)');
  assert.equal(withAlpha('rgb(1, 2, 3)', 0.2), 'rgba(1, 2, 3, 0.2)');
  assert.equal(withAlpha('oklch(0.5 0.1 200)', 0.2), 'oklch(0.5 0.1 200)');
});

test('a node reports its own agent version, older agents fall back to the release version', () => {
  assert.equal(nodeVersionOf({ version: '0.7.1', capabilities: ['metrics', 'node-version:0.7.0'] }), '0.7.0');
  assert.equal(nodeVersionOf({ version: 'v0.6.2', capabilities: ['metrics'] }), '0.6.2');
});

import { phaseOf, isActive, elapsedLabel, failureMessage } from '../src/lib/nodeUpdate.ts';

test('node update phase follows the job and what the node reports', () => {
  const track = { serverId: 's', jobId: 'j', release: '0.7.1', from: '0.6.2', startedAt: 1000, jobState: 'queued', error: '', sawOffline: false };
  const up = { connectionState: 'connected', version: '0.6.2' };
  assert.equal(phaseOf(track, up, 2000), 'queued');
  assert.equal(phaseOf({ ...track, jobState: 'running' }, up, 2000), 'updating');
  assert.equal(phaseOf({ ...track, jobState: 'running' }, { connectionState: 'disconnected', version: '0.6.2' }, 2000), 'restarting');
  assert.equal(phaseOf({ ...track, jobState: 'running', sawOffline: true }, up, 2000), 'verifying');
  assert.equal(phaseOf({ ...track, jobState: 'running' }, { connectionState: 'connected', version: 'v0.7.1' }, 2000), 'done');
  assert.equal(phaseOf({ ...track, jobState: 'failed' }, up, 2000), 'failed');
  assert.equal(phaseOf({ ...track, jobState: 'running' }, up, 1000 + 11 * 60 * 1000), 'stalled');
  assert.equal(isActive('restarting'), true);
  assert.equal(isActive('done'), false);
});

test('node update helpers format time and failures', () => {
  assert.equal(elapsedLabel(42_000), '42s');
  assert.equal(elapsedLabel(125_000), '2m 05s');
  assert.equal(failureMessage({ message: 'node core update failed' }, 'failed'), 'node core update failed');
  assert.equal(failureMessage(undefined, 'cancelled'), 'The update was cancelled.');
});

import { relayOptions, preferredRelay } from '../src/lib/relays.ts';

test('relay options prioritize active ready relays on top', () => {
  const servers = [
    { id: 's1', name: 'Server 1', address: '1.1.1.1', role: 'node', connectionState: 'connected' },
    { id: 's2', name: 'Server 2', address: '2.2.2.2', role: 'node', connectionState: 'connected' },
    { id: 's3', name: 'Server 3', address: '3.3.3.3', role: 'node', connectionState: 'connected' }
  ];
  const relays = [
    { server_id: 's2', name: 'Server 2', address: '2.2.2.2', port: 9798, connection_state: 'connected', nodes: 3 }
  ];
  const options = relayOptions(servers, relays);
  assert.equal(options.length, 3);
  assert.equal(options[0].id, 's2');
  assert.equal(options[0].ready, true);
  assert.equal(options[0].nodes, 3);
  assert.equal(options[1].ready, false);
  assert.equal(preferredRelay(options), 's2');
});
