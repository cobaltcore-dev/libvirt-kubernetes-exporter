// SPDX-FileCopyrightText: 2026 cobaltcore-dev contributors
//
// SPDX-License-Identifier: Apache-2.0

package integration

import (
	"context"
	"testing"
	"time"

	"github.com/cobaltcore-dev/libvirt-kubernetes-exporter/internal/controllers"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	ctrlconfig "sigs.k8s.io/controller-runtime/pkg/config"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	"github.com/cobaltcore-dev/libvirt-kubernetes-exporter/api/v1alpha1"
)

// validatorScheme returns a scheme with v1alpha1 types registered.
func validatorScheme() *runtime.Scheme {
	s := runtime.NewScheme()
	utilruntime.Must(v1alpha1.AddToScheme(s))
	metav1.AddToGroupVersion(s, v1alpha1.GroupVersion)
	return s
}

var skipValidation = true

// newEnvtestEnvWithValidator starts the operator and a ValidatorController
// manager against the same envtest kube-apiserver.
func newEnvtestEnvWithValidator(t *testing.T) *envtestEnv {
	t.Helper()
	env := newEnvtestEnv(t)

	mgr, err := ctrl.NewManager(envtestCfg, ctrl.Options{
		Scheme: validatorScheme(),
		Metrics: metricsserver.Options{
			BindAddress: "0",
		},
		Controller: ctrlconfig.Controller{
			SkipNameValidation: &skipValidation,
		},
	})
	if err != nil {
		t.Fatalf("create validator manager: %v", err)
	}

	if err := (&controllers.ValidatorController{
		Client:                 mgr.GetClient(),
		HeartbeatCheckInterval: 200 * time.Millisecond,
		HeartbeatGrace:         200 * time.Millisecond,
		TransitionGrace:        500 * time.Millisecond,
	}).SetupWithManager(mgr); err != nil {
		t.Fatalf("setup validator controller: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := mgr.Start(ctx); err != nil && ctx.Err() == nil {
			t.Logf("validator manager exited: %v", err)
		}
	}()

	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
		}
	})

	return env
}

// waitForCondition polls until the named lvd has a condition of the given type
// with the given status, or the timeout fires.
func (e *envtestEnv) waitForCondition(t *testing.T, uuid, condType, wantStatus string, timeout time.Duration) {
	t.Helper()
	name := "test-host-" + uuid
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		obj, err := e.DynClient.Resource(domainGVR2).Get(
			context.Background(), name, metav1.GetOptions{})
		if err == nil {
			conditions, _, _ := unstructured.NestedSlice(obj.Object, "status", "conditions")
			for _, raw := range conditions {
				c, ok := raw.(map[string]any)
				if !ok {
					continue
				}
				if c["type"] == condType && c["status"] == wantStatus {
					return
				}
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("domain %q condition %q=%q not seen within %v", name, condType, wantStatus, timeout)
}

// waitForHeartbeatGone polls until the heartbeat CRD for the given uuid is absent.
func (e *envtestEnv) waitForHeartbeatGone(t *testing.T, uuid string, timeout time.Duration) {
	t.Helper()
	name := "test-host-" + uuid
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		_, err := e.DynClient.Resource(heartbeatGVR2).Get(
			context.Background(), name, metav1.GetOptions{})
		if err != nil {
			return // not found — gone
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("heartbeat CRD %q still exists after %v", name, timeout)
}

// deleteHeartbeat deletes the heartbeat CRD for the given uuid.
func (e *envtestEnv) deleteHeartbeat(t *testing.T, uuid string) {
	t.Helper()
	name := "test-host-" + uuid
	err := e.DynClient.Resource(heartbeatGVR2).Delete(
		context.Background(), name, metav1.DeleteOptions{})
	if err != nil {
		t.Fatalf("delete heartbeat %q: %v", name, err)
	}
}

// -- tests --------------------------------------------------------------------

// TestEnvtest_Validator_HashMatch verifies that the validator writes
// True/HashMatch on a fresh domain with matching hashes.
func TestEnvtest_Validator_HashMatch(t *testing.T) {
	env := newEnvtestEnvWithValidator(t)

	uuid := env.addDomain(t,
		[16]byte{0xaa, 0xaa, 0xaa, 0xaa, 0xbb, 0xbb, 0xcc, 0xcc, 0xdd, 0xdd, 0xee, 0xee, 0xff, 0xff, 0x00, 0x01},
		"vm-validator-match",
	)

	// Wait for operator to write both CRDs.
	env.waitForDomainStatus(t, uuid, "running", 10*time.Second)
	env.waitForHeartbeat(t, uuid, 10*time.Second)

	// Validator should write True/HashMatch.
	env.waitForCondition(t, uuid, v1alpha1.ConditionConsistent, "True", 10*time.Second)
}

// TestEnvtest_Validator_HeartbeatStale verifies that when heartbeat updates
// stop the validator writes False/HeartbeatStale after TTL + grace.
func TestEnvtest_Validator_HeartbeatStale(t *testing.T) {
	env := newEnvtestEnvWithValidator(t)

	rawUUID := [16]byte{0xaa, 0xaa, 0xaa, 0xaa, 0xbb, 0xbb, 0xcc, 0xcc, 0xdd, 0xdd, 0xee, 0xee, 0xff, 0xff, 0x00, 0x02}
	uuid := env.addDomain(t, rawUUID, "vm-validator-stale")

	env.waitForDomainStatus(t, uuid, "running", 10*time.Second)
	env.waitForHeartbeat(t, uuid, 10*time.Second)
	env.waitForCondition(t, uuid, v1alpha1.ConditionConsistent, "True", 10*time.Second)

	// Remove domain from fake-libvirt so the exporter stops sending heartbeats,
	// but keep the CRDs in place by not waiting for deletion.
	if err := env.FakeLibvirt.State().RemoveDomain(rawUUID); err != nil {
		t.Fatalf("RemoveDomain: %v", err)
	}

	// Freeze the heartbeat TTL by patching it to a very short value via the
	// dynamic client so the ticker detects staleness quickly.
	c, err := client.New(envtestCfg, client.Options{Scheme: validatorScheme()})
	if err != nil {
		t.Fatalf("create client: %v", err)
	}
	name := "test-host-" + uuid
	var hb v1alpha1.LibvirtDomainHeartbeat
	if err := c.Get(context.Background(), client.ObjectKey{Name: name}, &hb); err != nil {
		t.Fatalf("get heartbeat: %v", err)
	}
	patch := client.MergeFrom(hb.DeepCopy())
	hb.Status.TTL = "100ms"
	hb.Status.Observed = time.Now().Add(-2 * time.Second).UTC().Format(time.RFC3339Nano)
	if err := c.Status().Patch(context.Background(), &hb, patch); err != nil {
		t.Fatalf("patch heartbeat TTL: %v", err)
	}

	// Validator's ticker should now detect staleness.
	env.waitForCondition(t, uuid, v1alpha1.ConditionConsistent, "False", 10*time.Second)
}

// TestEnvtest_Validator_Orphan verifies that when a lvdhb is deleted the
// validator writes False/Orphan on the matching lvd.
func TestEnvtest_Validator_Orphan(t *testing.T) {
	env := newEnvtestEnvWithValidator(t)

	uuid := env.addDomain(t,
		[16]byte{0xaa, 0xaa, 0xaa, 0xaa, 0xbb, 0xbb, 0xcc, 0xcc, 0xdd, 0xdd, 0xee, 0xee, 0xff, 0xff, 0x00, 0x03},
		"vm-validator-orphan",
	)

	env.waitForDomainStatus(t, uuid, "running", 10*time.Second)
	env.waitForHeartbeat(t, uuid, 10*time.Second)
	env.waitForCondition(t, uuid, v1alpha1.ConditionConsistent, "True", 10*time.Second)

	// Delete the heartbeat CRD — the lvd becomes orphaned.
	env.deleteHeartbeat(t, uuid)
	env.waitForHeartbeatGone(t, uuid, 5*time.Second)

	// Validator's ticker should detect the orphan and write False/Orphan.
	env.waitForCondition(t, uuid, v1alpha1.ConditionConsistent, "False", 10*time.Second)
}
