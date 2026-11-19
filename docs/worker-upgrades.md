# Worker rolling upgrades: orchestration contract

## Delivery boundary

The Operator now has a `CurvineUpgrade` API, immutable upgrade plans, a persistent
batch state machine, an idempotent action outbox, and an opt-in controller. **It
cannot yet perform a real rolling image upgrade.** The only adapter wired into
manager is `Unsupported`: `--enable-worker-upgrades` observes requests and writes
`RuntimeUnsupported` status without contacting Curvine or changing workloads.
There is no user-supplied safety override or runtime proof ConfigMap.

The v0.5.4 HTTP observer cannot prove replica coverage, drain completion, storage
compatibility or cache recovery. Pod readiness and live Worker counts do not fill
that gap. Implementing a production adapter requires the Curvine APIs and tests
below. Master/FUSE upgrades, origin-fallback availability, automatic rollback,
node replacement and migrating storage remain unsupported. No Pod deletion or
additional storage-write permission is granted by this change.

## Operation and state ownership

| State | Owner / lifetime | Mutation boundary |
| --- | --- | --- |
| Plan | Immutable CR spec, bound to cluster UID and source Worker identities | Admission plus runtime validation |
| Phase, batch, deadline, completed identities, pending action | CR status, durable across controller restart | Optimistic status patch |
| Exclusive cluster reservation | Future runtime adapter, durable across leader/controller failure | Acquire; no timed takeover |
| Replica coverage, maintenance, block inventory | Curvine, authority/session-specific | Must revalidate at every actual mutation |
| Pod/image and disk ownership | Kubernetes/storage plus runtime adapter | Exact old Pod UID, node/storage/config binding, target digest |

`internal/upgrade.Next` is a pure decision function. The controller persists a
pending action, returns, and re-observes on the next reconcile before dispatch.
The key is operation UID + plan hash + batch number + action. An action timeout
is ambiguous: preserve the outbox and query/retry the same key, never assume the
effect failed. Status-write conflicts or changed CR resource versions prevent
dispatch. A separate runtime-side fence is mandatory because Kubernetes status
and Curvine effects cannot be committed atomically.

## Worker protocol

`Acquiring → Selecting → Preparing → Restarting → Verifying → Resuming → Selecting`
then `Releasing → Succeeded` after all Workers pass.

- Inventory must contain the exact bound Worker set, including unavailable
  Workers. Missing, duplicate or additional identities block progress.
- Existing unavailable/non-serving Workers consume `maxUnavailable`. All members
  of the current batch count as reserved disruption slots throughout recovery.
  An additional outage stops further mutation when the budget is exhausted.
- Prepare stops new allocations and drains requests, retaining source cache.
  Curvine must establish readable copies **outside the whole batch**, including
  client failover and adequate remaining capacity. It cannot certify Workers
  independently when their only copies are on one another.
- Restart is a durable, per-Worker idempotent operation. Replaying it must not
  restart an already-recovered replacement or create overlapping writers. Keep
  node UID, storage identity, paths/config and data; disable formatting. Source
  and destination image compatibility must be validated before reservation.
- Recovery requires a new Pod UID and Worker session, exact target digest, same
  node/storage identity, ready state, complete block recovery and verified cache
  reads. Readiness alone is insufficient. Completed Workers remain checked.
- A continuous stabilization interval precedes Resume. The runtime must supply
  a session-bound recovery-since timestamp reset on failed probes, so a controller
  observation gap cannot hide a failed recovery interval. Invalid evidence, health
  loss or explicit pause resets that interval. Batch deadlines are fixed when
  selected and are not extended by retries, pauses or controller restarts.
- Pause/deletion stops dispatch without deleting data, clearing maintenance or
  releasing reservations. Expired batches require explicit operator-assisted
  recovery; this release has no deadline reset, force-complete or rollback API.
  Removing a CR is not cancellation and cannot safely release its runtime lock.

Only `CacheReplicaRequired` is accepted. Bounds: 2–1000 Workers, 1–32 unavailable
and strictly fewer than the total, 30–3600 seconds stabilization, and a batch
budget up to 24 hours that exceeds stabilization. The runtime must enforce actual
disruption at its effect boundary, not just accept a previously sampled budget.

## Production adapter prerequisites (not implemented)

1. Persistently serialize upgrades with scaling, rebalance, repair-sensitive
   maintenance and Helm/template ownership. Ordinary reconciliation must not
   revert the upgrade or start conflicting changes. The existing expansion CR's
   image/source pins are not an upgrade authorization.
2. Expose versioned maintenance and replica proof APIs with leader/session
   fencing. Retain ownership across A→B→A leadership changes and partial failures.
3. Validate exact source/target digests, on-disk formats and mixed-version RPCs;
   never infer compatibility from image tags. Preserve valid disk cache across
   init scripts, startup scanning, TTL/eviction and recovery. RAM-only state needs
   separate persistence/replication and is not covered.
4. Implement idempotent Acquire/Prepare/Restart/Resume/Release with queryable
   outcomes. Revalidate current intent, identity and safety at the side effect;
   persist per-Worker restart progress before and after Kubernetes mutations.
5. Validate continuous FUSE reads, block checksums/cache hits, no unexpected origin
   reload, maximum simultaneous disruption, leader/Worker/controller restart,
   lost replies, storage failures and incompatible releases in an isolated
   integration cluster before enabling real mutations.

A single Master remains an availability bottleneck. This Worker protocol does
not upgrade Masters or claim Raft quorum merely because a Master reports Active.

## Review and test map

| Invariant / failure sequence | Coverage |
| --- | --- |
| 10 Workers, batches of two; restart controller after each status transition | State-machine JSON round-trip simulation through all batches |
| Lost action response after successful acquisition | Controller test observes durable ownership and advances without duplicate acquisition |
| Status persisted before action / pause between observation and dispatch | Controller fake-client tests |
| Old operation/batch/cluster evidence; stale or future timestamp | Deterministic state-machine rejection tests |
| Node/disk replacement, session ABA, unknown image, changed inventory | Identity-fencing tests |
| Existing outage plus batch; third Worker fails during a two-Worker batch | Budget accounting tests |
| Pod ready without cache proof, coverage lost during stabilization | Recovery and stabilization reset tests |
| Fixed deadline, pause/deletion, malformed or changed plan | Non-destructive blocking tests |
| Immutable plan and unsupported runtime through real Kubernetes API | Isolated envtest admission/status tests |

These tests exercise Operator decisions and serialization, not real Curvine
maintenance, NVMe recovery, FUSE failover, or cross-system atomic fencing.

## Validation evidence — 2026-11-19

- Development machine: Linux amd64, Go 1.26.5, isolated source directory
  `/tmp/curvine-operator-upgrade-20261119`.
- Verified all 137 uploaded source files against a SHA-256 manifest before tests;
  manifest digest `49a31897650525f57ffc9f53b9bc12c957b8c6a11dbc81a37421ccd0014f03f1`.
  Regeneration matched the uploaded CRDs and deep-copy code exactly. This evidence
  paragraph was appended after validation; tested code is unchanged.
- `make generate` and `make check build`: passed (all Go race tests, six Python
  tests, vet, formatting, and four binaries).
- Focused `go test -race -count=1 -coverprofile=... ./internal/upgrade ./internal/controller`:
  passed; upgrade package statement coverage 91.8%.
- `KUBEBUILDER_ASSETS=<existing v1.36.0 binaries> ENVTEST_DOWNLOAD=0 make test-envtest`:
  passed; `tests/integration` 21.186s and `internal/existing` 7.358s. Tests explicitly
  set `UseExistingCluster=false`.
- The default Go proxy reset its connection; using goproxy.cn resolved dependency
  downloads. The auto-download envtest run was superseded and stopped after the
  cached-binary run passed; it is not counted as a successful run.
- Development-machine logs: `/tmp/curvine-upgrade-dev-tests.log` and
  `/tmp/curvine-upgrade-dev-envtest-cached.log`. Supplemental local checks also
  passed. No deployment, real Worker restart or live-cluster mutation was run.
