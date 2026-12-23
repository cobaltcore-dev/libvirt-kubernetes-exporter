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

func freshHB(hash string, ttl, age time.Duration) *v1alpha1.LibvirtDomainHeartbeat {
	now := time.Now()
	return &v1alpha1.LibvirtDomainHeartbeat{
		ObjectMeta: metav1.ObjectMeta{Name: "host-uuid"},
		Status: v1alpha1.HeartbeatStatus{
			Observed: now.Add(-age).UTC().Format(time.RFC3339Nano),
			TTL:      ttl.String(),
			XMLHash: v1alpha1.ObservationRecord{
				Value:    hash,
				Observed: now.Add(-age).UTC().Format(time.RFC3339Nano),
			},
		},
	}
}

func lvdFixture(hash string) *v1alpha1.LibvirtDomain {
	return &v1alpha1.LibvirtDomain{
		ObjectMeta: metav1.ObjectMeta{Name: "host-uuid"},
		Status:     v1alpha1.LibvirtDomainStatus{XMLHash: hash},
	}
}

func validatorForValidate() *ValidatorController {
	return &ValidatorController{
		HeartbeatGrace:  2 * time.Second,
		TransitionGrace: 3 * time.Second,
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

// -- validate tests -----------------------------------------------------------

func TestValidate_HashMatch(t *testing.T) {
	hb := freshHB("abc123", 10*time.Second, time.Second)
	lvd := lvdFixture("abc123")
	ctrl := validatorForValidate()

	c, _, err := ctrl.validate(hb, lvd)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if c.Status != metav1.ConditionTrue || c.Reason != v1alpha1.ReasonHashMatch {
		t.Errorf("expected True/HashMatch, got %s/%s", c.Status, c.Reason)
	}
}

func TestValidate_HashMismatch(t *testing.T) {
	hb := freshHB("abc123", 10*time.Second, time.Second)
	lvd := lvdFixture("zzz999")
	ctrl := validatorForValidate()

	c, _, err := ctrl.validate(hb, lvd)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if c.Status != metav1.ConditionFalse || c.Reason != v1alpha1.ReasonHashMismatch {
		t.Errorf("expected False/HashMismatch, got %s/%s", c.Status, c.Reason)
	}
}

func TestValidate_HeartbeatStale(t *testing.T) {
	ttl := 10 * time.Second
	grace := 2 * time.Second
	hb := freshHB("abc123", ttl, ttl+grace+time.Second) // age exceeds TTL+grace
	lvd := lvdFixture("abc123")
	ctrl := &ValidatorController{HeartbeatGrace: grace, TransitionGrace: 3 * time.Second}

	c, _, err := ctrl.validate(hb, lvd)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if c.Status != metav1.ConditionFalse || c.Reason != v1alpha1.ReasonHeartbeatStale {
		t.Errorf("expected False/HeartbeatStale, got %s/%s", c.Status, c.Reason)
	}
}

func TestValidate_BadObservedTimestamp(t *testing.T) {
	hb := &v1alpha1.LibvirtDomainHeartbeat{
		Status: v1alpha1.HeartbeatStatus{Observed: "not-a-time", TTL: "10s"},
	}
	lvd := lvdFixture("abc123")
	ctrl := validatorForValidate()

	c, _, err := ctrl.validate(hb, lvd)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if c.Status != metav1.ConditionUnknown || c.Reason != v1alpha1.ReasonInitializing {
		t.Errorf("expected Unknown/Initializing, got %s/%s", c.Status, c.Reason)
	}
}

func TestValidate_BadTTL(t *testing.T) {
	hb := &v1alpha1.LibvirtDomainHeartbeat{
		Status: v1alpha1.HeartbeatStatus{
			Observed: time.Now().UTC().Format(time.RFC3339Nano),
			TTL:      "not-a-duration",
		},
	}
	lvd := lvdFixture("abc123")
	ctrl := validatorForValidate()

	c, _, err := ctrl.validate(hb, lvd)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if c.Status != metav1.ConditionUnknown || c.Reason != v1alpha1.ReasonInitializing {
		t.Errorf("expected Unknown/Initializing, got %s/%s", c.Status, c.Reason)
	}
}

func TestValidate_TransitionGrace_WithinWindow(t *testing.T) {
	now := time.Now()
	hb := &v1alpha1.LibvirtDomainHeartbeat{
		Status: v1alpha1.HeartbeatStatus{
			Observed: now.Add(-time.Second).UTC().Format(time.RFC3339Nano),
			TTL:      "30s",
			XMLHash: v1alpha1.ObservationRecord{
				Value:     "newHash",
				PrevValue: "oldHash",
				Step:      "post",
				Observed:  now.Add(-time.Second).UTC().Format(time.RFC3339Nano), // 1s ago — within 3s grace
			},
		},
	}
	lvd := lvdFixture("oldHash") // lvd still has the old hash
	ctrl := validatorForValidate()

	c, remaining, err := ctrl.validate(hb, lvd)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if c.Status != metav1.ConditionTrue || c.Reason != v1alpha1.ReasonHashMatch {
		t.Errorf("expected True/HashMatch (via transition grace), got %s/%s", c.Status, c.Reason)
	}
	if remaining <= 0 {
		t.Errorf("expected positive remaining grace, got %v", remaining)
	}
}

func TestValidate_TransitionGrace_ExpiredWindow(t *testing.T) {
	now := time.Now()
	hb := &v1alpha1.LibvirtDomainHeartbeat{
		Status: v1alpha1.HeartbeatStatus{
			Observed: now.Add(-time.Second).UTC().Format(time.RFC3339Nano),
			TTL:      "30s",
			XMLHash: v1alpha1.ObservationRecord{
				Value:     "newHash",
				PrevValue: "oldHash",
				Step:      "post",
				Observed:  now.Add(-10 * time.Second).UTC().Format(time.RFC3339Nano), // 10s ago — outside 3s grace
			},
		},
	}
	lvd := lvdFixture("oldHash")
	ctrl := validatorForValidate()

	c, _, err := ctrl.validate(hb, lvd)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if c.Status != metav1.ConditionFalse || c.Reason != v1alpha1.ReasonHashMismatch {
		t.Errorf("expected False/HashMismatch (grace expired), got %s/%s", c.Status, c.Reason)
	}
}

// -- transitionTime tests -----------------------------------------------------

func TestTransitionTime_PreservesTimestampWhenStatusUnchanged(t *testing.T) {
	existing := metav1.NewTime(time.Now().Add(-5 * time.Minute))
	conditions := []metav1.Condition{{
		Type:               v1alpha1.ConditionConsistent,
		Status:             metav1.ConditionTrue,
		LastTransitionTime: existing,
	}}

	got := transitionTime(metav1.ConditionTrue, conditions)
	if !got.Equal(&existing) {
		t.Errorf("expected existing timestamp to be preserved, got %v", got)
	}
}

func TestTransitionTime_StampsNewTimeOnStatusChange(t *testing.T) {
	before := time.Now()
	conditions := []metav1.Condition{{
		Type:               v1alpha1.ConditionConsistent,
		Status:             metav1.ConditionTrue,
		LastTransitionTime: metav1.NewTime(before.Add(-5 * time.Minute)),
	}}

	got := transitionTime(metav1.ConditionFalse, conditions)
	if !got.After(before.Add(-time.Second)) {
		t.Errorf("expected a fresh timestamp, got %v", got)
	}
}

func TestTransitionTime_StampsNewTimeWhenNoExistingCondition(t *testing.T) {
	before := time.Now()
	got := transitionTime(metav1.ConditionTrue, nil)
	if !got.After(before.Add(-time.Second)) {
		t.Errorf("expected a fresh timestamp, got %v", got)
	}
}
