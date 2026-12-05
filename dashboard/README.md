<!--
SPDX-FileCopyrightText: 2026 cobaltcore-dev contributors

SPDX-License-Identifier: Apache-2.0
-->

# Libvirt heartbeat timing dashboard

Run locally from the repository root:

```bash
go run ./dashboard
```

Then open <http://127.0.0.1:8865/>.

The UI connects to the live `cc-b0-qa-de-1` stream by default. Use the
**Fake data** button when you want generated local events instead.

The live endpoint uses the same command shape as the manual inspection flow:

```bash
u8s kubectl -- --context <context> get lvdhbi748122 -ojson -w
```

SSE endpoint shape:

```text
/api/<context>/stream
/api/<context>/libvirt-events
```

Example:

```text
http://127.0.0.1:8865/api/cc-b0-qa-de-1/stream
```

For UI testing without a cluster, use the fake stream:

```text
http://127.0.0.1:8865/api/fake/stream?n=50
http://127.0.0.1:8865/api/fake/libvirt-events
```

Useful flags:

```bash
go run ./dashboard --addr 127.0.0.1:8865 --resource lvdhbi748122
```

The canvas view stores heartbeat boxes client-side by field, VM, host, window
start, and rendered value. `step: pre` records extend the current value from
`prevObserved` to `observed`. `step: post` records close/extend the previous value
from `prevObserved` to `queried` and also add a zero-width marker for the new
current value at `observed`; the next `step: pre` sample extends that marker.
Queried timestamps are retained as internal vertical ticks unless they are the
current box end.

Visual diagnostics:

- White dots mark observations whose source is `event`.
- The latest box in each lane fades to the right for the heartbeat `ttl`, showing
  the expected state/hash while the current heartbeat is still fresh.
- Cyan dots near the top of a lane mark attributed raw libvirt Events from
  the separate Kubernetes Event side channel. Events without VM UUID, host, or a
  parseable timestamp stay in the bottom raw-event log only.
- Magenta warning triangles mark value-changing status transitions recovered by polling
  (`step: post`, `src: poll`, `value != prevValue`). These are missed-libvirt-event
  candidates: the state changed, but the exporter learned it from poll fallback
  rather than from the event stream.

The raw libvirt event log at the bottom can be resized by dragging its top edge.
Clicking an attributed raw libvirt event scrolls the matching VM/host lane into
view and applies the same nested lane highlight used by hover. Events with an
exact VM UUID/host but no currently visible heartbeat lane are hidden from the
log; events that cannot be resolved to a lane at all stay visible as standalone
diagnostics. If the event timestamp is outside the visible time range, the
dashboard pans horizontally without changing zoom and leaves a short-lived ring
around the raw-event marker that pulses and fades away. Autoscroll stays enabled
when only vertical scrolling is needed, but is disabled when clicking an event
requires horizontal panning.
Dragging the waveform pans horizontally and scrolls vertically.
Double-clicking a lane in the waveform toggles the grouping (`VM → hosts` ↔
`Host → VMs`) and keeps the same VM/host lane at approximately the same vertical
screen position. The target lane gets a short-lived top/bottom guide-line pulse
so it remains findable after rows reorder. Double-clicking outside a lane still
fits the data range.
