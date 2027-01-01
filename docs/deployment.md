# Deploy incus-wrapper

Choose **systemd** or **Docker** on a dedicated Linux host. Both examples
use a local HTTPS reverse proxy and a remote Incus 7 server over mTLS.
Use Bash with `set -euo pipefail` for the command blocks. Install OpenSSL,
jq and htpasswd before preparing credentials.
For a first run use the [disposable lab](real-incus-e2e.md). All example
names use reserved domains, loopback or logical IDs. Substitute your own
values only in private files outside the repository and Docker build context.

## Network boundary

- Before starting anything, deny inbound TCP 8080 on every non-loopback
  interface (IPv4 and IPv6). The process listens on **all interfaces**.
  Limit 443 to intended clients. Only the proxy should reach the backend.
  Other processes on the proxy host can impersonate a loopback peer.
- Allow outbound TLS to the Incus API (typically 8443) and limit that
  API's inbound firewall to the wrapper. Restrict Incus image egress too.
  Never mount the root-equivalent Incus Unix socket into this service.
- Use a dedicated origin. Keep one wrapper replica because sessions,
  operation tracking and confirmation tokens are process-local.

Example Caddy 2 site for a host with working DNS and certificate issuance.
Caddy handles WebSocket upgrades and preserves Origin. Overwrite any
incoming client IP header. Disable request logging of cookies, bodies,
headers and session URLs at every hop.

```caddyfile
ui.example.org {
    reverse_proxy 127.0.0.1:8080 {
        header_up X-Real-IP {remote_host}
    }
}
```

Set the public origin to exactly `https://ui.example.org` in this example
(no path or trailing slash). Include nonstandard ports. The proxy must pass
`/ws/events` and `/ws/sessions/*` without buffering, with timeouts longer
than the terminal idle timeout (30 minutes by default).

## Enroll a dedicated client

Use an existing project named `lab` with appropriate quotas and project
restrictions. Check that the server uses TLS authorization for restricted
clients. An external authorization driver may require its own policy.
A restricted certificate still grants substantial rights inside the project.
See [Incus project confinement](https://linuxcontainers.org/incus/docs/main/howto/projects_confine/)
and [authorization](https://linuxcontainers.org/incus/docs/main/authorization/).

1. On the wrapper host, in a private shell with tracing disabled, generate
   a fresh client key per deployment. Keep the working directory private.

   ```bash
   umask 077
   work=$(mktemp -d)
   openssl req -new -x509 -newkey rsa:3072 -nodes -days 90 \
     -subj /CN=incus-wrapper-lab -addext basicConstraints=critical,CA:FALSE \
     -addext extendedKeyUsage=clientAuth \
     -keyout "$work/client.key" -out "$work/client.crt"
   chmod 0400 "$work/client.key"
   openssl x509 -in "$work/client.crt" -noout -fingerprint -sha256
   ```

2. Send only `client.crt` to the Incus administrator via an authenticated
   channel. Check the fingerprint out of band. In the directory containing
   that public certificate on the intended Incus host, use a local admin
   account. Check the project exists before enrolling. Stop on any error.

   ```bash
   incus project show local:lab
   incus config trust add-certificate local: client.crt \
     --name incus-wrapper-lab --restricted --projects lab
   client_fp=$(openssl x509 -in client.crt -outform DER | openssl dgst -sha256 -r | cut -d' ' -f1)
   [[ "$client_fp" =~ ^[0-9a-f]{64}$ ]]
   incus config trust show "local:$client_fp"
   incus query local:/1.0 | jq -er '.environment.certificate_fingerprint'
   ```

   Confirm `restricted: true` and exactly `lab` under `projects`. Retain the
   full **client** fingerprint privately for revocation. The last command
   gives the **server** fingerprint. Return that over a trusted channel.
   Do not establish trust by scraping the unauthenticated network endpoint.

3. In the wrapper shell, create `$work/hosts.yaml`. Replace the placeholder
   with the verified 64-digit hexadecimal server SHA-256 pin without colons.
   Alternatively replace the `server_fingerprint` entry with
   `ca_file: /etc/incus-wrapper/ca.crt`, install the trusted CA alongside
   the files below and use a DNS name covered by the certificate.
   A leaf pin replaces hostname and CA checks. Plan for server cert rotation.

   ```yaml
   hosts:
     - id: lab
       display_name: Lab
       mode: standalone
       transport: tls
       endpoint: "https://incus.example.org:8443"
       default_project: lab
       read_only: true
       tls:
         server_fingerprint: "<verified server SHA-256>"
         client_cert_file: /etc/incus-wrapper/client.crt
         client_key_file: /etc/incus-wrapper/client.key
   ```

4. Create `$work/users.yaml` from the [users example](../config/users.example.yaml).
   Run `htpasswd -nBC 12 viewer` interactively and copy only the hash after
   the colon into the quoted `password_hash`. Use a unique password of at
   most 72 bytes. Set `username` and `id` to `viewer`, `enabled: true`,
   `role: viewer` and `allowed_hosts: [lab]`. Use separate credentials for
   each additional account. Omitted host lists allow all hosts. Start with
   viewers only. Even with `read_only: true`, an operator can start, stop
   and restart instances. Review [permissions](../README.md#confirm-and-audit-changes)
   before enabling writes.

## Option A — systemd

Use a dedicated system account without supplementary groups. On a fresh
host run these commands from the checkout in the wrapper shell. Build as
an unprivileged user with current Go and Node LTS.

```bash
npm ci --ignore-scripts
npm run build
CGO_ENABLED=0 go build -trimpath -ldflags="-X main.version=$(git rev-parse HEAD)" \
  -o "$work/incus-wrapper" ./cmd/incus-wrapper
sudo useradd --system --user-group --no-create-home --shell /usr/sbin/nologin incus-wrapper
sudo install -m 0755 "$work/incus-wrapper" /usr/local/bin/incus-wrapper
sudo install -d -o root -g incus-wrapper -m 0750 /etc/incus-wrapper
sudo install -o incus-wrapper -g incus-wrapper -m 0400 \
  "$work/hosts.yaml" "$work/users.yaml" "$work/client.crt" "$work/client.key" /etc/incus-wrapper/
printf '%s\n' 'PUBLIC_ORIGIN=https://ui.example.org' > "$work/service.env"
sudo install -m 0600 "$work/service.env" /etc/incus-wrapper/service.env
sudo install -m 0644 deploy/incus-wrapper.service /etc/systemd/system/incus-wrapper.service
sudo systemd-analyze verify /etc/systemd/system/incus-wrapper.service
sudo systemctl daemon-reload
sudo systemctl enable --now incus-wrapper.service
sudo systemctl is-active incus-wrapper.service
```

The [unit](../deploy/incus-wrapper.service) expects a proxy connecting
from 127.0.0.1. systemd creates a private log directory writable under
`ProtectSystem=strict`. Keep the environment file free of credentials.
Use `sudo journalctl -u incus-wrapper.service` privately for diagnostics.

## Option B — Docker

These commands assume rootful Docker Engine on Linux without user namespace
remapping. For other engines map UID/GID 65532 to the corresponding host IDs.
Use an exclusive bridge, with no other workloads attached. The local proxy
connects to the loopback publication. Verify the translated peer address in
your network before trusting the bridge gateway.

```bash
docker build --build-arg VERSION="$(git rev-parse HEAD)" -t incus-wrapper:local .
sudo install -d -o 65532 -g 65532 -m 0700 /etc/incus-wrapper /var/log/incus-wrapper
sudo install -o 65532 -g 65532 -m 0400 \
  "$work/hosts.yaml" "$work/users.yaml" "$work/client.crt" "$work/client.key" /etc/incus-wrapper/
docker network create wrapper-net
peer=$(docker network inspect wrapper-net --format '{{(index .IPAM.Config 0).Gateway}}')
test -n "$peer" && docker run -d --name incus-wrapper --network wrapper-net \
  --restart unless-stopped --stop-timeout 45 --read-only --cap-drop ALL \
  --security-opt no-new-privileges=true -p 127.0.0.1:8080:8080 \
  --mount type=bind,src=/etc/incus-wrapper,dst=/etc/incus-wrapper,readonly \
  --mount type=bind,src=/var/log/incus-wrapper,dst=/var/log/incus-wrapper \
  incus-wrapper:local -hosts /etc/incus-wrapper/hosts.yaml \
  -users /etc/incus-wrapper/users.yaml -public-origin https://ui.example.org \
  -trusted-proxy "$peer" -audit-log /var/log/incus-wrapper/audit.jsonl
```

The container's loopback is separate from the Docker host. Use an Incus
endpoint reachable from the bridge. Check the running UID with
`docker exec incus-wrapper id -u` (65532). For a login rejection, confirm
the proxy peer and header before changing configuration. Never disable
origin checks or loosen key permissions to work around deployment issues.

## Verify, rotate and revoke

- Check `curl -fsS https://ui.example.org/api/v1/healthz` for the deployed
  commit in `data.version`. This checks HTTP availability only. Sign in at
  `/login`, confirm the lab is online, only the enrolled project appears
  and operations connect. Verify port 8080 is unreachable from another host.
- Protect `/var/log/incus-wrapper/audit.jsonl` (0600). Stop the service,
  archive the file privately, then start again to reopen it. Monitor disk
  space. Audit write failures block guarded changes. Restarts invalidate
  sessions, terminal connections and outstanding confirmations.
- For planned rotation enroll a new keypair under a distinct name, check
  its restrictions, replace the mounted files while stopped and restart.
  Validate fresh access before removing the old credential. Store the old
  and new fingerprints separately. Update server pins independently.
- To revoke, stop any wrapper still using the old key. From the local
  Incus admin shell, compare the saved full client fingerprint with the
  trust entry's name and project. Remove **only** that entry.

  ```bash
  incus config trust show "local:$client_fp"
  # After manually confirming the old identity:
  [[ "$client_fp" =~ ^[0-9a-f]{64}$ ]] && incus config trust remove "local:$client_fp"
  incus config trust list local:
  ```

  Confirm absence and test a fresh connection with the old credentials
  against a protected project endpoint as described in the lab. A public
  server-info or health response cannot prove trust. On suspected compromise,
  revoke immediately, end existing connections and review audit records.
  Securely retire obsolete keys, hashes and staging files per local policy.
