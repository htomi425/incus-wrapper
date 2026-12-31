# incus-wrapper

A human-friendly web GUI for [Incus](https://linuxcontainers.org/incus/),
wrapping the Incus API so everyday container/VM operations do not require
the CLI.

Status: initial server skeleton. See [design brief](docs/design-brief.md)
and [implementation plan](docs/design.md).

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
server listens on all interfaces on port 8080. Authentication is pending.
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
explicit configuration. No host operations are exposed to the browser.

## Events and operations

Each connected host shares one event stream for its configured project.
Use `Pool.Hub` and `Hub.Mutate` for authorized asynchronous changes.
A missing subscription blocks new mutations. In-flight operations use
bounded Incus wait requests during outages. Reconnection refreshes
operations and accessible resource lists. Slow subscribers must subscribe
again and refresh state. Event payloads omit raw logs, operation metadata
and credentials. Browser access will require session and origin checks.

The hub first requests operation, logging and lifecycle events. Incus
requires privileged access for logging. Only on HTTP 403 does the hub
retry with operation and lifecycle events alone. If that fails, new
mutations stay blocked until a subscription succeeds.

If Incus has already discarded a tracked operation (HTTP 404), an
operation event with `removed: true` and `outcome: "unknown"` clears
the stale entry. A missing operation does not imply success.
