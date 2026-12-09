# Core and module compatibility

Every server runs a Payesh **core** release (the `version` field on
`GET /api/v1/servers`). Each signed module release declares the cores it runs
on through `min_core` and, optionally, `max_core` in its manifest. Official
releases sign their modules with `min_core` set to the release itself, so a
module from release v0.9.29 needs a core of at least 0.9.29.

These rules are the same for the dashboard, the REST API, MCP agents, and any
automation.

## Comparing versions

- Versions are compared as `major.minor.patch`. A pre-release suffix is
  ignored, so a `0.9.29-dev.abc` build counts as 0.9.29.
- A release fits a server when `min_core <= core` and, if `max_core` is set,
  `core <= max_core`.
- The hub checks against the core it has on record for a node. A node also
  checks against its own running core before installing anything.

## What a new server gets

A server installed from the dashboard, the API, or a join command gets the
**hub's own core release**. The hub never hands out older files:

- The architecture files under `/usr/share/payesh/matrix` are used only while
  their `VERSION` stamp matches the hub's release. The installer writes that
  stamp when the hub is installed or updated.
- Otherwise the hub downloads that release's node archives from GitHub,
  checks the signed `SHA256SUMS` with the release key built into the hub, and
  keeps the verified files in `release-cache/` next to its database.
- If neither is possible, for example because GitHub is unreachable from the
  hub, the installation fails before anything changes on the target. The
  error names the hub's release and the release of the files it has. Updating
  the hub with the normal installer refreshes the stamped files.

A development build of the hub has no published release to compare with. It
keeps using the files installed with it.

The finished installation job reports the release it installed in
`result.installed_version`.

## Installing a module

`POST /api/v1/servers/{id}/modules/{module}/install` with a GitHub source:

- `version: "latest"` (or no version) installs the **newest release the
  server can run**. On a server with core 0.9.26 that is the module from
  v0.9.26, even when v0.9.29 is newer.
- A pinned `version` installs exactly that release, or fails as below.

When nothing fits, the request fails with HTTP 409 before anything is
recorded on the server:

| Code | Meaning |
| --- | --- |
| `core_too_old` | The release needs a newer core than the server runs. |
| `core_too_new` | The server's core is newer than the release's `max_core`. |

Both carry these `fields`:

| Field | Value |
| --- | --- |
| `node_core` | The server's core. |
| `required_core` | The release's `min_core`. |
| `latest_compatible_module` | Newest module version the server can run, or empty when none. |
| `latest_compatible_release` | Release tag of that module version, when there is one. |
| `max_core` | The release's `max_core`, when set. |
| `module_release` | The rejected release tag, when known. |

```json
{
  "code": "core_too_old",
  "message": "modules: server core 0.9.20 is older than this module release requires (min_core 0.9.29); update the server's core first",
  "retryable": false,
  "fields": {
    "node_core": "0.9.20",
    "required_core": "0.9.29",
    "latest_compatible_module": ""
  }
}
```

To handle it: install `latest_compatible_release` when it is set, or update
the server's core. You can update the core through a fleet update or with
`upgrade_core_if_needed`.

## Updating the core first

Add `"upgrade_core_if_needed": true` to an install or update request for a
node. It is off by default, so nothing is upgraded unless you ask.

- If the node's core already fits, the flag has no effect and the request
  completes normally with 200.
- Otherwise the hub answers 202 with a `module-core-install` job. The job
  runs the normal signed core update of that node to the **hub's** release,
  waits for the node to report its new core, then installs the newest module
  release that core can run.
- Poll `GET /api/v1/jobs/{id}`. On success, `result.module` is the module
  installation and `result.installed_version` the node's new core.
- `core_update_failed` means the core update did not finish. The node keeps
  its previous core, and the module is not installed.
- If even the hub's release is too old for the module, the request fails at
  once with `core_too_old` and an extra `hub_core` field. Update the hub
  first.
- Updating a core needs the same permission as a fleet update: an owner with
  access to all servers, and for API tokens `updates: write`. Without it the
  request fails with 403 `core_update_forbidden`.
- The flag applies to nodes. The hub's own core is updated from Settings.

## Seeing version drift

- `GET /api/v1/servers` includes `hub_version` and, on each server,
  `core_behind_hub: true` when its core is older than the hub's. The server
  list shows these servers with an "update available" marker next to their
  core version.
- `GET /api/v1/modules` adds `core_compatibility` to each module. It names
  the newest release and its `required_core`, and lists the servers you can
  see that cannot run it, with the newest release each one can run.

Servers behind the hub catch up through the normal fleet update ("Update all
nodes" in the dashboard, or `POST /api/v1/updates`).
