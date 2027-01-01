# incus-wrapper

A human-friendly web GUI for [Incus](https://linuxcontainers.org/incus/),
wrapping the Incus API so everyday container/VM operations do not require
the CLI.

See the [design brief](docs/design-brief.md) and [implementation plan](docs/design.md).

- [Deploy with systemd or Docker and manage restricted client certificates](docs/deployment.md)
- [Run the manual contract and E2E checks on a disposable Incus VM](docs/real-incus-e2e.md)

Workflow: Gemini designs, ChatGPT (Codex) implements, and Mugi supervises
(review against official Incus docs, PR/test/CI verification). Merges happen
only with the owner's go-ahead.

## Local development

Use current stable Go (1.27.5+) and Node.js LTS. Generate CSS before Go
commands and after changing templates. The binary embeds all UI assets.

```sh
npm ci --ignore-scripts
npm run build
go test ./...
go vet ./...
go run ./cmd/incus-wrapper
```

Alternatively, build and run the non-root container.

```sh
docker build --build-arg VERSION="$(git rev-parse HEAD)" -t incus-wrapper .
docker run --rm -p 127.0.0.1:8080:8080 incus-wrapper
```

Visit http://localhost:8080/ or check /api/v1/healthz. The development
server listens on all interfaces on port 8080. Without a users file, the
placeholder page is public and protected API and WS routes stay locked.
Keep the listener private. Keep real configuration and keys outside the
checkout. The [example](config/hosts.example.yaml) is illustrative only.

## Validate a host registry

Pass `-hosts /absolute/path/to/hosts.yaml` to the binary to validate a
registry at startup. Without this flag the server starts with no hosts.
Use the [example](config/hosts.example.yaml) as a template. An invalid
registry stops startup. Host probes run independently after validation.

Use absolute paths. Mount secrets read-only in a private directory (0700)
accessible to the service user (UID 65532 in the image). Provide a CA file
or a server certificate SHA-256 fingerprint (64 hex digits). Certificate
files may be public. Private keys must be readable and mode 0400 or 0600.
Symlinks are checked against their targets. For development only,
`-dev-allow-insecure-key-permissions` relaxes the key mode check.
Keep this flag off in deployment.

The official Incus v7 client probes each configured host with GET /
and reads API extensions from GET /1.0. TLS requires a client certificate
and key and TLS 1.3 or later. Fingerprint mode trusts exactly the pinned
leaf certificate in place of CA and hostname verification. Restart after
rotating credentials. Unix sockets grant powerful access and require
explicit configuration. Enabling users and hosts exposes the guarded HTTP
operations below. Use disposable hosts for testing.

## Events and operations

Each connected host shares one event stream for its configured project.
Use `Pool.Hub` and `Hub.Mutate` for authorized asynchronous changes.
A missing subscription blocks new mutations. In-flight operations use
bounded Incus wait requests during outages. Reconnection refreshes
operations and accessible resource lists. Slow subscribers must subscribe
again and refresh state. Event payloads omit raw logs, operation metadata
and credentials. Forward WebSocket upgrades for `GET /ws/events` through
the reverse proxy. Authenticated browsers receive project-scoped change
notifications and fetch fresh data over HTTP.

The hub first requests operation, logging and lifecycle events. Incus
requires privileged access for logging. Only on HTTP 403 does the hub
retry with operation and lifecycle events alone. If that fails, new
mutations stay blocked until a subscription succeeds.

If Incus has already discarded a tracked operation (HTTP 404), an
operation event with `removed: true` and `outcome: "unknown"` clears
the stale entry. A missing operation does not imply success.

## Sign in

Keep the HTTP listener private behind an HTTPS reverse proxy. Copy the
[users example](config/users.example.yaml) outside the checkout, restrict
file permissions to the service user, and replace the placeholder with a
bcrypt hash. For example, run `htpasswd -nBC 12 example` interactively and
copy only the part after the colon. Use a password of at most 72 bytes.
Accepted bcrypt costs are 10 through 14. Set `enabled: true` explicitly.

```sh
go run ./cmd/incus-wrapper -users /run/secrets/users.yaml -public-origin https://ui.example.org -trusted-proxy 192.0.2.10
```

Set the external HTTPS origin without a trailing slash. Hostnames are
lowercased and the default HTTPS port is omitted. Open
`/login` through that origin. Restart to reload users and revoke all
sessions. Session lifetimes are absolute (default `-session-ttl 8h`).
Cookies are Secure, HttpOnly and SameSite=Lax. The login page supplies
a pre-login CSRF token. After login, use the token from
`GET /api/v1/auth/me` as `X-CSRF-Token` on every mutation, including
`POST /api/v1/auth/logout`. WebSocket requests require a matching Origin.

Viewers have read access. Operators can manage instances and start
terminal sessions. Only admins can read audit records. Instance and snapshot deletion
require admin unless `-operator-can-delete` enables operator deletion. Omitting
`allowed_hosts` permits all hosts. An empty list permits none, including
for admins.

When using a reverse proxy, set `-trusted-proxy` to its actual peer IP as
seen by the service. Configure it to overwrite `X-Real-IP` with the verified
client IP. Only that proxy can submit login requests, and missing, multiple
or malformed addresses are rejected. Keep the listener inaccessible to
untrusted peers. Without the flag the immediate peer IP is used and
forwarding headers are ignored. This mode is for direct connections.

The server limits validly formatted login attempts to 10 per minute per
IPv4 address or IPv6 /64, with four concurrent password checks. Sessions and limits are
process-local. Run one replica.

## Confirm and audit changes

Authenticated requests can now change real Incus resources. Supply the
session cookie and CSRF header. The project defaults to the host's configured
project or `default`. Use the same `?project=...` on both requests. Additional
projects get their own event stream on demand so the subscription, mutation
and wait fallback all address the same project.

1. POST to `/api/v1/hosts/{host}/confirm-tokens` with JSON containing
   `action` (`instance.delete` or `snapshot.delete`) and `target` (the exact
   `host/instance` string). For a snapshot also supply `snapshot` (its name).
2. Ask the operator to type `host/instance` exactly. Send that text as
   `confirm_target` and the returned `data.confirm_token` as `confirm_token`
   in the JSON body of DELETE on `/api/v1/hosts/{host}/instances/{name}`
   or its `/snapshots/{snapshot}` subresource. Never put tokens in URLs.

The server checks actor, host, project, action, target and snapshot at
issuance and execution. A matching token is consumed atomically before
dispatch, even if the backend subsequently fails. The default lifetime is
60 seconds (`-confirm-token-ttl`). Restart invalidates outstanding tokens.
Instance and snapshot deletion default to admin only. Read-only hosts
reject creation of instances and snapshots, both deletions, snapshot restore
(POST to the snapshot's `/restore`) and forced stop. Following design §6,
ordinary start, stop and restart remain permitted (POST to the instance's
`/state` with an `action` field). Both `force-stop` and `stop` with
`force: true` count as forced stop.

Audit JSONL goes to stdout by default. For a persistent file use
`-audit-log /var/log/incus-wrapper/audit.jsonl` in a private writable
directory. The file is opened in append mode with 0600 permissions. Protect
and rotate it outside the service. Records contain only selected fields,
never raw headers, request bodies, configuration, upstream errors or
WebSocket descriptors. Correlate the pre-dispatch and outcome records by
`X-Request-ID`. A failed intent write blocks dispatch. HTTP 202 means
accepted, with the Incus operation ID for tracking, not final success.

Each actor can hold up to 32 unused confirmations (4096 total).
After a failed audit write the logger refuses further writes, which blocks
guarded changes. Repair or rotate the output before restarting. A log file
must be readable and writable by the service and end at a line boundary.

### Audit log viewer

Admins can open `/audit` or query `GET /api/v1/audit`. Viewers and operators
receive 403. Host permissions apply before pagination. Events without a
host, such as sign-ins, are visible only to admins without a host allowlist.

Combine exact matches for `host` (or `host_id`), `actor` (user ID), `action`,
`risk` and `result`. Use UTC dates in YYYY-MM-DD format for `from` (inclusive)
and `until` (exclusive). Pages start at 1 and show up to 50 matching records
in reverse append order. Each request reads a fresh snapshot, so new writes
can move page boundaries. The API returns `data.records`, `data.page`,
`data.has_more` and `data.recent_only`.
To bound new records, individual fields over 16 KiB are stored as
`[oversized value omitted]`. Events with an omitted host ID are visible only
to admins without a host allowlist.

With stdout, the viewer retains at most 500 recent events or 8 MiB in memory
since startup. With `-audit-log`, it reads the open file, including previous
runs. Rotated files are outside the viewer. A damaged record encountered
during a search causes a 503 so the results cannot silently omit it.

### Exec and serial console

Operators and admins can POST JSON `{"type":"exec"}` or `{"type":"console"}`
to `/api/v1/hosts/{host}/instances/{name}/exec-session?project=lab` with
their session cookie and CSRF header. Omitting the project selects the
host default. Both modes require a writable host. Exchange the returned
`data.session_id` once within 30 seconds (see `data.expires_at`) at
`/ws/sessions/{id}` over WSS, with the same user and configured Origin.
The immutable ticket selects the entire target. No query overrides are
accepted. Exclude this path from reverse proxy access logs and enable WS
upgrade forwarding.

The server starts the Incus operation after upgrade and reauthorization.
Exec opens an interactive `/bin/sh` (VMs need incus-agent). Console attaches
to the serial console without forcing a takeover. PTY traffic is binary.
Send text `{"type":"resize","cols":120,"rows":32}` or `{"type":"close"}`
for control. Request a fresh ticket to reconnect.

`-max-ws-sessions-per-user` defaults to 4 including pending tickets.
`-ws-idle-timeout` defaults to 30m of inactivity from the browser.
Access is checked every 30 seconds while connected. Audit entries pair
session start and end by request ID and omit terminal contents and tokens.

### Host and instance views

Sign in and open `/` to see permitted standalone servers and clusters.
Health and active operation counts use each host's default project. Host
probes run concurrently with a shared five-second deadline. An offline
host or a rejected certificate affects only that host's row.

The Instances and Operations links open project-scoped views. The local
account's host allowlist and the projects visible to that host's Incus
credential determine access. Use restricted credentials to limit projects.
The instance summary shows CPU and memory limits and a device count.
Raw configuration, operation metadata and upstream error text stay off
the page.

The operations page refreshes on Event Hub notifications and every five
seconds as a fallback. The log shows event types and times. A cancellation
requires an operator or admin, a writable host, project membership of the
operation and a current cancelable status. The server records intent and
outcome in the audit log.

### Instance workflows

Choose **Create instance** on a writable host. Changing the host reloads
the wizard with that host's projects. Choose a local image by its full
fingerprint or specify a remote image alias. The selected Incus host
pulls remote images, so only use trusted HTTPS servers and restrict
outbound access from the daemon appropriately. Profiles, storage pools
and managed networks must exist in the selected project. Leave limits
blank to inherit profile settings. A disk override needs a storage pool.

Review the destination before submitting. The wizard follows the returned
operation ID until completion. If the outcome is unknown, check Operations
before retrying. Instance detail includes lifecycle controls and snapshots.
Force stop skips graceful shutdown. Deleting a snapshot requires typing
the host and instance name, and its token also binds the snapshot name.

Open the terminal in a separate tab from a running instance, select Exec
or Serial console, then Connect. Each reconnect requests a new session.
Output is not persisted. The idle warning uses the server's configured
timeout. The build embeds xterm.js, its fit addon and their licenses.
The terminal page uses a per-response style nonce for xterm's generated
styles. Review the nonce adaptation in `build-terminal.mjs` on upgrades.

## Resource lists

Open Resources from a host or its Instances or Operations page. Viewers can
search images, profiles, networks, storage pools and visible projects. The
project switcher scopes requests to Incus, including resources shared by
the default project. The Projects tab links to each project's instances.

For clusters with member discovery access, select a member for networks,
storage pools or images (requires `image_locations` for images). Networks
are queried on that member. Images and storage pools are filtered by their
reported locations. Pool status remains cluster-wide. Profiles and projects
are shared across members. If member discovery is denied, the unfiltered
lists remain available subject to normal Incus permissions.
