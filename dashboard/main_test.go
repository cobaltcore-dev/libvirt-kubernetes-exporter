// SPDX-FileCopyrightText: 2026 cobaltcore-dev contributors
//
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"testing"
	"time"
)

func TestNormalizeHeartbeatObject(t *testing.T) {
	raw := json.RawMessage(`{
    "metadata": {
      "name": "node007-bb088-4135644a",
      "uid": "uid-1",
      "resourceVersion": "42",
      "labels": {
        "libvirt.kvm.cloud.sap/uuid": "4135644a",
        "libvirt.kvm.cloud.sap/name": "instance-4135644a",
        "libvirt.kvm.cloud.sap/nova-name": "demo-vm"
      }
    },
    "status": {
      "host": "node007-bb088",
      "driver": "CH",
      "observed": "2026-12-04T16:52:43.157097Z",
      "status": {
        "value": "running",
        "queried": "2026-12-04T16:52:43.157097Z",
        "observed": "2026-12-04T16:52:43.157097Z",
        "src": "poll",
        "step": "pre",
        "prevValue": "unknown",
        "prevSrc": "poll",
        "prevQueried": "2026-12-04T16:52:36.254406Z",
        "prevObserved": "2026-12-04T16:52:36.254406Z"
      },
      "xmlHash": {
        "value": "f9640bb279626213",
        "queried": "2026-12-04T16:52:43.157097Z",
        "observed": "2026-12-04T16:52:43.157097Z",
        "src": "poll",
        "step": "pre",
        "prevValue": "unknown",
        "prevSrc": "poll",
        "prevQueried": "2026-12-04T16:52:36.254406Z",
        "prevObserved": "2026-12-04T16:52:36.254406Z"
      }
    }
  }`)

	event, ok := normalizeHeartbeat("cc-b0-qa-de-1", raw)
	if !ok {
		t.Fatal("expected heartbeat object to normalize")
	}
	if event.Context != "cc-b0-qa-de-1" {
		t.Errorf("context = %q", event.Context)
	}
	if event.VMUUID != "4135644a" {
		t.Errorf("vm uuid = %q", event.VMUUID)
	}
	if event.NovaName != "demo-vm" {
		t.Errorf("nova name = %q", event.NovaName)
	}
	if event.Host != "node007-bb088" {
		t.Errorf("host = %q", event.Host)
	}
	if event.Status.Value != "running" {
		t.Errorf("status value = %q", event.Status.Value)
	}
	if event.Status.Step != "pre" {
		t.Errorf("status step = %q", event.Status.Step)
	}
	if event.XMLHash.Value != "f9640bb279626213" {
		t.Errorf("xmlHash value = %q", event.XMLHash.Value)
	}
}

func TestEmitKubernetesJSONHandlesListsAndWatchEnvelopes(t *testing.T) {
	raw := json.RawMessage(`{
    "items": [
      {
        "metadata": {"name": "one", "labels": {"libvirt.kvm.cloud.sap/uuid": "uuid-1"}},
        "status": {"host": "node-a", "status": {"value": "running"}}
      },
      {
        "type": "MODIFIED",
        "object": {
          "metadata": {"name": "two", "labels": {"libvirt.kvm.cloud.sap/uuid": "uuid-2"}},
          "status": {"host": "node-b", "status": {"value": "paused"}}
        }
      }
    ]
  }`)

	var events []dashboardEvent
	emitKubernetesJSON("ctx", raw, func(event dashboardEvent) {
		events = append(events, event)
	})

	if len(events) != 2 {
		t.Fatalf("got %d events, want 2", len(events))
	}
	if events[0].VMUUID != "uuid-1" || events[0].Host != "node-a" {
		t.Errorf("first event = %#v", events[0])
	}
	if events[1].VMUUID != "uuid-2" || events[1].Host != "node-b" {
		t.Errorf("second event = %#v", events[1])
	}
}

func TestSafePathToken(t *testing.T) {
	for _, value := range []string{"cc-b0-qa-de-1", "fake", "context_1.2"} {
		if !safePathToken(value) {
			t.Errorf("expected %q to be accepted", value)
		}
	}
	for _, value := range []string{"../secret", "ctx/slash", "ctx?query", ""} {
		if safePathToken(value) {
			t.Errorf("expected %q to be rejected", value)
		}
	}
}

func TestHeartbeatContextAllowed(t *testing.T) {
	cfg := config{heartbeatCluster: "cc-b0-qa-de-1"}
	for _, value := range []string{"cc-b0-qa-de-1", "cc-d0-qa-de-1"} {
		if !heartbeatContextAllowed(cfg, value) {
			t.Errorf("expected %q to be allowed", value)
		}
	}
	for _, value := range []string{"qa-de-1", "cc-b1-qa-de-1", "prod", "fake"} {
		if heartbeatContextAllowed(cfg, value) {
			t.Errorf("expected %q to be rejected", value)
		}
	}
}

func TestCDCContextAllowed(t *testing.T) {
	cfg := config{cdcCluster: "qa-de-1"}
	if !cdcContextAllowed(cfg, "qa-de-1") {
		t.Fatal("expected qa-de-1 to be allowed")
	}
	for _, value := range []string{"cc-b0-qa-de-1", "cc-d0-qa-de-1", "prod", "fake"} {
		if cdcContextAllowed(cfg, value) {
			t.Errorf("expected %q to be rejected", value)
		}
	}
}

func TestCDCBaseURLListen(t *testing.T) {
	host, port, err := cdcBaseURLListen("http://127.0.0.1:18000")
	if err != nil {
		t.Fatal(err)
	}
	if host != "127.0.0.1" || port != 18000 {
		t.Fatalf("got %s:%d, want 127.0.0.1:18000", host, port)
	}
	for _, value := range []string{"https://127.0.0.1:8000", "http://127.0.0.1", "http://127.0.0.1:8000/cdc"} {
		if _, _, err := cdcBaseURLListen(value); err == nil {
			t.Errorf("expected %q to be rejected", value)
		}
	}
}

func TestParseNovaInstanceSnapshotTSVSkipsWrapperNoise(t *testing.T) {
	rows, err := parseNovaInstanceSnapshotTSV("Syncing kubeconfig /tmp/config with registry\n" +
		"bed2049e-6a45-4449-88c5-16601c6a9e90\ti748122-tmp-03\ti748122-tmp-03\tnode002-bb088\tnode002-bb088\tnode007-bb088\tqa-de-1b\tactive\tNULL\t1\t2026-12-07 12:30:18\t0\tNULL\tNULL\n")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("got %d rows, want 1", len(rows))
	}
	if rows[0].UUID != "bed2049e-6a45-4449-88c5-16601c6a9e90" {
		t.Errorf("uuid = %q", rows[0].UUID)
	}
	if rows[0].TaskState != "" {
		t.Errorf("task_state = %q, want empty", rows[0].TaskState)
	}
	if rows[0].PowerState != 1 {
		t.Errorf("power_state = %d", rows[0].PowerState)
	}
}

func TestMakeFakeDomainsStartsNearNow(t *testing.T) {
	now := time.Date(2026, 12, 4, 19, 15, 0, 0, time.UTC)
	domains := makeFakeDomains(25, now)

	if len(domains) != 25 {
		t.Fatalf("got %d fake domains, want 25", len(domains))
	}
	for _, domain := range domains {
		if domain.Queried.After(now) {
			t.Errorf("initial queried is in the future: %s > %s", domain.Queried, now)
		}
		if domain.Queried.Before(now.Add(-30 * time.Second)) {
			t.Errorf("initial queried is too far behind now: %s", domain.Queried)
		}
		if domain.PrevObserved.After(domain.Queried) {
			t.Errorf("prevObserved should not be after queried: prev=%s queried=%s", domain.PrevObserved, domain.Queried)
		}
	}
}
