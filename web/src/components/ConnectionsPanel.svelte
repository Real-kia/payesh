<script lang="ts">
  import { onDestroy } from 'svelte';
  import StatusPill from './StatusPill.svelte';
  import { ApiError, apiClient, type ConnectionsResponse, type NetworkConnection } from '../api';
  import { formatDateTimeInTz } from '../timezone';
  import { PREVIEW_MODE } from '../lib/env';
  import { previewConnections } from '../preview/fixtures';

  let { serverId, timezone, onAuthExpired }: {
    serverId: string;
    timezone: string;
    onAuthExpired: () => void;
  } = $props();

  type ViewFilter = 'all' | 'active' | 'listening';
  type ProtocolFilter = 'all' | 'tcp' | 'udp';

  let view = $state<ViewFilter>('active');
  let protocol = $state<ProtocolFilter>('all');
  let stateFilter = $state<string>('');
  let search = $state('');
  let data = $state<ConnectionsResponse | null>(null);
  let busy = $state(false);
  let error = $state('');
  let copiedKey = $state('');
  let controller: AbortController | null = null;
  let searchTimer: number | null = null;
  let copyTimer: number | null = null;

  function buildPreviewResponse(): ConnectionsResponse {
    const q = search.trim().toLowerCase();
    const summary = {
      total: previewConnections.length,
      established: previewConnections.filter((c) => c.state === 'ESTABLISHED').length,
      listening: previewConnections.filter((c) => c.state === 'LISTEN').length,
      time_wait: previewConnections.filter((c) => c.state === 'TIME_WAIT').length,
      close_wait: previewConnections.filter((c) => c.state === 'CLOSE_WAIT').length,
      syn: 0,
      udp: previewConnections.filter((c) => c.protocol.startsWith('udp')).length,
      other: 0
    };
    const items = previewConnections.filter((c) => {
      if (view === 'listening' && c.state !== 'LISTEN') return false;
      if (view === 'active' && c.state === 'LISTEN') return false;
      if (protocol === 'tcp' && !c.protocol.startsWith('tcp')) return false;
      if (protocol === 'udp' && !c.protocol.startsWith('udp')) return false;
      if (stateFilter && c.state !== stateFilter) return false;
      if (q) {
        const hay = `${c.protocol} ${c.local_addr}:${c.local_port} ${c.remote_addr}:${c.remote_port} ${c.state} ${c.process ?? ''} ${c.pid ?? ''}`.toLowerCase();
        if (!hay.includes(q)) return false;
      }
      return true;
    });
    return {
      server_id: serverId,
      available: true,
      stale: false,
      observed_at: new Date().toISOString(),
      truncated: false,
      summary,
      matched: items.length,
      items
    };
  }

  async function load(): Promise<void> {
    if (PREVIEW_MODE) {
      data = buildPreviewResponse();
      error = '';
      busy = false;
      return;
    }
    const id = serverId;
    const current = new AbortController();
    controller?.abort();
    controller = current;
    busy = true;
    error = '';
    const timeout = window.setTimeout(() => current.abort(), 15000);
    try {
      const result = await apiClient.queryConnections(id, {
        view,
        protocol,
        state: stateFilter || undefined,
        search: search.trim() || undefined,
        signal: current.signal
      });
      if (controller === current && !current.signal.aborted && serverId === id) {
        data = result;
      }
    } catch (err) {
      if (controller === current && serverId === id && !(err instanceof DOMException && err.name === 'AbortError')) {
        error = err instanceof ApiError ? err.message : 'Connections could not be loaded. Please retry.';
      }
      if (err instanceof ApiError && err.authExpired) onAuthExpired();
    } finally {
      window.clearTimeout(timeout);
      if (controller === current) busy = false;
    }
  }

  $effect(() => {
    void serverId;
    void view;
    void protocol;
    void stateFilter;
    void load();
  });

  function onSearchInput() {
    if (searchTimer) window.clearTimeout(searchTimer);
    searchTimer = window.setTimeout(() => { void load(); }, 180);
  }

  function clearSearch() {
    search = '';
    void load();
  }

  function selectSummary(target: 'total' | 'established' | 'listening' | 'time_wait' | 'udp') {
    if (target === 'total') {
      view = 'all'; protocol = 'all'; stateFilter = '';
    } else if (target === 'established') {
      view = 'active'; protocol = 'all'; stateFilter = stateFilter === 'ESTABLISHED' ? '' : 'ESTABLISHED';
    } else if (target === 'listening') {
      view = 'listening'; protocol = 'all'; stateFilter = '';
    } else if (target === 'time_wait') {
      view = 'active'; protocol = 'all'; stateFilter = stateFilter === 'TIME_WAIT' ? '' : 'TIME_WAIT';
    } else if (target === 'udp') {
      view = 'all'; protocol = protocol === 'udp' ? 'all' : 'udp'; stateFilter = '';
    }
  }

  function formatEndpoint(addr: string, port: number): string {
    if (!addr || (port === 0 && (addr === '0.0.0.0' || addr === '::' || addr === '*'))) {
      return '*';
    }
    const host = addr.includes(':') ? `[${addr}]` : addr;
    return port > 0 ? `${host}:${port}` : host;
  }

  function protocolLabel(proto: string): string {
    if (proto === 'tcp') return 'TCP4';
    if (proto === 'tcp6') return 'TCP6';
    if (proto === 'udp') return 'UDP4';
    if (proto === 'udp6') return 'UDP6';
    return proto.toUpperCase();
  }

  function pillState(state: string): 'healthy' | 'stale' | 'unreachable' | 'pending' {
    switch (state) {
      case 'ESTABLISHED':
        return 'healthy';
      case 'LISTEN':
        return 'healthy';
      case 'TIME_WAIT':
      case 'CLOSE_WAIT':
      case 'FIN_WAIT1':
      case 'FIN_WAIT2':
      case 'CLOSING':
      case 'LAST_ACK':
        return 'stale';
      case 'SYN_SENT':
      case 'SYN_RECV':
      case 'NEW_SYN_RECV':
        return 'pending';
      default:
        return 'pending';
    }
  }

  function stateLabel(state: string): string {
    return state.replaceAll('_', ' ').toLowerCase();
  }

  function rowKey(c: NetworkConnection, idx: number): string {
    return `${c.protocol}-${c.local_addr}-${c.local_port}-${c.remote_addr}-${c.remote_port}-${c.state}-${idx}`;
  }

  async function copyEndpoint(key: string, value: string): Promise<void> {
    if (!value || value === '*') return;
    try {
      await navigator.clipboard.writeText(value);
      copiedKey = key;
      if (copyTimer) window.clearTimeout(copyTimer);
      copyTimer = window.setTimeout(() => { if (copiedKey === key) copiedKey = ''; }, 1400);
    } catch {
      // Clipboard may be unavailable outside secure contexts.
    }
  }

  const hasActiveFilters = $derived(protocol !== 'all' || stateFilter !== '' || search.trim() !== '');

  onDestroy(() => {
    controller?.abort();
    if (searchTimer) window.clearTimeout(searchTimer);
    if (copyTimer) window.clearTimeout(copyTimer);
  });
</script>

<article class="panel conn-panel" aria-labelledby="connections-heading">
  <div class="panel-heading">
    <div>
      <h2 id="connections-heading">Connections & listening ports</h2>
      <span class="muted">
        {#if data?.observed_at}
          Last snapshot {formatDateTimeInTz(data.observed_at, timezone)}{#if PREVIEW_MODE} · Preview fixture{/if}
        {:else}
          Live TCP and UDP sockets reported by the node agent
        {/if}
      </span>
    </div>
    <div class="conn-header-actions">
      <div class="segmented" role="group" aria-label="Connection view">
        <button type="button" aria-pressed={view === 'active'} onclick={() => { view = 'active'; stateFilter = ''; }}>Active</button>
        <button type="button" aria-pressed={view === 'listening'} onclick={() => { view = 'listening'; stateFilter = ''; }}>Listening</button>
        <button type="button" aria-pressed={view === 'all'} onclick={() => { view = 'all'; stateFilter = ''; }}>All</button>
      </div>
      <button type="button" class="btn-secondary btn-sm" disabled={busy} onclick={() => void load()}>
        {busy ? 'Refreshing…' : 'Refresh'}
      </button>
    </div>
  </div>

  {#if data?.available}
    <div class="conn-summary" role="group" aria-label="Quick filter by socket state">
      <button type="button" class="summary-tile" class:selected={view === 'all' && protocol === 'all' && !stateFilter} onclick={() => selectSummary('total')}>
        <span class="muted">Total</span>
        <strong class="tabular">{data.summary.total}</strong>
      </button>
      <button type="button" class="summary-tile" class:selected={stateFilter === 'ESTABLISHED'} onclick={() => selectSummary('established')}>
        <span class="muted">Established</span>
        <strong class="tabular">{data.summary.established}</strong>
      </button>
      <button type="button" class="summary-tile" class:selected={view === 'listening' && protocol === 'all' && !stateFilter} onclick={() => selectSummary('listening')}>
        <span class="muted">Listening</span>
        <strong class="tabular">{data.summary.listening}</strong>
      </button>
      <button type="button" class="summary-tile" class:selected={stateFilter === 'TIME_WAIT'} onclick={() => selectSummary('time_wait')}>
        <span class="muted">Time wait</span>
        <strong class="tabular">{data.summary.time_wait}</strong>
      </button>
      <button type="button" class="summary-tile" class:selected={protocol === 'udp'} onclick={() => selectSummary('udp')}>
        <span class="muted">UDP</span>
        <strong class="tabular">{data.summary.udp}</strong>
      </button>
    </div>

    <div class="conn-toolbar">
      <label class="search-field">
        <span class="sr-only">Filter connections</span>
        <input
          type="search"
          placeholder="Search IP, port, process, PID, or state…"
          bind:value={search}
          oninput={onSearchInput}
        />
        {#if search}
          <button type="button" class="clear-btn" aria-label="Clear search" onclick={clearSearch}>×</button>
        {/if}
      </label>

      <div class="toolbar-right">
        <div class="segmented" role="group" aria-label="Protocol filter">
          <button type="button" aria-pressed={protocol === 'all'} onclick={() => (protocol = 'all')}>All</button>
          <button type="button" aria-pressed={protocol === 'tcp'} onclick={() => (protocol = 'tcp')}>TCP</button>
          <button type="button" aria-pressed={protocol === 'udp'} onclick={() => (protocol = 'udp')}>UDP</button>
        </div>
        {#if hasActiveFilters}
          <button type="button" class="btn-ghost btn-sm" onclick={() => { protocol = 'all'; stateFilter = ''; search = ''; void load(); }}>Reset</button>
        {/if}
      </div>
    </div>

    {#if data.stale}
      <p class="warning-text" role="status">
        Connection snapshot is stale (older than 30 seconds). Refresh once the node reports a newer sample.
      </p>
    {/if}
    {#if data.truncated}
      <p class="muted conn-notice">
        Showing up to 500 prioritized sockets out of {data.summary.total} observed on this host.
      </p>
    {/if}
  {/if}

  {#if error}
    <div class="conn-state">
      <p class="error-text" role="alert">{error}</p>
      <button type="button" class="btn-secondary btn-sm" onclick={() => void load()}>Retry</button>
    </div>
  {:else if busy && !data}
    <div class="unavailable-panel" role="status">
      <strong>Loading connections…</strong>
      <span>Reading live TCP and UDP socket snapshot.</span>
    </div>
  {:else if data && !data.available}
    <div class="unavailable-panel">
      <strong>Waiting for connection snapshot</strong>
      <span>Update this node's agent to report live TCP/UDP connections and listening ports. Snapshots arrive automatically every few seconds.</span>
    </div>
  {:else if data && data.items.length === 0}
    <div class="unavailable-panel">
      <strong>No matching sockets</strong>
      <span>No {view === 'listening' ? 'listening ports' : view === 'active' ? 'active connections' : 'sockets'} match the current filters.</span>
    </div>
  {:else if data}
    <div class="conn-meta muted">
      <span class="tabular">{data.matched} {data.matched === 1 ? 'socket' : 'sockets'} shown</span>
      {#if stateFilter}
        <span class="filter-chip">State: {stateLabel(stateFilter)} <button type="button" aria-label="Clear state filter" onclick={() => (stateFilter = '')}>×</button></span>
      {/if}
    </div>
    <div class="conn-table-wrap">
      <table class="conn-table">
        <thead>
          <tr>
            <th>Protocol</th>
            <th>Local endpoint</th>
            <th>Remote endpoint</th>
            <th>State</th>
            <th>Process</th>
          </tr>
        </thead>
        <tbody>
          {#each data.items as item, idx (rowKey(item, idx))}
            {@const localText = formatEndpoint(item.local_addr, item.local_port)}
            {@const remoteText = formatEndpoint(item.remote_addr, item.remote_port)}
            {@const localKey = `l-${idx}`}
            {@const remoteKey = `r-${idx}`}
            <tr>
              <td data-label="Protocol">
                <span class="proto-badge" class:udp={item.protocol.startsWith('udp')}>{protocolLabel(item.protocol)}</span>
              </td>
              <td data-label="Local">
                <button
                  type="button"
                  class="endpoint mono"
                  title="Copy local endpoint"
                  onclick={() => void copyEndpoint(localKey, localText)}
                >
                  {copiedKey === localKey ? 'Copied' : localText}
                </button>
              </td>
              <td data-label="Remote">
                {#if remoteText === '*'}
                  <span class="muted mono">*</span>
                {:else}
                  <button
                    type="button"
                    class="endpoint mono"
                    title="Copy remote endpoint"
                    onclick={() => void copyEndpoint(remoteKey, remoteText)}
                  >
                    {copiedKey === remoteKey ? 'Copied' : remoteText}
                  </button>
                {/if}
              </td>
              <td data-label="State">
                <StatusPill state={pillState(item.state)} label={stateLabel(item.state)} />
              </td>
              <td data-label="Process">
                {#if item.process || item.pid}
                  <div class="proc-cell">
                    <strong>{item.process ?? 'unknown'}</strong>
                    {#if item.pid}<span class="muted mono">PID {item.pid}</span>{/if}
                  </div>
                {:else}
                  <span class="muted">—</span>
                {/if}
              </td>
            </tr>
          {/each}
        </tbody>
      </table>
    </div>
  {/if}
</article>

<style>
  .conn-header-actions { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
  .btn-sm { padding: 6px 10px; font-size: 12.5px; }
  .btn-ghost { border: 0; background: transparent; color: var(--muted); cursor: pointer; border-radius: var(--radius-md); }
  .btn-ghost:hover { color: var(--ink); background: var(--surface-alt, rgba(127, 127, 127, 0.1)); }

  .conn-summary { display: grid; grid-template-columns: repeat(5, minmax(0, 1fr)); gap: 10px; margin-bottom: 14px; }
  .summary-tile {
    display: grid;
    gap: 3px;
    padding: 11px 13px;
    text-align: left;
    border: 1px solid var(--line-light);
    border-radius: var(--radius-md);
    background: var(--surface);
    color: var(--ink);
    cursor: pointer;
    transition: border-color 140ms ease, background 140ms ease;
  }
  .summary-tile:hover { border-color: var(--line); background: var(--surface-alt, rgba(127, 127, 127, 0.05)); }
  .summary-tile.selected { border-color: var(--accent); box-shadow: inset 0 0 0 1px var(--accent); }
  .summary-tile span { font-size: 12px; }
  .summary-tile strong { font-size: 19px; font-weight: 600; letter-spacing: -0.02em; }

  .conn-toolbar { display: flex; align-items: center; justify-content: space-between; gap: 10px; flex-wrap: wrap; margin-bottom: 12px; }
  .search-field { position: relative; flex: 1 1 240px; min-width: 0; }
  .search-field input { width: 100%; padding-right: 28px; }
  .clear-btn { position: absolute; right: 6px; top: 50%; transform: translateY(-50%); border: 0; background: transparent; color: var(--muted); cursor: pointer; font-size: 16px; line-height: 1; padding: 2px 5px; }
  .clear-btn:hover { color: var(--ink); }
  .toolbar-right { display: flex; align-items: center; gap: 8px; }

  .conn-notice { margin: 0 0 10px; font-size: 12.5px; }
  .conn-meta { display: flex; align-items: center; gap: 10px; flex-wrap: wrap; margin-bottom: 8px; font-size: 12px; }
  .filter-chip { display: inline-flex; align-items: center; gap: 5px; padding: 2px 8px; border-radius: 999px; border: 1px solid var(--line); color: var(--ink-secondary); text-transform: capitalize; }
  .filter-chip button { border: 0; background: transparent; color: var(--muted); cursor: pointer; font-size: 14px; line-height: 1; padding: 0; }
  .conn-state { display: flex; align-items: center; justify-content: space-between; gap: 12px; flex-wrap: wrap; }

  .conn-table-wrap { overflow-x: auto; border: 1px solid var(--line-light); border-radius: var(--radius-md); }
  .conn-table { width: 100%; border-collapse: collapse; font-size: 13px; }
  .conn-table th {
    text-align: left;
    padding: 9px 12px;
    font-size: 11.5px;
    font-weight: 600;
    color: var(--muted);
    border-bottom: 1px solid var(--line-light);
    white-space: nowrap;
  }
  .conn-table td {
    padding: 9px 12px;
    border-bottom: 1px solid var(--line-light);
    vertical-align: middle;
  }
  .conn-table tbody tr:last-child td { border-bottom: 0; }
  .conn-table tbody tr:hover { background: var(--surface-alt, rgba(127, 127, 127, 0.04)); }

  .proto-badge {
    display: inline-block;
    padding: 2px 7px;
    border-radius: 999px;
    background: var(--surface-alt, rgba(127, 127, 127, 0.12));
    color: var(--ink-secondary);
    font-size: 11px;
    font-weight: 600;
    letter-spacing: 0.02em;
  }
  .proto-badge.udp { color: var(--accent); }

  .endpoint {
    border: 0;
    background: transparent;
    color: var(--ink);
    padding: 2px 4px;
    margin: -2px -4px;
    border-radius: 4px;
    cursor: pointer;
    font-size: 12.5px;
    text-align: left;
  }
  .endpoint:hover { background: var(--surface-alt, rgba(127, 127, 127, 0.12)); }
  .endpoint:focus-visible { outline: 2px solid var(--accent); outline-offset: 1px; }

  .proc-cell { display: flex; align-items: baseline; gap: 7px; flex-wrap: wrap; }
  .proc-cell strong { font-weight: 550; }
  .proc-cell span { font-size: 11.5px; }

  .sr-only {
    position: absolute;
    width: 1px;
    height: 1px;
    padding: 0;
    margin: -1px;
    overflow: hidden;
    clip: rect(0, 0, 0, 0);
    white-space: nowrap;
    border: 0;
  }

  @media (max-width: 720px) {
    .conn-summary { grid-template-columns: repeat(2, minmax(0, 1fr)); }
    .conn-table thead { display: none; }
    .conn-table, .conn-table tbody, .conn-table tr, .conn-table td { display: block; width: 100%; }
    .conn-table tr { padding: 10px 12px; border-bottom: 1px solid var(--line-light); }
    .conn-table tbody tr:last-child { border-bottom: 0; }
    .conn-table td { display: flex; align-items: center; justify-content: space-between; gap: 12px; padding: 4px 0; border-bottom: 0; }
    .conn-table td::before { content: attr(data-label); color: var(--muted); font-size: 11.5px; font-weight: 600; flex-shrink: 0; }
  }
</style>
