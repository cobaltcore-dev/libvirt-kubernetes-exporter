// SPDX-FileCopyrightText: 2026 cobaltcore-dev contributors
// SPDX-License-Identifier: Apache-2.0

package controllers

import (
	"context"

	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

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
}

func (r *ValidatorController) Reconcile(ctx context.Context, req reconcile.Request) (ctrl.Result, error) {
	validatorLogger.Debug("reconcile", "name", req.Name)
	// TODO: validation logic
	return ctrl.Result{}, nil
}

func (r *ValidatorController) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&v1alpha1.LibvirtDomainHeartbeat{}).
		Complete(r)
}
