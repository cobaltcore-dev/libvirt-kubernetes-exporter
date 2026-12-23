// SPDX-FileCopyrightText: 2026 cobaltcore-dev contributors
// SPDX-License-Identifier: Apache-2.0

package controllers

import (
	"context"
	"encoding/json"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8stypes "k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/workqueue"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	ctrlsource "sigs.k8s.io/controller-runtime/pkg/source"

	"github.com/cobaltcore-dev/libvirt-kubernetes-exporter/api/v1alpha1"
	"github.com/cobaltcore-dev/libvirt-kubernetes-exporter/internal/logging"
	"github.com/cobaltcore-dev/libvirt-kubernetes-exporter/pkg/crdmeta"
)

var validatorLogger = logging.For("validator")

// +kubebuilder:rbac:groups=kvm.cloud.sap,resources=libvirtdomainheartbeats,verbs=get;list;watch
// +kubebuilder:rbac:groups=kvm.cloud.sap,resources=libvirtdomains,verbs=get;list;watch
// +kubebuilder:rbac:groups=kvm.cloud.sap,resources=libvirtdomains/status,verbs=patch

const validatorFieldOwner = "libvirt-kubernetes-validator"

// ValidatorController reconciles LibvirtDomainHeartbeat objects and checks
// whether the matching LibvirtDomain is fresh and consistent.
type ValidatorController struct {
	client.Client
	// HeartbeatCheckInterval is how often the ticker scans for silent heartbeats.
	HeartbeatCheckInterval time.Duration
	// HeartbeatGrace is added to each heartbeat's TTL before declaring it stale.
	HeartbeatGrace time.Duration
	// TransitionGrace is the window after a hash change during which a mismatch
	// between lvdhb.xmlHash and lvd.xmlHash is tolerated (write-race window).
	TransitionGrace time.Duration
}

func (r *ValidatorController) Reconcile(ctx context.Context, req reconcile.Request) (ctrl.Result, error) {
	validatorLogger.Debug("reconcile", "name", req.Name)

	var lvd v1alpha1.LibvirtDomain
	if err := r.Get(ctx, req.NamespacedName, &lvd); err != nil {
		if client.IgnoreNotFound(err) != nil {
			return ctrl.Result{}, err
		}
		// lvd not found — nothing to write a condition on.
		validatorLogger.Debug("reconcile: no matching LibvirtDomain, skipping", "name", req.Name)
		return ctrl.Result{}, nil
	}

	var hb v1alpha1.LibvirtDomainHeartbeat
	if err := r.Get(ctx, req.NamespacedName, &hb); err != nil {
		if client.IgnoreNotFound(err) != nil {
			return ctrl.Result{}, err
		}
		// lvd exists but no lvdhb — orphaned.
		return ctrl.Result{}, r.reconcileOrphan(ctx, &lvd)
	}

	condition, requeueAfter, err := r.validate(&hb, &lvd)
	if err != nil {
		validatorLogger.Error("reconcile: validation failed", "name", req.Name, "err", err)
		return ctrl.Result{}, err
	}
	if condition == nil {
		validatorLogger.Warn("reconcile: no condition to apply, skipping", "name", req.Name)
		return ctrl.Result{}, nil
	}
	condition.ObservedGeneration = hb.Generation
	condition.LastTransitionTime = transitionTime(condition.Status, lvd.Status.Conditions)

	// SSA is idempotent — the API server treats an unchanged payload as a no-op,
	// so no diffing is needed before patching.
	if err := r.applyCondition(ctx, req.Name, hb.Namespace, *condition); err != nil {
		return ctrl.Result{}, err
	}
	// requeueAfter is non-zero when we're inside a transition grace window; requeue
	// at the exact moment it expires so we re-evaluate and can flip to Inconsistent.
	return ctrl.Result{RequeueAfter: requeueAfter}, nil
}

// reconcileOrphan writes the Orphan condition when the lvd has no matching lvdhb.
func (r *ValidatorController) reconcileOrphan(ctx context.Context, lvd *v1alpha1.LibvirtDomain) error {
	validatorLogger.Info("reconcile: lvd has no matching lvdhb, writing Orphan condition", "name", lvd.Name)
	condition := metav1.Condition{
		Type:               v1alpha1.ConditionConsistent,
		Status:             metav1.ConditionFalse,
		Reason:             v1alpha1.ReasonOrphan,
		Message:            "LibvirtDomain has no matching LibvirtDomainHeartbeat",
		ObservedGeneration: lvd.Generation,
		LastTransitionTime: transitionTime(metav1.ConditionFalse, lvd.Status.Conditions),
	}
	return r.applyCondition(ctx, lvd.Name, lvd.Namespace, condition)
}

// transitionTime returns the existing LastTransitionTime for the Consistent
// condition if its status matches newStatus, or metav1.Now() if it changed.
// This ensures SSA sends a stable timestamp on each tick when nothing changed.
func transitionTime(newStatus metav1.ConditionStatus, existing []metav1.Condition) metav1.Time {
	for _, c := range existing {
		if c.Type == v1alpha1.ConditionConsistent {
			if c.Status == newStatus {
				return c.LastTransitionTime
			}
			return metav1.Now()
		}
	}
	return metav1.Now()
}

// validate derives the Consistent condition for the given heartbeat.
// Returns (nil, 0, nil) on transient API errors — the caller should retry.
// The second return value is non-zero only inside a transition grace window;
// the caller should requeue after that duration so we re-evaluate when it expires.
//
//	bad timestamp/ttl → (Unknown/Initializing, 0, nil)
//	age > TTL+grace   → (False/HeartbeatStale, 0, nil)
//	hash match        → (True/HashMatch, 0, nil)
//	transition grace  → (True/HashMatch, remaining, nil)
//	hash mismatch     → (False/HashMismatch, 0, nil)
func (r *ValidatorController) validate(hb *v1alpha1.LibvirtDomainHeartbeat, lvd *v1alpha1.LibvirtDomain) (*metav1.Condition, time.Duration, error) {
	now := time.Now()

	// Check heartbeat freshness.
	observed, err := time.Parse(time.RFC3339Nano, hb.Status.Observed)
	if err != nil {
		validatorLogger.Warn("validate: unparseable observed timestamp", "name", hb.Name, "err", err)
		return &metav1.Condition{
			Type:    v1alpha1.ConditionConsistent,
			Status:  metav1.ConditionUnknown,
			Reason:  v1alpha1.ReasonInitializing,
			Message: "could not parse heartbeat observed timestamp",
		}, 0, nil
	}
	ttl, err := time.ParseDuration(hb.Status.TTL)
	if err != nil {
		validatorLogger.Warn("validate: unparseable TTL", "name", hb.Name, "err", err)
		return &metav1.Condition{
			Type:    v1alpha1.ConditionConsistent,
			Status:  metav1.ConditionUnknown,
			Reason:  v1alpha1.ReasonInitializing,
			Message: "could not parse heartbeat TTL",
		}, 0, nil
	}
	if now.Sub(observed) > ttl+r.HeartbeatGrace {
		validatorLogger.Info("validate: heartbeat stale", "name", hb.Name, "age", now.Sub(observed), "ttl", ttl)
		return &metav1.Condition{
			Type:    v1alpha1.ConditionConsistent,
			Status:  metav1.ConditionFalse,
			Reason:  v1alpha1.ReasonHeartbeatStale,
			Message: "no heartbeat update within TTL + grace",
		}, 0, nil
	}

	// Compare XML hashes.
	hbHash := hb.Status.XMLHash.Value
	lvdHash := lvd.Status.XMLHash

	if hbHash == lvdHash {
		validatorLogger.Debug("validate: hash match", "name", hb.Name, "hash", hbHash)
		return &metav1.Condition{
			Type:    v1alpha1.ConditionConsistent,
			Status:  metav1.ConditionTrue,
			Reason:  v1alpha1.ReasonHashMatch,
			Message: "LibvirtDomain XML hash matches heartbeat",
		}, 0, nil
	}

	// Check transition grace: heartbeat is in a post-step transition and lvd still
	// has the previous hash — the domain write hasn't propagated yet.
	if hb.Status.XMLHash.Step == "post" && hb.Status.XMLHash.PrevValue == lvdHash {
		// observed is when the new hash was first seen — the start of the write-race
		// window. prevObserved is the left edge of the old hash and is not used here.
		hashObserved, err := time.Parse(time.RFC3339Nano, hb.Status.XMLHash.Observed)
		if err == nil {
			remaining := r.TransitionGrace - now.Sub(hashObserved)
			if remaining > 0 {
				validatorLogger.Debug("validate: hash match via transition grace", "name", hb.Name, "age", now.Sub(hashObserved), "remaining", remaining)
				return &metav1.Condition{
					Type:    v1alpha1.ConditionConsistent,
					Status:  metav1.ConditionTrue,
					Reason:  v1alpha1.ReasonHashMatch,
					Message: "hash mismatch within transition grace window; treating as consistent",
				}, remaining, nil
			}
		}
	}

	validatorLogger.Info("validate: hash mismatch", "name", hb.Name, "hbHash", hbHash, "lvdHash", lvdHash)
	return &metav1.Condition{
		Type:    v1alpha1.ConditionConsistent,
		Status:  metav1.ConditionFalse,
		Reason:  v1alpha1.ReasonHashMismatch,
		Message: "LibvirtDomain XML hash does not match heartbeat",
	}, 0, nil
}

// applyCondition patches only the conditions field of the named LibvirtDomain via SSA.
func (r *ValidatorController) applyCondition(ctx context.Context, name, namespace string, condition metav1.Condition) error {
	// Build a minimal SSA payload containing only the fields this field owner manages.
	// Using the full LibvirtDomain struct would serialize zero-value required fields
	// (uuid, name, host, state) and claim ownership of them, conflicting with the exporter.
	payload := map[string]any{
		"apiVersion": v1alpha1.GroupVersion.String(),
		"kind":       crdmeta.LibvirtDomainKind(),
		"metadata":   map[string]any{"name": name, "namespace": namespace},
		"status": map[string]any{
			"conditions": []any{condition},
		},
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	// SSA on the status subresource via RawPatch: only the conditions field is
	// managed by this field owner; the exporter's other status fields are unaffected.
	// We only write one condition type (Consistent), so the single-entry list is
	// complete for this field manager. If a second condition type is added here,
	// the payload must retain the previously written condition to avoid SSA pruning it.
	obj := &v1alpha1.LibvirtDomain{}
	obj.Name = name
	obj.Namespace = namespace
	if err := r.SubResource("status").Patch(ctx, obj,
		client.RawPatch(k8stypes.ApplyPatchType, data),
		client.FieldOwner(validatorFieldOwner),
		client.ForceOwnership,
	); err != nil {
		validatorLogger.Error("applyCondition: patch failed", "name", name, "err", err)
		return err
	}
	return nil
}

// runStalenessChecker ticks at HeartbeatCheckInterval, lists all
// LibvirtDomainHeartbeat objects, and enqueues any whose observed timestamp
// has exceeded their TTL + HeartbeatGrace, and any LibvirtDomain with no
// matching heartbeat.
func (r *ValidatorController) runStalenessChecker(ctx context.Context, q workqueue.TypedRateLimitingInterface[reconcile.Request]) error {
	go func() {
		ticker := time.NewTicker(r.HeartbeatCheckInterval)
		defer ticker.Stop()

		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				var list v1alpha1.LibvirtDomainHeartbeatList
				if err := r.List(ctx, &list); err != nil {
					validatorLogger.Error("staleness check: list heartbeats failed", "err", err)
					continue
				}
				r.enqueueStale(q, r.HeartbeatGrace, list)
				r.enqueueOrphaned(ctx, q, list)
			}
		}
	}()
	return nil
}

// requestAdder is the only queue capability enqueueStale needs.
type requestAdder interface {
	Add(item reconcile.Request)
}

func (r *ValidatorController) enqueueStale(q requestAdder, grace time.Duration, list v1alpha1.LibvirtDomainHeartbeatList) {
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

func (r *ValidatorController) enqueueOrphaned(ctx context.Context, q requestAdder, heartbeats v1alpha1.LibvirtDomainHeartbeatList) {
	hbNames := make(map[string]struct{}, len(heartbeats.Items))
	for _, hb := range heartbeats.Items {
		hbNames[hb.Name] = struct{}{}
	}

	var lvdList v1alpha1.LibvirtDomainList
	if err := r.List(ctx, &lvdList); err != nil {
		validatorLogger.Error("orphan check: list domains failed", "err", err)
		return
	}

	for _, lvd := range lvdList.Items {
		if _, ok := hbNames[lvd.Name]; !ok {
			q.Add(reconcile.Request{
				NamespacedName: k8stypes.NamespacedName{Name: lvd.Name},
			})
			validatorLogger.Debug("orphan check: enqueuing lvd with no matching lvdhb", "name", lvd.Name)
		}
	}
}

func (r *ValidatorController) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&v1alpha1.LibvirtDomainHeartbeat{}).
		Watches(&v1alpha1.LibvirtDomain{}, handler.EnqueueRequestsFromMapFunc(
			func(_ context.Context, obj client.Object) []reconcile.Request {
				return []reconcile.Request{{NamespacedName: k8stypes.NamespacedName{
					Name:      obj.GetName(),
					Namespace: obj.GetNamespace(),
				}}}
			},
		)).
		WatchesRawSource(ctrlsource.TypedFunc[reconcile.Request](r.runStalenessChecker)).
		Complete(r)
}
