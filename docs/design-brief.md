# Design brief: incus-wrapper

## Goal

A human-friendly web GUI for Incus. The primary user is a human operator who
does not want to drive Incus from the CLI for everyday work.

## Roles

- Gemini: design (this brief is the input; output is `docs/design.md`)
- ChatGPT (Codex): implementation, following the approved design
- Mugi (supervisor): reviews the design against official Incus documentation,
  reviews implementation PRs, verifies tests/CI, and reports to the owner.
  Merges happen only with the owner's go-ahead.

## Hypothesis to verify (not a premise)

The owner's prediction is that an API wrapper is the optimal shape. Treat this
as a hypothesis to test, not a conclusion. Compare at least:

- A. GUI + API wrapper / BFF: browser talks to our backend, backend talks to
  the Incus REST API (Unix socket locally, HTTPS + mTLS remotely).
- B. GUI + CLI wrapper: backend shells out to the `incus` command.
- C. GUI talking directly to the Incus API from the browser
  (client certificates, CORS, and credential handling included in the eval).
- D. Existing web UIs: what they already cover, and where they fall short.
  Owner's assessment going in: the existing UI is adapted/reused from
  another project's UI (the LXD UI lineage, e.g. `incus-ui-canonical`) and
  lacks features this project needs, and the newer UI effort is not yet at
  a usable level. Verify or refute this with current evidence rather than
  assuming it, and name the specific missing features.

Evaluation axes: multi-host / multi-cluster support, where client
certificates live, console/exec over WebSocket, tracking asynchronous
operations, error fidelity, testability, operational burden, and how much
code we own.

## MVP scope (to be refined by the design)

Screens / features:

- Host registry and host dashboard (multiple Incus hosts/clusters in one UI)
- Instance list and detail (containers and VMs)
- Create-instance wizard: image, profiles, CPU/memory/disk limits, network
- Lifecycle: start, stop, restart, force-stop, delete
- Console / exec terminal in the browser
- Snapshots (create, restore, delete)
- Images, profiles, networks, storage pools, projects (list at minimum;
  CRUD where it is cheap)
- Operations / events view with progress for long-running actions

Safety and operations:

- Destructive actions require explicit confirmation (e.g. typing the
  instance name for delete); force operations are clearly marked
- Authentication for the GUI itself, with viewer / operator / admin roles
  (design may propose phasing this in, but the threat model must cover it)
- Audit log of who did what to which host/instance
- Incus client certificates never reach the browser
- No secrets in this public repository; configuration via files/env outside
  the repo, with examples using placeholders only

## Technical direction (design to decide, with reasons)

- Backend candidates: Go single binary using the official Incus client
  library with an embedded SPA, vs. a TypeScript full-stack app, vs. others
  worth considering. Recommend one and say why.
- Frontend framework and styling; keep custom CSS small
  (Tailwind + daisyUI is the owner's usual choice for web UIs).
- Deployment: container image and/or systemd unit; local Unix-socket host
  plus remote mTLS hosts.
- Version policy: dependencies float (latest / major-minor) with the
  executed version logged; fine pinning only where an automated follower
  updates it.

## Testing

- Unit tests with a mocked/fixture Incus API
- Contract checks against real Incus API response shapes
- E2E against a real Incus where feasible (CI or documented manual run)
- GitHub Actions CI: build, lint, tests

## Design deliverable

`docs/design.md` containing:

1. Architecture comparison (A-D above) and the recommended shape, with
   evidence linked to official Incus documentation
2. System diagram and component responsibilities
3. Screen list and user flows for the MVP
4. Backend API design (endpoints, request/response shapes, error format,
   WebSocket protocol for console/exec and events)
5. Data model (hosts, users/roles, audit log, settings)
6. Threat model and security decisions (certificates, auth, CSRF, etc.)
7. MVP vs. later scope cut
8. Implementation task breakdown sized for Codex PRs, in dependency order,
   each with acceptance criteria
9. Open questions for the owner, kept short and decision-shaped

## Constraints

- Public repository: no credentials, hostnames of private infrastructure,
  or personal data in code, docs, fixtures, or commit messages.
- Prefer official Incus APIs/libraries over reimplementing protocol details.
- Japanese technical wording in owner-facing summaries; code and docs in
  English unless there is a reason otherwise.
