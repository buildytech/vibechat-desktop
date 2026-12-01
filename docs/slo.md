# Service level objectives (pilot targets)

Status: **pilot targets**, proposed 2026-12-02 with [ADR 0003](adr/0003-editions.md). They are goals for the first pilot
stands (the RU stand on a Russia VPS and the EU stand on a Germany VPS), not commitments to customers, and not a contract.
Numbers are chosen to be realistic for one operator running one or two VPS hosts; they are revised after the first
four weeks of measurements. Components named here exist only in the profiles that have them (`saas-ru`, `saas-eu`);
`private-server` and `private-browser` have no control plane and no gateway service, so only the edge, cell and update
rows apply to them.

## How to read this document

- **SLI**: what is measured. **Target**: the objective over a rolling 30 days. **Error budget**: the allowed shortfall in
  that window. **Measurement**: where the number comes from. **On breach**: what the operator does.
- A component that burns more than its whole monthly budget **freezes feature releases** for that component until the
  cause is fixed and written down (a short post-mortem in the operator's own notes). A burn above 50 percent within the
  first 15 days is a warning: look at it in the weekly review.
- Planned maintenance announced 24 hours before, at most 2 hours a month, does not count against availability targets.
- Measurement is from an external probe (a small checker on a different host or provider than the stand, once a minute)
  plus the component's own counters. Logs of requests carry no message bodies, prompts, keys or personal data; counters
  are aggregate and per tenant id only.

## Summary

| # | Component | SLI | Pilot target (30 days) |
| --- | --- | --- | --- |
| 1 | Edge and Studio | successful `GET /` and `GET /runtime/v1/host/hello` | 99.5 % availability |
| 2 | Control plane signup and login | successful signup and login requests | 99.0 % availability, p95 under 1.5 s |
| 3 | Payment webhook acceptance | webhooks answered 2xx or queued | 99.9 % accepted within 5 s; 100 % processed within 15 min of control-plane recovery |
| 4 | Cell wake | sleeping cell to ready | p50 under 10 s, p95 under 30 s; 99 % success |
| 5 | Run start through providergw | prompt sent to first token or first event | p50 under 3 s, p95 under 8 s including the provider; gateway overhead p95 under 300 ms |
| 6 | Provider error budget | runs that fail for a provider reason | under 2 % of runs; per provider |
| 7 | Data durability (PocketBase and cells) | backup freshness and restore test | RPO 24 h (pilot), RTO 4 h; restore tested monthly |
| 8 | Update rollout | update applied without failed health check | 99 % of updates; rollback under 15 min |

## 1. Edge and Studio availability

- **SLI:** the share of one-minute probes that get HTTP 200 for the Studio page on the app domain and a valid
  `GET /runtime/v1/host/hello` (the only public seam route) through the edge.
- **Target:** 99.5 % per 30 days. **Error budget:** about 3 h 36 min of failed probes.
- **Measurement:** external probe plus Caddy status counters (no access log of personal data).
- **On breach:** restart the edge, then check the host; if a host is the cause, restore from the last snapshot. Post a
  status note on the status page of the stand. Burning the budget stops releases to the edge.

## 2. Control plane signup and login

- **SLI:** the share of signup and login requests (the auth port, both `pocketbase` and `oidc`) that end in a session or
  a clear client error (4xx caused by the user does not count as a failure); latency p95 of those requests.
- **Target:** 99.0 % success, p95 under 1.5 s (for `oidc` the issuer's own time is excluded and reported separately).
  **Error budget:** about 7 h 12 min or 1 % of requests.
- **Measurement:** control plane counters and the external probe (a synthetic login of a test account every 5 minutes).
- **On breach:** check the issuer (for `oidc`) and PocketBase; if the issuer is down, the stand shows a clear message and
  existing sessions keep working. Sessions are long enough (7 days) that a short outage of login does not stop active work.

## 3. Payment webhook acceptance (including queueing while the desktop control plane is offline)

- **SLI (accept):** the share of payment webhooks (`yookassa`, `robokassa`) answered with 2xx within 5 s by the always-on
  edge. **SLI (process):** the time from acceptance to the ledger entry being written.
- **Target:** 99.9 % accepted within 5 s. If the control plane runs on an operator desktop that is offline, the edge
  **queues the raw event durably** (signature check at the edge or at replay, depending on the gateway) and the control
  plane drains the queue on reconnect: 100 % of queued events processed within 15 minutes of recovery, idempotent on the
  provider event id, no event lost. **Error budget:** about 43 minutes of non-accepting edge per 30 days; zero lost
  events (a single lost payment event is an incident regardless of budget).
- **Measurement:** counters at the edge (received, accepted, queued, replayed) and a daily reconciliation of the
  gateway's payment list against the ledger.
- **On breach:** reconcile by hand from the gateway's list; credit the missing entries; freeze billing-related releases.
  Rule for the pilot: once real payments start, the control plane moves from the desktop to a server (ADR 0003, section 8).

## 4. Cell wake latency

- **SLI:** time from the first request to a sleeping cell until `GET /runtime/v1/host/hello` of that cell answers ready,
  measured by the control plane (cold start of the Incus container plus `vibechat-server`). Cells that are already running
  are not counted.
- **Target:** p50 under 10 s, p95 under 30 s, 99 % of wakes succeed. **Error budget:** 1 % failed wakes.
- **Measurement:** control plane timers per wake, labeled by host.
- **On breach:** check host memory pressure and disk (a full or slow btrfs pool is the usual cause); lower the number of
  cells per host or extend the sleep timeout so fewer cells sleep; the Studio shows a waking state, never a blank page.
- Note: these are goals before measurement; the real container start time on the stand sets the final numbers.

## 5. Run start latency through providergw

- **SLI:** gateway overhead, from the cell's request to the gateway until the request leaves toward the provider
  (token check, balance precheck, ledger reserve); and time to first event of a run as seen by the Studio.
- **Target:** gateway overhead p95 under 300 ms; time to first event p50 under 3 s and p95 under 8 s, **provider time
  included** for the stand's default provider (the provider's own latency dominates). **Error budget:** 5 % of runs may
  exceed the p95 target.
- **Measurement:** gateway timers (overhead is its own histogram) and run events; per provider.
- **On breach:** if overhead is the cause, fix the gateway; if a provider is slow, switch the default model of that
  provider in `edition.json` or mark it degraded (the Studio shows the model as slow). No silent switch to another
  provider (fail closed, ADR 0002).

## 6. Provider error budget

- **SLI:** the share of runs that end with a provider-caused failure (HTTP 5xx, 429, timeouts, malformed tool calls),
  per provider and model, counted after the one retry the agent policy allows.
- **Target:** under 2 % of runs per provider. **Error budget:** 2 % of runs; a failed run is **not charged** to the
  tenant's credits (the reserve is released) unless the provider reports a cost.
- **Measurement:** gateway status counters and the agent's run result.
- **On breach:** open a ticket with the provider, mark the model degraded, move the default to the next provider by
  an `edition.json` change (a deliberate edit and a release, not an automatic fallback). Track tool-calling failures
  of Pi separately: they are a model-quality signal and the main risk for RU models.
- **Spend guard:** a daily provider spend ceiling per stand; at 80 percent the operator is notified, at 100 percent the
  gateway refuses new runs with a clear message.

## 7. Data durability, backup, RPO and RTO

- **Scope:** the control plane PocketBase (`pb_data`: users, orgs, ledger, audit log), each cell's `/var/lib/vibechat`
  (projects, transcripts), and the project data of go-templ projects (PocketBase) and JSON fixtures.
- **Target (pilot):** **RPO 24 hours** (a daily encrypted backup off the host with restic to an S3-compatible bucket in the
  same legal region as the data: Russia for `saas-ru`, EU for `saas-eu`), **RTO 4 hours** for the control plane,
  **RTO 24 hours** for cells. The ledger is the exception: take a backup also after every payment batch so the ledger's
  effective RPO is 1 hour. A restore test of a random tenant and the control plane runs **monthly**; a backup that was not
  restored in the last 35 days is treated as missing.
- **Measurement:** the age of the newest verified backup (alert at 26 hours), the result and duration of the restore test.
- **Error budget:** one missed daily backup per 30 days; two in a row is a breach.
- **On breach:** fix and run the backup immediately; no new paying operators or plan changes until a restore test passes.
- **Tenant data deletion:** an account delete (GDPR export and delete section) also removes backups within 35 days.

## 8. Update rollout

- **SLI:** the share of updates (server `.deb`, providergw, control plane, runner images) that pass the post-update
  health check (`vibechat-server doctor` and the seam `hello`) on the first try; time to roll back.
- **Target:** 99 % of updates pass; rollback to the previous release in under 15 minutes. **Rollout:** `canary`
  channel first on the owner's own stand for 48 hours, then `stable`; operators on `stable` update inside a maintenance
  window; the protocol check (`protocol` / `minClientProtocol`) must hold, or the update is refused, not forced.
- **Measurement:** the update timer's result, health check output, version reported in `hello`.
- **Error budget:** one failed update per 100.
- **On breach:** automatic rollback to the previous package (keep the last two releases on the host); stop the channel
  promotion; write down the cause before the next release.
- **Supply chain:** releases are checked against `SHA256SUMS` from GitHub Releases now (integrity only); minisign signing
  and a Russian mirror are planned and change this section when they arrive.

## What is not measured in the pilot

- Availability of external providers and payment gateways themselves (only our error rate toward them).
- Preview and published-site availability of end users' own projects (best effort in the pilot).
- Any number for the desktop app.

## Review

- A weekly 15-minute review of the table above during the pilot; a monthly written summary of burn per component.
- After four weeks of data, replace each target with a measured value plus a margin and drop the "pilot" mark only
  for the rows the operator is willing to promise to customers.
