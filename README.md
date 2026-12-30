# k8s-operator-lab

Building one real Kubernetes operator, layer by layer, as a daily learning practice.

**The operator:** `BackupSchedule` — declare *when* and *how* a workload's data is backed up; the controller creates and manages the backup Jobs, tracks status, and cleans up old runs. Think of the CRD as a calendar invite and the controller as the assistant who actually books the room, sends reminders, and cancels when plans change.

## Roadmap
- [x] Day 1: API design — `BackupSchedule` CRD types + sample manifest
- [x] Day 2: manager + reconciler skeleton, generated CRD/RBAC manifests
- [x] Day 3: reconciler creates Jobs from schedule, owner references
- [x] Day 4: status conditions (Ready / Degraded) + events
- [x] Day 5: finalizer + cleanup of old backup Jobs (retention)
- [x] Day 6: validation webhook (cron syntax, retention bounds)
- [x] Day 7: Prometheus metrics (Jobs created/pruned, invalid specs)
- [x] Day 8: v1beta1 types + lossless conversion (hub/spoke)
- [x] Day 9: serve v1beta1 + conversion webhook (storage still v1alpha1)
- [ ] Flip storage version to v1beta1, migrate stored objects
- [ ] envtest integration tests + CI
- [ ] Helm chart + Argo CD deployment to homelab

## Layout
- `api/v1alpha1/` — CRD types (storage version, for now) + conversion to the hub
- `api/v1beta1/` — the hub version: grouped spec, `paused` not `suspend`, served since Day 9
- `config/samples/` — example manifests
- `cmd/` — manager entrypoint (cache, leader election, probes)
- `internal/controller/` — reconciler
- `internal/webhook/` — validating admission webhook (rules + adapter)
- `internal/controller/metrics.go` — fleet counters behind a small interface
- `config/crd/bases/`, `config/rbac/`, `config/webhook/` — generated manifests, checked in for GitOps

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

## Day 6: say no at the door

**Analogy:** a bouncer with a checklist, standing where the calendar
invites come in. Until now a broken invite got accepted, filed, and
only failed later when the assistant tried to act on it — that's the
`Degraded` condition from Day 4. The webhook moves the "no" to apply
time, while the person who typed the typo is still looking at the
terminal.

**Code:** `internal/webhook/validation.go` is the rules, as a plain
function over the spec: cron parses, retention within 1–90, image
present and space-free, target kind/name set, no empty args. It
returns every problem at once with field paths (`spec.schedule`,
`spec.args[1]`), so one `kubectl apply` fixes everything instead of
one field per round-trip. `backupschedule_webhook.go` is the thin
adapter that speaks admission — create and spec-changing updates get
validated, delete never does. The manager serves it by default
(`--enable-webhooks`); `config/webhook/manifests.yaml` is the
ValidatingWebhookConfiguration that points the API server at it, with
the service namespace and CA bundle as placeholders until the Helm +
cert-manager layer fills them in. Until then the code runs but nothing
calls it, and a bad spec still lands as `Degraded` — sequencing, not
an oversight.

Decisions worth stealing:

- **Same cron parser as the reconciler.** `cron.ParseStandard` in both
  places, so admission and the controller can't disagree about what's
  valid. That means `@daily` works, because the reconciler would run
  it. Two parsers would eventually drift, and the failure mode is
  awful: objects that apply cleanly and sit broken forever.
- **Parses isn't enough — it has to fire.** `0 0 31 2 *` is February
  31st. Valid syntax, never runs, backup silently doesn't exist. The
  check asks the parser for the next fire time and rejects a zero
  answer. This is the class of bug only a webhook (or CEL with real
  effort) can catch; the CRD schema can't.
- **Warn on silly, reject on broken.** A schedule firing every minute
  is probably a typo, but maybe it's a tiny thing backed up often.
  Admission warnings exist for exactly this: it applies, and kubectl
  prints the raised eyebrow. Anything under a 15-minute gap warns.
- **Never trap an object.** If the spec didn't change, the update
  passes untouched — labels, finalizer add/remove, all of it. An
  object created before the webhook with a bad spec must still be
  deletable and fixable, not wedged. Delete is never validated at
  all. And status writes don't even match the webhook rules
  (`backupschedules/status` is a different resource), so the
  controller keeps reporting while the webhook is down.
- **Rules and adapter stay separate.** The rules take a spec and a
  clock and return field errors; no AdmissionReview faking in tests.
  The adapter is thirty lines of translation. When the conversion
  webhook lands, it reuses the same rules instead of growing a second
  copy.

**When to use / when not to:** a webhook earns its keep when validity
needs real logic — parsing, cross-field rules, "does this ever fire".
For plain bounds and lengths, CRD schema validation (or CEL rules in
the CRD) is cheaper: no server to run, no certs to rotate, no new way
for writes to fail. Retention bounds are in both here on purpose, but
if that were the only rule, the webhook wouldn't exist.

**Production trade-off:** `failurePolicy: Fail` means a broken webhook
deployment blocks spec edits until it's fixed. That's the honest
price of fail-closed validation — the alternative, `Ignore`, quietly
accepts garbage exactly when something's already wrong. It also means
the webhook is now on the write path's critical path: it has to be
fast, boring, and up before anyone applies anything, which is why the
rules do no I/O. No lookups, no client calls, just the spec in hand.

Tested: `gofmt`, `go vet ./...`, `go test ./...` — table-driven rule
tests (never-firing cron, bounds, empty args, everything-wrong-at-once)
plus adapter tests for create, spec-changing update, metadata-only
update on a broken object, and delete. Not tested against a real API
server yet; that needs certs and envtest, both still on the roadmap.

## Day 7: count the fleet, not the schedule

**Analogy:** a bus depot's whiteboard. Conditions and Events are the
notes on one bus — "route 12 is late, driver called in sick". Metrics
are the tally at the top of the board: buses dispatched today, buses
retired, routes that couldn't run. You don't write every bus's number
in the tally; you count. The tally is how you notice "dispatches
dropped by half since Tuesday" without reading every note.

**Code:** `internal/controller/metrics.go` defines a three-method
`Metrics` interface — `JobCreated`, `JobsPruned(n)`, `InvalidSchedule`
— and a Prometheus implementation registering
`backupschedule_jobs_created_total`, `backupschedule_jobs_pruned_total`
and `backupschedule_invalid_schedule_total` on controller-runtime's
registry, so they land on the same `/metrics` endpoint as the built-in
reconcile metrics. The reconciler calls the interface; nil means noop,
same as the Event recorder. Registration happens explicitly in `main`
before the controller starts, not in an `init()`.

Decisions worth stealing:

- **No schedule name or namespace labels.** Every label value is a new
  time series, and schedule names are unbounded user input. A few
  hundred schedules turns into a cardinality bill and a slow
  Prometheus. Per-schedule questions already have answers: conditions
  for state, Events for history. Metrics are for fleet questions —
  creation rate, pruning keeping up, invalid specs spiking after a
  deploy.
- **Count transitions, not reconciles.** A broken cron reconciles on
  every resync. Counting each look would make
  `invalid_schedule_total` mean "resync frequency times broken
  schedules". It increments only when the Degraded condition flips to
  `InvalidSchedule`, the same trigger as the Warning Event — and a
  test pins that two reconciles count once.
- **The interface earns its place.** Tests assert counting with a fake
  recorder instead of scraping a registry, and the reconciler doesn't
  import Prometheus. But it's three methods, not a metrics framework —
  the day a second backend shows up, it can grow.
- **Duplicate registration fails at startup.** Two recorders on one
  registry would double-count silently. `main` exits instead. Running
  with quietly wrong numbers is worse than not running; dashboards
  people trust are the whole product here.
- **Metric names are API.** The `_total` suffix and subsystem prefix
  follow Prometheus convention, and renaming later breaks every alert
  and dashboard referencing them — same rule as condition reasons from
  Day 4.

**When to use / when not to:** counters like these suit anything with a
rate worth alerting on — creations stopping, errors spiking. They are
the wrong tool for "when did schedule X last succeed": that's status,
already written, queryable per object. A gauge per schedule is how
operators end up as the top cardinality offender in someone else's
Prometheus.

**Production trade-off:** three counters won't tell you a backup is
*late*, only that creations stopped fleet-wide. The alert that
actually matters — a schedule whose last success is older than its
period plus slack — needs either a per-schedule gauge (cardinality,
see above) or an external check reading status conditions, e.g. a
kube-state-metrics custom resource state config. That's a deliberate
next layer, not something to smuggle into a label.

Tested: `gofmt`, `go vet ./...`, `go test ./...` — counter values
through a fresh registry, duplicate registration failing, noop safety,
and the transition-only counting rule against the fake client. Not
scraped by a real Prometheus yet; that arrives with the Helm chart.

## Day 8: a second version, without losing anything

**Analogy:** reprinting a form with the boxes rearranged. The new form
groups "what runs" and "how long we keep it" into their own sections,
and renames a confusing checkbox. Every answer on the old form still
has a box on the new one — and someone has to prove that, field by
field, before the new form goes out.

**Code:** `api/v1beta1/` is the hub version. `image`/`args` group under
`spec.backup`, the bare `retention: 14` becomes
`spec.retention.keepLast: 14`, and `suspend` becomes `paused`.
`api/v1alpha1/conversion.go` implements controller-runtime's
`Convertible` interface (`ConvertTo`/`ConvertFrom` the hub), copying
spec, status and metadata. DeepCopy for the new package came from
`make generate`, same pinned controller-gen as everything else.

Decisions worth stealing:

- **Hub and spoke, not pairwise.** With two versions it hardly matters.
  With four, pairwise conversion is twelve functions that all drift;
  hub/spoke is six, and every path goes through the one shape you'd
  design today. The hub should be that shape, not the oldest version
  still sitting in etcd.
- **Lossless or it's a bug.** Conversion that silently drops a field
  doesn't error — the user just finds their retention changed after an
  upgrade. So the round-trip test compares the whole object, status
  and metadata included. The day a field exists in only one version,
  it needs a stash (usually an annotation) and this test is where
  that gets proven.
- **Status converts too.** Conditions vanishing on a version bump
  looks exactly like the operator forgetting everything it knew.
  Cheap to copy, expensive to debug if you don't.
- **No aliasing.** Converted slices and label maps are copies, and a
  test mutates the converted object to prove the original doesn't
  move. Conversion runs in the API server's request path; shared
  backing arrays there are a race waiting for a busy day.
- **Types first, webhook later.** This PR does not register a
  conversion webhook or touch the CRD's storage version. v1alpha1 is
  still what's stored. Splitting it this way means the risky part —
  flipping storage and migrating stored objects — gets its own diff
  with the conversion already tested.

**When to use / when not to:** add a version when the shape itself is
wrong — flat fields that should group, a name users keep misreading.
Don't bump a version to add an optional field; that's what optional
fields are for, and every version you serve is a version you convert,
test and eventually migrate people off.

**Production trade-off:** serving two versions doubles the surface
every future change has to think about until v1alpha1 can be dropped,
and dropping it means waiting until no stored objects remain at that
version — a migration job, not a delete key. That's the real price of
renaming `suspend`, and it's only worth paying before the API has
users you can't coordinate with.

Tested: `make generate` (pinned controller-gen v0.22.0), `gofmt`,
`go vet ./...`, `go test ./...` — round-trip losslessness, no-aliasing
and empty-object conversion, plus the existing controller and webhook
suites. Not tested: an actual conversion webhook against a real API
server. That needs the CRD to serve both versions, which is the next
layer.

## Day 9: serve the new version, store the old one

**Analogy:** a bank that starts accepting the new form at the counter
while the vault still files the old one. Every new-form deposit gets
transcribed into the old format before it's filed, and every
withdrawal gets transcribed back. If the transcription is wrong, you
find out while the vault format hasn't changed yet — the cheap time
to find out.

**Code:** the CRD now serves both versions. v1beta1 is
`served: true, storage: false`; v1alpha1 keeps `storage: true`
(`+kubebuilder:storageversion` on the type, so regeneration agrees).
`spec.conversion` points at the manager's `/convert` endpoint, which
controller-runtime registers once both versions are in the scheme and
it can see the hub/spoke pair from Day 8 — `cmd/main.go` now adds
v1beta1 to the scheme, and that one line is load-bearing. There's
also a second validating webhook for v1beta1, reusing the same rules
with field paths rewritten to the v1beta1 spelling
(`spec.backup.image`, `spec.retention.keepLast`).

Decisions worth stealing:

- **Served, hub and storage are three different switches.** Served
  is what clients may ask for. Hub is the Go type conversion passes
  through. Storage is the one version written to etcd. They usually
  end up aligned, but moving them one at a time is how you avoid a
  flag day: today only "served" moved.
- **A second served version is a second front door.** With only the
  v1alpha1 validator registered, applying a broken v1beta1 manifest
  would skip every rule from Day 6. Serving a version means
  validating it, with errors naming the fields in *that* version's
  manifest — `spec.image` in a v1beta1 error sends the user hunting
  for a field they never typed.
- **Conversion has no Ignore.** A validating webhook can be
  `failurePolicy: Ignore` if you're feeling brave. Conversion can't:
  if `/convert` is unreachable, cross-version reads and writes fail
  with a 500 from the API server. The manager just became part of
  the read path for this resource, which raises the bar on its
  availability — replicas and a PDB stop being nice-to-haves the
  day the Helm chart lands.
- **`strategy: None` would have been a lie.** None means "same shape,
  different label" and the API server just relabels. Our shapes
  genuinely differ, so None would serve v1alpha1-shaped objects
  claiming to be v1beta1. Webhook conversion is the only honest
  option once fields move.
- **Retention defaults in both spellings.** v1beta1's `retention` is
  optional as a whole with a `{"keepLast": 7}` CRD default, matching
  v1alpha1's bare `retention: 7`. Without that, the new version
  would be stricter than the old one for no reason anyone chose.

**When to use / when not to:** serve the new version before flipping
storage whenever the API has users you can't coordinate with — it
lets clients migrate at their own pace while conversion traffic
proves itself. If it's still just you and a homelab, this staging
is ceremony; flip storage in the same change and move on. The
ceremony is the lesson here, not a rule.

**Production trade-off:** until storage flips, every v1beta1 write
converts down and every read converts up, so the webhook is on the
hot path for the new version and a conversion bug corrupts intent
silently in both directions. That's still the right order — the
alternative is flipping storage first and discovering the bug with
the stored objects already in the new shape and no clean way back.

Tested: `gofmt`, `go vet ./...`, `go test ./...` — new v1beta1
validator tests (same broken spec rejected with v1beta1 field paths,
metadata-only update passes, delete never blocks) plus the existing
suites. `make manifests` run in a scratch copy with the pinned
controller-gen v0.22.0 confirmed the generated CRD agrees on
served/storage, required fields and the retention default; the
checked-in CRD keeps its condensed form and the conversion block is
hand-maintained, since controller-gen doesn't emit it. Not tested
against a real API server — that still needs certs and envtest, and
until the webhook Service and CA bundle are real, applying this CRD
as-is would break cross-version reads. Sequencing, again: the code
and manifests are ready together, the deployment layer fills in the
placeholders.

## Status: paused here (30 Dec 2026)

Nine days in, this is where the operator stops for now. What exists
is a working `BackupSchedule` controller built one layer at a time:
API design, the reconcile loop, deterministic Job creation, status
conditions and events, finalizer plus retention, a validating
webhook, Prometheus metrics, and a second served version (v1beta1)
with lossless conversion while v1alpha1 stays the storage version.

The lessons that stuck are the sequencing ones. Idempotency came
from deterministic names, not locks. Status had to be written only
on change or the controller hot-looped against itself. Serving a
new version turned out to be three separate switches — served, hub,
storage — and moving them one at a time is what keeps an API change
boring. Every layer also showed up in the RBAC diff, which is a
decent way to review an operator: if the permissions do not match
the story, the story is wrong.

If this resumes, the order is already set:

1. Flip the storage version to v1beta1 and migrate stored objects.
2. envtest integration tests against a real API server, plus CI.
3. Helm chart, then deploy to the homelab with Argo CD and let it
   back up something real.

Honest limits as it stands: unit and fake-client tests only, no
real cluster yet, and the webhook and conversion endpoints need
real certificates and a Service before the CRD is safe to apply
anywhere. That is the next layer's job, whenever it happens.
