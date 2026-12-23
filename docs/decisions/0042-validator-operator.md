<!--
SPDX-FileCopyrightText: 2026 cobaltcore-dev contributors

SPDX-License-Identifier: Apache-2.0
-->

# 0042 — Validator operator: separate process for consistency checks

Status: accepted · Date: 2026-12

## Context

The exporter pipeline (Observer → Tracker → Exporter) is a faithful, low-latency
writer: it exports what libvirt reports, as fast as possible, without
interpretation.

Consumers of `LibvirtDomain` CRDs need a reliable signal for whether a domain's
data CRD is current and matches its heartbeat. Without that signal they must
re-derive staleness logic themselves or poll both CRDs and diff them manually.

## Decision

Consistency validation lives in a separate `validator` binary
(`cmd/validator/main.go`) with its own controller-runtime manager. The
`ValidatorController` (`internal/controllers/validator_controller.go`) writes a
single `Consistent` condition on the `LibvirtDomain` status subresource via SSA,
owned by field manager `libvirt-kubernetes-validator`. It never touches heartbeat
objects.

**Transition grace window.** The heartbeat sees the new XML hash before the
domain-write controller propagates it to the `LibvirtDomain` CRD — a write-race
window of typically milliseconds, bounded by `TransitionGrace`. When
`hb.xmlHash.step == "post"` and `hb.xmlHash.prevValue == lvd.xmlHash`, the
mismatch is tolerated for the remaining grace duration. `validate` returns that
duration to `Reconcile`, which passes it to `ctrl.Result{RequeueAfter}` so the
controller re-evaluates at the exact moment the window expires. If the lvd has
not caught up by then it flips to `False / HashMismatch` immediately — no relying
on the next ticker tick.

## Consequences

The exporter remains a faithful writer with no validation logic. Consistency
state is a first-class field on the `LibvirtDomain` CRD, queryable with standard
Kubernetes tooling. The validator can be deployed, scaled, and restarted
independently. The transition grace window means a brief hash mismatch during a
normal XML-change propagation does not produce a false `Inconsistent` signal.

## Alternatives rejected

- **Validation inside the exporter.** Would avoid a second binary, but couples
  write throughput control with consistency judgement and makes both harder to
  test in isolation.
- **Periodic batch job.** Simpler operationally, but detection latency is the
  job interval; misses events between runs.
