# k8s-operator-lab

Building one real Kubernetes operator, layer by layer, as a daily learning practice.

**The operator:** `BackupSchedule` — declare *when* and *how* a workload's data is backed up; the controller creates and manages the backup Jobs, tracks status, and cleans up old runs. Think of the CRD as a calendar invite and the controller as the assistant who actually books the room, sends reminders, and cancels when plans change.

## Roadmap
- [x] Day 1: API design — `BackupSchedule` CRD types + sample manifest
- [x] Day 2: manager + reconciler skeleton, generated CRD/RBAC manifests
- [ ] Reconciler: create Jobs from schedule, owner references
- [ ] Status conditions (Ready / Degraded) + events
- [ ] Finalizer + cleanup of old backup Jobs (retention)
- [ ] Validation webhook (cron syntax, retention bounds)
- [ ] Conversion webhook v1alpha1 -> v1beta1
- [ ] envtest integration tests + CI
- [ ] Helm chart + FluxCD deployment to homelab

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
