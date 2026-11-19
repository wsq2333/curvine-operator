//go:build integration

package integration

import (
	"context"
	api "github.com/wsq2333/curvine-operator/api/v1alpha1"
	"github.com/wsq2333/curvine-operator/internal/controller"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"os"
	"path/filepath"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	"strings"
	"testing"
)

func TestUpgradeAdmissionAndUnsupportedRuntime(t *testing.T) {
	root, _ := filepath.Abs("../..")
	assets := os.Getenv("KUBEBUILDER_ASSETS")
	download := os.Getenv("ENVTEST_DOWNLOAD") == "1"
	if assets == "" && !download {
		t.Fatal("envtest assets required")
	}
	existing := false
	env := &envtest.Environment{CRDDirectoryPaths: []string{filepath.Join(root, "config/crd/bases")}, ErrorIfCRDPathMissing: true, BinaryAssetsDirectory: assets, DownloadBinaryAssets: download, DownloadBinaryAssetsVersion: "1.36.0", UseExistingCluster: &existing}
	cfg, err := env.Start()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := env.Stop(); err != nil {
			t.Error(err)
		}
	})
	scheme := runtime.NewScheme()
	_ = api.AddToScheme(scheme)
	_ = corev1.AddToScheme(scheme)
	cl, err := client.New(cfg, client.Options{Scheme: scheme})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err = cl.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "upgrade"}}); err != nil {
		t.Fatal(err)
	}
	c := &api.CurvineUpgrade{ObjectMeta: metav1.ObjectMeta{Name: "upgrade", Namespace: "upgrade"}, Spec: api.UpgradeSpec{Plan: api.UpgradePlan{ClusterUID: "cluster", RuntimeContract: "curvine-v0.5.4-alpha", TargetImage: "r@sha256:" + strings.Repeat("b", 64), AvailabilityMode: "CacheReplicaRequired", MaxUnavailable: 1, StabilizationSeconds: 30, BatchTimeoutSeconds: 300}}}
	for _, id := range []string{"a", "b"} {
		c.Spec.Plan.Workers = append(c.Spec.Plan.Workers, api.UpgradeWorker{ID: id, PodUID: id, NodeUID: id, StorageID: id, Session: id, Image: "r@sha256:" + strings.Repeat("a", 64)})
	}
	if err = cl.Create(ctx, c); err != nil {
		t.Fatal(err)
	}
	key := client.ObjectKeyFromObject(c)
	c.Spec.Plan.TargetImage = "r@sha256:" + strings.Repeat("c", 64)
	if err = cl.Update(ctx, c); err == nil {
		t.Fatal("immutable image changed")
	}
	_ = cl.Get(ctx, key, c)
	c.Spec.Paused = true
	if err = cl.Update(ctx, c); err != nil {
		t.Fatal(err)
	}
	c.Spec.Paused = false
	if err = cl.Update(ctx, c); err != nil {
		t.Fatal(err)
	}
	r := &controller.UpgradeReconciler{Client: cl, APIReader: cl}
	if _, err = r.Reconcile(ctx, ctrl.Request{NamespacedName: key}); err != nil {
		t.Fatal(err)
	}
	_ = cl.Get(ctx, key, c)
	if c.Status.Reason != "RuntimeUnsupported" || c.Status.Pending != "" {
		t.Fatal(c.Status)
	}
	for _, bad := range []func(*api.CurvineUpgrade){func(x *api.CurvineUpgrade) { x.Spec.Plan.MaxUnavailable = 0 }, func(x *api.CurvineUpgrade) { x.Spec.Plan.Workers[1] = x.Spec.Plan.Workers[0] }, func(x *api.CurvineUpgrade) { x.Spec.Plan.AvailabilityMode = "OriginFallbackAllowed" }} {
		x := c.DeepCopy()
		x.Name = "invalid"
		x.ResourceVersion = ""
		x.UID = ""
		x.Status = api.UpgradeStatus{}
		bad(x)
		if err = cl.Create(ctx, x); err == nil {
			t.Fatal("invalid plan admitted")
		}
	}
}
