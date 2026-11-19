// Package upgrade implements the persistent Worker upgrade protocol. It does
// not infer application safety from Kubernetes readiness.
package upgrade

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	api "github.com/wsq2333/curvine-operator/api/v1alpha1"
	"time"
)

// Runtime is a trusted version-specific integration boundary, not user-provided
// health flags. There is intentionally no production implementation yet.
//
// Observe must inventory ALL Workers and bind evidence to cluster, operation,
// plan, batch and current authority epoch. Capability=true requires validated
// mixed-version/disk-format compatibility, durable local cache, no format or
// maintenance eviction, and exclusive workload ownership (including Helm).
//
// Execute MUST atomically revalidate authority, operation reservation, plan,
// worker sessions/storage, complete-batch replica coverage, client failover and
// availability budget at the effect boundary. A fresh snapshot alone is NOT a
// fencing mechanism. Acquire serializes upgrades with scaling/drain/rebalance;
// reservations never expire into an unsafe takeover. Restart retains storage,
// uses exact old Pod UID preconditions and target digest, and cannot restart a
// recovered replacement on retry. Prepare retains source blocks; Resume restores
// eligibility. Release is allowed only after every worker is verified serving.
// All actions are durable and idempotent by ActionKey, including lost replies.
// Kubernetes template changes and ordinary reconciler ownership must be mediated
// by this adapter. Do not implement Execute as an unchecked kubectl command.
type Runtime interface {
	Observe(context.Context, *api.CurvineUpgrade) (Snapshot, error)
	Execute(context.Context, *api.CurvineUpgrade, string) error
}
type Snapshot struct {
	Supported                                           bool
	ClusterUID, OperationUID, PlanHash, BatchKey, Epoch string
	At                                                  time.Time
	Compatible, MetadataHealthy, ServiceHealthy         bool
	Owner                                               string
	Prepared, Coverage, Released                        bool
	Workers                                             []Worker
}
type Worker struct {
	Binding                                  api.UpgradeWorker
	Ready, Serving, Recovered, CacheVerified bool
	// Continuously verified recovery under the current session; reset on any
	// failed probe. Required to cover gaps when the Operator was not running.
	RecoveredSince time.Time
}

// Unsupported is the only adapter wired into manager: no RPC, patch or deletion.
type Unsupported struct{}

func (Unsupported) Observe(context.Context, *api.CurvineUpgrade) (Snapshot, error) {
	return Snapshot{}, nil
}
func (Unsupported) Execute(context.Context, *api.CurvineUpgrade, string) error {
	return fmt.Errorf("upgrade runtime unsupported")
}
func PlanHash(c *api.CurvineUpgrade) string {
	b, _ := json.Marshal(c.Spec.Plan)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}
func BatchKey(c *api.CurvineUpgrade) string {
	return fmt.Sprintf("%s/%s/%d", c.UID, PlanHash(c), c.Status.BatchNumber)
}
func ActionKey(c *api.CurvineUpgrade) string { return BatchKey(c) + "/" + c.Status.Pending }
