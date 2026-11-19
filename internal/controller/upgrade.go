package controller

import (
	"context"
	api "github.com/wsq2333/curvine-operator/api/v1alpha1"
	"github.com/wsq2333/curvine-operator/internal/upgrade"
	"reflect"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"time"
)

type UpgradeReconciler struct {
	client.Client
	APIReader client.Reader
	Runtime   upgrade.Runtime
	Now       func() time.Time
}

func (r *UpgradeReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).For(&api.CurvineUpgrade{}, builder.WithPredicates(predicate.GenerationChangedPredicate{})).Complete(r)
}
func (r *UpgradeReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	reader := r.APIReader
	if reader == nil {
		reader = r.Client
	}
	var c api.CurvineUpgrade
	if err := reader.Get(ctx, req.NamespacedName, &c); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	runtime := r.Runtime
	if runtime == nil {
		runtime = upgrade.Unsupported{}
	}
	now := time.Now
	if r.Now != nil {
		now = r.Now
	}
	// A deleted/paused object must not dispatch even a runtime observation that
	// might be implemented incorrectly by a future adapter.
	var sample upgrade.Snapshot
	var err error
	if c.DeletionTimestamp == nil && !c.Spec.Paused && c.Spec.Plan.Validate() == nil {
		bounded, cancel := context.WithTimeout(ctx, 10*time.Second)
		sample, err = runtime.Observe(bounded, c.DeepCopy())
		cancel()
	}
	decision := upgrade.Next(&c, sample, now())
	if err != nil {
		decision.Status = c.DeepCopy().Status
		decision.Status.ObservedGeneration = c.Generation
		decision.Status.Reason = "RuntimeObservationUnavailable"
		decision.Status.StableSince = nil
		decision.Execute = false
	}
	var current api.CurvineUpgrade
	if err := reader.Get(ctx, req.NamespacedName, &current); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if current.UID != c.UID || current.ResourceVersion != c.ResourceVersion || !reflect.DeepEqual(current.Spec, c.Spec) || current.DeletionTimestamp != nil {
		return ctrl.Result{RequeueAfter: time.Second}, nil
	}
	if !reflect.DeepEqual(c.Status, decision.Status) {
		base := current.DeepCopy()
		current.Status = decision.Status
		err := r.Status().Patch(ctx, &current, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{}))
		return ctrl.Result{RequeueAfter: time.Second}, err
	}
	if decision.Execute {
		// The outbox has already been persisted. Runtime MUST also fence at the
		// actual side-effect boundary; the above read is not a cross-system lock.
		bounded, cancel := context.WithTimeout(ctx, 10*time.Second)
		err = runtime.Execute(bounded, c.DeepCopy(), upgrade.ActionKey(&c))
		cancel()
		if err != nil {
			base := current.DeepCopy()
			current.Status.Reason = "RuntimeActionUncertain"
			// Never advance after an error: it may be a lost reply after success.
			err = r.Status().Patch(ctx, &current, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{}))
			return ctrl.Result{RequeueAfter: 30 * time.Second}, err
		}
		return ctrl.Result{RequeueAfter: time.Second}, nil
	}
	return ctrl.Result{RequeueAfter: 10 * time.Second}, nil
}
