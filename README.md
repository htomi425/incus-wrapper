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
server listens on all interfaces on port 8080. It has no authentication
or Incus connection yet. Keep real configuration and keys outside the
checkout. The [example](config/hosts.example.yaml) is illustrative only.
