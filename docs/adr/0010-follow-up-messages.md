# ADR 0010: Follow-up messages while the agent works

Status: accepted (owner request of 2026-12-06, epic item 5 from the session audit of 2026-12-05). Host and Studio; the
Agent Contract stays v1 (additive: one capability, two events, five routes).

## Context

The composer was locked during a run, so adding a clarification meant cancelling the run and losing its work in
progress. We looked for a way to put the text into the run that is going on.

- The Cursor SDK has `run.steer`, but only for local TypeScript runs. The bridge we pin (v1.2.0) has no `SteerRun` call
  (it appears in bridge 1.5.0), and moving the pin is a separate, risky change we cannot test without a real key.
- The Pi runtime starts one process per prompt; there is nothing running to type into.

So there is no steer that works for every runtime and the pinned bridge. The host queues instead.

## Decision

A message sent while the agent of a chat is working is a **queued follow-up**: stored on the host, shown in the chat
as queued, and sent as the next turn of the **same conversation** (same agent, same work folder, the model the user had
picked) the moment the current run ends cleanly. It works for every runtime because the host does it, not the runtime.
If a runtime or the bridge later supports a real mid-run steer, it can sit behind the same routes (`delivered` is then
the steer, and the events stay the same).

### Rules

- Text only, at most 10 waiting messages per chat (`409` over that). Attachments and screenshots go in a normal prompt.
- A message can be edited or removed until it is delivered. Delivery takes it out of the queue under the host's lock,
  so it is delivered at most once; editing or removing a delivered message answers `409`.
- **Auto-delivery only after a clean run** (the run ended `idle`, and the user did not press Stop). After Stop or an
  error the queue is **held**: nothing is sent behind the user's back. The messages stay visible with **Send now**.
- **Send now** in an idle chat starts the run with that message. During a run it stops the run and sends that message
  first; the rest of the queue follows in order.
- The chat stays busy between chained runs (the slot `h.runs[sid]` is handed over, never freed), so an ordinary prompt
  cannot slip in between; a normal prompt in a busy chat still answers `409`, as before.
- The queue is saved in `followups.json` in the store, and removed with its chat. A host restart keeps held messages;
  they wait for the user (nothing runs after a restart).
- A follow-up that was delivered is a normal user row in the transcript with `followUp: true` (the Studio shows a
  "sent from the queue" mark).

### API (host seam, `packages/agent-contract/src/host.ts` is the source)

Paths are under `/projects/:id/agent/sessions/:sid`:

| Route | Body | Answer |
| --- | --- | --- |
| `GET /queue` | | `200 {items: QueuedFollowUp[], held: boolean}` |
| `POST /queue` | `{text, modelId, modelParams?, clientMsgId?}` | `201 {item}`; `409` when the chat is idle (send a normal prompt) or full; `400` for a bad text or model |
| `PUT /queue/:qid` | `{text}` | `200 {item}`; `409` when already delivered or removed |
| `DELETE /queue/:qid` | | `204`; `409` when already delivered or removed |
| `POST /queue/:qid/send` | | `202 {ok:true}`; `409` when gone |

`QueuedFollowUp` is `{id, text, modelId, createdAt, updatedAt?}`. The capability `followUps: true` in
`GET /agent/capabilities` says a host has the routes; a Studio without it keeps the composer locked, as before.

Events on the chat's SSE stream (`/events`; a closed set, so an older Studio drops them):

- `queue.changed {items, held, delivered?}`: the whole queue after every change, with `delivered` on the one that has
  just left the queue to run (`ref.runId` is its run). The stream's first message carries the current queue when it is
  not empty.
- `run.outcome {...PromptOutcome, continues?}`: the answer of a run that was started by the host (a delivered
  follow-up), because there is no HTTP response to carry it. The answer of the first run is still the response of
  `POST /messages`, now with `continues: true` when the host went straight on with a queued message (the Studio keeps
  the chat busy and waits for the next `run.outcome`).

`session.status` goes `running` once and ends when the whole chain ends.

## Consequences

- Not a true steer: the agent sees the clarification when its current run ends, not in the middle. For a long run the
  user can press **Send now** to cut it and send the message at once.
- One more file in the store and one more goroutine per chain; nothing for chats that never queue.
- Tests: store (queue file, order, reopen, limit, deliver once), codingagent (event wire), host (`followups_test.go`: queue while
  running, order, edit/remove of a delivered message, stop and failure hold, send now idle and during a run, limit and client id, delete chat,
  capabilities), seam contract and golden, Studio (follow-ups state, `ChatQueue` DOM, host client). Live check with the
  real `vibechat-server` binary and a fake bridge process: scenarios in the release notes' commit message.
