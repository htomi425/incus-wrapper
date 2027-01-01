# Architecture & Design: `incus-wrapper`

- **Status**: Proposed (design phase; no implementation merged)
- **Date**: 2026-12-31
- **Input**: [`docs/design-brief.md`](design-brief.md)
- **Roles**: Gemini (design), Codex (implementation), Mugi (review against official Incus docs, PR/CI verification)
- **Public repository rule**: No credentials, private hostnames, real IPs, or personal data appear in this document. Examples use RFC 2606 / RFC 5737 placeholders (`host-a.example.internal`, `192.0.2.10`).

---

## 1. Architecture Comparison (A–D) and Recommendation

The owner's initial hypothesis is that an API wrapper (Option A) is the optimal shape. Below, all four options are evaluated against official Incus documentation and current (2026-12-31) evidence for existing Web UIs.

### 1.1 Verification of Existing Web UIs (Option D Evidence)

The owner's assessment going in was: (1) the existing UI is adapted from the LXD UI lineage (`incus-ui-canonical`) and lacks features this project needs, and (2) the newer UI effort is not yet usable. **Both points are supported by current evidence**, with one nuance: `incus-ui-canonical` is usable today for single-cluster daily operations.

- **`zabbly/incus-ui-canonical` (fork of `canonical/lxd-ui`, GPL-3.0)**
  - **Lineage & maintenance**: Maintained as a frequently rebased fork of Canonical's `lxd-ui` ([zabbly/incus-ui-canonical](https://github.com/zabbly/incus-ui-canonical)). Because it is GPL-3.0, Incus lead Stéphane Graber noted on 2026-03-14 that Incus will not adopt it as the official UI, preferring Apache-2.0 or BSD licensing ([Forum #19522](https://discuss.linuxcontainers.org/t/how-to-install-and-setup-the-incus-web-ui/19522)). Upstream README text still carries LXD references (`snap install lxd`, `lxc config set ...`). It is not packaged in native Debian or Ubuntu repositories ([Forum #25103](https://discuss.linuxcontainers.org/t/debian-13-incus-web-ui-best-install-option/25103)), and Alpine's `edge/testing` package (`0.18.0-r0`, 2025-08) has lagged behind ([Forum #23889](https://discuss.linuxcontainers.org/t/incus-web-ui-not-found-on-alpine-linux-despite-incus-ui-canonical-and-incus-ui-path-set/23889)).
  - **Specific missing or lagging features**:
    1. **No multi-host management of standalone (non-clustered) hosts**: Deployed as static files served by `incusd` (`/opt/incus/ui` or `INCUS_UI`), constrained by browser CORS to a single server/cluster ([Forum #27494](https://discuss.linuxcontainers.org/t/incus-ui-is-open-for-development/27494)).
    2. **Incus-specific & Incus 7.0 LTS coverage lag**: The `lxd-ui` design predates full adoption of OCI containers, fine-grained OpenFGA/scriptlet authorization, API metadata, and advanced networking (forwards, load balancers, zones, interconnects) ([Forum #19522 p.2](https://discuss.linuxcontainers.org/t/how-to-install-and-setup-the-incus-web-ui/19522?page=2)). Incus 7.0.2 LTS (2026-10-29) adds BGP unnumbered peers, OpenFGA security tags, OIDC claims in scriptlet authorizers, multi-authorizer client routing, and per-member/pool metrics ([Forum #27453](https://discuss.linuxcontainers.org/t/incus-7-0-2-lts-has-been-released/27453)), which forked UIs pick up unevenly.
    3. **VM/ISO and terminal UX gaps**: Missing basics such as detaching an ISO after VM installation, sluggish VM console responsiveness ([Forum #25103](https://discuss.linuxcontainers.org/t/debian-13-incus-web-ui-best-install-option/25103)), and web terminal state resetting on navigation ([Zenn 2026-09-06](https://zenn.dev/vnochiv/articles/6122bb7e92534f)).
    4. **No server-enforced destructive-action guards or cross-host audit UI**: No typed confirmation token enforcement, no `read_only` host mode, and no operator-level audit log search across hosts.
  - **What it does cover today**: Instance list/create, terminal and VM console, storage pools/volumes/snapshots, networks and Network ACLs, permission groups, operations, profiles, warnings, cluster view/groups, server settings, and `.pfx` client certificate onboarding (`incus webui`).

- **`hyecompany/incus-ui` (new first-party Incus Web UI, Apache-2.0)**
  - Announced 2026-11-05 ([Forum #27494](https://discuss.linuxcontainers.org/t/incus-ui-is-open-for-development/27494); predecessor `hyecompany/ararat-web` paused regular releases after `v3.0.0-beta.4` in 2026-05).
  - **Status as of 2026-12-31**: **Not usable in production.** Zero published releases (only CI edge builds). Its README roadmap targets `v0.1` (scheduled 2026-11-12) at foundation items only (Projects list/switch, TLS client cert / OIDC / CLI auth flows). **Instances, Storage, Networks, Images, and Profiles are all unimplemented.** Requires **Incus 7+**. Explicitly **not multi-cluster** due to CORS ([Forum #27494](https://discuss.linuxcontainers.org/t/incus-ui-is-open-for-development/27494)).

- **Community alternatives (for context)**
  - **`ixui`** (`xlmnxp/ixui`, Apache-2.0, `v26.12.0-alpha`): Broadest Incus-native feature list (OCI, storage buckets, network zones/ACLs/LBs/peers, OpenFGA UI, SPICE VGA), but single-server/cluster only and explicitly marked pre-alpha (*"Do not point it at a production cluster you are not prepared to re-create"*).
  - **`LXConsole`** (`PenningLabs/lxconsole`, AGPL-3.0, `v0.7.0` ~Jan 2026): Flask + SQLite BFF supporting multiple standalone hosts and local RBAC. Last release is ~11 months old and does not advertise OCI, OpenFGA, storage buckets, network zones/ACLs/LBs, or SPICE VGA.
  - **`IncusOS` + `Operations Center`**: Multi-cluster fleet provisioning/inventory plane for IncusOS, not a general-purpose operator GUI for arbitrary Incus hosts.

*Unverified gap*: Specific open issue numbers in `zabbly/incus-ui-canonical` and exact latest git tag were not directly browsed due to URL policy restrictions during research.

### 1.2 Options Comparison Matrix

| Evaluation axis | A: GUI + API Wrapper / BFF | B: GUI + CLI Wrapper (`incus`) | C: Browser → Incus API Direct | D: Existing Web UIs |
| :--- | :--- | :--- | :--- | :--- |
| **Official Incus alignment** | **High.** All client–daemon communication is REST JSON over Unix socket or TLS + WebSocket events ([REST API](https://linuxcontainers.org/incus/docs/main/rest-api/)). | **Low.** CLI is a human frontend; docs recommend `--debug` only to inspect underlying REST calls. | **Medium.** Works for one host/cluster via `POST /tls/login` (`tls_jwt` cookie) and CORS config ([Authentication](https://linuxcontainers.org/incus/docs/main/authentication/)). | **Medium–Low.** See §1.1. |
| **Multi-host / multi-cluster** | **Strong.** BFF aggregates standalone remotes and clusters (`?target=<member>`) under one origin. | **Weak.** Couples app state to `incus` client config files and remote aliases. | **Poor.** Blocked by browser CORS, per-host CA trust, and cert-picker UX across origins. | **Poor** (`incus-ui-canonical`, `incus-ui`, `ixui` are single-endpoint). Only `LXConsole` does multi-host. |
| **Where client certs live** | **Server-side only.** Read-only mounted secret dir (`0600`). Browser never receives client certs or `fds` secrets. | Server-side (`~/.config/incus`), but hard to isolate per host/user or rotate cleanly. | **Browser.** Requires `.pfx` import per client ([Debugging](https://linuxcontainers.org/incus/docs/main/debugging/)). TLS-terminating L7 proxies break mTLS ([Cluster access](https://linuxcontainers.org/incus/docs/main/howto/cluster_access/)). | Browser `.pfx` or OIDC+OpenFGA (except `LXConsole`). |
| **Console / exec WebSocket** | **Strong.** BFF terminates and proxies WS with origin checks, auth, timeouts, and single-use session tokens. | **Poor.** PTY/TTY resizing, binary framing, and detachment over subprocess pipes are fragile. | **Medium.** Possible via `tls_jwt` cookie + `core.https_allowed_websocket_origin`, subject to single-host/TLS constraints. | **Medium.** Works today, with reported nav-reset/lag issues in `incus-ui-canonical`. |
| **Async operations & events** | **Strong.** Subscribes to `/1.0/events` before triggering ops, tracks integer `status_code`, falls back to `/wait`, handles cancel. | **Poor.** Hard to stream progress, correlate operation IDs, or cancel reliably. | **Medium.** Direct WS events work per host, but tab reload drops tracking state. | **Medium.** Basic operation views exist. |
| **Error fidelity** | **High.** Structured `type: "error"`, HTTP codes (`400/401/403/404/409/412/500`), `status_code`, `err`. | **Low.** Text parsing and exit-code collisions (`incus exec` returns `255` on transport failure, matching `ssh`). | **High.** Direct JSON errors from `incusd`. | **Medium.** |
| **Testability** | **High.** Mockable HTTP/WS fixtures + contract checks against `doc/rest-api.yaml`. | **Low.** Requires shelling out to fake binaries or capturing stdout/stderr. | **Medium.** Needs browser/CORS test harness. | N/A (not our code). |
| **Operational burden & security** | **Medium.** One extra service/binary to run, but centralizes auth, audit log, CSRF, and destructive guards. | **High.** Subprocess overhead, argument-escaping/injection risk, poor audit fidelity. | **Low server ops, high client ops.** `.pfx` distribution to every operator browser; no server-side guardrails. | **Low**, but fails core requirements. |
| **Code we own** | Backend BFF + thin frontend (minimized by using the official Go Incus client library). | Backend subprocess glue + parser + frontend. | Frontend only. | None. |

### 1.3 Recommendation & Revisit Triggers

**Adopt Option A (GUI + API Wrapper / BFF)**, while keeping **`incus-ui-canonical` (Option D)** available as an optional companion for deep single-cluster settings until parity is needed.

- Reject **Option B**: wrapping `incus` CLI sacrifices async operation fidelity, event streaming, `ETag`/`If-Match` concurrency control, and safe PTY handling while adding shell/argument risks. Use `incus <cmd> --debug` strictly as a development reference.
- Reject **Option C**: cannot manage multiple independent hosts cleanly, forces client certs into browsers, breaks behind TLS-terminating L7 proxies ([Cluster access](https://linuxcontainers.org/incus/docs/main/howto/cluster_access/)), and cannot enforce server-side destructive-action guards or audit logs.

**Revisit triggers** (when to reconsider Option D or shrink Option A):
1. Scope narrows to a single Incus cluster with no requirement for standalone multi-host management.
2. Server-enforced destructive guards and cross-host audit logs are dropped.
3. `hyecompany/incus-ui` + `Operations Center` reach stable production releases covering the MVP feature set on Incus 7+.

### 1.4 Stack Decisions

- **Backend: Go single binary** using the official Incus client library at its **latest major version** (currently `github.com/lxc/incus/v7/client`; do not hard-code an older major) with embedded static assets (`embed.FS`).
  - *Why over TypeScript full-stack*: Incus itself is written in Go; reusing the official client avoids reimplementing TLS 1.3 mTLS, event WS decoding, `exec` control frames, and `ETag` handling. A single static binary fits cleanly in `distroless`/`alpine` or as a `systemd` unit with minimal runtime dependencies.
- **Frontend: Server-rendered HTML (`html/template`) + lightweight JS/TS + Tailwind CSS + daisyUI**. CSS/JS assets (including `xterm.js`) are **generated/vendored at build time and embedded** in the binary; no CDN or other runtime network dependency, so the UI works offline and under a strict CSP.
  - Keeps custom CSS minimal (matching the owner's usual Tailwind + daisyUI preference), avoids heavy SPA/React runtime overhead, and stays compatible with browser auto-translation (applying `translate="no"` to host IDs, instance names, JSON views, and terminal elements). `xterm.js` is loaded only on the terminal view.
- **Deployment**: Container image (`distroless` or `alpine`, non-root) and/or `systemd` unit. Supports both local Unix socket hosts (opt-in) and remote HTTPS + mTLS hosts.
- **Version policy**: Dependencies float to latest (major/minor) with the exact built version logged at startup; fine pinning only where an automated follower (Dependabot/Renovate) proposes updates. CI tooling uses immutable commit SHAs.

---

## 2. System Diagram and Component Responsibilities

```text
+-------------------------------------------------------------------+
|  Browser (Human Operator)                                         |
|  - Tailwind + daisyUI views    - xterm.js (console/exec only)     |
+-------------------------------------------------------------------+
        | HTTPS (Session Cookie: Secure, HttpOnly, SameSite=Lax)
        | WSS (/ws/events, /ws/sessions/:id)
        v
+-------------------------------------------------------------------+
|  incus-wrapper (Single Go Binary, embedded UI assets)             |
|                                                                   |
|  [HTTP / Middleware]  AuthN, RBAC, CSRF, Origin check, RateLimit  |
|  [Guard Service]      Risk class, read_only check, Confirm tokens |
|  [Audit Logger]       Append-only JSONL (auto-redaction)          |
|  [Host Registry]      Config loader, TLS cert validator, Health   |
|  [Event Hub]          Per-host /1.0/events WS + resync hooks      |
|  [Operation Tracker]  HTTP 202 tracking, /wait fallback, cancel   |
|  [WS Proxy]           Bridges browser WS <-> Incus exec/console   |
|  [Incus Client Pool]  Official Go Incus SDK (Unix / mTLS 1.3+)    |
+-------------------------------------------------------------------+
        |                          |                          |
        | Unix socket (opt-in)     | HTTPS + mTLS (1.3+)      | HTTPS + mTLS (1.3+)
        v                          v                          v
  [Local Incus Host]     [Standalone Remote Host]    [Incus Cluster (?target=)]
```

| Component | Responsibility |
| :--- | :--- |
| **HTTP / Middleware** | Serves embedded HTML/assets and `/api/v1/*`; enforces session auth, viewer/operator/admin RBAC, CSRF on mutating methods, `Origin` verification on WS upgrades, security headers (CSP, `nosniff`, `DENY`), and rate limiting. |
| **Host Registry** | Loads external host configuration (YAML, outside the repo), validates secret file permissions (`0600`), tracks `standalone` vs `cluster` mode, probes `GET /` for `api_extensions` and reachability. |
| **Event Hub** | Maintains one `/1.0/events?type=operation,logging,lifecycle` WS per host, fans out normalized updates to browser clients via `/ws/events`, and triggers full resync on reconnect (Incus drops slow consumers and does not replay missed events; [Events](https://linuxcontainers.org/incus/docs/main/events/)). |
| **Operation Tracker** | Subscribes before triggering mutating ops, tracks integer `status_code`, persists in-flight state in memory, offers cancel only when `may_cancel: true`, falls back to `GET /1.0/operations/{id}/wait` when event WS is down. |
| **WS Proxy** | Exchanges authorized requests for short-lived (30 s) one-time session IDs; keeps Incus `metadata.fds` secrets strictly server-side; enforces session count limits, idle timeouts, and audit entries. |
| **Guard Service** | Classifies mutations (`Low` / `Medium` / `High` / `Critical`), blocks `High`/`Critical` on `read_only` hosts, requires `If-Match` ETag for full replacements, and validates short-lived confirmation tokens + typed `<host>/<name>` target strings for `Critical` ops. |
| **Audit Logger** | Writes structured JSONL events for auth, mutations, and exec/console sessions, redacting secrets and sensitive Incus config keys. |

---

## 3. Screen List and MVP User Flows

### 3.1 MVP Screens

| Route | Screen | Key Capabilities |
| :--- | :--- | :--- |
| `/login` | Sign In | Local password login (Phase 1); OIDC button (Phase 3). |
| `/` | Host Dashboard | All registered hosts/clusters with health badge, mode (`standalone`/`cluster`), Incus version, reachability error (e.g., `403` revoked cert), active operation count, quick links. |
| `/hosts/:hostId/instances` | Instance List | Containers and VMs filtered by project/status/type/search; cluster member column for cluster mode. |
| `/hosts/:hostId/instances/new` | Create Instance Wizard | Step 1: Host/project/name/type → Step 2: Image & profiles → Step 3: CPU, memory, root disk limits → Step 4: Network → Step 5: Review & submit (shows resulting operation progress). |
| `/hosts/:hostId/instances/:name` | Instance Detail | State, config/devices summary, cluster location, lifecycle buttons (start, stop, restart, force-stop clearly marked, delete), snapshots panel, open terminal/console links. |
| `/hosts/:hostId/instances/:name/terminal` | Exec / Serial Console | Opens in dedicated view/tab (prevents accidental reset on navigation); `xterm.js` with resize, status banner, idle warning, explicit reconnect button. |
| `/hosts/:hostId/resources/:kind` | Resources | List views (minimum) for `images`, `profiles`, `networks`, `storage-pools`, `projects` (with lightweight CRUD for profiles/projects where safe). |
| `/hosts/:hostId/operations` | Operations & Events | Live progress from Event Hub, integer status badge, error text, cancel button (`may_cancel: true` only), lifecycle event stream. |
| `/audit` | Audit Log (Admin) | Filterable table by host, actor, action, risk level, result, and time window. |

### 3.2 Key User Flows

1. **Create instance**: Operator opens wizard → image source is one of: local image (`source: {type: image, fingerprint}`), or remote image (`source: {type: image, alias, server, protocol: simplestreams|incus, mode: pull}`; wizard offers known remotes plus a custom server URL). The BFF passes this shape through to Incus rather than inventing its own image naming. Flow: operator opens wizard → picks host/project/image/profile/limits/network → submits → BFF ensures event WS is active, sends `POST /1.0/instances` → Incus returns `202` → UI redirects/pins progress toast until `status_code == 200` (Success) or `400/401` (Failure/Canceled).
2. **Destructive action (delete instance)**: Operator clicks Delete → BFF issues short-lived confirm token bound to `actor`, `host_id`, `action`, and `target` → UI modal displays host/name/state warning and requires typing `<host_id>/<name>` → submit verifies token + typed string on server before calling Incus → audited regardless of outcome.
3. **Exec / Console session**: Operator opens Terminal → BFF checks RBAC (`operator`/`admin`), creates Incus exec/console op (`wait-for-websocket: true`), stores `metadata.fds` in memory, returns one-time `session_id` → browser connects `wss://<bff>/ws/sessions/<session_id>` → BFF bridges data + control WS channels and logs session start/end.

---

## 4. Backend API Design

All JSON endpoints live under `/api/v1` and require an authenticated session (except `/api/v1/auth/login` and `/api/v1/healthz`). Mutating endpoints require `X-CSRF-Token`.

### 4.1 Core Endpoints

| Method & Path | Role | Purpose |
| :--- | :--- | :--- |
| `GET /api/v1/healthz` | Public | Liveness check + build/runtime version metadata. |
| `POST /api/v1/auth/login` / `logout` | Public / Any | Create or destroy session cookie. |
| `GET /api/v1/auth/me` | Any | Current user, role, CSRF token. |
| `GET /api/v1/hosts` | Viewer+ | List hosts with connection health, mode, `read_only`, `api_extensions` summary. |
| `GET /api/v1/hosts/:hostId/projects` | Viewer+ | List projects. |
| `GET /api/v1/hosts/:hostId/instances?project=&filter=` | Viewer+ | List instances (maps to `recursion=1` + optional OData `filter`). |
| `GET /api/v1/hosts/:hostId/instances/:name?project=` | Viewer+ | Instance detail + state + `etag` for safe updates. |
| `POST /api/v1/hosts/:hostId/instances?project=` | Operator+ | Create instance (returns `202` with normalized operation). |
| `PUT /api/v1/hosts/:hostId/instances/:name?project=` | Operator+ | Replace config (requires `If-Match: <etag>`). |
| `PATCH /api/v1/hosts/:hostId/instances/:name?project=` | Operator+ | Partial config update. |
| `POST /api/v1/hosts/:hostId/instances/:name/state?project=` | Operator+ | Lifecycle: `start`, `stop`, `restart`, `force-stop` (`force: true` marked `High` risk). |
| `POST /api/v1/hosts/:hostId/confirm-tokens` | Operator+ | Issue short-lived (60 s) confirmation token for a `Critical` action. |
| `DELETE /api/v1/hosts/:hostId/instances/:name?project=` | Admin (or Operator*) | Delete instance (requires `confirm_token` + `confirm_target: "<host>/<name>"`). |
| `GET / POST / DELETE .../snapshots` & `POST .../restore` | Viewer+ / Operator+ | Snapshot list, create, delete (`Critical`), restore (`High`). |
| `GET /api/v1/hosts/:hostId/{images,profiles,networks,storage-pools}` | Viewer+ | Resource lists (optional `target` query param on clusters). |
| `GET /api/v1/hosts/:hostId/operations` | Viewer+ | Active and recent operations. |
| `POST /api/v1/hosts/:hostId/operations/:opId/cancel` | Operator+ | Cancel operation if `may_cancel == true` (`409` otherwise). |
| `POST /api/v1/hosts/:hostId/instances/:name/exec-session` | Operator+ | Create interactive `exec` or `console` WS session; returns `{ session_id, expires_at }`. |
| `GET /api/v1/audit` | Admin | Paginated/filtered audit log query. |

*\*Configurable policy: whether `operator` may delete instances or only `admin` (see Open Questions §9).*

### 4.2 Request / Response Shapes & Error Format

- **Success (sync, `200`)**: `{ "data": <object|array>, "etag": "\"...\"" }`
- **Accepted (async, `202`)**:
  ```json
  {
    "operation": {
      "host_id": "lab-a",
      "id": "op-uuid",
      "class": "task",
      "status_code": 100,
      "status": "Operation created",
      "may_cancel": false,
      "resources": { "instances": ["/1.0/instances/app-01"] }
    }
  }
  ```
- **Error (`400`/`401`/`403`/`404`/`409`/`412`/`429`/`502`)**:
  ```json
  {
    "error": {
      "code": "confirm_target_mismatch",
      "message": "Confirmation target must match 'lab-a/app-01'.",
      "upstream_status": 0,
      "request_id": "req_01J..."
    }
  }
  ```
  - Always map Incus integer `status_code` (`100–113` state, `200` success, `400` failure, `401` canceled) rather than branching on string `status` ([REST API](https://linuxcontainers.org/incus/docs/main/rest-api/)).
  - Distinguish upstream `403` (revoked cert or insufficient project permission) from `412` (`ETag` precondition conflict) and `502` (host unreachable).

### 4.3 WebSocket Protocols

- **Events stream (`GET /ws/events?host_id=`)**:
  - Server-to-client JSON messages: `{ "host_id", "location", "type": "operation|logging|lifecycle|resync", "timestamp", "payload": {} }`.
  - When upstream `/1.0/events` disconnects and reconnects, BFF emits `{ "type": "resync" }` so the browser refreshes lists and in-flight operations.
- **Exec / Console proxy (`GET /ws/sessions/:sessionId`)**:
  - Client passes a one-time `session_id` obtained from `POST .../exec-session`. `Origin` header must match allowed origin.
  - Binary frames carry PTY stdin/stdout byte streams; text JSON frames on the BFF control envelope carry `{ "type": "resize", "cols": 120, "rows": 32 }` (forwarded via the official Go Incus client's control WS handler) and `{ "type": "close" }`.
  - Exact upstream `control` payload and binary/text framing should be relied on through the official Go Incus SDK (verified with `incus exec --debug` during Task T07).
  - Note on VMs: `exec` requires `incus-agent` inside the guest ([Instance exec](https://linuxcontainers.org/incus/docs/main/instance-exec/)); `console?type=console` works for serial output; `type=vga` (SPICE) is deferred post-MVP ([Console](https://linuxcontainers.org/incus/docs/main/howto/instances_console/)).

---

## 5. Data Model

### 5.1 Hosts (`config/hosts.yaml`, outside repo)

```yaml
hosts:
  - id: local-host
    display_name: "Example Local Host"
    mode: standalone            # standalone | cluster
    transport: unix             # unix (opt-in) | tls
    unix_socket: "/var/lib/incus/unix.socket"
    default_project: "default"
    read_only: false
    tags: ["local"]

  - id: cluster-main
    display_name: "Example Cluster"
    mode: cluster
    transport: tls
    endpoint: "https://cluster.example.internal:8443"
    default_project: "default"
    read_only: false
    tls:
      ca_file: "/run/secrets/incus/internal-ca.crt"          # or server_fingerprint
      client_cert_file: "/run/secrets/incus/cluster-main.crt"
      client_key_file: "/run/secrets/incus/cluster-main.key"
    tags: ["prod"]
```

### 5.2 Users & Roles (MVP file/env → Phase 4 OIDC)

- `user`: `id`, `username`, `password_hash` (Argon2id/bcrypt only; never plaintext), `role` (`viewer` | `operator` | `admin`), `allowed_hosts` (optional host ID allowlist), `enabled`.
- **Sessions**: server-side session store keyed by an opaque random session ID; the cookie carries only that ID (stored hashed server-side). MVP store is in-memory (restart invalidates sessions, acceptable for MVP); the store sits behind an interface so a persistent backend can replace it later. Session records hold `user_id`, `role`, `csrf_token`, `created_at`, `expires_at`.
- Role matrix:
  - `viewer`: read-only views, operations list, no `exec`, no mutations.
  - `operator`: `viewer` + create/lifecycle/snapshots/exec (configurable whether `delete` is allowed).
  - `admin`: full access including `delete`, `read_only` override disabled, audit log view, settings view.

### 5.3 Audit Log (append-only JSONL)

```json
{
  "ts": "2026-12-31T03:40:00Z",
  "request_id": "req_01J...",
  "actor": "admin",
  "role": "admin",
  "client_ip": "192.0.2.50",
  "host_id": "cluster-main",
  "project": "default",
  "action": "instance.delete",
  "target": "cluster-main/app-01",
  "risk": "critical",
  "confirmation_verified": true,
  "operation_id": "op-uuid",
  "status_code": 200,
  "result": "success",
  "error": ""
}
```

### 5.4 Settings (env / YAML)

- `listen_addr`, `public_origin` (for WS `Origin` check), `session_ttl`, `cookie_secure` (default `true`), `audit_log_path`, `max_ws_sessions_per_user`, `ws_idle_timeout` (default `30m`), `confirm_token_ttl` (default `60s`), `operator_can_delete` (default `false`).

---

## 6. Threat Model and Security Decisions

| Threat | Decision / Mitigation |
| :--- | :--- |
| **Client certificate theft via browser** | Certificates and private keys stay strictly on the BFF server (`0600` key, `0700` dir, read-only secret mount). Never sent to browser, never embedded in image/git/env. |
| **Over-privileged Incus access** | Prefer restricted TLS certs (`incus config trust add-certificate <file> --projects <p> --restricted`) over unrestricted certs ([Authorization](https://linuxcontainers.org/incus/docs/main/authorization/)). Local `unix.socket` (`incus-admin`) is root-equivalent ([Security](https://linuxcontainers.org/incus/docs/main/explanation/security/)) and requires explicit opt-in. Maintain `authorization.client.tls-restricted=tls` on Incus. |
| **Revoked certificate / stale CA** | `incus config trust remove <fingerprint>` causes `HTTP 403`; BFF surfaces host as auth-failed without crashing other hosts. Note: trust-store CA entries do not check CRLs; PKI mode CRL expiry rejects all clients. |
| **Unrestricted OIDC (Phase 3)** | Per Incus docs, any OIDC-authenticated user gets full Incus access unless OpenFGA or scriptlet authorization is configured with `authorization.client.*` routing (set `authorization.client.default` last). Long-running exec/console ops re-check every 30 s ([Authorization](https://linuxcontainers.org/incus/docs/main/authorization/)). |
| **CSRF / Cross-site WebSocket hijacking** | `SameSite=Lax` + `HttpOnly` + `Secure` cookies; mandatory `X-CSRF-Token` on all mutating HTTP calls; strict `Origin` header match on `/ws/*`. |
| **Bypassing UI confirmation** | Server enforces short-lived confirmation token + exact `<host_id>/<name>` match for `Critical` ops; `read_only: true` hosts reject all `High`/`Critical` ops in middleware. |
| **Concurrent overwrite race** | Full `PUT` updates require `If-Match: <ETag>`; `412` aborts cleanly instead of overwriting. |
| **Secret leakage in logs/API** | Auto-redact private keys, tokens, cookies, `Authorization`, `metadata.fds`, and sensitive Incus config keys (`cloud-init.*`, `environment.*`, `systemd.credential.*`, `systemd.credential-binary.*`, `user.*`). |
| **Session hijacking / DoS on WS** | One-time 30 s session IDs for exec/console, per-user WS session cap, idle timeout, login rate limiting. |
| **Public repo leakage** | Example configs use placeholders only; CI runs secret scanning. |

---

## 7. MVP vs. Later Scope Cut

| In MVP (Phases 0–3) | Deferred (Phase 4+) |
| :--- | :--- |
| Host registry (`standalone` + `cluster`), health dashboard | Host CRUD via UI (editing host registry at runtime) |
| Instance list, detail, create wizard, lifecycle (`start`/`stop`/`restart`/`force-stop`/`delete`) | Full config/device YAML editor, migration between hosts |
| Browser `exec` + serial `console` (`type=console`) via `xterm.js` | Graphical SPICE/VGA console (`type=vga`) |
| Snapshots (`create`, `restore`, `delete`) | Scheduled backups, export/import tarballs |
| List views for images, profiles, networks, storage pools, projects | Full CRUD for networks (zones, ACLs, LBs, BGP peers), storage buckets, OCI registries |
| Operations & events view with progress + cancel | Long-term metrics charts, alerting |
| Local auth (`viewer`/`operator`/`admin`), CSRF, destructive guards, JSONL audit log | OIDC Authorization Code + PKCE, OpenFGA UI, external SIEM export |

---

## 8. Implementation Task Breakdown (Codex PRs)

Each task is sized for one small PR in dependency order. All GitHub Actions must pin third-party actions by full commit SHA and use minimal `permissions`.

| ID | PR Title | Depends On | Acceptance Criteria |
| :--- | :--- | :--- | :--- |
| **T01** | Repo skeleton, `Dockerfile`, and GitHub Actions CI | — | `go test ./...`, `go vet ./...`, lint, and secret scan run on CI; Tailwind/daisyUI assets are generated at build time and embedded (no CDN); Dependabot/Renovate config present as the automated follower for pinned dependencies; all `uses:` pinned by full commit SHA; non-root `distroless`/`alpine` build succeeds; `config/hosts.example.yaml` has placeholders only. |
| **T02** | Config loader & TLS cert permission validator | T01 | Loads `standalone`/`cluster` and `unix`/`tls` entries; rejects keys looser than `0600` (unless explicit dev flag); never logs key bytes or passphrases; supports `read_only: true`. |
| **T03** | Incus client pool wrapper & error normalization | T02 | Uses official Go Incus client library; fetches `GET /` (`api_extensions`); maps sync/async/error envelopes; judges state by integer `status_code`; distinguishes `403` and `412`; requires `If-Match` on `PUT`. |
| **T04** | Event Hub & Operation Tracker | T03 | Subscribes to `/1.0/events?type=operation,logging,lifecycle` before mutations; resyncs ops/resources on reconnect; `/wait` fallback works when WS down; cancel rejected if `may_cancel: false`. |
| **T05** | Auth, sessions, CSRF, RBAC, security headers | T01 | `Secure`/`HttpOnly`/`SameSite=Lax` cookie; CSRF required on mutating methods; `401` on unauth `/api/*` and `/ws/*`; `viewer`/`operator`/`admin` enforced; rate limiting on login. |
| **T06** | Destructive-action Guard & JSONL Audit Logger | T03, T05 | `Critical` ops rejected without valid confirm token + exact `<host_id>/<name>`; `read_only` hosts block `High`/`Critical`; audit JSONL captures all required fields; sensitive keys/`fds`/`Authorization` redacted. |
| **T07** | Console / exec WebSocket proxy | T03, T05, T06 | One-time 30 s session ID; `metadata.fds` never sent to browser or logged; invalid `Origin` rejected; idle timeout + session cap enforced; resize works via official client control handler (verified against `incus exec --debug`); start/end audited. |
| **T08** | Host dashboard, instance list/detail, operations UI | T03, T04, T05 | Tailwind + daisyUI embedded templates; 2 standalone + 1 cluster mock hosts render together; offline/`403` host isolates error without breaking others; `translate="no"` on IDs/names/logs; live operation progress + cancel button. |
| **T09** | Create wizard, snapshot UI, guard modals, terminal view | T06, T07, T08 | Wizard creates instance and tracks `202` op; `Critical` delete requires typed `<host_id>/<name>` + confirm token; force-stop visually distinct; terminal survives navigation via dedicated view and shows explicit reconnect on drop. |
| **T10** | Resource list views (`images`, `profiles`, `networks`, `storage-pools`, `projects`) | T08 | All five resource lists render per host/project with cluster target support where applicable; contract tests match fixture shapes. |
| **T11** | Admin audit log viewer UI | T06, T08 | Admin-only page filters by host/actor/action/risk/result; non-admin returns `403`. |
| **T12** | Real-Incus contract/E2E guide & deployment docs | T09 | Documents systemd unit + container deployment, restricted cert enrollment/revocation, and manual/optional CI E2E run against a disposable Incus instance with zero private hostnames/secrets. |

---

## 9. Owner Decisions (2026-12-31)

1. **Operator delete permission**: `delete` is **admin-only by default** (`operator_can_delete: false`), relaxable by configuration.
2. **Initial deployment target**: **Both** container image and `systemd` unit in MVP.
3. **Phase 1 auth mode**: **Local file-configured user/password auth** for MVP; OIDC deferred to Phase 4.
4. **Resource CRUD in MVP**: **Read-only list views** for `images`/`profiles`/`networks`/`storage-pools`/`projects`; CRUD later.
5. **VM graphical console (`type=vga` / SPICE)**: **Deferred post-MVP**, provided postponing causes no implementation difficulty. It does not: exec/serial-console sessions and a future VGA session share the one-time session-ID + WS-proxy shape, so VGA can be added as a new session type without reworking T07. Serial `console` + `exec` only in MVP.

## 10. Official Documentation & References

- [REST API — Incus documentation](https://linuxcontainers.org/incus/docs/main/rest-api/)
- [Main API specification — Incus documentation](https://linuxcontainers.org/incus/docs/main/rest-api-spec/)
- [Events — Incus documentation](https://linuxcontainers.org/incus/docs/main/events/)
- [Remote API authentication — Incus documentation](https://linuxcontainers.org/incus/docs/main/authentication/)
- [Authorization — Incus documentation](https://linuxcontainers.org/incus/docs/main/authorization/)
- [Accessing a cluster — Incus documentation](https://linuxcontainers.org/incus/docs/main/howto/cluster_access/)
- [About clustering — Incus documentation](https://linuxcontainers.org/incus/docs/main/explanation/clustering/)
- [How to run commands in an instance — Incus documentation](https://linuxcontainers.org/incus/docs/main/instance-exec/)
- [How to access the console — Incus documentation](https://linuxcontainers.org/incus/docs/main/howto/instances_console/)
- [About security — Incus documentation](https://linuxcontainers.org/incus/docs/main/explanation/security/)
- [How to debug Incus — Incus documentation](https://linuxcontainers.org/incus/docs/main/debugging/)
- [`zabbly/incus-ui-canonical`](https://github.com/zabbly/incus-ui-canonical)
- [`hyecompany/incus-ui`](https://github.com/hyecompany/incus-ui)
- [Linux Containers Forum #27494 — Incus UI is open for development](https://discuss.linuxcontainers.org/t/incus-ui-is-open-for-development/27494)
- [Linux Containers Forum #19522 — How to install and setup the Incus Web UI](https://discuss.linuxcontainers.org/t/how-to-install-and-setup-the-incus-web-ui/19522)
- [Linux Containers Forum #25103 — Debian 13 Incus web UI](https://discuss.linuxcontainers.org/t/debian-13-incus-web-ui-best-install-option/25103)
- [Linux Containers Forum #27453 — Incus 7.0.2 LTS](https://discuss.linuxcontainers.org/t/incus-7-0-2-lts-has-been-released/27453)

## 11. Next-Phase Topics (recorded 2027-01-01)

Owner context: the home server currently runs Proxmox; migration to Incus is
under consideration and IncusOS is trial-running in a Proxmox VM.
`incus-wrapper` is the operations GUI for that setup. Reference UIs for future
work: the Proxmox web UI (operation model and information density; its biggest
drawback is no smartphone support), `incus-ui-canonical` (LXD-UI-derived;
screen structure, but feature coverage lags Incus itself), and the in-development
`hyecompany/incus-ui` (direction only; not yet usable).

### Smartphone support: severity assessment

Ideal end state (owner): everything usable from both PC and smartphone.
Assessment: this does **not** require reworking the architecture. The BFF,
guard/audit, event hub, and WebSocket proxy are presentation-independent, and
the server-rendered Tailwind/daisyUI stack is responsive by construction.
The impact is concentrated in the presentation layer:

- Dense tables (instance/resource/audit lists) need a small-screen form
  (card layout or column prioritization), not horizontal scrolling.
- The create wizard and guard confirmation modals must stay completable
  one-handed; typed `<host>/<name>` confirmation needs a mobile-friendly form.
- The xterm.js terminal/console is the hardest part: touch input, software
  keyboard, and small viewport sizing need dedicated treatment.
- Navigation must collapse (drawer/bottom bar) without hiding destructive-action
  context.

Therefore: PC-first completion of the MVP is acceptable, provided basic
responsive hygiene (viewport, no horizontal overflow, tap-target sizing) is
not regressed. Full smartphone support is a next-phase task, sequenced after
the MVP is usable on PC. It must not be treated as optional polish to drop:
smartphone non-support is the owner's stated biggest drawback of Proxmox.

Caveats from the design review of this assessment (2027-01-01):

- "Concentrated in the presentation layer" is slightly optimistic for the
  terminal. Mobile OSes suspend/discard background tabs, and the current
  reconnect-equals-new-session model means checking another screen while a
  command runs is effectively unusable on a phone. The next phase may need
  backend session retention/re-attach (or in-app screen switching), plus
  `visualViewport` tracking with debounced resize, an auxiliary key bar
  (Ctrl/Alt/Esc/Tab/arrows), and font-size/column handling. The create
  wizard likewise needs image selection from the images list API instead of
  hand-typed 64-char fingerprints, and `autocapitalize`/`autocorrect`/
  `spellcheck` off on identifier fields.
- MVP hygiene floor, concretely: at 390px width, no horizontal scrolling
  outside table frames; destructive-action buttons keep generous tap size
  and spacing (e.g. snapshot Restore/Delete must not be adjacent `btn-sm`
  targets); guard modal subject and input stay simultaneously visible with
  the software keyboard open.

### Other next-phase topics

- Screen/UX improvements referencing the three UIs above.
- Incus feature-coverage inventory: list Incus API capabilities the GUI does
  not yet expose (projects, clustering, VM specifics) and prioritize.
