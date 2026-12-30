package v1beta1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// BackupScheduleSpec is the v1beta1 shape. Same information as v1alpha1,
// grouped the way people actually talk about it: what runs (Backup), how
// much history stays (Retention), and whether it's on (Paused, which reads
// better than Suspend in a manifest someone is debugging at 2am).
type BackupScheduleSpec struct {
	// Schedule is a standard 5-field cron expression, e.g. "0 2 * * *".
	// +kubebuilder:validation:MinLength=9
	Schedule string `json:"schedule"`

	// Target identifies the workload whose data is backed up.
	Target BackupTarget `json:"target"`

	// Backup is the tool that runs.
	Backup BackupConfig `json:"backup"`

	// Retention is how much history to keep. Optional as a whole:
	// leave it out and the default below fills it in, same as
	// v1alpha1's bare retention defaulting to 7.
	// +optional
	// +kubebuilder:default={"keepLast":7}
	Retention RetentionPolicy `json:"retention,omitempty"`

	// Paused stops new runs without deleting the object.
	// +optional
	Paused bool `json:"paused,omitempty"`
}

type BackupTarget struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
}

type BackupConfig struct {
	// +kubebuilder:validation:MinLength=1
	Image string `json:"image"`

	// +optional
	Args []string `json:"args,omitempty"`
}

type RetentionPolicy struct {
	// KeepLast is how many completed runs to keep. A struct, not a bare
	// int, so "keep everything newer than 30d" can arrive later as a
	// sibling field instead of a second breaking change.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=90
	// +kubebuilder:default=7
	KeepLast int32 `json:"keepLast,omitempty"`
}

// BackupScheduleStatus mirrors v1alpha1 for now. Status converts too, and
// pretending it doesn't is how conditions vanish on a version bump.
type BackupScheduleStatus struct {
	// +optional
	LastSuccessfulTime *metav1.Time `json:"lastSuccessfulTime,omitempty"`

	// +optional
	NextScheduleTime *metav1.Time `json:"nextScheduleTime,omitempty"`

	// +optional
	ActiveJobs []string `json:"activeJobs,omitempty"`

	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// Hub marks v1beta1 as the version every other version converts through.
// One hub means n-1 conversion pairs instead of n-squared, and the hub
// should be the version you'd design today, not the oldest one still
// lying around in etcd.
func (*BackupSchedule) Hub() {}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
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
