package upgrade

import (
	api "github.com/wsq2333/curvine-operator/api/v1alpha1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"reflect"
	"sort"
	"time"
)

type Decision struct {
	Status  api.UpgradeStatus
	Execute bool
}

// Next is pure. Persist Status before executing its outbox. Re-observe after any
// write/error/restart; execution is permitted only for an unchanged outbox.
func Next(c *api.CurvineUpgrade, s Snapshot, now time.Time) Decision {
	st := c.DeepCopy().Status
	st.ObservedGeneration = c.Generation
	stop := func(reason string) Decision { st.Reason = reason; st.StableSince = nil; return Decision{Status: st} }
	if c.UID == "" || c.Spec.Plan.Validate() != nil {
		return stop("InvalidPlan")
	}
	if c.DeletionTimestamp != nil {
		return stop("DeletionRetainsMaintenance")
	}
	if c.Spec.Paused {
		return stop("UserPaused")
	}
	hash := PlanHash(c)
	if st.PlanHash != "" && st.PlanHash != hash {
		return stop("PlanChanged")
	}
	if !s.Supported {
		return stop("RuntimeUnsupported")
	}
	if s.ClusterUID != c.Spec.Plan.ClusterUID || s.OperationUID != string(c.UID) || s.PlanHash != hash || s.BatchKey != BatchKey(c) || s.Epoch == "" {
		return stop("EvidenceIdentityMismatch")
	}
	if s.At.IsZero() || now.Sub(s.At) > 30*time.Second || s.At.After(now.Add(5*time.Second)) {
		return stop("EvidenceExpired")
	}
	if !s.Compatible {
		return stop("CompatibilityUnverified")
	}
	if !s.MetadataHealthy || !s.ServiceHealthy {
		return stop("ClusterUnhealthy")
	}
	if st.Phase != "" && st.Phase != "Acquiring" && st.Phase != "Succeeded" && st.Phase != "Releasing" && st.Deadline != nil && !now.Before(st.Deadline.Time) {
		return stop("BatchDeadlineExceeded")
	}
	expected := map[string]api.UpgradeWorker{}
	for _, w := range c.Spec.Plan.Workers {
		expected[w.ID] = w
	}
	completed := map[string]bool{}
	for _, w := range st.Completed {
		old, ok := expected[w.ID]
		if !ok || completed[w.ID] || w.NodeUID != old.NodeUID || w.StorageID != old.StorageID || w.Image != c.Spec.Plan.TargetImage || w.PodUID == "" || w.PodUID == old.PodUID || w.Session == "" || w.Session == old.Session {
			return stop("InvalidProgress")
		}
		completed[w.ID] = true
		expected[w.ID] = w
	}
	batch := map[string]bool{}
	if len(st.Batch) > int(c.Spec.Plan.MaxUnavailable) {
		return stop("InvalidProgress")
	}
	for _, id := range st.Batch {
		if _, ok := expected[id]; !ok || batch[id] || completed[id] {
			return stop("InvalidProgress")
		}
		batch[id] = true
	}
	workers := map[string]Worker{}
	for _, w := range s.Workers {
		if _, ok := expected[w.Binding.ID]; !ok {
			return stop("InventoryChanged")
		}
		if _, ok := workers[w.Binding.ID]; ok {
			return stop("InventoryChanged")
		}
		workers[w.Binding.ID] = w
	}
	if len(workers) != len(expected) {
		return stop("InventoryChanged")
	}
	// Unavailable Workers must still be present in inventory with their identity.
	outsideUnavailable := 0
	for id, w := range workers {
		old := expected[id]
		if w.Binding.NodeUID != old.NodeUID || w.Binding.StorageID != old.StorageID {
			return stop("StorageIdentityChanged")
		}
		replacing := batch[id] && (st.Phase == "Restarting" || st.Phase == "Verifying" || st.Phase == "Resuming")
		if !replacing && !reflect.DeepEqual(w.Binding, old) {
			return stop("WorkerIdentityChanged")
		}
		if replacing && !reflect.DeepEqual(w.Binding, old) && (w.Binding.Image != c.Spec.Plan.TargetImage || w.Binding.PodUID == "" || w.Binding.PodUID == old.PodUID || w.Binding.Session == "" || w.Binding.Session == old.Session) {
			return stop("UnexpectedReplacement")
		}
		if !batch[id] && (!w.Ready || !w.Serving) {
			outsideUnavailable++
		}
		if completed[id] && (!w.Ready || !w.Serving || !w.Recovered || !w.CacheVerified) {
			return stop("CompletedWorkerDegraded")
		}
	}
	if outsideUnavailable+len(batch) > int(c.Spec.Plan.MaxUnavailable) {
		return stop("AvailabilityBudgetExceeded")
	}
	if st.Phase != "" && st.Phase != "Acquiring" && st.Phase != "Succeeded" && !(st.Phase == "Releasing" && s.Released && s.Owner == "") && s.Owner != string(c.UID) {
		return stop("ReservationLost")
	}
	action := func(kind string) Decision {
		st.Pending = kind
		st.Reason = "ActionPending"
		return Decision{Status: st, Execute: true}
	}
	transition := func(phase string) Decision {
		st.Phase = phase
		st.Pending = ""
		st.Reason = "Progressing"
		return Decision{Status: st}
	}
	switch st.Phase {
	case "":
		if s.Owner != "" && s.Owner != string(c.UID) {
			return stop("OperationConflict")
		}
		st.PlanHash = hash
		st.Phase = "Acquiring"
		return action("Acquire")
	case "Acquiring":
		if s.Owner == string(c.UID) {
			return transition("Selecting")
		}
		if s.Owner != "" {
			return stop("OperationConflict")
		}
		return action("Acquire")
	case "Selecting":
		if len(batch) != 0 {
			return stop("InvalidProgress")
		}
		if len(completed) == len(expected) {
			return transition("Releasing")
		}
		// A pre-existing outage consumes budget. Never exceed the configured total.
		slots := int(c.Spec.Plan.MaxUnavailable) - outsideUnavailable
		ids := []string{}
		for id, w := range workers {
			if !completed[id] && w.Ready && w.Serving {
				ids = append(ids, id)
			}
		}
		sort.Strings(ids)
		if slots <= 0 || len(ids) == 0 {
			return stop("NoSafeCandidate")
		}
		if len(ids) > slots {
			ids = ids[:slots]
		}
		st.Batch = ids
		st.BatchNumber++
		deadline := metav1.NewTime(now.Add(time.Duration(c.Spec.Plan.BatchTimeoutSeconds) * time.Second))
		st.Deadline = &deadline
		return transition("Preparing")
	case "Preparing":
		if len(batch) == 0 || st.Deadline == nil {
			return stop("InvalidProgress")
		}
		if s.Prepared && s.Coverage {
			return transition("Restarting")
		}
		return action("Prepare")
	case "Restarting":
		if len(batch) == 0 || st.Deadline == nil {
			return stop("InvalidProgress")
		}
		if !s.Prepared || !s.Coverage {
			return stop("BatchSafetyUnverified")
		}
		if !batchRecovered(c, workers) {
			return action("Restart")
		}
		st.StableSince = nil
		return transition("Verifying")
	case "Verifying":
		if len(batch) == 0 || st.Deadline == nil {
			return stop("InvalidProgress")
		}
		if !s.Prepared || !s.Coverage || !batchRecovered(c, workers) {
			return stop("RecoveryUnverified")
		}
		for _, id := range st.Batch {
			since := workers[id].RecoveredSince
			if since.IsZero() || since.After(now) || now.Sub(since) < time.Duration(c.Spec.Plan.StabilizationSeconds)*time.Second {
				return stop("RecoveryWindowUnverified")
			}
		}
		if st.StableSince == nil {
			v := metav1.NewTime(now)
			st.StableSince = &v
			st.Reason = "Stabilizing"
			return Decision{Status: st}
		}
		if st.StableSince.After(now) {
			return stop("ClockMovedBackwards")
		}
		if now.Sub(st.StableSince.Time) < time.Duration(c.Spec.Plan.StabilizationSeconds)*time.Second {
			st.Reason = "Stabilizing"
			return Decision{Status: st}
		}
		return transition("Resuming")
	case "Resuming":
		if len(batch) == 0 || st.Deadline == nil {
			return stop("InvalidProgress")
		}
		if !s.Prepared || !s.Coverage || !batchRecovered(c, workers) {
			return stop("RecoveryUnverified")
		}
		for _, id := range st.Batch {
			if !workers[id].Serving {
				return action("Resume")
			}
		}
		for _, id := range st.Batch {
			st.Completed = append(st.Completed, workers[id].Binding)
		}
		st.Batch = nil
		st.Deadline = nil
		st.StableSince = nil
		return transition("Selecting")
	case "Releasing":
		if len(batch) != 0 || len(completed) != len(expected) || outsideUnavailable != 0 {
			return stop("InvalidProgress")
		}
		if s.Released && s.Owner == "" {
			return transition("Succeeded")
		}
		return action("Release")
	case "Succeeded":
		if len(batch) != 0 || len(completed) != len(expected) {
			return stop("InvalidProgress")
		}
		st.Pending = ""
		st.Reason = "UpgradeVerified"
		return Decision{Status: st}
	default:
		return stop("InvalidProgress")
	}
}
func batchRecovered(c *api.CurvineUpgrade, workers map[string]Worker) bool {
	for _, id := range c.Status.Batch {
		w := workers[id]
		var old api.UpgradeWorker
		for _, b := range c.Spec.Plan.Workers {
			if b.ID == id {
				old = b
				break
			}
		}
		if !w.Ready || !w.Recovered || !w.CacheVerified || w.Binding.Image != c.Spec.Plan.TargetImage || w.Binding.PodUID == old.PodUID || w.Binding.Session == old.Session {
			return false
		}
	}
	return true
}
