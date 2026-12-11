<!--
SPDX-FileCopyrightText: 2026 cobaltcore-dev contributors

SPDX-License-Identifier: Apache-2.0
-->

# Dashboard features and UX notes

Short memory aid for interaction details that were explicitly discussed while
building the heartbeat timing debugger.

- Local Go server serving an embedded no-dependency browser dashboard plus SSE
  endpoints for live `u8s kubectl ... get lvdhbi748122 -ojson -w` data and fake
  local data.
- Canvas waveform renderer for heartbeat timing boxes, virtualized vertically so
  large host/VM sets do not create a huge backing canvas.
- Observation field switch between `status.status` and `status.xmlHash`, with
  `step: pre|post` rendering: `pre` extends the current value window; `post`
  closes the previous value window and shows the new current value immediately.
- Boxes key by field, VM UUID, host, window start, and rendered value. Repeated
  samples extend boxes and draw internal query ticks.
- Event-source markers: small white dots on box starts, box ends, and internal
  ticks when the corresponding observation source was `event`.
- Missed-libvirt-event diagnostic: magenta warning triangle for value-changing
  status transitions recovered by poll (`step: post`, current source `poll`).
- Latest open box can show a TTL expectation fade to the right; `gone` is treated
  as a normal state but rendered more subdued.
- Grouping modes: VM row with host lanes, or host row with VM lanes. Host names
  like `nodeNNN-bbMMM` sort by BB then node.
- Nested hover highlighting: exact lane gets the stronger highlight; the enclosing
  VM/host aggregate gets a softer highlight in both label table and waveform.
- Left labels are real selectable HTML (not canvas text), with resizable columns,
  double-click autofit, monospace text, fixed-size-friendly UUID/host defaults,
  and width remapping when grouping changes.
- Mouse interactions: wheel zooms horizontally over the waveform, drag pans time
  and scrolls vertically, Fit Data uses visible heartbeat data only, and follow-now
  mode autoscrolls unless the user intentionally pans/zooms horizontally.
- Double-clicking a lane toggles grouping while keeping the same `(VM UUID, host)`
  lane near the same vertical screen position; a short top/bottom guide-line pulse
  makes the target lane easier to find after reordering.
- Raw libvirt Events side panel: resizable height, resizable/autofit table columns,
  newest-first sorting, pretty lifecycle summaries, and unresolvable events kept as
  standalone diagnostics.
- Attributed raw libvirt Events also render as cyan lane dots. Clicking an event
  scrolls to the exact visible `(VM UUID, host)` lane, horizontally pans if needed,
  and plays a large fading pulse around the event marker.
- Raw event rows with exact UUID+host but no currently visible heartbeat lane are
  filtered from the panel; completely unresolvable events remain visible.
- Dashboard debug console logging is disabled by default; app version is shown in
  the status bar to detect stale embedded assets during local `go run` testing.
