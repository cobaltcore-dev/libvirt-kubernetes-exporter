<!--
SPDX-FileCopyrightText: 2026 cobaltcore-dev contributors

SPDX-License-Identifier: Apache-2.0
-->

# Validator operator reference

Reference for the `validator` binary and its `ValidatorController`. This is the
*what* (tunables, trigger sources, condition values); for the *why* see
[ADR 0042](../decisions/0042-validator-operator.md).

**Design intent, with code as authority.** Verified 2026-12 against
`internal/controllers/validator_controller.go` and `cmd/validator/main.go`.

## Tunables

| Flag / field | Type | Description |
|---|---|---|
| `HeartbeatCheckInterval` | `time.Duration` | How often the staleness ticker scans all heartbeats and orphaned domains. |
| `HeartbeatGrace` | `time.Duration` | Added to each heartbeat's own TTL before declaring it stale. Absorbs minor scheduling jitter. |
| `TransitionGrace` | `time.Duration` | Window after a hash change (`xmlHash.step == "post"`) during which a mismatch between `hb.xmlHash` and `lvd.xmlHash` is tolerated. Covers the write-race between the heartbeat writer and the domain-write controller. |

## Reconcile trigger sources

The controller has three independent sources that enqueue reconcile requests:

**1. `LibvirtDomainHeartbeat` watch (primary)**
Every write to a heartbeat object triggers a reconcile for the same name. This
is the main path: a fresh heartbeat is what normally drives the consistency
check.

**2. `LibvirtDomain` watch (secondary)**
Every write to a domain CRD also enqueues a reconcile. This allows the
transition grace window to clear immediately when the domain-write controller
propagates the new hash — without waiting for the ticker or the
`RequeueAfter` timer.

**3. Staleness ticker**
A background goroutine ticks at `HeartbeatCheckInterval` and enqueues:
- Any heartbeat whose age (`now - hb.status.observed`) exceeds
  `hb.status.ttl + HeartbeatGrace`.
- Any `LibvirtDomain` that has no heartbeat with the same name (orphan
  detection).

The ticker is the safety net: it catches domains that go silent without
triggering a watch event (e.g. the exporter stops writing).

## `Consistent` condition

The validator writes exactly one condition type, `Consistent`, on
`LibvirtDomain.status.conditions`. It is owned by field manager
`libvirt-kubernetes-validator` via SSA and does not interfere with other
conditions or status fields.

| Status | Reason | Meaning |
|--------|--------|---------|
| `Unknown` | `Initializing` | Heartbeat timestamp or TTL is unparseable; waiting for a valid write. |
| `False` | `HeartbeatStale` | No heartbeat update within `TTL + HeartbeatGrace`. The exporter may be down or the domain unreachable. |
| `True` | `HashMatch` | `lvd.status.xmlHash` matches `hb.status.xmlHash.value`. Domain data is current. |
| `False` | `HashMismatch` | Hashes differ and the transition grace window has expired. Domain data CRD is out of date. |
| `False` | `Orphan` | A `LibvirtDomain` exists with no matching `LibvirtDomainHeartbeat`. |

### Transition grace and requeue

When `hb.status.xmlHash.step == "post"` and `hb.status.xmlHash.prevValue ==
lvd.status.xmlHash`, the new hash is known to the heartbeat but has not yet
propagated to the domain CRD — a normal write-race. The validator returns
`True / HashMatch` and schedules a requeue at the exact moment the
`TransitionGrace` window expires. If the domain CRD catches up before then
(via the lvd watch), the requeue fires and re-evaluates to `True / HashMatch`
with no requeue. If it does not, the requeue fires and flips to
`False / HashMismatch`.

`LastTransitionTime` is preserved across reconciles when the condition status
does not change, so SSA sends a stable payload and the API server treats it as
a no-op.
