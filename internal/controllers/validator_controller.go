// SPDX-FileCopyrightText: 2026 cobaltcore-dev contributors
// SPDX-License-Identifier: Apache-2.0

package controllers

import (
	"context"
	"time"

	k8stypes "k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/workqueue"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	ctrlsource "sigs.k8s.io/controller-runtime/pkg/source"

	"github.com/cobaltcore-dev/libvirt-kubernetes-exporter/api/v1alpha1"
	"github.com/cobaltcore-dev/libvirt-kubernetes-exporter/internal/logging"
)

var validatorLogger = logging.For("validator")

// +kubebuilder:rbac:groups=kvm.cloud.sap,resources=libvirtdomainheartbeats,verbs=get;list;watch
// +kubebuilder:rbac:groups=kvm.cloud.sap,resources=libvirtdomains,verbs=get;list;watch

// ValidatorController reconciles LibvirtDomainHeartbeat objects and checks
// whether the matching LibvirtDomain is fresh and consistent.
type ValidatorController struct {
	client.Client
	// HeartbeatCheckInterval is how often the ticker scans for silent heartbeats.
	HeartbeatCheckInterval time.Duration
	// HeartbeatGrace is added to each heartbeat's TTL before declaring it stale.
	HeartbeatGrace time.Duration
}

func (r *ValidatorController) Reconcile(ctx context.Context, req reconcile.Request) (ctrl.Result, error) {
	validatorLogger.Debug("reconcile", "name", req.Name)
	// TODO: validation logic
	return ctrl.Result{}, nil
}

// runStalenessChecker ticks at HeartbeatCheckInterval, lists all
// LibvirtDomainHeartbeat objects, and enqueues any whose observed timestamp
// has exceeded their TTL + HeartbeatGrace.
func (r *ValidatorController) runStalenessChecker(ctx context.Context, q workqueue.TypedRateLimitingInterface[reconcile.Request]) error {
	go func() {
		ticker := time.NewTicker(r.HeartbeatCheckInterval)
		defer ticker.Stop()

		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				r.enqueueStale(ctx, q, r.HeartbeatGrace)
			}
		}
	}()
	return nil
}

// requestAdder is the only queue capability enqueueStale needs.
type requestAdder interface {
	Add(item reconcile.Request)
}

func (r *ValidatorController) enqueueStale(ctx context.Context, q requestAdder, grace time.Duration) {
	var list v1alpha1.LibvirtDomainHeartbeatList
	if err := r.List(ctx, &list); err != nil {
		validatorLogger.Error("staleness check: list heartbeats failed", "err", err)
		return
	}

	now := time.Now()

	for _, hb := range list.Items {
		observed, err := time.Parse(time.RFC3339Nano, hb.Status.Observed)
		if err != nil {
			validatorLogger.Warn("staleness check: unparseable observed timestamp", "name", hb.Name, "observed", hb.Status.Observed, "err", err)
			continue
		}
		ttl, err := time.ParseDuration(hb.Status.TTL)
		if err != nil {
			validatorLogger.Warn("staleness check: unparseable TTL", "name", hb.Name, "ttl", hb.Status.TTL, "err", err)
			continue
		}
		age := now.Sub(observed)
		validatorLogger.Debug("staleness check: checking heartbeat", "name", hb.Name, "age", age, "ttl", ttl, "grace", grace)
		if age > ttl+grace {
			q.Add(reconcile.Request{
				NamespacedName: k8stypes.NamespacedName{Name: hb.Name},
			})
			validatorLogger.Debug("staleness check: enqueuing stale heartbeat", "name", hb.Name)
		}
	}
}

func (r *ValidatorController) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&v1alpha1.LibvirtDomainHeartbeat{}).
		WatchesRawSource(ctrlsource.TypedFunc[reconcile.Request](r.runStalenessChecker)).
		Complete(r)
}
