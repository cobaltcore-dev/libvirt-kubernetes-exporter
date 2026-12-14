<!--
SPDX-FileCopyrightText: 2026 cobaltcore-dev contributors

SPDX-License-Identifier: Apache-2.0
-->

# 0041 — Keep heartbeat state labels despite duplicate watch events

Status: accepted · Date: 2026-12 · Depends on: 0017, 0021, 0039

## Context

`LibvirtDomainHeartbeat` carries labels such as
`libvirt.kvm.cloud.sap/state` so that operators and simple clients can select and
debug heartbeat resources directly. The heartbeat also has a status subresource
([[0017-heartbeat-data-crd-split]]), so Kubernetes does not persist `.status` via
the normal object update path. When both labels/metadata and status change, the
exporter cannot update them in one Kubernetes request: it must update the main
object and then update `/status` ([[0021-optimistic-k8s-writes]]).

A watch client can therefore see two events for one logical state transition:
one caused by the main object update and one caused by the status update. This is
visible in timeline/debugging clients and requires client-side deduplication.

There is a possible optimization: stop updating the dynamic state label on the
heartbeat resource. Clients that need label-based discovery could instead query
the slower data CRD (`LibvirtDomain`), which also carries labels
([[0039-nova-metadata-labels-and-status]]), using Kubernetes metadata-only
content negotiation (`Accept: application/json;as=PartialObjectMetadata;g=meta.k8s.io;v=v1`).
That returns a `PartialObjectMetadataList` containing names, labels, UIDs and
resource versions, but not the full object status. The client could then fetch or
watch the precise corresponding heartbeat resources by name.

## Decision

Keep updating the heartbeat state label for now. Treat duplicate heartbeat watch
events caused by separate object/status writes as the lesser evil, and handle
them in clients by deduplicating logical observation records rather than removing
direct labelability from the heartbeat CRD.

The metadata-only data-CRD discovery path remains a possible future escape hatch
if heartbeat watch amplification becomes a measured problem.

## Consequences

Heartbeat resources remain directly useful with ordinary `kubectl` label
selectors and with simple watch clients. A consumer can ask for heartbeat objects
by state/host/VM labels without first consulting another resource type.

The cost is that clients watching heartbeat resources must tolerate duplicate
events with different Kubernetes `resourceVersion`s but identical logical
observation payloads. Deduplication must key on the observation content — for
example field, VM UUID, host, step, value, previous value, timestamps and sources
— not on `resourceVersion`.

This keeps the operational model simple at the expense of some extra watch noise
on state changes. The current judgement is that this noise is smaller than the
complexity and race surface of a two-step discovery/read procedure.

## Alternatives rejected

- **Drop or disable heartbeat state-label updates.** This would avoid one source
  of duplicate heartbeat watch events because state transitions would no longer
  require a main-object label update plus a `/status` update. It would also make
  the heartbeat less self-contained and less useful for direct Kubernetes
  inspection.
- **Discover through `LibvirtDomain` metadata, then read exact heartbeats.** A
  client can list data CRDs with a label selector and request
  `PartialObjectMetadata` so that full data CRDs are not transferred, then query
  the corresponding heartbeat names. This is technically viable, but it couples
  heartbeat consumers to the data CRD, needs fallback for endpoints that do not
  support metadata-only negotiation, adds extra round trips, and introduces races
  between the metadata list and heartbeat reads.
- **Accept only metadata-only discovery as the public filtering mechanism.** This
  optimizes API payload size but makes the common debugging path depend on a less
  familiar API shape instead of `kubectl get ... -l ...` against the heartbeat
  resource itself.
