# Manual contract and end-to-end run against Incus 7

Run this opt-in test on a **fresh, disposable Linux VM** with its own
Incus daemon, browser and wrapper. It creates, restores and deletes a real
container. Never reuse a production daemon, client config, trust store,
project, user or network. Stop on unexpected output and destroy the VM
even if a step fails. Keep production credentials out of the VM.

The normal CI suite exercises mocks and a container smoke test. This
manual run checks the actual Incus event stream, API responses and console
transport. No GitHub secrets or privileged CI runner are required.

## 1. Prepare an isolated target

Install Incus 7 server and client, OpenSSL, jq, Caddy 2, htpasswd, Node LTS,
Go and systemd. Use a local Incus administrator on the VM. Confirm the
default remote is `local`, backed by the VM's Unix socket, and the daemon
is new and uninitialized. Allow image downloads. Block external inbound
traffic including 8080 and 8443. Keep this checkout free of lab files.

```sh
incus remote get-default
incus remote list
incus version
```

Only after verifying the target, initialize a single standalone daemon.
Use the default pool and a project-local profile with a root disk. No guest
network connection is needed for exec.

```sh
incus admin init --minimal
incus storage show local:default
incus config set local: core.https_address=127.0.0.1:8443
incus project create local:lab --config features.images=true --config features.profiles=true
incus profile device add local:default root disk path=/ pool=default --project lab
incus profile show local:default --project lab
incus image list images: debian/13
```

Choose an available **container** image for the VM's architecture from
the trusted public remote. Use a distribution with a shell and normal
shutdown support. Substitute its alias if the example is unavailable.

```sh
incus image copy images:debian/13 local: --target-project lab --alias lab-base
incus image info local:lab-base --project lab
incus list local: --project lab
```

Record the full 64-character image fingerprint locally. The instance
list must be empty. If the pool, project or profile differs from these
assumptions, reset the VM before proceeding.

## 2. Deploy inside the VM

Follow [deployment](deployment.md) through enrollment and **Option A**,
with the following lab settings.

- Use the VM's loopback endpoint `https://127.0.0.1:8443`, the verified
  server pin and the restricted client for `lab`. The host ID and default
  project must both be `lab`. Set `read_only: false` only for this lab.
  In the Incus admin step change into the private directory containing
  `client.crt`, then return to the checkout for the build.
- Add three enabled users with separate temporary passwords and hashes.
  Use IDs and usernames `viewer`, `operator`, `admin` with matching roles
  and `allowed_hosts: [lab]`. Keep operator deletion disabled.
- Replace the example origin in `service.env` with `https://localhost`
  before installation. Use this Caddy site instead of the production site.
  Trust the lab Caddy CA only in the disposable VM's browser. Leave
  certificate verification enabled.

```caddyfile
https://localhost {
    bind 127.0.0.1
    tls internal
    reverse_proxy 127.0.0.1:8080 {
        header_up X-Real-IP {remote_host}
    }
}
```

Start Caddy with that configuration. Open `https://localhost/api/v1/healthz`
and compare `data.version` with `git rev-parse HEAD`. Use separate browser
profiles or sign out between roles. Inspect HTTP status and field names
locally in the Network panel. Never export a HAR, session URL, request
header, cookie, token, terminal output or raw audit record.

## 3. Compare the HTTP contract with the daemon

Use these paths on the same HTTPS origin. Visit authenticated GET routes
in a second tab. Observe mutations made by the UI. Keep the CLI admin
connection separate from the wrapper's restricted credential.

| Step | Expected result |
| --- | --- |
| Before login, GET `/api/v1/hosts` | 401. Open `/login` and sign in as viewer. |
| GET `/api/v1/hosts` and `/api/v1/hosts/lab/projects` | 200. The lab is online. The project list contains only `lab`. Stop if any other project is visible. |
| GET `/api/v1/hosts/lab/instances?project=default` | 403. Do not grant access to default to make a check pass. |
| Open Instances and Resources for lab | Empty instances. Images includes the copied fingerprint and Profiles includes default. Compare with the CLI above. |
| Viewer and operator each open `/audit` and `/api/v1/audit` | Both paths return 403. Viewer has no create action. |
| Operator opens Operations | `/ws/events` upgrades with 101. The UI connects. Restricted clients may need the hub's automatic retry without logging events. |

### Create and track

1. As operator open `/hosts/lab/instances/new?project=lab`. Select lab,
   name `e2e-one`, type Container, local image by full fingerprint and
   profile `default`. Leave resource overrides and network blank.
2. Review and submit **once**. Expect POST to
   `/api/v1/hosts/lab/instances?project=lab` to return 202 with
   `operation.id`, `host_id` and `project`. Check that the wizard follows
   that ID and reports completion. A tracked successful Incus operation has
   `status_code: 200`. An HTTP 202 alone is insufficient.
3. Verify `incus info local:e2e-one --project lab` and refresh Instances.
   If tracking is interrupted or the operation expires, reconcile the CLI
   state and Operations page before retrying. Record a tracking failure
   separately. Never relax certificate restrictions to obtain events.

### Lifecycle, terminal and snapshots

1. Start the instance if stopped. Verify Running in the UI and CLI.
   Open Exec in its dedicated tab and connect. Expect the session POST
   to return a short-lived session ID and the socket to upgrade with
   101. No Incus `metadata.fds` should be present in browser responses.
2. Run `stty size`, resize the window and repeat. The dimensions should
   change. Navigate the dashboard in the original tab and verify the shell
   is still usable. Write a harmless marker in the guest with
   `echo before > /root/e2e-marker`. Exit and verify explicit
   reconnect starts a fresh session.
3. Stop gracefully. Create snapshot `baseline` and verify it with
   `incus info local:e2e-one --project lab`. Start again, run
   `echo after > /root/e2e-marker`, exit and stop. Restore the snapshot while stopped.
   Start and confirm `cat /root/e2e-marker` returns `before`. Stop again.
   Wait for each operation before continuing.
4. Confirm Force stop is visibly distinct and the operator has no delete
   action. As admin, delete the snapshot and then the stopped instance.
   Test a mistyped target first and verify the resource remains. For each
   deletion type exactly `lab/e2e-one`. Observe successful confirmation
   issuance and a 202 DELETE followed by completion. Verify
   `incus list local: --project lab` is empty.
5. Open `/audit` as admin. Combine host `lab`, actor `admin`, action
   `instance.delete`, risk `critical` and result `accepted`. Check the
   confirmation flag and operation ID. Clear filters and check terminal
   start and end records. Host-restricted admins cannot see global sign-ins.

## 4. Prove revocation and clean up

Stop the wrapper, remove only this lab client using the saved fingerprint
and [revocation procedure](deployment.md#verify-rotate-and-revoke). Verify
the local daemon and project remain healthy with `incus project show local:lab`.
Restart the wrapper with the unchanged old client credentials and sign
in again. The lab must no longer be usable. Check the protected instances
request for `project=lab` fails and the old trust entry is absent. A DNS,
pin, proxy or daemon outage is inconclusive. Do not restore unrestricted
access to finish the test.

Stop the wrapper and proxy, close the browser and destroy the entire VM
including disks, trust material and any snapshots. Never run cleanup
against a shared remote. Report only the tested commit, software versions,
step names, status codes and pass/fail or skipped outcomes. Keep diagnostics
private and remove identifying data before sharing any failure summary.
