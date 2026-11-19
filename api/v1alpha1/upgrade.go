package v1alpha1

import (
	"fmt"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// CurvineUpgrade records a Worker-only upgrade. A verified runtime adapter is
// required; a CR is never evidence that its requested operation is safe.
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Namespaced,shortName=cvupgrade
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=".status.phase"
type CurvineUpgrade struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Spec              UpgradeSpec `json:"spec"`
	// +optional
	Status UpgradeStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true
type CurvineUpgradeList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []CurvineUpgrade `json:"items"`
}

// +kubebuilder:validation:XValidation:rule="self.plan == oldSelf.plan",message="upgrade plan is immutable"
type UpgradeSpec struct {
	Plan UpgradePlan `json:"plan"`
	// Pause retains in-flight maintenance and reservations; it is not rollback.
	// +optional
	Paused bool `json:"paused,omitempty"`
}

// +kubebuilder:validation:XValidation:rule="self.maxUnavailable < size(self.workers)",message="at least one Worker must remain outside the batch"
// +kubebuilder:validation:XValidation:rule="self.batchTimeoutSeconds > self.stabilizationSeconds",message="batch timeout must exceed stabilization"
type UpgradePlan struct {
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=128
	ClusterUID string `json:"clusterUID"`
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=128
	RuntimeContract string `json:"runtimeContract"`
	// +kubebuilder:validation:MaxLength=327
	// +kubebuilder:validation:Pattern="^.+@sha256:[a-f0-9]{64}$"
	TargetImage string `json:"targetImage"`
	// Only cache-replica availability is accepted. Origin fallback needs a separate contract.
	// +kubebuilder:validation:Enum=CacheReplicaRequired
	AvailabilityMode string `json:"availabilityMode"`
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=32
	MaxUnavailable int32 `json:"maxUnavailable"`
	// +kubebuilder:validation:Minimum=30
	// +kubebuilder:validation:Maximum=3600
	StabilizationSeconds int32 `json:"stabilizationSeconds"`
	// Fixed per-batch deadline, including stabilization and retries.
	// +kubebuilder:validation:Minimum=60
	// +kubebuilder:validation:Maximum=86400
	BatchTimeoutSeconds int32 `json:"batchTimeoutSeconds"`
	// +kubebuilder:validation:MinItems=2
	// +kubebuilder:validation:MaxItems=1000
	// +listType=map
	// +listMapKey=id
	Workers []UpgradeWorker `json:"workers"`
}
type UpgradeWorker struct {
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=128
	ID string `json:"id"`
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=128
	PodUID string `json:"podUID"`
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=128
	NodeUID string `json:"nodeUID"`
	// StorageID must bind persistent devices/PVC UIDs, paths, layout and config.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=128
	StorageID string `json:"storageID"`
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=128
	Session string `json:"session"`
	// +kubebuilder:validation:MaxLength=327
	// +kubebuilder:validation:Pattern="^.+@sha256:[a-f0-9]{64}$"
	Image string `json:"image"`
}
type UpgradeStatus struct {
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
	// +optional
	Phase string `json:"phase,omitempty"`
	// +optional
	Reason string `json:"reason,omitempty"`
	// +optional
	// +kubebuilder:validation:MaxLength=64
	PlanHash string `json:"planHash,omitempty"`
	// +optional
	BatchNumber int32 `json:"batchNumber,omitempty"`
	// +optional
	// +kubebuilder:validation:MaxItems=32
	// +listType=set
	Batch []string `json:"batch,omitempty"`
	// +optional
	// +kubebuilder:validation:MaxItems=1000
	// +listType=map
	// +listMapKey=id
	Completed []UpgradeWorker `json:"completed,omitempty"`
	// Pending is a durable outbox. Retries use the same operation/batch/action key.
	// +optional
	Pending string `json:"pending,omitempty"`
	// +optional
	Deadline *metav1.Time `json:"deadline,omitempty"`
	// +optional
	StableSince *metav1.Time `json:"stableSince,omitempty"`
}

func (p UpgradePlan) Validate() error {
	if p.ClusterUID == "" || p.RuntimeContract == "" || !validPinnedImage(p.TargetImage) || p.AvailabilityMode != "CacheReplicaRequired" || len(p.Workers) < 2 || len(p.Workers) > 1000 || p.MaxUnavailable < 1 || p.MaxUnavailable > 32 || int(p.MaxUnavailable) >= len(p.Workers) || p.StabilizationSeconds < 30 || p.StabilizationSeconds > 3600 || p.BatchTimeoutSeconds <= p.StabilizationSeconds || p.BatchTimeoutSeconds > 86400 || p.BatchTimeoutSeconds < 60 {
		return fmt.Errorf("invalid upgrade plan")
	}
	ids, pods := map[string]bool{}, map[string]bool{}
	for _, w := range p.Workers {
		if w.ID == "" || w.PodUID == "" || w.NodeUID == "" || w.StorageID == "" || w.Session == "" || !validPinnedImage(w.Image) || w.Image == p.TargetImage || ids[w.ID] || pods[w.PodUID] {
			return fmt.Errorf("invalid or duplicate worker binding")
		}
		ids[w.ID] = true
		pods[w.PodUID] = true
	}
	return nil
}
