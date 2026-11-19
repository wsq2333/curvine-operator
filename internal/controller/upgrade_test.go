package controller

import (
	"context"
	"errors"
	api "github.com/wsq2333/curvine-operator/api/v1alpha1"
	"github.com/wsq2333/curvine-operator/internal/upgrade"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"strings"
	"testing"
	"time"
)

type upgradeRuntime struct {
	cl      client.Client
	effects []string
	owner   string
	hook    func()
	fail    bool
}

func (r *upgradeRuntime) Observe(ctx context.Context, c *api.CurvineUpgrade) (upgrade.Snapshot, error) {
	if r.hook != nil {
		r.hook()
	}
	s := upgrade.Snapshot{Supported: true, At: time.Now(), ClusterUID: c.Spec.Plan.ClusterUID, OperationUID: string(c.UID), PlanHash: upgrade.PlanHash(c), BatchKey: upgrade.BatchKey(c), Epoch: "leader", Compatible: true, MetadataHealthy: true, ServiceHealthy: true, Owner: r.owner}
	for _, w := range c.Spec.Plan.Workers {
		s.Workers = append(s.Workers, upgrade.Worker{Binding: w, Ready: true, Serving: true})
	}
	return s, nil
}
func (r *upgradeRuntime) Execute(ctx context.Context, c *api.CurvineUpgrade, key string) error {
	var saved api.CurvineUpgrade
	if err := r.cl.Get(ctx, client.ObjectKeyFromObject(c), &saved); err != nil {
		return err
	}
	if saved.Status.Pending == "" || upgrade.ActionKey(&saved) != key {
		return errors.New("outbox not persisted")
	}
	r.effects = append(r.effects, key)
	r.owner = string(c.UID)
	if r.fail {
		return errors.New("lost reply after acquire")
	}
	return nil
}
func upgradeFixture(t *testing.T) (client.Client, *api.CurvineUpgrade, ctrl.Request) {
	t.Helper()
	c := &api.CurvineUpgrade{ObjectMeta: metav1.ObjectMeta{Name: "test", Namespace: "test", UID: "op", Generation: 1}, Spec: api.UpgradeSpec{Plan: api.UpgradePlan{ClusterUID: "cluster", RuntimeContract: "test", TargetImage: "r@sha256:" + strings.Repeat("b", 64), AvailabilityMode: "CacheReplicaRequired", MaxUnavailable: 1, StabilizationSeconds: 30, BatchTimeoutSeconds: 300}}}
	for _, id := range []string{"a", "b"} {
		c.Spec.Plan.Workers = append(c.Spec.Plan.Workers, api.UpgradeWorker{ID: id, PodUID: id, NodeUID: id, StorageID: id, Session: id, Image: "r@sha256:" + strings.Repeat("a", 64)})
	}
	scheme := runtime.NewScheme()
	if err := api.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	cl := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(c).WithObjects(c).Build()
	return cl, c, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(c)}
}
func TestUpgradeDefaultRuntimeCannotMutate(t *testing.T) {
	cl, c, req := upgradeFixture(t)
	r := &UpgradeReconciler{Client: cl}
	for i := 0; i < 3; i++ {
		if _, err := r.Reconcile(context.Background(), req); err != nil {
			t.Fatal(err)
		}
	}
	_ = cl.Get(context.Background(), req.NamespacedName, c)
	if c.Status.Reason != "RuntimeUnsupported" || c.Status.Pending != "" {
		t.Fatal(c.Status)
	}
}
func TestUpgradeDurableOutboxAndLostReply(t *testing.T) {
	cl, c, req := upgradeFixture(t)
	rt := &upgradeRuntime{cl: cl, fail: true}
	r := &UpgradeReconciler{Client: cl, Runtime: rt}
	if _, err := r.Reconcile(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if len(rt.effects) != 0 {
		t.Fatal("executed before persistence")
	}
	// New reconciler simulates an Operator restart.
	r = &UpgradeReconciler{Client: cl, Runtime: rt}
	for i := 0; i < 3; i++ {
		if _, err := r.Reconcile(context.Background(), req); err != nil {
			t.Fatal(err)
		}
	}
	_ = cl.Get(context.Background(), req.NamespacedName, c)
	if len(rt.effects) != 1 || c.Status.Phase != "Preparing" {
		t.Fatal(rt.effects, c.Status)
	}
}
func TestUpgradeConcurrentPauseFencesDispatch(t *testing.T) {
	cl, c, req := upgradeFixture(t)
	rt := &upgradeRuntime{cl: cl}
	r := &UpgradeReconciler{Client: cl, Runtime: rt}
	_, _ = r.Reconcile(context.Background(), req)
	rt.hook = func() {
		_ = cl.Get(context.Background(), req.NamespacedName, c)
		c.Spec.Paused = true
		if err := cl.Update(context.Background(), c); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := r.Reconcile(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if len(rt.effects) != 0 {
		t.Fatal("concurrent pause dispatched an action")
	}
}

func TestUpgradePauseSkipsRuntimeAndPreservesOutbox(t *testing.T) {
	cl, c, req := upgradeFixture(t)
	rt := &upgradeRuntime{cl: cl}
	r := &UpgradeReconciler{Client: cl, Runtime: rt}
	_, _ = r.Reconcile(context.Background(), req)
	_ = cl.Get(context.Background(), req.NamespacedName, c)
	key := upgrade.ActionKey(c)
	c.Spec.Paused = true
	if err := cl.Update(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	rt.hook = func() { t.Fatal("paused request observed runtime") }
	if _, err := r.Reconcile(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	_ = cl.Get(context.Background(), req.NamespacedName, c)
	if len(rt.effects) != 0 || upgrade.ActionKey(c) != key || c.Status.Reason != "UserPaused" {
		t.Fatal(c.Status)
	}
}
