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

The UI connects to the live `cc-b0-qa-de-1` stream by default while
**autoconnect** is checked. Once the primary SSE stream opens, **Connect** becomes
**Disconnect**. Explicit disconnect unchecks **autoconnect**, closes all SSE
streams, and keeps the already-rendered libvirt heartbeat data in place. Nova CDC
open-ended boxes are closed at the disconnect time, so reconnecting starts new
Nova boxes and leaves a visible client-side CDC gap. Use the **Fake data** button
when you want generated local events instead; switching to fake data clears the
current client-side model because it is a different dataset.

The dashboard server reads Kubernetes directly with `client-go` using the standard
`KUBECONFIG` environment/default kubeconfig loading rules. It does not shell out to
`kubectl`/`u8s`. Heartbeat CRDs and raw libvirt Events use the
`--heartbeat-cluster` context (default `cc-b0-qa-de-1`), while the Nova DB snapshot
uses the `--nova-db-cluster` context (default `qa-de-1`) to execute `mysql` in the
`monsoon3/nova-mariadb` pod. The server also starts a managed local port-forward to
`monsoon3/svc/cdc` using `--cdc-cluster` (default `qa-de-1`) unless
`--cdc-port-forward=false` is set.

Equivalent manual heartbeat inspection flow:

```bash
kubectl --context cc-b0-qa-de-1 get lvdhbi748122 -ojson -w
```

SSE endpoint shape:

```text
/api/<context>/stream
/api/<context>/libvirt-events
/api/<context>/nova-instances
```

Example:

```text
http://127.0.0.1:8865/api/cc-b0-qa-de-1/stream
```

Experimental Nova CDC state stream:

```bash
curl -N -H 'Accept: text/event-stream' \
  'http://127.0.0.1:8865/api/qa-de-1/nova-instances'
```

On connect, the server subscribes to CDC first, queries `nova.instances` via a
Kubernetes exec into the `nova-mariadb` deployment, replays any buffered CDC
updates over that snapshot, then emits `nova-instances` snapshot batches followed
by live `nova-instance` events. It is filtered to Nova rows whose `host` or `node`
is in the libvirt data host families `node%-bb086`, `node%-bb087`, `node%-bb088`,
`node%-bb089`, or `node%-bb271`.
By default the dashboard binds `http://127.0.0.1:8000` itself and forwards it to the
CDC service. If that address is already in use, the server logs a warning and keeps
using the configured `--cdc-base-url`, which covers the case where you already have
a manual port-forward running. Use `--cdc-port-forward=false` when the CDC endpoint
is managed externally.

The UI connects to the Nova stream alongside the libvirt heartbeat stream and
exposes the Nova data as separate observations: `nova.vm_state`,
`nova.task_state`, `nova.power_state`, and `nova.host`. Nova CDC observations are
treated as complete current-state updates: repeated same-value updates extend the
current box and are shown as white sample bars, while value or host changes close
the old box and start a new one. The latest connected Nova value renders solid to
the later of the latest confirmed CDC timestamp and an estimated CDC-safe time
(`now - approx_delay`), then fades from there to wall-clock "now". The delay
estimate is a small client-side EMA of receive time minus CDC event time
(`approx = 0.88*approx + 0.12*measured`), making expected CDC delivery lag visible
instead of back-correcting a fully solid box on every update. Measurements are
ignored while the tab is hidden and briefly after it becomes visible again, because
browser background throttling can delay JavaScript delivery independently of CDC.
Client-side SSE disconnects close the open box so
reconnects leave a visible gap. Nova deletion/removal events, including terminal
`vm_state=deleted` or terminated rows, close all open Nova boxes for that VM
instead of creating/extending terminal zero-width deleted/none values. The **Host source** selector controls whether Nova observations are
placed on OpenStack `nova.host` lanes (default) or on the latest libvirt-reported
host lane. The selector only applies to Nova CDC observations: heartbeat fields
always use libvirt host lanes, so the selector is disabled and shown as
`libvirt` while `libvirt status` or `libvirt xmlHash` is selected. Switching back
to a Nova field restores the last selected Nova host-source mode.

The **enable details** checkbox is off by default for demo safety. The adjacent
**Details…** popover chooses which observations may be injected globally; by
default `libvirt xmlHash` is deselected to keep the overlay compact, and quick
presets provide `minimal`, `migration`, and `all` sets. When details are enabled,
clicking a normal waveform lane toggles selected-VM detail mode. The label table
is intentionally not clickable so names and UUIDs remain selectable text. The
primary observation lanes remain unchanged, and additional detail lanes for the
selected observations are injected for the selected VM. In `VM row → host lanes`
grouping, host-scoped libvirt detail lanes repeat under each VM/host lane, while
VM-scoped Nova CDC detail lanes appear once below the selected VM's host lanes. In
`Host row → VM lanes` grouping, host-scoped libvirt details and VM-scoped Nova
details appear directly below only the selected VM lane inside the selected host
group. Detail lanes are visually boxed with the selected lane/group and can be
toggled off by clicking the selected normal lane again. Clicking a detail lane
switches the whole board to that detail lane's observation.

For UI testing without a cluster, use the fake stream:

```text
http://127.0.0.1:8865/api/fake/stream?n=50
http://127.0.0.1:8865/api/fake/libvirt-events
```

Useful flags:

```bash
go run ./dashboard \
  --addr 127.0.0.1:8865 \
  --resource lvdhbi748122 \
  --heartbeat-cluster cc-b0-qa-de-1 \
  --nova-db-cluster qa-de-1 \
  --cdc-cluster qa-de-1 \
  --cdc-port-forward=true \
  --cdc-base-url http://127.0.0.1:8000
```

The canvas view stores heartbeat boxes client-side by field, VM, host, window
start, and rendered value. `step: pre` records extend the current value from
`prevObserved` to `observed`. `step: post` records close/extend the previous value
from `prevObserved` to `queried` and also add a zero-width marker for the new
current value at `observed`; the next `step: pre` sample extends that marker.
Queried timestamps are retained as internal vertical ticks unless they are the
current box end.
Older LibvirtDomainHeartbeat resources that do not include `step` are treated as
legacy poll slices: the UI uses `prevQueried → queried` when available and creates
a new immutable slice for each observation instead of trusting rewritten
`prevObserved` timestamps. These legacy slices do not get the latest-heartbeat TTL
expectation tail, because that would make the newest poll look like an extending
current-value window.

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
Dragging the waveform pans horizontally and scrolls vertically. Horizontal
trackpad wheel gestures (`deltaX`, e.g. two-finger left/right swipes on a
MacBook) pan the timeline without changing zoom; vertical wheel gestures still
zoom, and browser pinch/ctrl-wheel zoom gestures keep zoom semantics.
Hovering the `now` line highlights a wider hit area. Clicking it re-enables
autoscroll/follow-now and consumes the click/double-click gesture so it does not
also select lanes or toggle grouping. When autoscroll is already enabled,
wheel-zooming on the `now` line keeps `now` anchored and leaves autoscroll
enabled. The **smooth now line** checkbox keeps the wall-clock `now` marker
animating even when autoscroll is disabled; turning it off lets non-follow views
stay idle except for data or interaction updates.
The Grouping dropdown remains the explicit mode control, and the adjacent `⟳`
button quickly cycles to the next grouping option. If selected-VM detail mode is
enabled and a VM/host lane is selected, `⟳` uses that selected lane as the stable
anchor, matching the double-click behavior. Double-clicking a lane in the
waveform also toggles the grouping (`VM → hosts` ↔ `Host → VMs`) and keeps the
same VM/host lane at approximately the same vertical screen position. The target
lane gets a short-lived top/bottom guide-line pulse so it remains findable after
rows reorder. Double-clicking outside a lane still fits the data range.
