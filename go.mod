module github.com/Satya-jit/k8s-operator-lab

// Pins follow the current Kubebuilder scaffold line: controller-runtime
// v0.25.x is built against k8s.io v0.37.x and needs Go 1.26+. The k8s.io
// libraries move as a set, one minor per Kubernetes release — bump them
// together with controller-runtime, never one at a time, or it won't compile.
// Run `go mod tidy` after cloning to generate go.sum.
go 1.26

require (
	github.com/robfig/cron/v3 v3.0.1
	k8s.io/api v0.37.3
	k8s.io/apimachinery v0.37.3
	k8s.io/client-go v0.37.3
	sigs.k8s.io/controller-runtime v0.25.3
)
