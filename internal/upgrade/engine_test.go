package upgrade

import (
	"encoding/json"
	"fmt"
	api "github.com/wsq2333/curvine-operator/api/v1alpha1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"reflect"
	"strings"
	"testing"
	"time"
)

func fixture(n int) (*api.CurvineUpgrade, Snapshot, time.Time) {
	now := time.Date(2026, 11, 19, 0, 0, 0, 0, time.UTC)
	c := &api.CurvineUpgrade{ObjectMeta: metav1.ObjectMeta{Name: "upgrade", Namespace: "test", UID: "operation", Generation: 1}, Spec: api.UpgradeSpec{Plan: api.UpgradePlan{ClusterUID: "cluster", RuntimeContract: "test-only", TargetImage: "repo@sha256:" + strings.Repeat("b", 64), AvailabilityMode: "CacheReplicaRequired", MaxUnavailable: 2, StabilizationSeconds: 30, BatchTimeoutSeconds: 300}}}
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("w%02d", i)
		c.Spec.Plan.Workers = append(c.Spec.Plan.Workers, api.UpgradeWorker{ID: id, PodUID: id + "-pod", Session: id + "-session", NodeUID: id + "-node", StorageID: id + "-disk", Image: "repo@sha256:" + strings.Repeat("a", 64)})
	}
	s := Snapshot{Supported: true, ClusterUID: "cluster", OperationUID: "operation", PlanHash: PlanHash(c), BatchKey: BatchKey(c), Epoch: "leader-1", At: now, Compatible: true, MetadataHealthy: true, ServiceHealthy: true}
	for _, w := range c.Spec.Plan.Workers {
		s.Workers = append(s.Workers, Worker{Binding: w, Ready: true, Serving: true, Recovered: true, CacheVerified: true, RecoveredSince: now.Add(-time.Minute)})
	}
	return c, s, now
}
func roundTrip(t *testing.T, c *api.CurvineUpgrade) {
	t.Helper()
	b, e := json.Marshal(c)
	if e != nil {
		t.Fatal(e)
	}
	if e = json.Unmarshal(b, c); e != nil {
		t.Fatal(e)
	}
}
func TestTenWorkersTwoAtATimeRecoverAfterEveryStep(t *testing.T) {
	c, s, now := fixture(10)
	actions := map[string]int{}
	maxOffline := 0
	for i := 0; i < 150; i++ {
		s.At = now
		s.BatchKey = BatchKey(c)
		before := c.DeepCopy()
		d := Next(c, s, now)
		if !reflect.DeepEqual(before, c) {
			t.Fatal("planner mutated input")
		}
		if !reflect.DeepEqual(c.Status, d.Status) {
			if d.Status.Phase == "Preparing" && c.Status.Phase == "Selecting" {
				s.Prepared = false
				s.Coverage = false
			}
			c.Status = d.Status
			roundTrip(t, c)
			continue
		}
		if d.Execute {
			key := ActionKey(c)
			actions[key]++
			switch c.Status.Pending {
			case "Acquire":
				s.Owner = string(c.UID)
			case "Prepare":
				s.Prepared = true
				s.Coverage = true
			case "Restart":
				offline := 0
				for _, id := range c.Status.Batch {
					for k := range s.Workers {
						w := &s.Workers[k]
						if w.Binding.ID == id {
							offline++
							w.Binding.PodUID += "-new"
							w.Binding.Session += "-new"
							w.Binding.Image = c.Spec.Plan.TargetImage
							w.Serving = false
							w.RecoveredSince = now
						}
					}
				}
				if offline > maxOffline {
					maxOffline = offline
				}
			case "Resume":
				for k := range s.Workers {
					s.Workers[k].Serving = true
				}
			case "Release":
				s.Owner = ""
				s.Released = true
			default:
				t.Fatal(c.Status.Pending)
			}
			// Simulate a successful effect whose response was lost: no status advance.
			roundTrip(t, c)
		} else if c.Status.Phase == "Verifying" {
			now = now.Add(31 * time.Second)
		} else if c.Status.Phase == "Succeeded" {
			if len(c.Status.Completed) != 10 || maxOffline != 2 {
				t.Fatal(c.Status, maxOffline)
			}
			for _, w := range s.Workers {
				if !w.Serving || w.Binding.Image != c.Spec.Plan.TargetImage {
					t.Fatal(w)
				}
			}
			if len(actions) != 17 {
				t.Fatalf("unexpected operation count %d", len(actions))
			}
			return
		} else {
			t.Fatalf("stuck: %+v", d)
		}
	}
	t.Fatal("did not converge")
}
func preparing(c *api.CurvineUpgrade, s *Snapshot, now time.Time) {
	c.Status = api.UpgradeStatus{PlanHash: PlanHash(c), Phase: "Restarting", Batch: []string{"w00", "w01"}, BatchNumber: 1, Deadline: ptrTime(now.Add(5 * time.Minute))}
	s.Owner = string(c.UID)
	s.BatchKey = BatchKey(c)
	s.Prepared = true
	s.Coverage = true
}
func ptrTime(t time.Time) *metav1.Time { v := metav1.NewTime(t); return &v }
func TestUnsafeEvidenceNeverExecutes(t *testing.T) {
	cases := []struct {
		name, reason string
		mutate       func(*api.CurvineUpgrade, *Snapshot, time.Time)
	}{
		{"unsupported", "RuntimeUnsupported", func(c *api.CurvineUpgrade, s *Snapshot, n time.Time) { s.Supported = false }},
		{"stale", "EvidenceExpired", func(c *api.CurvineUpgrade, s *Snapshot, n time.Time) { s.At = n.Add(-31 * time.Second) }},
		{"future", "EvidenceExpired", func(c *api.CurvineUpgrade, s *Snapshot, n time.Time) { s.At = n.Add(6 * time.Second) }},
		{"wrong-cluster", "EvidenceIdentityMismatch", func(c *api.CurvineUpgrade, s *Snapshot, n time.Time) { s.ClusterUID = "other" }},
		{"wrong-operation", "EvidenceIdentityMismatch", func(c *api.CurvineUpgrade, s *Snapshot, n time.Time) { s.OperationUID = "old" }},
		{"old-batch", "EvidenceIdentityMismatch", func(c *api.CurvineUpgrade, s *Snapshot, n time.Time) { s.BatchKey = "old" }},
		{"missing-authority", "EvidenceIdentityMismatch", func(c *api.CurvineUpgrade, s *Snapshot, n time.Time) { s.Epoch = "" }},
		{"incompatible", "CompatibilityUnverified", func(c *api.CurvineUpgrade, s *Snapshot, n time.Time) { s.Compatible = false }},
		{"master-failed", "ClusterUnhealthy", func(c *api.CurvineUpgrade, s *Snapshot, n time.Time) { s.MetadataHealthy = false }},
		{"service-failed", "ClusterUnhealthy", func(c *api.CurvineUpgrade, s *Snapshot, n time.Time) { s.ServiceHealthy = false }},
		{"third-outage", "AvailabilityBudgetExceeded", func(c *api.CurvineUpgrade, s *Snapshot, n time.Time) { s.Workers[2].Ready = false }},
		{"no-coverage", "BatchSafetyUnverified", func(c *api.CurvineUpgrade, s *Snapshot, n time.Time) { s.Coverage = false }},
		{"no-drain", "BatchSafetyUnverified", func(c *api.CurvineUpgrade, s *Snapshot, n time.Time) { s.Prepared = false }},
		{"lost-owner", "ReservationLost", func(c *api.CurvineUpgrade, s *Snapshot, n time.Time) { s.Owner = "other" }},
		{"node-replaced", "StorageIdentityChanged", func(c *api.CurvineUpgrade, s *Snapshot, n time.Time) { s.Workers[0].Binding.NodeUID = "other" }},
		{"disk-replaced", "StorageIdentityChanged", func(c *api.CurvineUpgrade, s *Snapshot, n time.Time) { s.Workers[0].Binding.StorageID = "other" }},
		{"session-aba", "WorkerIdentityChanged", func(c *api.CurvineUpgrade, s *Snapshot, n time.Time) { s.Workers[2].Binding.Session = "other" }},
		{"unapproved-image", "UnexpectedReplacement", func(c *api.CurvineUpgrade, s *Snapshot, n time.Time) { s.Workers[0].Binding.Image = "unknown" }},
		{"duplicate-inventory", "InventoryChanged", func(c *api.CurvineUpgrade, s *Snapshot, n time.Time) { s.Workers[1] = s.Workers[0] }},
		{"missing-worker", "InventoryChanged", func(c *api.CurvineUpgrade, s *Snapshot, n time.Time) { s.Workers = s.Workers[1:] }},
		{"extra-worker", "InventoryChanged", func(c *api.CurvineUpgrade, s *Snapshot, n time.Time) {
			s.Workers = append(s.Workers, Worker{Binding: api.UpgradeWorker{ID: "extra"}})
		}},
		{"deadline", "BatchDeadlineExceeded", func(c *api.CurvineUpgrade, s *Snapshot, n time.Time) { c.Status.Deadline = ptrTime(n) }},
		{"paused", "UserPaused", func(c *api.CurvineUpgrade, s *Snapshot, n time.Time) { c.Spec.Paused = true }},
		{"delete", "DeletionRetainsMaintenance", func(c *api.CurvineUpgrade, s *Snapshot, n time.Time) { c.DeletionTimestamp = ptrTime(n) }},
		{"changed-plan", "PlanChanged", func(c *api.CurvineUpgrade, s *Snapshot, n time.Time) { c.Spec.Plan.MaxUnavailable = 1 }},
		{"duplicate-batch", "InvalidProgress", func(c *api.CurvineUpgrade, s *Snapshot, n time.Time) { c.Status.Batch = []string{"w00", "w00"} }},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			c, s, n := fixture(10)
			preparing(c, &s, n)
			tt.mutate(c, &s, n)
			d := Next(c, s, n)
			if d.Execute || d.Status.Reason != tt.reason {
				t.Fatalf("%+v", d)
			}
			if !reflect.DeepEqual(d.Status.Batch, c.Status.Batch) || !reflect.DeepEqual(d.Status.Deadline, c.Status.Deadline) {
				t.Fatal("lost batch/deadline")
			}
		})
	}
}
func TestExistingOutageConsumesSlot(t *testing.T) {
	c, s, n := fixture(10)
	c.Status = api.UpgradeStatus{Phase: "Selecting", PlanHash: PlanHash(c)}
	s.Owner = string(c.UID)
	s.Workers[9].Ready = false
	d := Next(c, s, n)
	if len(d.Status.Batch) != 1 || d.Status.Batch[0] != "w00" {
		t.Fatal(d)
	}
}
func TestRetriesKeepActionKeyAndDeadline(t *testing.T) {
	c, s, n := fixture(10)
	preparing(c, &s, n)
	c.Status = Next(c, s, n).Status
	key := ActionKey(c)
	deadline := c.Status.Deadline.DeepCopy()
	for i := 0; i < 3; i++ {
		s.At = n.Add(time.Duration(i) * time.Second)
		d := Next(c, s, s.At)
		if !d.Execute || ActionKey(c) != key || !reflect.DeepEqual(d.Status.Deadline, deadline) {
			t.Fatal(d)
		}
	}
}
func TestReadinessDoesNotProveRecoveryAndStabilityResets(t *testing.T) {
	c, s, n := fixture(10)
	preparing(c, &s, n)
	for i := 0; i < 2; i++ {
		s.Workers[i].Binding.PodUID += "-new"
		s.Workers[i].Binding.Session += "-new"
		s.Workers[i].Binding.Image = c.Spec.Plan.TargetImage
	}
	c.Status.Phase = "Verifying"
	s.Workers[0].CacheVerified = false
	if d := Next(c, s, n); d.Execute || d.Status.Reason != "RecoveryUnverified" {
		t.Fatal(d)
	}
	s.Workers[0].CacheVerified = true
	c.Status = Next(c, s, n).Status
	s.Coverage = false
	d := Next(c, s, n.Add(time.Second))
	if d.Status.StableSince != nil || d.Execute {
		t.Fatal(d)
	}
	c.Status = d.Status
	s.Coverage = true
	s.At = n.Add(2 * time.Second)
	c.Status = Next(c, s, s.At).Status
	if !c.Status.StableSince.Equal(ptrTime(s.At)) {
		t.Fatal("stability did not restart")
	}
}
func TestValidation(t *testing.T) {
	for _, mutate := range []func(*api.UpgradePlan){func(p *api.UpgradePlan) { p.MaxUnavailable = 10 }, func(p *api.UpgradePlan) { p.TargetImage = "repo:latest" }, func(p *api.UpgradePlan) { p.Workers[1] = p.Workers[0] }, func(p *api.UpgradePlan) { p.AvailabilityMode = "OriginFallbackAllowed" }, func(p *api.UpgradePlan) { p.BatchTimeoutSeconds = 30 }} {
		c, _, _ := fixture(10)
		mutate(&c.Spec.Plan)
		if c.Spec.Plan.Validate() == nil {
			t.Fatal("invalid plan accepted")
		}
	}
}

func TestCompetingUpgradeAndCorruptProgress(t *testing.T) {
	c, s, n := fixture(10)
	s.Owner = "another-operation"
	if d := Next(c, s, n); d.Execute || d.Status.Reason != "OperationConflict" {
		t.Fatal(d)
	}
	preparing(c, &s, n)
	c.Status.Phase = "bogus"
	if d := Next(c, s, n); d.Execute || d.Status.Reason != "InvalidProgress" {
		t.Fatal(d)
	}
	c.Status.Phase = "Releasing"
	c.Status.Batch = nil
	if d := Next(c, s, n); d.Execute || d.Status.Reason != "InvalidProgress" {
		t.Fatal(d)
	}
}
func TestBudgetAcrossAllOutageCounts(t *testing.T) {
	for outages := 0; outages <= 10; outages++ {
		c, s, n := fixture(10)
		c.Status = api.UpgradeStatus{Phase: "Selecting", PlanHash: PlanHash(c)}
		s.Owner = string(c.UID)
		for i := 0; i < outages; i++ {
			s.Workers[i].Ready = false
		}
		d := Next(c, s, n)
		if outages >= 2 {
			if len(d.Status.Batch) != 0 || d.Execute {
				t.Fatal(outages, d)
			}
		} else if len(d.Status.Batch) != 2-outages {
			t.Fatal(outages, d)
		}
	}
}
func TestPartialRestartRetainsBatchAndRecoveredIdentities(t *testing.T) {
	c, s, n := fixture(10)
	preparing(c, &s, n)
	s.Workers[0].Binding.PodUID += "-new"
	s.Workers[0].Binding.Session += "-new"
	s.Workers[0].Binding.Image = c.Spec.Plan.TargetImage
	s.Workers[1].Ready = false
	d := Next(c, s, n)
	if !d.Execute || d.Status.Pending != "Restart" || len(d.Status.Batch) != 2 {
		t.Fatal(d)
	}
	// The same Restart key lets the runtime resume only the unfinished member.
	c.Status = d.Status
	key := ActionKey(c)
	d = Next(c, s, n.Add(time.Second))
	if !d.Execute || ActionKey(c) != key {
		t.Fatal(d)
	}
	s.Workers[0].Binding.Image = "unexpected"
	if d = Next(c, s, n); d.Execute || d.Status.Reason != "UnexpectedReplacement" {
		t.Fatal(d)
	}
}

func TestOperatorObservationGapCannotProveContinuousRecovery(t *testing.T) {
	c, s, n := fixture(10)
	preparing(c, &s, n)
	c.Status.Phase = "Verifying"
	c.Status.StableSince = ptrTime(n.Add(-time.Minute))
	for i := 0; i < 2; i++ {
		s.Workers[i].Binding.PodUID += "-new"
		s.Workers[i].Binding.Session += "-new"
		s.Workers[i].Binding.Image = c.Spec.Plan.TargetImage
		s.Workers[i].RecoveredSince = n.Add(-time.Second)
	}
	d := Next(c, s, n)
	if d.Execute || d.Status.Reason != "RecoveryWindowUnverified" || d.Status.StableSince != nil {
		t.Fatal(d)
	}
}
