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

## Manifest

The intended rules, stated in the original review wording, are:

```text
- `value` is always valid at `observed`
- step = pre: `value` is valid since `prevObserved`
- step = post: `value` is valid since `observed`
- step = pre: `prevValue` is valid until `prevQueried`
- step = post: `prevValue` is valid until `queried`
- now the ugly thing:
  - step = pre: `prevValue` is valid at `prevQueried`
  - step = post: `prevValue is valid at `prevObserved`
- if observations are monotonous and not _exactly_ at the same time, then
  - a `step = post` window is never of time size zero
  - given a perfect connection (no write drops) we can reconstruct the whole value exactly (!) only from the "step = post" windows (and the very last one, currently not closed)
  - only the very first window may be zero time sized, while all further ones are nonzero time sized
```

The unbalanced backtick in this manifest is preserved verbatim. The explanations
below restate the same rules with normalized Markdown formatting.

## Interpreting the manifest

`value` is always the current value at `observed`. This is load-bearing for the
heartbeat/data-CRD validation pattern: a client can read `LibvirtDomain` and then
`LibvirtDomainHeartbeat` and compare `LibvirtDomain.status.xmlHash` with
`LibvirtDomainHeartbeat.status.xmlHash.value` without waiting for a later sample.

The subtlety is that the exported window is not always labelled by `value`:

- `step: pre` means the current value owns the window. Draw `value` from
  `prevObserved` to `observed`. The previous value is only known to have held up
  to `prevQueried`.
- `step: post` means the record closes the previous value's window while already
  publishing the new current value. Draw `prevValue` from `prevObserved` to
  `queried`. Draw `value` only as current at `observed` until a later `step: pre`
  record extends it.

**This deliberately avoids delaying heartbeat updates.** At a transition, we publish
the new `value` immediately for validation, but we attribute the just-closed
nonzero window to `prevValue`.

## Validating `LibvirtDomain` data with heartbeat hashes

The heartbeat hash record has two candidate hashes:

- `value`: the hash that is current at `observed`;
- `prevValue`: the hash that belonged to the previous side of the step window.

Validation consumers may need to accept either candidate during a narrow update
race: the exporter can publish the heartbeat transition before the data CRD write
with the matching new `LibvirtDomain.status.xmlHash` is visible to the client. The
safe rule is therefore not simply "accept `value` or `prevValue` forever". The
candidate must be interpreted through `step` and its timestamps:

- Prefer `xmlHash.value`. It is the current hash at `xmlHash.observed` and is the
  normal validation target.
- Treat `xmlHash.prevValue` as a transitional candidate only while the record that
  exposes it still describes the old side of a recent transition.
- For `step: post`, `prevValue` owns the closed window
  `prevObserved → queried`. It is reasonable for a reverse-order validation client
  to accept this hash as the immediately previous data version while handling the
  heartbeat-first/data-later race.
- For a long `step: pre` window, `prevValue` is old history. It may still be true
  that `prevValue` was valid at `prevQueried`, but it is no longer a good current
  validation candidate merely because it is present in the record.

A practical verifier should therefore use a freshness policy for `prevValue`, for
example:

```text
read LibvirtDomain first
read LibvirtDomainHeartbeat second

if data.status.xmlHash == heartbeat.status.xmlHash.value:
  accept current data

else if data.status.xmlHash == heartbeat.status.xmlHash.prevValue:
  accept only if the heartbeat hash record is still in the transition grace window
  implied by step/timestamps and the verifier's freshness budget

else:
  reject as stale, inconsistent, or outside the observed validation window
```

The exact freshness budget is a policy choice for the verifier. It should be short
relative to the heartbeat TTL and expected controller write latency. In particular,
`prevValue` should not validate data across an arbitrarily long `step: pre`
window.

When a domain disappears and is retained as `gone`, the operator also transitions
the XML-hash observation to `unknown`. This closes the previous concrete hash in
the same way as any other value change: `xmlHash.prevValue` owns the closed
pre-deletion window, while `xmlHash.value: unknown` is the current value from the
gone observation onward. Consumers should not treat the previous concrete hash as
current after that transition.

## Why both `queried` and `observed` matter

Polling has two times:

- `queried`: when the libvirt/API query started.
- `observed`: when the result was known and recorded.

For events, these collapse by construction: `queried == observed`.

For polls, `queried < observed` can create a small gap. Under `step: post`, the
old value is valid until `queried`, while the new value is valid at `observed`.
The interval between them is not backfilled. This is intentional: the exporter
does not pretend to know what happened while the query was in flight.

## First observation

The first observation has no known previous value. Therefore it is emitted as a
`step: pre` current-value point/window:

```yaml
value: running
step: pre
prevValue: unknown
prevQueried: <first queried>
prevObserved: <first observed>
queried: <first queried>
observed: <first observed>
```

On the observed-time axis this may be zero-width. That is honest: the first
sample establishes that the value is current at `observed`, but there is no prior
known duration to close.

## Transition example

Assume a VM was known `gone` and then an event reports it as `running`:

```yaml
value: running
src: event
step: post
prevValue: gone
prevObserved: 20:19:54
prevQueried: 20:19:54
queried: 20:29:30
observed: 20:29:30
```

Interpretation:

```text
20:19:54 ---------------- 20:29:30
gone gone gone gone gone | running is current here
```

The new `running` value is available immediately at `observed`. The nonzero
closed window belongs to `gone`. A later no-change `running` sample becomes
`step: pre` and extends the `running` window from its establishing observation.

## Assumptions

The reconstruction guarantees depend on these assumptions:

- observations are processed in order for a given `(field, VM, host)` stream;
- the watcher starts before the windows it wants to reconstruct are overwritten;
- distinct state-changing observations have monotonically advancing timestamps and
  are not exactly equal;
- missed libvirt transitions inside a poll gap remain unobservable and are not
  reconstructed magically.

If two distinct values are reported with identical timestamps, even `step: post`
can produce a zero-width closed window. The schema does not invent time to hide
that edge case.

## Lost watch updates and unknown terrain

A perfect Kubernetes watch connection gives the strongest reconstruction: every
`step: post` transition window arrives, and the client can rebuild the full value
history plus the final still-open value.

Real clients should not assume this. The useful guarantee we want is weaker but
still strong: a client should not have to silently paint through a missing segment.
If a watch update is lost and the next records no longer provide a continuous
chain of windows, the client can detect the uncovered time span and render it as
unknown terrain.

The rule for a reconstructing client is:

1. Convert records into explicit intervals using the algorithms below.
2. Keep the covered intervals per `(field, VM, host)` stream.
3. When a new interval starts after the end of known coverage, insert a special
   `unknown`/empty interval for the gap.
4. When a new interval overlaps known coverage with the same value, merge or
   extend it.
5. When a new interval overlaps known coverage with a different value, report a
   conflict or reorder/drop condition rather than hiding it.

This detects missing **value coverage**. It does not necessarily detect every
dropped Kubernetes watch event: losing a redundant same-value heartbeat sample may
leave no semantic gap. Conversely, losing a transition record can become visible
as an uncovered interval once a later record cannot attach cleanly to the existing
coverage.

Dashboards should render these uncovered intervals differently from observed
`unknown` state values. An observed `unknown` value is data from the exporter; an
uncovered interval is absence of client-side evidence.

## Missing libvirt events versus poll fallback

The exporter relies on libvirt events for timely transitions, with polling as a
fallback. A transition discovered by polling is therefore important diagnostic
evidence: the state changed, but the event stream did not deliver the transition
that should ideally have announced it.

In heartbeat records this shows up as a value-changing observation whose current
source is `poll` rather than `event` — in practice, a `step: post` record with
`src: poll`. This should be logged, and it is a good future alert signal for
"missed libvirt event; transition recovered by poll".

This is different from a lost Kubernetes watch update. A missed libvirt event is
an upstream observation gap inside the exporter; the exporter can only discover it
when polling sees the new value later. A lost Kubernetes watch update is a
downstream client-history gap; the exporter may have written the correct record,
but the client did not see it.

## Converting to a step time series

Yes, the representation is convertible to a step-pre/step-post style time series.
The safest conversion first turns each record into explicit intervals, then feeds
those intervals into a plotting library.

### Exact, query-aware conversion

For each observation record in watch order:

1. Parse `prevObserved`, `prevQueried`, `queried`, and `observed`.
2. If `step == "post"`:
   - emit a closed interval for the old value:
     `prevValue` from `prevObserved` to `queried`;
   - emit or remember a point marker for the new value at `observed`.
3. If `step == "pre"`:
   - emit/update the current interval:
     `value` from `prevObserved` to `observed`.
4. Coalesce adjacent intervals with the same value when their end/start times
   touch and no gap needs to be shown.
5. Preserve gaps. In particular, for poll-detected transitions, the interval
   `queried → observed` may be unknown.

This keeps the query/observation distinction intact.

### Collapsed plotting conversion

Many plotting APIs only want a single timestamp axis and cannot represent the
`queried < observed` nuance. In that case, explicitly choose an approximation.
The usual dashboard-friendly projection is an **observed-time projection**:

- use `observed` as the right edge of transition records;
- use `prevObserved` as the left edge;
- treat `queried → observed` poll latency as too small to display or as part of
  the transition instant.

Observed-time algorithm:

```text
for each record in watch order:
  if step == "post":
    add interval [prevObserved, observed) labelled prevValue
    add point at observed labelled value
  if step == "pre":
    add/update interval [prevObserved, observed] labelled value
coalesce adjacent intervals with the same label
```

To feed a typical `where="post"` step plot after intervalization:

```text
intervals = sorted non-overlapping intervals [start, end, value]
x = [intervals[0].start]
y = [intervals[0].value]
for each interval in intervals:
  append interval.end to x
  append next interval's value to y, or repeat interval.value for the final end
plot step(x, y, where="post")
```

If the plotting library supports explicit spans or stairs, prefer those over raw
`step()` points because they make gaps and zero-width first observations easier
to represent honestly.
