# Settings

Settings has six sections: General, SSL / TLS, Versions & updates, Storage &
sampling, Notifications, and User management.
User management is visible to the owner, who can search, add, edit, and remove
users and set their role and read/edit access. Sign out is in the top bar.

General holds per-browser preferences: the theme (light, dark, or following the
operating system), an accent colour, reduced animations for slow machines or
remote desktops, compact density for large fleets, and the time zone used for
charts, logs, and alerts. They are stored in the browser, apply before the
dashboard draws its first frame, and do not change the hub.

Versions & updates shows the installed version, latest stable release, and the
50 most recent GitHub releases, shown five per page, with dates and links to release notes. Drafts,
prereleases, and tags that are not application versions are excluded. Private
repositories use the hub's GITHUB_TOKEN; an unavailable release history does not
hide the installed version.

SSL / TLS manages the domain, certificate, dashboard port, and a separate node
transport port. The dashboard defaults to **8787**; TLS node transport defaults
to **9797**. Nodes initiate an outbound connection to the hub. No inbound Payesh
listener is required on the node.

Changing either port reserves its listening socket before persisting the change.
Occupied ports and invalid values are rejected without changing the current
address. Changing the dashboard port opens the new browser address and does not
change the separate node transport endpoint. Dashboard port history is stored
in `ports.json` in the TLS state directory; old dashboard listeners remain
available and are restored on restart.

Changing the node port starts a verified migration. Agents advertising
`transport-migration` test the new TLS/WebSocket endpoint, save it durably, and
reconnect. Failed migrations retain the working endpoint. Offline nodes receive
the proposal when they return; older agents must be upgraded. New installations
use the current node endpoint and test reachability and TLS trust from the node
before applying services.

The node card shows progress and migration errors. Temporary settings-fetch
failures offer a retry and recover automatically while SSL / TLS is open. A hub
without this endpoint shows an upgrade message rather than an empty error. Previous node listeners remain
available until every enrolled, non-revoked node has connected on the current
port and an operator selects **Retire previous node endpoints**. Upgraded hubs
may also retain node access through dashboard listeners for legacy agents;
retirement disables that compatibility access. It does not close old dashboard
listeners. Node listener history and observations are stored in
`node-ports.json`; both port histories are capped at 16 entries.

Enable managed HTTPS or configure a trusted node TLS certificate before adding
nodes. Removing the managed domain also affects nodes using that certificate.
Existing connections may remain open temporarily, but reconnects fail until
managed HTTPS is restored or independent node TLS is configured.
Migration changes the port on the same hostname; moving the hub to another
hostname requires separate configuration. Open the new port in the firewall
and update any forwarding rules before migration. Retire old firewall rules only
after the endpoint retirement succeeds.

Mutations retain session, CSRF, and read/edit permission checks. The hub does not
change firewall rules when selecting a port.

Opening Settings directly loads the TLS settings after authentication. The SSL / TLS
panel reports browser HTTPS separately from the managed certificate state; loading
and failed settings requests are never shown as an unencrypted connection.

The update panel checks releases automatically and offers an owner-only Update
button when the update service is installed. An installed version newer than the
latest public release is labeled **Beta · ahead of latest release**, and is never
automatically downgraded. Older installations need one command-line update to
install the browser update service. Browser updates require production release
trust configured by the operator. Requests expire after 30 minutes and remain
durable through activation; the worker checks installed version and service
health and uses the installation transaction for rollback and crash recovery.

## Storage and notifications

The owner can configure the database limit (default 1 GB), normal sampling
(default 15 seconds), automatic storage-saving sampling (default 60 seconds),
and in-app notifications. See [storage and notifications](STORAGE_AND_NOTIFICATIONS.md)
for cleanup thresholds, node compatibility, and retention behavior.

**Delete unreachable nodes after** is an owner setting in **Storage & sampling**.
Enter a whole number of hours since the last heartbeat. The default, **0**,
disables automatic deletion. Payesh checks disconnected nodes at startup and about every five minutes,
removing up to ten per pass. Eligible nodes and their history are permanently deleted, including
nodes that already exceed the timeout when the setting is enabled. The hub
and nodes awaiting their first connection are protected. Cleanup also skips
nodes with frozen or relinquished cutover authority.

## Fleet traffic history

When **Save fleet traffic history** is on, the hub keeps fine-resolution fleet
bandwidth for 24 hours, five-minute totals for 7 days and hourly totals for
30 days. The **Fleet traffic** page draws ranges of 2 to 7 days from the
five-minute totals. They are built from per-server five-minute summaries, so a
hub that already recorded fleet traffic fills in the last 7 days (from its
first hourly record) within about an hour of upgrading. The owner can choose
**5 minutes** (default), **1 minute**, **30 seconds**, **20 seconds** or **15 seconds** for the
fine records. Records under five minutes are built from raw samples, so they
need a sampling interval no longer than the record (well under a minute for
one-minute records); in storage-saving mode they may show gaps. Changing the detail keeps
existing records; new records start at the next boundary. The setting is
available through `GET`/`PUT /api/v1/settings/fleet-traffic` as `fine_seconds`
(`15`, `20`, `30`, `60` or `300`).

The **Fleet traffic** page can compare a range with the day before, two days
before, the week before or the previous period. The earlier window comes from
the hourly totals, so it must fit inside their 30 days. It is drawn as dotted
lines, and each total shows its change when both windows are at least 90%
recorded.

## Server country flags

The hub shows a country flag before each server name. It finds the country by
asking a public lookup service (country.is, with ipinfo.io as a fallback) about
the server's public address: the configured address, or for nodes added without
one, the public address the node connects from. The hub looks up its own
location by asking the service about the caller. Private and local addresses are
never sent.

Each server is looked up once and the result is cached for 30 days, so the
services' rate limits are not reached. Lookups are spaced out, a rate-limited
service is skipped for an hour, and a failed lookup is retried with back-off
(15 minutes, doubling up to once a day). Until a lookup succeeds, the server
simply has no flag. A changed address triggers a new lookup.

Set `PAYESH_COUNTRY_LOOKUP=false` in `/etc/payesh/payesh.env` and restart
`payesh-server` to turn lookups off. Flag emoji are drawn by the browser's
system font; Windows shows the two-letter code instead.

**Storage & sampling** also controls enrollment. The owner can set the maximum
number of open join commands and reusable join links from 1 to 500. Each defaults
to 30. Set a different startup default with
`--max-open-join-commands` / `PAYESH_MAX_OPEN_JOIN_COMMANDS` or
`--max-open-join-links` / `PAYESH_MAX_OPEN_JOIN_LINKS`. Flags take precedence over
environment variables. Saved owner settings take effect immediately and override
the startup defaults.

An issued command occupies a slot while its target exists and its unexpired
enrollment is queued or running. A reusable link occupies a slot while it has
uses remaining and is unexpired and active. If a limit is reached, the creation
API returns HTTP 429 with the limit, current count, oldest expiry, and
`Retry-After`.
