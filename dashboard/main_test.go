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
