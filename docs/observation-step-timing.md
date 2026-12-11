<!--
SPDX-FileCopyrightText: 2026 cobaltcore-dev contributors

SPDX-License-Identifier: Apache-2.0
-->

# Observation step timing manifest

This document explains the `step: pre|post` timing choice for
`LibvirtDomainHeartbeat.status.status` and `.status.xmlHash` observation records.
It is a companion explanation to the durable decision records:

- [ADR 0015 — `ObservedValue[T]`: one level of history per tracked field](decisions/0015-observedvalue-one-level-history.md)
- [ADR 0016 — Time-slice guarantee: `q`/`t` samples and stepped constant-state windows](decisions/0016-time-slice-guarantee.md)
- [ADR 0017 — Split data CRD from heartbeat/validation CRD](decisions/0017-heartbeat-data-crd-split.md)

The short version: `value` must be available immediately for validation, but the
nonzero window emitted at a transition still belongs to the value that just ended.
`step` says which side of the step function owns the exported window.

## The problem

![](./libvirt-exporter-step-pre-post.svg)

Suppose we have an observation window (blue) after an operator startup that has `prevValue` as `unknown` and `value` as `running` for a VM.
Now, after some time this window is extended (green) by a poll that again observes the VM as `running`.
Both windows should convey that a transition `unknown -> running` happened _at the beginning of the window_ (later called `step=pre`).
Now, suppose an event comes in `running -> paused`. We want to immediately create an update to make this new state available to Kubernetes. Our approach is to again emit a window-extension, but now with a transition `running -> paused` that is asserted to happen _at the end of the window_ (called `step=post` later on). After a while then the next poll may again observe the VM to be still `paused` via a poll and for that we emit a new window of the same transition `running -> paused` which is now at the beginning of this new window.

## Manifest

While the previous elaboration is not yet a specification, we here state the intended invariants that an implementation should preserve:

- `value` is always valid at `observed`
- `step = pre`: `value` is valid since `prevObserved`
- `step = post`: `value` is valid since `observed`
- `step = pre`: `prevValue` is valid until `prevQueried`
- `step = post`: `prevValue` is valid until `queried`
- now the ugly thing:
  - `step = pre`: `prevValue` is valid at `prevQueried`
  - `step = post`: `prevValue` is valid at `prevObserved`
- if observations are monotonous and not _exactly_ at the same time, then
  - a `step = post` window is never of time size zero
  - given a perfect connection (no write drops) we can reconstruct the whole value exactly (!) only from the `step = post` windows (and the very last one, currently not closed)
  - only the very first window may be zero time sized, while all further ones are nonzero time sized

## Validating `LibvirtDomain` data with heartbeat hashes

The heartbeat hash record has two candidate hashes:

- `value`: the hash that is current at `observed`;
- `prevValue`: the hash that belonged to the previous side of the step window.

Validation consumers may need to accept either candidate during a narrow update
race: the exporter can publish the heartbeat transition before the data CRD write
with the matching new `LibvirtDomain.status.xmlHash` is visible to the client. The
safe rule is therefore not simply "accept `value` or `prevValue` forever". The
candidate must be interpreted through `step` and its timestamps.

A practical verifier should therefore use a freshness policy for `prevValue`, for
example:

```text
read LibvirtDomain first
read LibvirtDomainHeartbeat second

heartbeatAge = now - heartbeat.status.observed
maxHeartbeatAge = heartbeat.status.ttl + clock-skew/freshness budget
transitionGrace = short controller/write/read skew budget

if heartbeatAge > maxHeartbeatAge:
  reject because the heartbeat itself is stale

if data.status.xmlHash == heartbeat.status.xmlHash.value:
  accept current data

else if data.status.xmlHash == heartbeat.status.xmlHash.prevValue:
  if heartbeat.status.xmlHash.step == "post":
    transitionAge = now - heartbeat.status.xmlHash.observed
  else if heartbeat.status.xmlHash.step == "pre":
    transitionAge = now - heartbeat.status.xmlHash.prevObserved
  else:
    reject as malformed

  if transitionAge <= transitionGrace:
    accept previous data during the write-visibility race
  else:
    reject as old data from before the current hash window

else:
  reject as stale, inconsistent, or outside the observed validation window
```

There are two separate budgets here: heartbeat freshness says whether the
operator is still updating the validation record at all, while `transitionGrace`
says how long an old `prevValue` may cover the heartbeat-first/data-later write
race. The exact `transitionGrace` is a policy choice for the verifier, but it
should be short relative to the heartbeat TTL and expected controller write
latency. In particular, `prevValue` should not validate data for the whole
heartbeat TTL and should not validate data across an arbitrarily long `step: pre`
window.
