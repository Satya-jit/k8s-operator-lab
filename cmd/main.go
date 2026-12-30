// Command manager runs the BackupSchedule controller.
//
// Analogy: the manager is the building's front desk — it owns the shared
// infrastructure (cache, client, leader election, health probes, metrics)
// and hands each controller a room. Controllers never build their own
// client or cache; sharing one cache is what keeps a fleet of operators
// from each hammering the API server with duplicate watches.
package main

import (
	"flag"
	"os"

	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	backupv1alpha1 "github.com/Satya-jit/k8s-operator-lab/api/v1alpha1"
	backupv1beta1 "github.com/Satya-jit/k8s-operator-lab/api/v1beta1"
	"github.com/Satya-jit/k8s-operator-lab/internal/controller"
	"github.com/Satya-jit/k8s-operator-lab/internal/webhook"
)

var scheme = runtime.NewScheme()

func init() {
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(backupv1alpha1.AddToScheme(scheme))
	// Both versions in one scheme is what lets controller-runtime
	// find the hub/spoke pair and register /convert. Leave v1beta1
	// out and the conversion webhook silently never registers.
	utilruntime.Must(backupv1beta1.AddToScheme(scheme))
}

func main() {
	var metricsAddr, probeAddr string
	var leaderElect, enableWebhooks bool
	flag.StringVar(&metricsAddr, "metrics-bind-address", ":8080", "address the metrics endpoint binds to")
	flag.StringVar(&probeAddr, "health-probe-bind-address", ":8081", "address the probe endpoint binds to")
	flag.BoolVar(&leaderElect, "leader-elect", false,
		"enable leader election so only one replica reconciles; required in production, off for local kind runs")
	// Defaults on, and that's deliberate: a validation webhook that
	// silently isn't running is worse than one that fails to start.
	// The webhook server needs TLS certs (cert-manager in a cluster);
	// for a local run without them, pass --enable-webhooks=false and
	// know that bad specs will only surface as Degraded conditions.
	flag.BoolVar(&enableWebhooks, "enable-webhooks", true,
		"serve the validating and conversion webhooks; needs TLS certs, disable only for local runs")
	flag.Parse()

	ctrl.SetLogger(zap.New(zap.UseDevMode(true)))
	setupLog := ctrl.Log.WithName("setup")

	mgr, err := ctrl.NewManager(ctrl.GetConfigOrDie(), ctrl.Options{
		Scheme:                 scheme,
		Metrics:                metricsserver.Options{BindAddress: metricsAddr},
		HealthProbeBindAddress: probeAddr,
		LeaderElection:         leaderElect,
		LeaderElectionID:       "backupschedule.backup.platform.dev",
	})
	if err != nil {
		setupLog.Error(err, "unable to create manager")
		os.Exit(1)
	}

	// Register before the controller starts reconciling, so the
	// first Job created is counted. Failing here is right: running
	// with silently missing metrics is worse than not running.
	recorder, err := controller.DefaultMetrics()
	if err != nil {
		setupLog.Error(err, "unable to register metrics")
		os.Exit(1)
	}

	if err := (&controller.BackupScheduleReconciler{
		Client:   mgr.GetClient(),
		Scheme:   mgr.GetScheme(),
		Recorder: mgr.GetEventRecorderFor("backupschedule-controller"),
		Metrics:  recorder,
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", "BackupSchedule")
		os.Exit(1)
	}

	if enableWebhooks {
		// One validator per served version. Registering only
		// v1alpha1 would leave v1beta1 as a way around every rule
		// in validation.go, which is worse than no webhook at all:
		// it looks covered. The first SetupWithManager also
		// registers /convert, because both versions are in the
		// scheme and one of them is the hub.
		if err := (&webhook.BackupScheduleValidator{}).SetupWithManager(mgr); err != nil {
			setupLog.Error(err, "unable to set up webhook", "webhook", "BackupSchedule v1alpha1")
			os.Exit(1)
		}
		if err := (&webhook.BackupScheduleValidatorV1Beta1{}).SetupWithManager(mgr); err != nil {
			setupLog.Error(err, "unable to set up webhook", "webhook", "BackupSchedule v1beta1")
			os.Exit(1)
		}
	}

	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		setupLog.Error(err, "unable to set up health check")
		os.Exit(1)
	}
	if err := mgr.AddReadyzCheck("readyz", healthz.Ping); err != nil {
		setupLog.Error(err, "unable to set up ready check")
		os.Exit(1)
	}

	setupLog.Info("starting manager")
	if err := mgr.Start(ctrl.SetupSignalHandler()); err != nil {
		setupLog.Error(err, "manager exited with error")
		os.Exit(1)
	}
}
