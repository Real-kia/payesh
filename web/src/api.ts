/**
 * Small, typed browser client for the v1 HTTP contract.
 *
 * The API uses an HttpOnly session cookie, so requests deliberately use
 * credentials: include.  Decimal uint64 values are kept as strings at this
 * boundary; callers must not coerce counters or revisions to Number.
 */

export type ApiErrorBody = {
  code?: string;
  message?: string;
  retryable?: boolean;
  correlation_id?: string;
  fields?: Record<string, string>;
};

export class ApiError extends Error {
  readonly status: number;
  readonly code?: string;
  readonly retryable: boolean;
  readonly correlationId?: string;
  readonly authExpired: boolean;
  readonly retryAfterSeconds?: number;
  /** Machine-readable details, e.g. node_core and required_core for core_too_old. */
  readonly fields?: Record<string, string>;

  constructor(status: number, body: ApiErrorBody | undefined, fallback = 'Request failed', retryAfterSeconds?: number) {
    super(body?.message || fallback);
    this.name = 'ApiError';
    this.status = status;
    this.code = body?.code;
    this.retryable = body?.retryable === true || status >= 500;
    this.correlationId = body?.correlation_id;
    this.authExpired = status === 401;
    this.retryAfterSeconds = retryAfterSeconds;
    this.fields = body?.fields;
  }
}

export type Server = {
  can_delete?: boolean;
  deletion_blocked_reason?: string;
  id: string;
  name: string;
  address?: string;
  role: 'standalone' | 'hub' | 'node' | 'cli-only';
  architecture: string;
  platform: string;
  capabilities: string[];
  version?: string;
  /** The hub's own core release; core_behind_hub is true when version is older. */
  hub_version?: string;
  core_behind_hub?: boolean;
  agent_version?: string;
  last_heartbeat?: string | null;
  connection_state: 'connected' | 'disconnected' | 'never-connected' | 'revoked';
  freshness_state: 'fresh' | 'stale' | 'unknown';
  freshness_reason?: string;
  configuration_revision: string;
  country_code?: string;
  /** Set on a disconnected record that is evidently the same machine as a connected one. */
  duplicate_of?: string;
  duplicate_of_name?: string;
  tags?: string[];
  /** Configured address, connection source and the node's interface addresses. */
  addresses?: string[];
};

export type ServerPage = { hub_version?: string; items: Server[]; next_cursor?: string };
export type NodeTransportStatus = { port: string; url?: string; ca_sha256?: string; previous_ports: string[]; legacy_dashboard: boolean; pending: number; total: number; migrated: number; next_cursor?: string; nodes: { id: string; name: string; state: 'migrated' | 'pending' | 'update-required' | 'failed'; error?: string }[] };
export type HTTPSStatus = { domain?: string; state: 'disabled' | 'pending' | 'active' | 'failed'; method?: 'http-01' | 'dns-cloudflare'; expires_at?: string; error?: string; https_port?: string };
export type HTTPSSettingsRequest = { domain: string; email?: string; cloudflare_api_token?: string };
export type WebUpdateState = { state: 'queued' | 'running' | 'succeeded' | 'failed'; target?: string; message?: string; updated_at: string };
export type UpdateStatus = { current: string; latest: string; latest_node?: string; update_available: boolean; installed_ahead?: boolean; url: string; releases?: { version: string; url: string; published_at: string }[]; shared_update_scope?: boolean; web_update_supported?: boolean; web_update?: WebUpdateState | null; restart_available?: string };
export type UpdateProgress = { current: string; shared_update_scope?: boolean; web_update_supported: boolean; web_update: WebUpdateState | null };
export type Account = { username: string; role: 'owner' | 'admin' | 'member'; permission: 'read' | 'edit'; token_count?: number };
export type TokenPermissionMode = 'none' | 'read' | 'write';
export type TokenPermissions = Partial<Record<'monitoring' | 'logs' | 'traffic' | 'alerts' | 'packages' | 'operations' | 'settings' | 'updates', TokenPermissionMode>>;
export type ApiToken = { id: string; name: string; username: string; permission: 'read' | 'edit'; hint: string; created_at: string; expires_at: string; last_used_at?: string; last_used_ip?: string; status?: 'active' | 'expiring' | 'expired'; permissions?: TokenPermissions; server_ids?: string[]; actions?: string[] };
export type CreatedApiToken = ApiToken & { token: string };
export type ApiTokenUpdate = { name?: string; permission?: 'read' | 'edit'; expires_in_days?: number; permissions?: TokenPermissions; server_ids?: string[]; actions?: string[] };
export type ApiTokenActivity = { at: string; method: string; path: string; status: number; ip: string };
export type Module = { repository?: string; release?: string; install_supported?: boolean; id: string; name: string; description?: string; latest_version: string; dependencies?: string[]; required_privileges?: string[]; resource_estimate_source: string; core_compatibility?: ModuleCoreCompatibility };
export type ModuleIncompatibleServer = { server_id: string; server_name: string; core_version: string; code: 'core_too_old' | 'core_too_new'; required_core: string; latest_compatible_module: string; latest_compatible_release?: string };
export type ModuleCoreCompatibility = { latest_release: string; required_core: string; max_core?: string; incompatible_servers: ModuleIncompatibleServer[] };
export type ModulePage = { items: Module[]; next_cursor?: string; source?: string; stale?: boolean; warning?: string };
export type ModuleInstallation = { server_id: string; module_id: string; version?: string; state: 'unavailable' | 'available' | 'downloading' | 'verifying' | 'installing' | 'installed-disabled' | 'enabled' | 'updating' | 'removing' | 'failed'; revision: string; updated_at: string; error?: ApiErrorBody };
export type ModuleInstallationPage = { items: ModuleInstallation[]; next_cursor?: string };
export type ModuleManifest = Record<string, unknown>;
export type PackageSource = { kind: 'github' | 'local' | 'url'; location: string; version?: string; manifest_location?: string; signature_location?: string };
export type AlertState = { id: string; rule_id: string; server_id?: string; state: 'pending' | 'firing' | 'recovered'; last_observation?: string; last_value?: number; incident_id?: string; precision_warning?: string };
export type AlertStatePage = { items: AlertState[]; next_cursor?: string };
export type AlertRule = { id: string; name: string; expression: string; server_id?: string; enabled: boolean; duration_seconds: number; recovery_threshold?: number; reminder_seconds: number; group_key?: string; idempotency_key: string; created_at: string };
export type AlertRulePage = { items: AlertRule[]; next_cursor?: string };

export type MetricSample = {
  server_id: string;
  collector_epoch: string;
  sequence: string;
  observed_at: string;
  received_at: string;
  timestamp_uncertainty?: string;
  values: Record<string, number>;
  counters?: Record<string, string>;
  units?: Record<string, string>;
  validity?: Record<string, string>;
};
export type MetricQuery = {
  samples: MetricSample[];
  rollups: Array<Record<string, unknown>>;
  coverage: Record<string, number>;
  gaps?: Array<Record<string, unknown>>;
  next_cursor?: string;
  gaps_next_cursor?: string;
  truncated?: boolean;
};

export type TrafficPeriod = {
  scope: string;
  interfaces?: string[];
  from: string;
  to: string;
  timezone: string;
  allowance_bytes: string;
  direction: 'inbound' | 'outbound' | 'combined';
  counted_bytes: string;
  continuity: 'complete' | 'gap' | 'uncertain';
};
export type StorageSettings = { max_database_bytes: number; sample_seconds: number; pressure_sample_seconds: number; adaptive_sampling: boolean; notifications_enabled: boolean; relay_cleanup_days?: number; join_command_expiry_hours?: number; max_open_join_commands?: number; max_open_join_links?: number; offline_node_cleanup_hours?: number; revision: string; pressure_state: string };
export type StorageStatus = { settings: StorageSettings; database_bytes: number; recovery_snapshot_bytes: number; effective_sample_seconds: number };
export type StorageNotification = { id: string; kind: string; message: string; created_at: string; read: boolean };
export type DestinationFilter = { kinds?: string[]; tags?: string[]; rules?: string[]; servers?: string[] };
export type DestinationDelivery = { at: string; ok: boolean; status: string; error?: string };
export type NotificationDestination = {
  id: string; name: string; kind: 'webhook' | 'telegram'; url_preview: string; has_secret: boolean; chat_id?: string; header_names: string[];
  format: string; template?: string; allow_insecure_http: boolean; allow_private_network: boolean;
  timeout_seconds: number; max_attempts: number; retry_backoff_seconds: number; max_per_minute: number;
  filter: DestinationFilter; enabled: boolean; managed: boolean; secrets_unreadable?: boolean; last_delivery?: DestinationDelivery;
};
/** Write-only fields (url, secret, headers) are only ever sent, never returned. */
export type DestinationInput = Partial<{
  name: string; kind: string; url: string; secret: string; chat_id: string; headers: Record<string, string | null>;
  format: string; template: string; allow_insecure_http: boolean; allow_private_network: boolean;
  timeout_seconds: number; max_attempts: number; retry_backoff_seconds: number; max_per_minute: number;
  filter: DestinationFilter; enabled: boolean;
}>;
export type DestinationTestResult = { ok: boolean; status: string; error?: string; duration_ms: number };
export type TrafficQuery = { periods: TrafficPeriod[]; next_cursor?: string };
export type FleetTrafficHour = { start: string; download_bytes: string | null; upload_bytes: string | null; download_servers: number; upload_servers: number; server_count: number; seconds?: number };
// five_minutes holds the fine-resolution points; fine_seconds is the length of new ones.
// mid holds five-minute points kept for 7 days, returned when mid_hours is requested.
export type FleetTrafficHistory = { enabled: boolean; end: string; hours: FleetTrafficHour[]; five_minute_end?: string; five_minutes?: FleetTrafficHour[]; fine_seconds?: number; tags?: string[]; mid_end?: string; mid?: FleetTrafficHour[] };
export type FleetTrafficSettings = { enabled: boolean; fine_seconds: number };
export type TrafficUsage = { from: string; to: string; download_bytes: string | null; upload_bytes: string | null; total_bytes: string | null; download_hours: number; upload_hours: number; requested_hours: number };
export type IPTrafficItem = {
  ip: string;
  family: 'ipv4' | 'ipv6';
  rx_bytes: number;
  tx_bytes: number;
  total_bytes: number;
  rx_packets: number;
  tx_packets: number;
  rx_bps: number;
  tx_bps: number;
  total_bps: number;
  share_percent: number;
  observed_at: string;
  continuity: string;
  reason?: string;
};
export type IPTrafficResponse = {
  server_id: string;
  total_rx_bytes: number;
  total_tx_bytes: number;
  total_bytes: number;
  total_rx_bps: number;
  total_tx_bps: number;
  items: IPTrafficItem[];
};

export type LogEntry = {
  source_id: string;
  cursor: string;
  timestamp: string;
  severity?: string;
  text: string;
  truncated?: boolean;
  redacted?: boolean;
};
export type LogQuery = { entries: LogEntry[]; next_cursor?: string; truncated?: boolean };
export type LogSource = { id: string; label: string };
export type LogSourcePage = { items: LogSource[]; next_cursor?: string };

export type QueryOptions = { signal?: AbortSignal };

export type JobState = 'queued' | 'running' | 'paused' | 'skipped' | 'cancelling' | 'succeeded' | 'failed' | 'cancelled' | 'recovery-required';
export type Job = {
  id: string;
  kind: string;
  state: JobState;
  resumable?: boolean;
  revision: string;
  idempotency_key: string;
  target_server_id?: string;
  expires_at: string;
  cancel_requested?: boolean;
  progress: number;
  error?: ApiErrorBody;
  /** Set on finished jobs: installed_version is the core release installed, module the module result. */
  result?: { accepted: boolean; installed_version?: string; module?: ModuleInstallation };
};
export type SetupRequest = { setup_secret: string; username: string; password: string };
export type EnrollmentRequest = { token: string; idempotency_key: string };
export type EnrollmentToken = { server_id: string; token: string; expires_at: string };
export type UpdateRequest = {
  release: string;
  idempotency_key: string;
  expires_at?: string;
  canary?: number;
  max_fail_pct?: number;
  skip_up_to_date?: boolean;
  update_window?: { start: string; end: string };
  stagger_seconds?: number;
} & ({ selected_server_ids: string[]; tag?: never } | { tag: string; selected_server_ids?: never });
export type OverviewSeries = { t: number[]; cpu: Array<number | null>; memory: Array<number | null>; swap: Array<number | null>; disk: Array<number | null>; rx: Array<number | null>; tx: Array<number | null> };
export type OverviewItem = {
  server_id: string;
  observed_at?: string;
  cpu: number | null;
  cpu_cores?: number | null;
  memory: number | null;
  memory_total_bytes?: string | null;
  memory_used_bytes?: string | null;
  swap: number | null;
  swap_total_bytes?: string | null;
  swap_used_bytes?: string | null;
  disk: number | null;
  disk_total_bytes?: string | null;
  disk_used_bytes?: string | null;
  rx: number | null;
  tx: number | null;
  series: OverviewSeries;
  billing?: { counted_bytes: string; allowance_bytes: string };
};
export type Overview = { generated_at: string; items: OverviewItem[] };
export type RelayInfo = { server_id: string; name: string; address: string; port: number; connection_state: string; nodes: number };
export type JoinLink = { id: string; command: string; relay?: string; created_at: string; expires_at: string; max_uses: number; uses: number };
export type JoinScript = { command: string; script_url: string; expires_at: string; relay?: string };

export type InstallRequest = {
  server_id: string;
  host: string;
  port: number;
  user: string;
  password?: string;
  private_key?: string;
  private_key_passphrase?: string;
  sudo_password?: string;
  expected_host_key_fingerprint?: string;
  role?: 'node' | 'standalone' | 'hub' | 'cli-only';
  listen?: string;
  start?: boolean;
  idempotency_key: string;
  expires_at?: string;
  /** http:// or socks5:// proxy for reaching a server the hub cannot reach directly. */
  proxy_url?: string;
  /** How the installed node reaches the hub when a proxy or relay is used (default auto). */
  node_route?: 'auto' | 'proxy' | 'direct';
  /** A connected node that relays both the installation and the node's hub connection. */
  relay_server_id?: string;
};

/** Run independent reads with a bounded number of active workers. */
export async function mapWithConcurrency<T, R>(
  items: readonly T[],
  concurrency: number,
  signal: AbortSignal,
  mapper: (item: T, signal: AbortSignal) => Promise<R>
): Promise<R[]> {
  if (concurrency < 1 || !Number.isInteger(concurrency)) throw new RangeError('concurrency must be a positive integer');
  const results = new Array<R>(items.length);
  let next = 0;
  const worker = async () => {
    while (!signal.aborted) {
      const index = next++;
      if (index >= items.length) return;
      results[index] = await mapper(items[index], signal);
    }
  };
  await Promise.all(Array.from({ length: Math.min(concurrency, items.length) }, worker));
  if (signal.aborted) throw new DOMException('The request was aborted.', 'AbortError');
  return results;
}

function queryString(params: Record<string, string | number | undefined>): string {
  const query = new URLSearchParams();
  for (const [key, value] of Object.entries(params)) if (value !== undefined) query.set(key, String(value));
  const encoded = query.toString();
  return encoded ? `?${encoded}` : '';
}

export class ApiClient {
  private readonly baseUrl: string;
  private readonly fetchImpl: typeof fetch;
  private csrfToken = '';

  // Safari requires fetch to be called with its Window/Worker receiver. Keep
  // the injectable implementation for tests, but bind the browser default so
  // a detached method call cannot fail at runtime.
  constructor(baseUrl = import.meta.env.VITE_PAYESH_API_BASE || '/api/v1', fetchImpl: typeof fetch = globalThis.fetch.bind(globalThis)) {
    this.baseUrl = baseUrl.replace(/\/$/, '');
    this.fetchImpl = fetchImpl;
  }

  private async request<T>(path: string, options: RequestInit = {}): Promise<T> {
    let response: Response;
    try {
      response = await this.fetchImpl(`${this.baseUrl}${path}`, {
        ...options,
        credentials: 'include',
        headers: { Accept: 'application/json', ...(options.body ? { 'Content-Type': 'application/json' } : {}), ...options.headers }
      });
    } catch (error) {
      // Abort is intentionally allowed through so stale requests cannot update
      // the view after navigation.
      if (error instanceof DOMException && error.name === 'AbortError') throw error;
      // Browsers report a dropped or unreachable connection as a bare
      // "Load failed" / "Failed to fetch"; say what actually happened.
      if (error instanceof TypeError) throw new Error('Could not reach the hub. It may be restarting or busy; try again in a moment.');
      throw error;
    }
    if (response.ok) {
      const csrf = response.headers.get('X-CSRF-Token');
      if (csrf) this.csrfToken = csrf;
      if (response.status === 204) return undefined as T;
      // Setup returns 201 with an intentionally empty body. Read text first
      // so both empty success responses and JSON responses are supported.
      const payload = await response.text();
      return (payload.trim() ? JSON.parse(payload) : undefined) as T;
    }
    let body: ApiErrorBody | undefined;
    try { body = await response.json() as ApiErrorBody; } catch { /* non-JSON gateway error */ }
    const retryAfter = Number(response.headers.get('Retry-After'));
    throw new ApiError(response.status, body, response.status === 401 ? 'Your session has expired.' : `Request failed (${response.status})`, Number.isFinite(retryAfter) && retryAfter > 0 ? retryAfter : undefined);
  }

  private mutationHeaders(headers: Record<string, string> = {}): Record<string, string> {
    return { ...(this.csrfToken ? { 'X-CSRF-Token': this.csrfToken } : {}), ...headers };
  }

  completeSetup(body: SetupRequest, options: QueryOptions = {}): Promise<void> {
    return this.request<void>('/setup', { method: 'POST', body: JSON.stringify(body), signal: options.signal });
  }

  login(username: string, password: string, options: QueryOptions = {}): Promise<void> {
    return this.request<void>('/session', { method: 'POST', body: JSON.stringify({ username, password }), signal: options.signal });
  }

  getMyAccount(): Promise<Account> { return this.request<Account>('/account/me'); }
  listAccounts(): Promise<{ items: Account[] }> { return this.request<{ items: Account[] }>('/accounts'); }
  createAccount(body: Account & { password: string }): Promise<void> { return this.request<void>('/accounts', { method: 'POST', headers: this.mutationHeaders(), body: JSON.stringify(body) }); }
  updateAccount(username: string, body: { username?: string; role?: string; permission?: string; password?: string }): Promise<void> { return this.request<void>(`/accounts/${encodeURIComponent(username)}`, { method: 'PATCH', headers: this.mutationHeaders(), body: JSON.stringify(body) }); }
  deleteAccount(username: string): Promise<void> { return this.request<void>(`/accounts/${encodeURIComponent(username)}`, { method: 'DELETE', headers: this.mutationHeaders() }); }
  listApiTokens(params: { username?: string; search?: string } = {}): Promise<{ items: ApiToken[] }> { return this.request<{ items: ApiToken[] }>(`/api-tokens${queryString(params)}`); }
  createApiToken(body: { name: string; permission: 'read' | 'edit'; expires_in_days: number; permissions: TokenPermissions }): Promise<CreatedApiToken> { return this.request<CreatedApiToken>('/api-tokens', { method: 'POST', headers: this.mutationHeaders(), body: JSON.stringify(body) }); }
  updateApiToken(id: string, body: ApiTokenUpdate): Promise<ApiToken> { return this.request<ApiToken>(`/api-tokens/${encodeURIComponent(id)}`, { method: 'PATCH', headers: this.mutationHeaders(), body: JSON.stringify(body) }); }
  rotateApiToken(id: string, body: { expires_in_days?: number } = {}): Promise<CreatedApiToken> { return this.request<CreatedApiToken>(`/api-tokens/${encodeURIComponent(id)}/rotate`, { method: 'POST', headers: this.mutationHeaders(), body: JSON.stringify(body) }); }
  getApiTokenActivity(id: string): Promise<{ items: ApiTokenActivity[] }> { return this.request<{ items: ApiTokenActivity[] }>(`/api-tokens/${encodeURIComponent(id)}/activity`); }
  revokeAllApiTokens(username?: string): Promise<void> { return this.request<void>(`/api-tokens${queryString({ username })}`, { method: 'DELETE', headers: this.mutationHeaders() }); }
  revokeApiToken(id: string): Promise<void> { return this.request<void>(`/api-tokens/${encodeURIComponent(id)}`, { method: 'DELETE', headers: this.mutationHeaders() }); }

  async logout(options: QueryOptions = {}): Promise<void> {
    await this.request<void>('/session', { method: 'DELETE', headers: this.mutationHeaders(), signal: options.signal });
    this.csrfToken = '';
  }

  updateServerLabel(serverId: string, name: string, expectedRevision: string, idempotencyKey: string, options: QueryOptions = {}): Promise<Server> {
    return this.request<Server>(`/servers/${encodeURIComponent(serverId)}`, {
      method: 'PATCH', headers: this.mutationHeaders({ 'Idempotency-Key': idempotencyKey }),
      body: JSON.stringify({ name, expected_revision: expectedRevision }), signal: options.signal
    });
  }

  deleteServer(serverId: string, expectedRevision: string, options: QueryOptions = {}): Promise<void> {
    return this.request<void>(`/servers/${encodeURIComponent(serverId)}`, {
      method: 'DELETE', headers: this.mutationHeaders(),
      body: JSON.stringify({ expected_revision: expectedRevision }), signal: options.signal
    });
  }

  controlNode(serverId: string, body: { action: 'restart' | 'disable' | 'enable'; port: number; user: string; password?: string; private_key?: string; expected_host_key_fingerprint: string }): Promise<void> {
    return this.request<void>(`/servers/${encodeURIComponent(serverId)}/control`, {
      method: 'POST', headers: this.mutationHeaders(), body: JSON.stringify(body)
    });
  }

  enrollServer(serverId: string, body: EnrollmentRequest, options: QueryOptions = {}): Promise<Job> {
    return this.request<Job>(`/servers/${encodeURIComponent(serverId)}/enrollment`, {
      method: 'POST', headers: this.mutationHeaders(), body: JSON.stringify(body), signal: options.signal
    });
  }

  createEnrollmentToken(serverId: string, idempotencyKey: string, options: QueryOptions = {}): Promise<EnrollmentToken> {
    return this.request<EnrollmentToken>(`/servers/${encodeURIComponent(serverId)}/enrollment-token`, {
      method: 'POST', headers: this.mutationHeaders(), body: JSON.stringify({ idempotency_key: idempotencyKey }), signal: options.signal
    });
  }

  revokeServer(serverId: string, idempotencyKey: string, options: QueryOptions = {}): Promise<Job> {
    return this.request<Job>(`/servers/${encodeURIComponent(serverId)}/enrollment`, {
      method: 'DELETE', headers: this.mutationHeaders({ 'Idempotency-Key': idempotencyKey }), signal: options.signal
    });
  }

  getHTTPSSettings(options: QueryOptions = {}): Promise<HTTPSStatus> {
    return this.request<HTTPSStatus>('/settings/https', { signal: options.signal });
  }

  setHTTPSDomain(body: HTTPSSettingsRequest, options: QueryOptions = {}): Promise<HTTPSStatus> {
    return this.request<HTTPSStatus>('/settings/https', { method: 'PUT', headers: this.mutationHeaders(), body: JSON.stringify(body), signal: options.signal });
  }

  /** Current values and a 15-minute series for every server, in one response. */
  getOverview(options: QueryOptions = {}): Promise<Overview> {
    return this.request<Overview>('/overview', { signal: options.signal });
  }

  setServerTags(serverId: string, tags: string[]): Promise<{ tags: string[] }> {
    return this.request<{ tags: string[] }>(`/servers/${encodeURIComponent(serverId)}/tags`, { method: 'PUT', headers: this.mutationHeaders(), body: JSON.stringify({ tags }) });
  }

  /** Nodes already acting as relays, most used first. */
  listRelays(options: QueryOptions = {}): Promise<{ items: RelayInfo[] }> {
    return this.request<{ items: RelayInfo[] }>('/relays', { signal: options.signal });
  }

  /** A one-command join served by this hub, optionally through a relay node. */
  createJoinScript(serverId: string, body: { job_id: string; token: string; relay_server_id?: string; node_route?: 'auto' | 'proxy' | 'direct' }): Promise<JoinScript> {
    return this.request<JoinScript>(`/servers/${encodeURIComponent(serverId)}/join-script`, { method: 'POST', headers: this.mutationHeaders(), body: JSON.stringify(body) });
  }

  /** One reusable command that adds every server it is run on. */
  createJoinLink(body: { relay_server_id?: string; node_route?: 'auto' | 'proxy' | 'direct'; max_uses?: number }): Promise<JoinLink> {
    return this.request<JoinLink>('/join-links', { method: 'POST', headers: this.mutationHeaders(), body: JSON.stringify(body) });
  }

  async listJoinLinks(): Promise<JoinLink[]> {
    return (await this.request<{ items: JoinLink[] }>('/join-links')).items;
  }

  revokeJoinLink(id: string): Promise<void> {
    return this.request<void>(`/join-links/${encodeURIComponent(id)}`, { method: 'DELETE', headers: this.mutationHeaders() });
  }

  getNodeTransportSettings(params: { limit?: number; cursor?: string } = {}): Promise<NodeTransportStatus> {
    return this.request<NodeTransportStatus>(`/settings/node-transport${queryString(params)}`);
  }

  setNodeTransportPort(port: number): Promise<NodeTransportStatus> {
    return this.request<NodeTransportStatus>('/settings/node-transport', { method: 'PATCH', headers: this.mutationHeaders(), body: JSON.stringify({ port }) });
  }

  retireNodeTransportPorts(): Promise<NodeTransportStatus> {
    return this.request<NodeTransportStatus>('/settings/node-transport', { method: 'DELETE', headers: this.mutationHeaders() });
  }

  setDashboardPort(port: number): Promise<HTTPSStatus> {
    return this.request<HTTPSStatus>('/settings/https', { method: 'PATCH', headers: this.mutationHeaders(), body: JSON.stringify({ port }) });
  }

  removeHTTPSDomain(options: QueryOptions = {}): Promise<void> {
    return this.request<void>('/settings/https', { method: 'DELETE', headers: this.mutationHeaders(), signal: options.signal });
  }

  getJob(jobId: string, options: QueryOptions = {}): Promise<Job> {
    return this.request<Job>(`/jobs/${encodeURIComponent(jobId)}`, { signal: options.signal });
  }

  cancelJob(jobId: string, expectedRevision: string, idempotencyKey: string, options: QueryOptions = {}): Promise<Job> {
    return this.request<Job>(`/jobs/${encodeURIComponent(jobId)}`, {
      method: 'POST', headers: this.mutationHeaders(),
      body: JSON.stringify({ idempotency_key: idempotencyKey, expected_revision: expectedRevision }), signal: options.signal
    });
  }

  createUpdate(body: UpdateRequest, options: QueryOptions = {}): Promise<Job> {
    return this.request<Job>('/updates', { method: 'POST', headers: this.mutationHeaders(), body: JSON.stringify(body), signal: options.signal });
  }

  checkLatestUpdate(): Promise<UpdateStatus> { return this.request<UpdateStatus>('/updates/latest'); }

  applyWebUpdate(version: string): Promise<WebUpdateState> {
    return this.request<WebUpdateState>('/updates/apply', { method: 'POST', headers: this.mutationHeaders(), body: JSON.stringify({ version }) });
  }

  restartHub(): Promise<{ restarting_into: string }> {
    return this.request<{ restarting_into: string }>('/updates/restart', { method: 'POST', headers: this.mutationHeaders(), body: '{}' });
  }

  getUpdateProgress(): Promise<UpdateProgress> { return this.request<UpdateProgress>('/updates/status'); }

  enqueueInstall(body: InstallRequest, options: QueryOptions = {}): Promise<Job> {
    return this.request<Job>('/installations', { method: 'POST', headers: this.mutationHeaders(), body: JSON.stringify(body), signal: options.signal });
  }

  listServers(options: QueryOptions & { cursor?: string } = {}): Promise<ServerPage> {
    return this.request<ServerPage>(`/servers${queryString({ limit: 200, cursor: options.cursor })}`, { signal: options.signal });
  }

  createServer(body: { name: string; address: string }, options: QueryOptions = {}): Promise<Server> {
    return this.request<Server>('/servers', { method: 'POST', headers: this.mutationHeaders(), body: JSON.stringify(body), signal: options.signal });
  }

  processes(serverId: string, sort: string, search: string, options: QueryOptions = {}): Promise<ProcessSnapshot> {
    return this.request<ProcessSnapshot>(`/servers/${encodeURIComponent(serverId)}/processes${queryString({ sort, search, limit: 200 })}`, { signal: options.signal });
  }

  listModules(options: QueryOptions & { refresh?: boolean } = {}): Promise<ModulePage> {
    return this.request<ModulePage>(`/modules${queryString({ limit: 200, refresh: options.refresh ? 'true' : undefined })}`, { signal: options.signal });
  }

  listServerModules(serverId: string, options: QueryOptions = {}): Promise<ModuleInstallationPage> {
    return this.request<ModuleInstallationPage>(`/servers/${encodeURIComponent(serverId)}/modules`, { signal: options.signal });
  }

  installModule(serverId: string, moduleId: string, body: { manifest: ModuleManifest; manifest_signature_b64: string; archive_base64: string; expected_revision: string; idempotency_key: string }, options: QueryOptions = {}): Promise<ModuleInstallation> {
    return this.request<ModuleInstallation>(`/servers/${encodeURIComponent(serverId)}/modules/${encodeURIComponent(moduleId)}/install`, { method: 'POST', headers: this.mutationHeaders(), body: JSON.stringify(body), signal: options.signal });
  }

  /** With upgradeCore, a node whose core is too old answers with a module-core-install Job to poll. */
  installModuleSource(serverId: string, moduleId: string, source: PackageSource, expectedRevision: string, idempotencyKey: string, upgradeCore = false): Promise<ModuleInstallation | Job> {
    return this.request<ModuleInstallation | Job>(`/servers/${encodeURIComponent(serverId)}/modules/${encodeURIComponent(moduleId)}/install`, { method: 'POST', headers: this.mutationHeaders(), body: JSON.stringify({ source, expected_revision: expectedRevision, idempotency_key: idempotencyKey, ...(upgradeCore ? { upgrade_core_if_needed: true } : {}) }) });
  }

  moduleAction(serverId: string, moduleId: string, action: 'enable' | 'disable' | 'remove', expectedRevision: string, idempotencyKey: string, options: QueryOptions = {}): Promise<ModuleInstallation> {
    return this.request<ModuleInstallation>(`/servers/${encodeURIComponent(serverId)}/modules/${encodeURIComponent(moduleId)}/${action}`, { method: 'POST', headers: this.mutationHeaders(), body: JSON.stringify({ expected_revision: expectedRevision, idempotency_key: idempotencyKey }), signal: options.signal });
  }

  listAlerts(params: { limit?: number; cursor?: string; server_id?: string } & QueryOptions = {}): Promise<AlertStatePage> {
    return this.request<AlertStatePage>(`/alerts${queryString({ limit: params.limit ?? 200, cursor: params.cursor, server_id: params.server_id })}`, { signal: params.signal });
  }

  listAlertRules(params: { limit?: number; cursor?: string } & QueryOptions = {}): Promise<AlertRulePage> {
    return this.request<AlertRulePage>(`/alerts/rules${queryString({ limit: params.limit ?? 200, cursor: params.cursor })}`, { signal: params.signal });
  }

  createAlertRule(body: { name: string; expression: string; idempotency_key: string; enabled?: boolean; duration_seconds?: number }, options: QueryOptions = {}): Promise<AlertRule> {
    return this.request<AlertRule>('/alerts/rules', { method: 'POST', headers: this.mutationHeaders(), body: JSON.stringify(body), signal: options.signal });
  }

  updateAlertRule(id: string, body: { enabled?: boolean }, options: QueryOptions = {}): Promise<AlertRule> {
    return this.request<AlertRule>(`/alerts/rules/${encodeURIComponent(id)}`, { method: 'PATCH', headers: this.mutationHeaders(), body: JSON.stringify(body), signal: options.signal });
  }

  getServer(serverId: string, options: QueryOptions = {}): Promise<Server> {
    return this.request<Server>(`/servers/${encodeURIComponent(serverId)}`, { signal: options.signal });
  }

  async queryMetrics(serverId: string, params: { from: string; to: string; resolution?: 'raw' | 'minute' | 'hour'; limit?: number } & QueryOptions): Promise<MetricQuery> {
    const path = `/servers/${encodeURIComponent(serverId)}/metrics`;
    const query = { from: params.from, to: params.to, resolution: params.resolution, limit: params.limit ?? 200 };
    const result = await this.request<MetricQuery>(`${path}${queryString(query)}`, { signal: params.signal });
    const seen = new Set<string>();
    while (result.next_cursor) {
      const cursor = result.next_cursor;
      if (seen.has(cursor)) throw new Error('Metric history pagination did not advance');
      seen.add(cursor);
      const page = await this.request<MetricQuery>(`${path}${queryString({ ...query, cursor })}`, { signal: params.signal });
      result.samples.push(...page.samples);
      result.rollups.push(...page.rollups);
      result.next_cursor = page.next_cursor;
      result.truncated = page.truncated;
    }
    return result;
  }

  queryTraffic(serverId: string, params: { from: string; to: string; scope?: string; limit?: number } & QueryOptions): Promise<TrafficQuery> {
    return this.request<TrafficQuery>(`/servers/${encodeURIComponent(serverId)}/traffic${queryString({ from: params.from, to: params.to, scope: params.scope, limit: params.limit ?? 200 })}`, { signal: params.signal });
  }

  getStorageSettings(): Promise<StorageStatus> { return this.request<StorageStatus>('/settings/storage'); }
  getFleetTraffic(signal?: AbortSignal, tag = '', midHours = 0) {
    const params = new URLSearchParams({ ...(tag ? { tag } : {}), ...(midHours ? { mid_hours: String(midHours) } : {}) });
    const query = params.toString() ? '?' + params : '';
    return this.request<FleetTrafficHistory>('/fleet/traffic' + query, { signal });
  }
  getFleetTrafficSettings(signal?: AbortSignal) { return this.request<FleetTrafficSettings>('/settings/fleet-traffic', { signal }); }
  saveFleetTrafficSettings(change: { enabled?: boolean; fine_seconds?: number }) {
    return this.request<FleetTrafficSettings>('/settings/fleet-traffic', { method: 'PUT', headers: this.mutationHeaders(), body: JSON.stringify(change) });
  }
  saveStorageSettings(settings: StorageSettings): Promise<StorageStatus> { return this.request<StorageStatus>('/settings/storage', { method: 'PUT', headers: this.mutationHeaders(), body: JSON.stringify(settings) }); }
  getNotifications(): Promise<{items: StorageNotification[]}> { return this.request<{items: StorageNotification[]}>('/notifications'); }
  markNotificationsRead(): Promise<void> { return this.request<void>('/notifications', { method: 'POST', headers: this.mutationHeaders() }); }

  listDestinations(): Promise<{ items: NotificationDestination[]; limit: number }> { return this.request('/alerts/destinations'); }
  createDestination(input: DestinationInput): Promise<NotificationDestination> { return this.request('/alerts/destinations', { method: 'POST', headers: this.mutationHeaders(), body: JSON.stringify(input) }); }
  updateDestination(id: string, input: DestinationInput): Promise<NotificationDestination> { return this.request(`/alerts/destinations/${encodeURIComponent(id)}`, { method: 'PATCH', headers: this.mutationHeaders(), body: JSON.stringify(input) }); }
  deleteDestination(id: string): Promise<void> { return this.request(`/alerts/destinations/${encodeURIComponent(id)}`, { method: 'DELETE', headers: this.mutationHeaders() }); }
  testDestination(id: string): Promise<DestinationTestResult> { return this.request(`/alerts/destinations/${encodeURIComponent(id)}/test`, { method: 'POST', headers: this.mutationHeaders() }); }
  previewDestination(input: { kind?: string; format: string; template?: string }): Promise<{ body: string; content_type: string }> { return this.request('/alerts/destinations/preview', { method: 'POST', headers: this.mutationHeaders(), body: JSON.stringify(input) }); }

  queryTrafficUsage(serverId: string, params: { from: string; to: string } & QueryOptions): Promise<TrafficUsage> {
    return this.request<TrafficUsage>(`/servers/${encodeURIComponent(serverId)}/traffic/usage${queryString({ from: params.from, to: params.to })}`, { signal: params.signal });
  }

  queryIPTraffic(serverId: string, params: { sort?: 'bytes' | 'rate' } & QueryOptions = {}): Promise<IPTrafficResponse> {
    return this.request<IPTrafficResponse>(`/servers/${encodeURIComponent(serverId)}/ip-traffic${queryString({ sort: params.sort })}`, { signal: params.signal });
  }

  queryConnections(serverId: string, params: { view?: 'all' | 'active' | 'listening'; protocol?: 'all' | 'tcp' | 'udp'; state?: string; search?: string } & QueryOptions = {}): Promise<ConnectionsResponse> {
    return this.request<ConnectionsResponse>(
      `/servers/${encodeURIComponent(serverId)}/connections${queryString({
        view: params.view,
        protocol: params.protocol,
        state: params.state,
        search: params.search
      })}`,
      { signal: params.signal }
    );
  }

  listLogSources(serverId: string, options: QueryOptions = {}): Promise<LogSourcePage> {
    return this.request<LogSourcePage>(`/servers/${encodeURIComponent(serverId)}/logs/sources${queryString({ limit: 200 })}`, { signal: options.signal });
  }

  queryLogs(serverId: string, params: { source: string; from?: string; to?: string; severity?: string; search?: string; limit?: number; cursor?: string; order?: 'asc' | 'desc' } & QueryOptions): Promise<LogQuery> {
    return this.request<LogQuery>(`/servers/${encodeURIComponent(serverId)}/logs${queryString({ source: params.source, from: params.from, to: params.to, severity: params.severity, search: params.search, limit: params.limit ?? 100, cursor: params.cursor, order: params.order ?? 'desc' })}`, { signal: params.signal });
  }
}

export const apiClient = new ApiClient();

export type ProcessSample = {
 pid: number; name: string; uid: number | null; state: string; threads: number;
 memory_bytes: string; cpu_percent: number | null;
 read_bytes_per_second: number | null; write_bytes_per_second: number | null;
 connections: number | null;
};
export type ProcessSnapshot = { sampled_at: string; interval_seconds: number; total: number; matched: number; truncated: boolean; network_accounting: 'connections-only'; items: ProcessSample[] };

export type NetworkConnection = {
  protocol: string;
  local_addr: string;
  local_port: number;
  remote_addr: string;
  remote_port: number;
  state: string;
  pid?: number;
  process?: string;
};

export type ConnectionSummary = {
  total: number;
  established: number;
  listening: number;
  time_wait: number;
  close_wait: number;
  syn: number;
  udp: number;
  other: number;
};

export type ConnectionsResponse = {
  server_id: string;
  available: boolean;
  stale: boolean;
  observed_at?: string;
  truncated: boolean;
  summary: ConnectionSummary;
  matched: number;
  items: NetworkConnection[];
};
