// SPDX-FileCopyrightText: 2026 cobaltcore-dev contributors
// SPDX-License-Identifier: Apache-2.0

package controllers

import (
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/cobaltcore-dev/libvirt-kubernetes-exporter/api/v1alpha1"
)

// -- fakeQueue ----------------------------------------------------------------

type fakeQueue struct {
	items []reconcile.Request
}

func (q *fakeQueue) Add(item reconcile.Request) { q.items = append(q.items, item) }

// -- helpers ------------------------------------------------------------------

func heartbeatFixture(name string, observed time.Time, ttl time.Duration) *v1alpha1.LibvirtDomainHeartbeat {
	return &v1alpha1.LibvirtDomainHeartbeat{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Status: v1alpha1.HeartbeatStatus{
			Observed: observed.UTC().Format(time.RFC3339Nano),
			TTL:      ttl.String(),
		},
	}
}

func heartbeatList(hbs ...*v1alpha1.LibvirtDomainHeartbeat) v1alpha1.LibvirtDomainHeartbeatList {
	items := make([]v1alpha1.LibvirtDomainHeartbeat, len(hbs))
	for i, hb := range hbs {
		items[i] = *hb
	}
	return v1alpha1.LibvirtDomainHeartbeatList{Items: items}
}

func newValidatorCtrl(hbs ...*v1alpha1.LibvirtDomainHeartbeat) *ValidatorController {
	objs := make([]client.Object, len(hbs))
	for i, hb := range hbs {
		objs[i] = hb
	}
	c := fake.NewClientBuilder().WithScheme(testScheme).WithObjects(objs...).Build()
	return &ValidatorController{
		Client:                 c,
		HeartbeatCheckInterval: 10 * time.Second,
		HeartbeatGrace:         2 * time.Second,
	}
}

// -- tests --------------------------------------------------------------------

func TestEnqueueStale_StaleHeartbeatIsEnqueued(t *testing.T) {
	now := time.Now()
	ttl := 10 * time.Second
	grace := 2 * time.Second

	stale := heartbeatFixture("host-uuid-1", now.Add(-(ttl + grace + time.Second)), ttl)
	fresh := heartbeatFixture("host-uuid-2", now.Add(-time.Second), ttl)

	ctrl := newValidatorCtrl(stale, fresh)
	q := &fakeQueue{}
	ctrl.enqueueStale(q, grace, heartbeatList(stale, fresh))

	if len(q.items) != 1 {
		t.Fatalf("expected 1 enqueued item, got %d", len(q.items))
	}
	if q.items[0].Name != stale.Name {
		t.Errorf("expected %q to be enqueued, got %q", stale.Name, q.items[0].Name)
	}
}

func TestEnqueueStale_FreshHeartbeatNotEnqueued(t *testing.T) {
	now := time.Now()
	ttl := 10 * time.Second
	grace := 2 * time.Second

	fresh := heartbeatFixture("host-uuid-1", now.Add(-time.Second), ttl)

	ctrl := newValidatorCtrl(fresh)
	q := &fakeQueue{}
	ctrl.enqueueStale(q, grace, heartbeatList(fresh))

	if len(q.items) != 0 {
		t.Fatalf("expected no enqueued items, got %d", len(q.items))
	}
}

func TestEnqueueStale_ExactlyAtGraceBoundaryNotEnqueued(t *testing.T) {
	now := time.Now()
	ttl := 10 * time.Second
	grace := 2 * time.Second

	// observed just inside the boundary (1ms before expiry) — must not be enqueued
	boundary := heartbeatFixture("host-uuid-1", now.Add(-(ttl + grace - time.Millisecond)), ttl)

	ctrl := newValidatorCtrl(boundary)
	q := &fakeQueue{}
	ctrl.enqueueStale(q, grace, heartbeatList(boundary))

	if len(q.items) != 0 {
		t.Fatalf("expected no enqueued items at boundary, got %d", len(q.items))
	}
}

func TestEnqueueStale_MultipleStaleEnqueued(t *testing.T) {
	now := time.Now()
	ttl := 10 * time.Second
	grace := 2 * time.Second
	staleAge := ttl + grace + time.Second

	hbs := []*v1alpha1.LibvirtDomainHeartbeat{
		heartbeatFixture("host-uuid-1", now.Add(-staleAge), ttl),
		heartbeatFixture("host-uuid-2", now.Add(-time.Second), ttl),
		heartbeatFixture("host-uuid-3", now.Add(-staleAge), ttl),
	}

	ctrl := newValidatorCtrl(hbs...)
	q := &fakeQueue{}
	ctrl.enqueueStale(q, grace, heartbeatList(hbs...))

	if len(q.items) != 2 {
		t.Fatalf("expected 2 enqueued items, got %d", len(q.items))
	}
}
