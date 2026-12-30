package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// BackupScheduleSpec defines the desired backup behaviour for a workload.
// Analogy: the spec is the calendar invite (when, what, how long to keep
// records); the controller is the assistant who makes it happen.
type BackupScheduleSpec struct {
	// Schedule is a standard 5-field cron expression, e.g. "0 2 * * *".
	// +kubebuilder:validation:MinLength=9
	Schedule string `json:"schedule"`

	// Target identifies the workload whose data is backed up.
	Target BackupTarget `json:"target"`

	// Image is the backup tool image the Job runs. Deliberately just an
	// image + args, not a full PodSpec: the operator owns resources,
	// restart policy and env, so every backup runs the same shape and
	// the CRD stays reviewable. A template field can come later if a
	// real use case (sidecars, volumes) demands it.
	// +kubebuilder:validation:MinLength=1
	Image string `json:"image"`

	// Args are passed to the backup image. Target kind/name and the
	// scheduled time arrive as env vars (TARGET_KIND, TARGET_NAME,
	// SCHEDULED_TIME), so args stay static per schedule.
	// +optional
	Args []string `json:"args,omitempty"`

	// Retention is how many completed backup runs to keep. Older Jobs and
	// their artefacts are pruned by the controller.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=90
	// +kubebuilder:default=7
	Retention int32 `json:"retention,omitempty"`

	// Suspend pauses scheduling without deleting the object.
	// +optional
	Suspend bool `json:"suspend,omitempty"`
}

type BackupTarget struct {
	// Kind of the target workload, e.g. Deployment or StatefulSet.
	Kind string `json:"kind"`
	// Name of the target workload in the same namespace.
	Name string `json:"name"`
}

// Retention bounds. The kubebuilder markers on Spec.Retention say the
// same numbers for the CRD schema — markers can't reference constants,
// so change both together. The webhook checks against these.
const (
	MinRetention = 1
	MaxRetention = 90
)

// FinalizerName holds the BackupSchedule around until the controller
// has deleted its Jobs itself. The name is API too: renaming it strands
// every object carrying the old one.
const FinalizerName = "backup.platform.dev/finalizer"

// Condition types and reasons. Reasons are part of the API: dashboards and
// alerts match on them, so treat a rename like a breaking change.
const (
	// ConditionReady: the next backup will happen without human help.
	ConditionReady = "Ready"
	// ConditionDegraded: something is already wrong and worth a look.
	ConditionDegraded = "Degraded"

	ReasonScheduleActive  = "ScheduleActive"
	ReasonSuspended       = "Suspended"
	ReasonInvalidSchedule = "InvalidSchedule"
	ReasonBackupFailed    = "BackupFailed"
)

// BackupScheduleStatus is written only by the controller.
type BackupScheduleStatus struct {
	// LastSuccessfulTime is when the last backup Job completed.
	// +optional
	LastSuccessfulTime *metav1.Time `json:"lastSuccessfulTime,omitempty"`

	// NextScheduleTime is the next planned run.
	// +optional
	NextScheduleTime *metav1.Time `json:"nextScheduleTime,omitempty"`

	// ActiveJobs lists currently running backup Jobs.
	// +optional
	ActiveJobs []string `json:"activeJobs,omitempty"`

	// Conditions follow the standard metav1.Condition pattern
	// (Ready, Progressing, Degraded).
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:storageversion
// +kubebuilder:printcolumn:name="Schedule",type=string,JSONPath=`.spec.schedule`
// +kubebuilder:printcolumn:name="Last Success",type=date,JSONPath=`.status.lastSuccessfulTime`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`

// BackupSchedule is the Schema for the backupschedules API.
type BackupSchedule struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   BackupScheduleSpec   `json:"spec,omitempty"`
	Status BackupScheduleStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// BackupScheduleList contains a list of BackupSchedule.
type BackupScheduleList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []BackupSchedule `json:"items"`
}
