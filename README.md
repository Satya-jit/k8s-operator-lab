# k8s-operator-lab

Building one real Kubernetes operator, layer by layer, as a daily learning practice.

**The operator:** `BackupSchedule` — declare *when* and *how* a workload's data is backed up; the controller creates and manages the backup Jobs, tracks status, and cleans up old runs. Think of the CRD as a calendar invite and the controller as the assistant who actually books the room, sends reminders, and cancels when plans change.

## Roadmap
- [x] Day 1: API design — `BackupSchedule` CRD types + sample manifest
- [ ] Kubebuilder scaffold + generated CRD manifests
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
- `internal/controller/` — reconciler (from Day 2)
