# k8s-operator-lab

Building one real Kubernetes operator, layer by layer, as a daily learning practice.

**The operator:** `BackupSchedule` — declare *when* and *how* a workload's data is backed up; the controller creates and manages the backup Jobs, tracks status, and cleans up old runs. Think of the CRD as a calendar invite and the controller as the assistant who actually books the room, sends reminders, and cancels when plans change.

## Roadmap
- [x] Day 1: API design — `BackupSchedule` CRD types + sample manifest
- [x] Day 2: manager + reconciler skeleton, generated CRD/RBAC manifests
- [x] Day 3: reconciler creates Jobs from schedule, owner references
- [x] Day 4: status conditions (Ready / Degraded) + events
- [x] Day 5: finalizer + cleanup of old backup Jobs (retention)
- [ ] Validation webhook (cron syntax, retention bounds)
- [ ] Conversion webhook v1alpha1 -> v1beta1
- [ ] envtest integration tests + CI
- [ ] Helm chart + Argo CD deployment to homelab

## Layout
- `api/v1alpha1/` — CRD types
- `config/samples/` — example manifests
- `cmd/` — manager entrypoint (cache, leader election, probes)
- `internal/controller/` — reconciler
- `config/crd/bases/`, `config/rbac/` — generated manifests, checked in for GitOps

## Day 2: the loop, before the side effects

**Analogy:** a thermostat that only *reads* the thermometer and writes the
target temperature on the wall. Before wiring it to the furnace (backup
Jobs), prove it reads correctly, doesn't flicker, and wakes up on time.

**Code:** `cmd/main.go` builds the controller-runtime manager (shared
cache/client, optional leader election, health probes);
`internal/controller/` reconciles each `BackupSchedule` by parsing the cron
expression in UTC, publishing `status.nextScheduleTime`, and requeueing for
that moment — capped at one hour so a monthly schedule still resyncs.
`make manifests generate` regenerates the CRD, RBAC and DeepCopy code from
kubebuilder markers with a pinned controller-gen.

Three details that matter in production:

- **Status writes only on change.** Writing status every reconcile bumps
  `resourceVersion`, re-triggers the watch, and the controller hot-loops
  against itself.
- **Bad cron is not a retryable error.** Returning it would exponential-
  backoff forever; instead the reconciler waits for the spec to change,
  which re-triggers it via the watch. (Surfacing it as a `Degraded`
  condition is a later layer.)
- **UTC, always.** Local-time cron double-fires or skips at DST transitions.

**When to use / when not to:** this skeleton-first order suits any operator
whose side effects are expensive or irreversible — get idempotency and
status right while mistakes are free. Skip it for a throwaway spike; the
generated-code discipline (pinned tools, checked-in manifests, CI drift
check) only pays off if the operator will live in GitOps.

**Production trade-off:** checked-in generated manifests make GitOps
applies trivial and RBAC diffs reviewable, at the cost of a generation step
everyone must remember — so CI, not memory, has to enforce it. Pins follow
the current scaffold line (controller-runtime v0.25.x against k8s.io
v0.37.x, Go 1.26+); the k8s.io libraries move as a set and must be bumped
together with controller-runtime.

## Day 3: first side effect — one Job per slot, never two

**Analogy:** a calendar assistant who books the room under a booking
reference derived from the meeting time itself. Ask twice, from two
desks, and you still get one room — the reference collides instead of
double-booking.

**Code:** when a cron slot falls due, the reconciler creates a batch
Job named `<schedule>-<slot-unix-time>` with a controller owner
reference (`ctrl.SetControllerReference`), a `schedule-uid` label, and
the slot recorded in an annotation. `Owns(&batchv1.Job{})` routes Job
completion back into reconcile, so `status.activeJobs` and
`status.lastSuccessfulTime` stay fresh. The spec gained `image` +
`args` (target and slot arrive as env vars) rather than a full
PodSpec template. Unit tests cover the slot maths, name determinism
and the owner reference — no cluster needed.

Four decisions that matter in production:

- **Deterministic names are the idempotency mechanism.** Reconcile is
  level-triggered and may run any number of times on any replica;
  converging on the same Job name turns `AlreadyExists` into success.
  No lock, no "did I run this slot?" table to keep consistent.
- **Missed slots have a grace window (1h), then they are gone.**
  Controller down at 02:00, back at 02:40: run it. Back at 15:00: do
  not backfill a stale backup into peak load. This is CronJob's
  `startingDeadlineSeconds` idea, and a slot from before the
  BackupSchedule was created never fires at all.
- **Concurrency policy: Forbid.** A backup still running at the next
  slot means slow or stuck; a second one against the same target
  makes both slower and the artefacts ambiguous. Skip and retry next
  slot — for backups, a skipped run beats two overlapping ones.
- **Owner reference, same namespace, UID label.** Deleting the
  schedule garbage-collects its Jobs for free. Cross-namespace owners
  are silently ignored by the GC, and a name-based label would let a
  recreated schedule adopt a dead predecessor's Jobs — hence UID.

**When to use / when not to:** deterministic child names suit any
operator whose children are per-slot or per-generation (backups,
reports, migrations). They are the wrong tool when children are
long-lived and mutated in place (a Deployment you keep patching) —
there, server-side apply on a stable name is the pattern.

**Production trade-off:** `image` + `args` keeps the CRD reviewable
and every backup pod identically shaped (resources, restart policy,
env), at the cost of flexibility — no sidecars or extra volumes until
a real use case forces a template field. Finished Jobs also
accumulate until the retention layer lands; that is deliberate
sequencing, not an oversight, and the RBAC diff shows it: `create`
arrived today, `delete` has not.

## Day 4: Ready is not the opposite of Degraded

**Analogy:** a delivery van's dashboard. "Ready" is the green light that
says it'll leave on schedule without anyone pushing it. "Degraded" is the
amber light that says something already went wrong. Both can be on at
once — yesterday's delivery failed, tomorrow's still leaves on time — and
neither light should come on just because the driver parked it on purpose.

**Code:** `internal/controller/conditions.go` is a pure function from one
reconcile's facts (suspended? cron parses? last Job failed?) to the two
conditions, written with `meta.SetStatusCondition` so
`lastTransitionTime` only moves when the status actually flips.
`observedGeneration` is stamped on every condition, so a reader can tell
"Ready for the spec I just applied" from "Ready for the old one". Events
fire on transitions only: `BackupJobCreated` when a Job is created, a
`Warning`/`InvalidSchedule` event the first time a broken cron string is
seen. The RBAC diff tells the same story — `events: create, patch` arrived
with this layer and not before. A `Ready` printcolumn puts the verdict in
plain `kubectl get backupschedules`.

Decisions worth stealing:

- **Suspended is not degraded.** Ready=False with reason `Suspended`,
  Degraded=False. Alerting on a deliberate pause trains people to ignore
  the alert, and then they ignore the real one too.
- **A failed Job degrades, it doesn't block.** Ready stays True because
  the next slot fires on its own. And once a later backup succeeds, the
  old failure stops counting — Degraded describes now, not history.
- **Invalid cron wins over everything.** It's the one state that needs a
  human edit before anything else can happen, so it owns both conditions
  even if the schedule is also suspended.
- **Reasons are API.** `InvalidSchedule`, `BackupFailed`, `Suspended`,
  `ScheduleActive` live as constants in `api/v1alpha1`. Dashboards match
  on these strings; renaming one is a breaking change, so they don't get
  invented inline in the controller.

**When to use / when not to:** two conditions is the right size for most
operators. Add more only when a consumer (GitOps health checks, an
alert) genuinely branches on them. A condition nobody reads is just
status churn — and every status write that changes something re-triggers
the watch, which is why the write-on-change guard from Day 2 now compares
conditions too.

**Production trade-off:** Events are best-effort and expire (an hour by
default), so they're a `kubectl describe` convenience, never an audit
log. Anything you must not lose belongs in metrics or a log pipeline.
Conditions are the durable signal; events are the sticky note.

Tested: `go vet ./...` and `go test ./...` — condition rules, transition
time stability, plus the Day 3 slot/name/owner tests. Not tested against
a real cluster yet; envtest is its own layer on the roadmap.

## Day 5: clean up after yourself

**Analogy:** checking out of a hotel. The finalizer is the front desk
holding your card until housekeeping confirms the room is empty.
Retention is the same hotel only keeping the last few nights of
security footage — older tapes get wiped, but never the one from the
last night everything was fine.

**Code:** first reconcile now just adds the
`backup.platform.dev/finalizer` finalizer and requeues, before creating
anything. On deletion, the controller deletes the schedule's Jobs
(background propagation, so pods go too) and only removes the finalizer
once the Job list comes back empty — a Job still terminating keeps the
schedule alive. Retention lives in `internal/controller/retention.go`
as a pure function: keep the newest `spec.retention` finished Jobs,
never touch a running one, and always keep the newest successful run
even if a flood of failures pushed it past the budget. Pruning runs on
every path, suspended and broken-cron included, and leaves a
`BackupJobsPruned` Event. The RBAC diff tells the story again: `delete`
on Jobs and `update` on BackupSchedules arrived with this layer.

Decisions worth stealing:

- **Be honest about what a finalizer buys.** Owner references already
  garbage-collect the Jobs, so the finalizer isn't load-bearing yet.
  It buys order and proof — Jobs gone while the schedule is still
  there to inspect — and it's the hook external cleanup (a snapshot, a
  bucket prefix) hangs off later. If neither applies, skip it: a
  finalizer whose controller is down stalls deletion until it's back.
  It's a promise that someone is home.
- **Retention counts, TTL ages.** `ttlSecondsAfterFinished` is the
  obvious alternative and it's the wrong shape here: a schedule paused
  for a month would lose its whole history to the clock. Keeping the
  newest N finished runs means history survives pauses and only
  shrinks when new runs replace it. CronJob's
  `successfulJobsHistoryLimit` is the same idea.
- **The last success is load-bearing.** `status.lastSuccessfulTime` is
  derived from the Jobs, so pruning the newest success during a
  failure flood would make the schedule forget it ever worked and
  flip Degraded on for no real reason. Keeping retention+1 Jobs in
  that case is cheaper than amnesia.
- **Decide pure, delete in the reconciler.** `jobsToPrune` takes a
  slice and returns names, so the tricky rules are table-testable
  without a cluster. The fake-client tests cover the finalizer dance:
  added first, held while Jobs terminate, released after.

**When to use / when not to:** count-based retention suits anything
whose history is the audit trail (backups, reports, migrations). If
old objects are just clutter with no diagnostic value, TTL is less
code. And don't add a finalizer "just in case" — every one is a new
way for deletion to wedge, and `kubectl patch` to strip finalizers by
hand is a rite of passage nobody enjoys.

**Production trade-off:** pruning on every reconcile keeps the Job
list bounded without a separate cron or TTL controller, at the cost
of a delete call in the hot path when there's work to do — bounded by
how far over budget you are, and idempotent if it repeats. The
failure mode to watch is the opposite one: if pruning breaks, Jobs
accumulate quietly, so the prune Event (and eventually a metric) is
how you'd notice.

Tested: `go vet ./...` and `go test ./...` — retention rules
(newest-N, running Jobs untouched, last success survives a failure
flood, retention 0 doesn't mean delete-everything) plus fake-client
finalizer tests. Still not tested against a real cluster; envtest is
its own layer on the roadmap.
