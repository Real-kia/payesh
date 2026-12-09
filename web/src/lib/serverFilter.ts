import type { DisplayState, PreviewServer } from '../preview/fixtures';
// Explicit extension so node's unit tests can load this module directly.
import { allAddresses, currentNetworkRate } from './format.ts';

export type StatusFilter = 'all' | 'attention' | 'healthy' | 'offline';
export type SortKey = 'urgency' | 'name' | 'cpu' | 'memory' | 'disk' | 'download' | 'upload';
export type ServerFilterState = { query: string; status: StatusFilter; tag: string; country: string; sort: SortKey };

export const defaultFilter: ServerFilterState = { query: '', status: 'all', tag: '', country: '', sort: 'urgency' };

const urgency: Record<DisplayState, number> = { failed: 0, unreachable: 1, stale: 2, installing: 3, pending: 4, unsupported: 5, disabled: 6, healthy: 7 };

const offline = (server: PreviewServer) => server.connectionState !== 'connected';

/** The busiest resource, so "Most urgent" ranks healthy servers by how close they are to full. */
const peakUsage = (server: PreviewServer): number => Math.max(-1, ...(['cpu', 'memory', 'disk', 'swap'] as const)
  .map((key) => server.metrics[key])
  .filter((value): value is number => value != null && Number.isFinite(value)));

export function reconcileServerFilter(state: ServerFilterState, tags: string[], countries: string[]): ServerFilterState {
  const tag = state.tag
    ? tags.find((tag) => tag === state.tag) ?? tags.find((tag) => tag.toLowerCase() === state.tag.toLowerCase()) ?? ''
    : '';
  const country = countries.includes(state.country) ? state.country : '';
  return tag === state.tag && country === state.country ? state : { ...state, tag, country };
}

/** Search (name, every address, tags), filters and sort, applied in the browser. */
export function filterServers(servers: PreviewServer[], state: ServerFilterState): PreviewServer[] {
  const query = state.query.trim().toLowerCase();
  const metric = (server: PreviewServer): number => {
    if (state.sort === 'download' || state.sort === 'upload') return currentNetworkRate(server, state.sort) ?? -1;
    if (state.sort === 'cpu' || state.sort === 'memory' || state.sort === 'disk') return server.metrics[state.sort] ?? -1;
    return 0;
  };
  return servers
    .filter((server) => state.status === 'all'
      || (state.status === 'healthy' && server.displayState === 'healthy')
      || (state.status === 'attention' && server.displayState !== 'healthy')
      || (state.status === 'offline' && offline(server)))
    .filter((server) => !state.tag || (server.tags ?? []).some((tag) => tag.toLowerCase() === state.tag.toLowerCase()))
    .filter((server) => !state.country || (server.countryCode ?? '').toUpperCase() === state.country)
    .filter((server) => !query || `${server.name} ${allAddresses(server).join(' ')} ${(server.tags ?? []).join(' ')}`.toLowerCase().includes(query))
    .sort((a, b) => {
      if (state.sort === 'name') return a.name.localeCompare(b.name);
      if (state.sort === 'urgency') return urgency[a.displayState] - urgency[b.displayState] || peakUsage(b) - peakUsage(a) || a.name.localeCompare(b.name);
      return metric(b) - metric(a) || a.name.localeCompare(b.name);
    });
}

/** Filters are deliberately not persisted: they reset when the page is left or reloaded. */
export function freshFilter(sort: SortKey = defaultFilter.sort): ServerFilterState {
  return { ...defaultFilter, sort };
}

/** Removes filters saved by older versions, which kept them across reloads. */
export function clearSavedFilters(): void {
  try {
    for (const key of ['servers', 'monitoring']) localStorage.removeItem(`payesh.filter.${key}`);
  } catch { /* storage unavailable */ }
}
