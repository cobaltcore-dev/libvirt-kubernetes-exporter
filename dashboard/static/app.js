// SPDX-FileCopyrightText: 2026 cobaltcore-dev contributors
//
// SPDX-License-Identifier: Apache-2.0

(() => {
  'use strict';

  const appVersion = 'legacy-heartbeat-slices-2026-12-09';
  const dashboardDebugEnabled = false;
  const debugVMUUID = '23ba86ea-60a6-488e-b993-547d62609b20';
  const monoFont = 'ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, "Liberation Mono", "Courier New", monospace';
  const minViewDuration = 100;
  const maxViewDuration = 24 * 60 * 60 * 1000;
  const novaCDCDelayAlpha = 0.88;
  const novaCDCDelayDefaultMs = 1500;
  const novaCDCDelayMaxMs = 60_000;
  const novaCDCDelayVisibilityGraceMs = 5000;
  let novaCDCDelayMeasurementPausedUntil = 0;

  const statusColors = new Map(Object.entries({
    nostate: '#667085',
    running: '#35c878',
    blocked: '#7c9cff',
    paused: '#f5b841',
    shutdown: '#a7adba',
    shutoff: '#697386',
    crashed: '#f97066',
    pmsuspended: '#b47cff',
    unknown: '#9aa4b2',
    hanging: '#ff8a4c',
    gone: '#4b5565',
    deleted: '#2d3648',
    invalid: '#ff4d8d',
  }));

  const novaVMStateColors = new Map(Object.entries({
    active: '#35c878',
    stopped: '#697386',
    paused: '#f5b841',
    suspended: '#b47cff',
    resized: '#7c9cff',
    rescued: '#7c9cff',
    soft_deleted: '#4b5565',
    deleted: '#2d3648',
    error: '#f97066',
    building: '#62b8ff',
    shelved: '#8da1b5',
    shelved_offloaded: '#667085',
    unknown: '#9aa4b2',
  }));

  const novaPowerStateColors = new Map(Object.entries({
    '0 nostate': '#667085',
    '1 running': '#35c878',
    '3 paused': '#f5b841',
    '4 shutdown': '#697386',
    '6 crashed': '#f97066',
    '7 suspended': '#b47cff',
    unknown: '#9aa4b2',
  }));

  const novaObservationFields = ['nova.vm_state', 'nova.task_state', 'nova.power_state', 'nova.host'];
  const groupingModes = ['vm-host', 'host-vm'];
  const detailObservationFields = ['status', 'xmlHash', 'nova.vm_state', 'nova.task_state', 'nova.power_state', 'nova.host'];
  const detailPresetFields = {
    minimal: ['status', 'nova.task_state', 'nova.host'],
    migration: ['status', 'nova.vm_state', 'nova.task_state', 'nova.power_state', 'nova.host'],
    all: detailObservationFields,
  };
  const observationLabels = new Map(Object.entries({
    status: 'libvirt status',
    xmlHash: 'libvirt xmlHash',
    'nova.vm_state': 'Nova vm_state',
    'nova.task_state': 'Nova task_state',
    'nova.power_state': 'Nova power_state',
    'nova.host': 'Nova host',
  }));

  const els = {
    canvas: document.getElementById('timelineCanvas'),
    tooltip: document.getElementById('tooltip'),
    context: document.getElementById('contextInput'),
    autoconnect: document.getElementById('autoconnectCheckbox'),
    connect: document.getElementById('connectButton'),
    fake: document.getElementById('fakeButton'),
    grouping: document.getElementById('groupingSelect'),
    groupingCycle: document.getElementById('groupingCycleButton'),
    hostBasis: document.getElementById('hostBasisSelect'),
    field: document.getElementById('fieldSelect'),
    filter: document.getElementById('filterInput'),
    follow: document.getElementById('followCheckbox'),
    smoothNow: document.getElementById('smoothNowCheckbox'),
    details: document.getElementById('detailsCheckbox'),
    detailOptions: document.getElementById('detailOptionsButton'),
    detailOptionsPopover: document.getElementById('detailOptionsPopover'),
    rawEvents: document.getElementById('rawEventsCheckbox'),
    fit: document.getElementById('fitButton'),
    reset: document.getElementById('resetButton'),
    dot: document.getElementById('connectionDot'),
    connectionText: document.getElementById('connectionText'),
    eventCount: document.getElementById('eventCount'),
    rawEventCount: document.getElementById('rawEventCount'),
    boxCount: document.getElementById('boxCount'),
    laneCount: document.getElementById('laneCount'),
    rangeText: document.getElementById('rangeText'),
    appVersion: document.getElementById('appVersion'),
    rawEventLog: document.getElementById('rawEventLog'),
    rawEventPanel: document.querySelector('.raw-event-panel'),
    rawEventPanelResize: document.getElementById('rawEventPanelResize'),
    rawEventColumns: document.getElementById('rawEventColumns'),
  };

  class HeartbeatModel {
    constructor() {
      this.boxes = new Map();
      this.markers = [];
      this.markerMap = new Map();
      this.rawEvents = [];
      this.rawEventMap = new Map();
      this.libvirtHostByVM = new Map();
      this.novaOpenBoxes = new Map();
      this.novaConnectionUp = false;
      this.novaGapStart = NaN;
      this.novaCDCDelayMs = NaN;
      this.eventCount = 0;
      this.minTime = Infinity;
      this.maxTime = -Infinity;
    }

    clear() {
      this.boxes.clear();
      this.markers = [];
      this.markerMap.clear();
      this.rawEvents = [];
      this.rawEventMap.clear();
      this.libvirtHostByVM.clear();
      this.novaOpenBoxes.clear();
      this.novaConnectionUp = false;
      this.novaGapStart = NaN;
      this.novaCDCDelayMs = NaN;
      this.eventCount = 0;
      this.minTime = Infinity;
      this.maxTime = -Infinity;
    }

    ingest(event) {
      this.eventCount++;
      if (event.vmUUID && event.host) this.libvirtHostByVM.set(event.vmUUID, event.host);
      this.ingestObservation('status', event, event.status);
      this.ingestObservation('xmlHash', event, event.xmlHash);
    }

    ingestNovaInstance(event) {
      this.eventCount++;
      this.observeNovaCDCDelay(event);
      const vmUUID = event.vmUUID || event.uuid || 'unknown-vm';
      if (novaEventRemoved(event)) {
        this.closeNovaBoxesForVM(vmUUID, novaRemovalTime(event), 'nova-delete');
        return;
      }
      const novaHost = event.hypervisor || event.host || event.node || 'nova-unknown-host';
      const libvirtHost = this.libvirtHostByVM.get(vmUUID) || novaHost;
      const base = {
        context: event.context || '',
        name: event.name || `nova-${vmUUID}`,
        vmUUID,
        vmName: event.vmName || event.displayName || '',
        novaName: event.vmName || event.displayName || '',
        host: novaHost,
        novaHost,
        libvirtHost,
        ttl: '',
      };
      for (const field of novaObservationFields) {
        const observation = novaObservationRecord(field, event);
        if (observation) this.ingestNovaObservation(field, base, observation);
      }
    }

    observeNovaCDCDelay(event) {
      if (!event || event.snapshot) return;
      const now = Date.now();
      if (document.hidden || now < novaCDCDelayMeasurementPausedUntil) return;
      const row = event.after || event.before || event;
      const observed = parseTime(event.observed || formatNovaTime(row?.updatedAt || row?.updated_at || event.updatedAt));
      if (!Number.isFinite(observed)) return;
      const measured = clamp(now - observed, 0, novaCDCDelayMaxMs);
      this.novaCDCDelayMs = Number.isFinite(this.novaCDCDelayMs)
        ? novaCDCDelayAlpha * this.novaCDCDelayMs + (1 - novaCDCDelayAlpha) * measured
        : measured;
    }

    novaApproxDelayMs() {
      return Number.isFinite(this.novaCDCDelayMs) ? this.novaCDCDelayMs : novaCDCDelayDefaultMs;
    }

    ingestNovaObservation(field, event, observation) {
      if (!observation) return;
      const observed = parseTime(observation.observed || observation.queried);
      if (!Number.isFinite(observed)) return;

      const vmUUID = event.vmUUID || event.name || 'unknown-vm';
      const host = event.novaHost || event.host || 'unknown-host';
      const value = observation.value || 'unknown';
      const pathKey = `${field}|${vmUUID}`;
      const current = this.novaOpenBoxes.get(pathKey);
      const sameHost = current && (current.novaHost || current.host) === host;
      const sameValue = current && current.value === value;
      const src = observation.src || 'nova-cdc';

      if (current && (!sameHost || !sameValue)) {
        this.closeNovaBox(current, observed, src);
        this.novaOpenBoxes.delete(pathKey);
      }

      const open = this.novaOpenBoxes.get(pathKey);
      if (open && sameHost && sameValue) {
        this.extendNovaBox(open, observed, src);
        return;
      }

      const prevObserved = parseTime(observation.prevObserved || observation.observed || observation.queried);
      const useSnapshotHistory = observation.src === 'nova-snapshot' && !Number.isFinite(this.novaGapStart);
      const start = useSnapshotHistory && Number.isFinite(prevObserved) ? Math.min(prevObserved, observed) : observed;
      const startText = useSnapshotHistory
        ? (observation.prevObserved || observation.observed || observation.queried)
        : (observation.observed || observation.queried);
      const box = this.createNovaBox(field, event, observation, {
        value,
        start,
        startText,
        observed,
        src,
      });
      this.novaOpenBoxes.set(pathKey, box);
    }

    createNovaBox(field, event, observation, window) {
      const vmUUID = event.vmUUID || event.name || 'unknown-vm';
      const host = event.novaHost || event.host || 'unknown-host';
      const key = `${field}|${vmUUID}|${host}|${window.startText || window.start}|${window.value}|nova-current`;
      const box = {
        key,
        field,
        vmUUID,
        vmName: event.vmName || '',
        novaName: event.novaName || '',
        objectName: event.name || '',
        host,
        novaHost: event.novaHost || host,
        libvirtHost: event.libvirtHost || host,
        value: window.value,
        prevValue: observation.prevValue || 'unknown',
        src: window.src,
        prevSrc: observation.prevSrc || '',
        step: observation.step || 'pre',
        transitionValue: window.value,
        ttlMs: NaN,
        start: window.start,
        startText: window.startText,
        latestQueried: window.observed,
        latestSrc: window.src,
        latestObserved: window.observed,
        firstObserved: window.observed,
        openEnded: true,
        openUntil: NaN,
        sourceKind: 'nova-cdc',
        samples: [],
        sampleMap: new Map(),
        observed: [],
      };
      this.boxes.set(key, box);
      this.extendNovaBox(box, window.observed, window.src);
      return box;
    }

    extendNovaBox(box, observed, src) {
      if (!Number.isFinite(observed)) return;
      box.openEnded = true;
      box.openUntil = NaN;
      box.latestQueried = Math.max(box.latestQueried, observed);
      box.latestObserved = Math.max(box.latestObserved, observed);
      box.firstObserved = Math.min(box.firstObserved, observed);
      box.latestSrc = src || box.latestSrc;
      addSample(box, observed, src || 'nova-cdc');
      box.observed.push(observed);
      box.samples.sort((a, b) => a.queried - b.queried);
      this.minTime = Math.min(this.minTime, box.start, observed);
      this.maxTime = Math.max(this.maxTime, observed);
    }

    closeNovaBox(box, at, src) {
      if (!box || !Number.isFinite(at)) return;
      box.openEnded = false;
      box.openUntil = at;
      box.latestQueried = Math.max(box.latestQueried, at);
      box.latestObserved = Math.max(box.latestObserved, at);
      box.latestSrc = src || box.latestSrc;
      addSample(box, at, src || 'nova-cdc');
      box.samples.sort((a, b) => a.queried - b.queried);
      this.maxTime = Math.max(this.maxTime, at);
    }

    closeNovaBoxesForVM(vmUUID, at, src) {
      if (!Number.isFinite(at)) at = Date.now();
      for (const [pathKey, box] of this.novaOpenBoxes.entries()) {
        if (box.vmUUID !== vmUUID) continue;
        this.closeNovaBox(box, at, src || 'nova-cdc');
        this.novaOpenBoxes.delete(pathKey);
      }
    }

    noteNovaConnection(connected) {
      this.novaConnectionUp = connected;
      if (connected) return false;
      const now = Date.now();
      let changed = false;
      for (const box of this.novaOpenBoxes.values()) {
        this.closeNovaBox(box, now, 'nova-disconnect');
        changed = true;
      }
      this.novaOpenBoxes.clear();
      this.novaGapStart = now;
      return changed;
    }

    finishNovaReconnectSnapshot() {
      this.novaGapStart = NaN;
    }

    ingestObservation(field, event, observation) {
      if (!observation) return;

      const step = (observation.step || '').toLowerCase();
      if (!step) {
        this.ingestLegacyObservation(field, event, observation);
        return;
      }
      const missedEvent = isMissedLibvirtEvent(field, observation, step);
      debugObservation(field, event, observation, step, missedEvent);
      if (step === 'post') {
        // A post-step record closes the previous value's non-empty window while
        // still carrying the new current value at observation.observed.
        this.ingestBox(field, event, {
          value: observation.prevValue || 'unknown',
          prevValue: observation.prevValue || 'unknown',
          src: observation.src || '',
          prevSrc: observation.prevSrc || '',
          step,
          start: parseTime(observation.prevObserved || observation.observed),
          startText: observation.prevObserved || observation.observed,
          end: parseTime(observation.queried || observation.observed),
          queried: parseTime(observation.queried || observation.observed),
          observed: parseTime(observation.observed || observation.queried),
          transitionValue: observation.value || 'unknown',
          ttlMs: parseDuration(event.ttl),
          missedEvent: false,
          missedEventTime: NaN,
        });
        const currentAt = parseTime(observation.observed || observation.queried);
        this.ingestBox(field, event, {
          value: observation.value || 'unknown',
          prevValue: observation.prevValue || 'unknown',
          src: observation.src || '',
          prevSrc: observation.src || '',
          step: 'pre',
          start: currentAt,
          startText: observation.observed || observation.queried,
          end: currentAt,
          queried: parseTime(observation.queried || observation.observed),
          observed: currentAt,
          transitionValue: observation.value || 'unknown',
          ttlMs: parseDuration(event.ttl),
          missedEvent: false,
          missedEventTime: NaN,
        });
        if (missedEvent) {
          this.addDiagnosticMarker(field, event, observation, parseTime(observation.queried || observation.observed));
        }
        return;
      }

      this.ingestBox(field, event, {
        value: observation.value || 'unknown',
        prevValue: observation.prevValue || 'unknown',
        src: observation.src || '',
        prevSrc: observation.prevSrc || '',
        step: 'pre',
        start: parseTime(observation.prevObserved || observation.observed),
        startText: observation.prevObserved || observation.observed,
        end: parseTime(observation.observed || observation.queried),
        queried: parseTime(observation.queried || observation.observed),
        observed: parseTime(observation.observed || observation.queried),
        transitionValue: observation.value || 'unknown',
        ttlMs: parseDuration(event.ttl),
        missedEvent: false,
        missedEventTime: NaN,
      });
    }

    // NOTE: this should be removed once the operator patch is rolled out to prod
    ingestLegacyObservation(field, event, observation) {
      // Older LibvirtDomainHeartbeat CRDs did not expose the step semantics, and
      // some versions rewrote prevObserved on each poll. Do not use those fields
      // to re-anchor an existing value window: render each received poll as an
      // immutable query slice instead.
      const startText = observation.prevQueried || observation.queried || observation.observed;
      const endText = observation.queried || observation.observed || observation.prevQueried;
      const start = parseTime(startText);
      const end = parseTime(endText);
      if (!Number.isFinite(start) || !Number.isFinite(end)) return;
      this.ingestBox(field, event, {
        value: observation.value || 'unknown',
        prevValue: observation.prevValue || 'unknown',
        src: observation.src || '',
        prevSrc: observation.prevSrc || '',
        step: 'legacy',
        start: Math.min(start, end),
        startText: startText || endText,
        end: Math.max(start, end),
        queried: parseTime(observation.queried || endText),
        observed: parseTime(observation.observed || observation.queried || endText),
        transitionValue: observation.value || 'unknown',
        ttlMs: parseDuration(event.ttl),
        missedEvent: false,
        missedEventTime: NaN,
      });
    }

    ingestBox(field, event, window) {
      if (!Number.isFinite(window.start) || !Number.isFinite(window.end)) return;

      const vmUUID = event.vmUUID || event.name || 'unknown-vm';
      const host = event.host || 'unknown-host';
      const startKey = window.startText || String(window.start);
      const key = `${field}|${vmUUID}|${host}|${startKey}|${window.value}`;
      let box = this.boxes.get(key);
      if (!box) {
        box = {
          key,
          field,
          vmUUID,
          vmName: event.vmName || '',
          novaName: event.novaName || '',
          objectName: event.name || '',
          host,
          value: window.value,
          prevValue: window.prevValue,
          src: window.src,
          prevSrc: window.prevSrc,
          step: window.step,
          transitionValue: window.transitionValue,
          ttlMs: window.ttlMs,
          start: window.start,
          startText: window.startText,
          latestQueried: window.end,
          latestSrc: window.src,
          latestObserved: Number.isFinite(window.observed) ? window.observed : window.end,
          firstObserved: Number.isFinite(window.observed) ? window.observed : window.end,
          samples: [],
          sampleMap: new Map(),
          observed: [],
        };
        this.boxes.set(key, box);
      }

      box.vmName = event.vmName || box.vmName;
      box.novaName = event.novaName || box.novaName;
      box.objectName = event.name || box.objectName;
      box.value = window.value || box.value;
      box.prevValue = window.prevValue || box.prevValue;
      box.src = window.src || box.src;
      box.prevSrc = window.prevSrc || box.prevSrc;
      box.step = window.step || box.step;
      box.transitionValue = window.transitionValue || box.transitionValue;
      if (Number.isFinite(window.ttlMs)) box.ttlMs = window.ttlMs;
      addSample(box, window.queried, window.src || '');
      if (Number.isFinite(window.observed)) {
        box.observed.push(window.observed);
        box.firstObserved = Math.min(box.firstObserved, window.observed);
        box.latestObserved = Math.max(box.latestObserved, window.observed);
      }
      if (window.end > box.latestQueried || (window.end === box.latestQueried && window.src === 'event')) {
        box.latestQueried = window.end;
        box.latestSrc = window.src || box.latestSrc;
      }
      box.samples.sort((a, b) => a.queried - b.queried);

      this.minTime = Math.min(this.minTime, box.start, box.latestQueried);
      this.maxTime = Math.max(this.maxTime, box.latestQueried, box.latestObserved);
      debugBoxRenderInput(box, window);
    }

    addDiagnosticMarker(field, event, observation, time) {
      if (!Number.isFinite(time)) return;
      const vmUUID = event.vmUUID || event.name || 'unknown-vm';
      const host = event.host || 'unknown-host';
      const key = `${field}|${vmUUID}|${host}|missed-libvirt-event|${Math.round(time * 1000) / 1000}|${observation.prevValue}|${observation.value}`;
      if (this.markerMap.has(key)) return;
      const marker = {
        key,
        kind: 'missed-libvirt-event',
        field,
        vmUUID,
        vmName: event.vmName || '',
        novaName: event.novaName || '',
        objectName: event.name || '',
        host,
        time,
        prevValue: observation.prevValue || 'unknown',
        value: observation.value || 'unknown',
        src: observation.src || '',
        prevSrc: observation.prevSrc || '',
        step: (observation.step || 'pre').toLowerCase(),
        queried: parseTime(observation.queried || observation.observed),
        observed: parseTime(observation.observed || observation.queried),
      };
      this.markerMap.set(key, marker);
      this.markers.push(marker);
      this.minTime = Math.min(this.minTime, time);
      this.maxTime = Math.max(this.maxTime, time);
      debugDiagnosticMarker(marker);
    }

    clearRawLibvirtEvents() {
      this.rawEvents = [];
      this.rawEventMap.clear();
    }

    ingestRawLibvirtEvent(event) {
      const time = parseTime(event.time || event.eventTime);
      const vmUUID = event.vmUUID || '';
      const host = event.host || '';
      if (!vmUUID || !host || !Number.isFinite(time)) return false;

      const key = rawLibvirtEventKey(event, time);
      if (this.rawEventMap.has(key)) return false;

      const marker = {
        key,
        kind: 'raw-libvirt-event',
        context: event.context || '',
        name: event.name || '',
        namespace: event.namespace || '',
        resourceVersion: event.resourceVersion || '',
        time,
        host,
        vmUUID,
        vmName: event.vmName || '',
        novaName: event.novaName || '',
        objectName: event.name || '',
        eventID: event.eventID || '',
        eventName: event.eventName || event.action || event.reason || 'libvirt-event',
        action: event.action || '',
        reason: event.reason || '',
        summary: event.summary || event.callbackType || event.note || '',
        callbackType: event.callbackType || '',
        note: event.note || '',
        payload: event.payload || null,
      };
      this.rawEventMap.set(key, marker);
      this.rawEvents.push(marker);
      if (this.rawEvents.length > 2000) {
        const removed = this.rawEvents.shift();
        if (removed) this.rawEventMap.delete(removed.key);
      }
      return true;
    }

    rows(grouping, field, filterText, selection = null) {
      const filter = filterText.trim().toLowerCase();
      const groups = new Map();
      for (const box of this.boxes.values()) {
        if (box.field !== field) continue;
        if (filter && !vmSearchText(box).includes(filter)) continue;

        const vmLabel = bestVMLabel(box);
        const displayHost = this.displayHostForBox(box);
        const groupKey = grouping === 'host-vm' ? displayHost : box.vmUUID;
        const groupLabel = grouping === 'host-vm' ? displayHost : vmLabel;
        const groupSubLabel = grouping === 'host-vm' ? '' : box.vmUUID;
        const laneKey = grouping === 'host-vm' ? box.vmUUID : displayHost;
        const laneLabel = grouping === 'host-vm' ? vmLabel : displayHost;

        let group = groups.get(groupKey);
        if (!group) {
          group = { key: groupKey, label: groupLabel, subLabel: groupSubLabel, lanes: new Map() };
          groups.set(groupKey, group);
        }
        let lane = group.lanes.get(laneKey);
        if (!lane) {
          lane = { key: laneKey, label: laneLabel, boxes: [], markers: [], rawEvents: [] };
          group.lanes.set(laneKey, lane);
        }
        lane.boxes.push(box);
      }

      for (const marker of this.markers) {
        if (marker.field !== field) continue;
        if (filter && !vmSearchText(marker).includes(filter)) continue;

        const vmLabel = bestVMLabel(marker);
        const groupKey = grouping === 'host-vm' ? marker.host : marker.vmUUID;
        const groupLabel = grouping === 'host-vm' ? marker.host : vmLabel;
        const groupSubLabel = grouping === 'host-vm' ? '' : marker.vmUUID;
        const laneKey = grouping === 'host-vm' ? marker.vmUUID : marker.host;
        const laneLabel = grouping === 'host-vm' ? vmLabel : marker.host;

        let group = groups.get(groupKey);
        if (!group) {
          group = { key: groupKey, label: groupLabel, subLabel: groupSubLabel, lanes: new Map() };
          groups.set(groupKey, group);
        }
        let lane = group.lanes.get(laneKey);
        if (!lane) {
          lane = { key: laneKey, label: laneLabel, boxes: [], markers: [], rawEvents: [] };
          group.lanes.set(laneKey, lane);
        }
        lane.markers.push(marker);
      }

      for (const rawEvent of this.rawEvents) {
        if (filter && !vmSearchText(rawEvent).includes(filter)) continue;

        const groupKey = grouping === 'host-vm' ? rawEvent.host : rawEvent.vmUUID;
        const laneKey = grouping === 'host-vm' ? rawEvent.vmUUID : rawEvent.host;

        const group = groups.get(groupKey);
        if (!group) continue;
        const lane = group.lanes.get(laneKey);
        if (!lane) continue;
        lane.rawEvents.push(rawEvent);
      }

      const rows = Array.from(groups.values()).sort((a, b) => compareGroups(a, b, grouping));
      for (const group of rows) {
        group.lanes = Array.from(group.lanes.values()).sort((a, b) => compareLanes(a, b, grouping));
        this.injectDetailLanes(grouping, field, group, selection, filter);
        for (const lane of group.lanes) {
          lane.boxes.sort((a, b) => a.start - b.start || a.latestQueried - b.latestQueried);
          lane.markers.sort((a, b) => a.time - b.time);
          lane.rawEvents.sort((a, b) => a.time - b.time);
        }
      }
      return rows;
    }

    injectDetailLanes(grouping, field, group, selection, filter) {
      if (!selection?.vmUUID) return;
      if (filter && !String(selection.searchText || selection.vmUUID).toLowerCase().includes(filter)) return;
      if (grouping === 'vm-host') {
        if (group.key !== selection.vmUUID) return;
        const expanded = [];
        for (const lane of group.lanes) {
          expanded.push(lane);
          expanded.push(...this.libvirtDetailLanesForHost(field, selection, lane.key));
        }
        expanded.push(...this.novaDetailLanesForSelection(field, selection));
        group.lanes = expanded;
        return;
      }

      let insertAt = -1;
      for (let i = 0; i < group.lanes.length; i++) {
        const lane = group.lanes[i];
        if (lane.key !== selection.vmUUID) continue;
        if (selection.host && group.key !== selection.host) continue;
        insertAt = i;
        break;
      }
      if (insertAt < 0) return;
      const detailLanes = [
        ...this.libvirtDetailLanesForHost(field, selection, group.key),
        ...this.novaDetailLanesForSelection(field, selection),
      ];
      if (detailLanes.length > 0) group.lanes.splice(insertAt + 1, 0, ...detailLanes);
    }

    libvirtDetailLanesForHost(currentField, selection, host) {
      const lanes = [];
      for (const detailField of enabledDetailFields().filter(isLibvirtField)) {
        if (detailField === currentField) continue;
        const boxes = [];
        const markers = [];
        for (const box of this.boxes.values()) {
          if (box.vmUUID === selection.vmUUID && box.field === detailField && box.host === host) boxes.push(box);
        }
        for (const marker of this.markers) {
          if (marker.vmUUID === selection.vmUUID && marker.field === detailField && marker.host === host) markers.push(marker);
        }
        if (boxes.length === 0 && markers.length === 0) continue;
        lanes.push({
          key: `__detail__:${host}:${detailField}`,
          label: observationLabel(detailField),
          boxes,
          markers,
          rawEvents: [],
          detail: true,
          detailField,
          vmUUID: selection.vmUUID,
          host,
        });
      }
      return lanes;
    }

    novaDetailLanesForSelection(currentField, selection) {
      const lanes = [];
      for (const detailField of enabledDetailFields().filter(isCDCField)) {
        if (detailField === currentField) continue;
        const boxes = [];
        const markers = [];
        for (const box of this.boxes.values()) {
          if (box.vmUUID === selection.vmUUID && box.field === detailField) boxes.push(box);
        }
        for (const marker of this.markers) {
          if (marker.vmUUID === selection.vmUUID && marker.field === detailField) markers.push(marker);
        }
        if (boxes.length === 0 && markers.length === 0) continue;
        lanes.push({
          key: `__detail__:nova:${detailField}`,
          label: observationLabel(detailField),
          boxes,
          markers,
          rawEvents: [],
          detail: true,
          detailField,
          vmUUID: selection.vmUUID,
        });
      }
      return lanes;
    }

    displayHostForBox(box) {
      if (box?.sourceKind !== 'nova-cdc') return box.host || 'unknown-host';
      if (novaHostBasis() === 'libvirt') {
        if (box.openEnded && this.libvirtHostByVM.has(box.vmUUID)) {
          return this.libvirtHostByVM.get(box.vmUUID);
        }
        return box.libvirtHost || box.novaHost || box.host || 'unknown-host';
      }
      return box.novaHost || box.host || 'unknown-host';
    }
  }

  class TimelineRenderer {
    constructor(canvas, tooltip, model) {
      this.canvas = canvas;
      this.shell = canvas.parentElement;
      this.spacer = document.getElementById('canvasSpacer');
      this.labelOverlay = document.getElementById('labelOverlay');
      this.ctx = canvas.getContext('2d');
      this.tooltip = tooltip;
      this.model = model;
      const defaultLabelWidths = fixedSizeLabelColumnDefaults(this.ctx);
      this.groupLabelWidth = defaultLabelWidths.vmName;
      this.uuidLabelWidth = defaultLabelWidths.vmUUID;
      this.hostLabelWidth = defaultLabelWidths.host;
      this.labelWidth = this.groupLabelWidth + this.uuidLabelWidth + this.hostLabelWidth;
      this.columnGrouping = els.grouping.value;
      this.rightPad = 18;
      this.topPad = 30;
      this.laneHeight = 24;
      this.groupGap = 4;
      this.boxHeight = 15;
      this.duration = 15 * 60 * 1000;
      this.defaultDuration = this.duration;
      this.viewEnd = Date.now() + this.duration * 0.05;
      this.follow = true;
      this.dirty = true;
      this.dragging = false;
      this.dragLastX = 0;
      this.dragLastY = 0;
      this.dragMoved = false;
      this.hits = [];
      this.visibleLaneCount = 0;
      this.lastLabelHTML = '';
      this.lastDebugDrawSignature = '';
      this.currentLayout = null;
      this.hoveredLaneId = '';
      this.hoveredGroupId = '';
      this.selectedVMUUID = '';
      this.selectedHost = '';
      this.selectedSearchText = '';
      this.hoveredNowLine = false;
      this.hoverLockedUntilMouseMove = null;
      this.suppressCanvasClick = false;
      this.suppressCanvasDblClick = false;
      this.suppressCanvasDblClickTimer = 0;
      this.focusedRawEvent = null;
      this.focusAnimationFrame = 0;
      this.focusedLane = null;
      this.laneFocusAnimationFrame = 0;
      this.columnResize = null;
      this.rawPanelResize = null;
      this.rawTableResize = null;
      this.rawTimeWidth = 184;
      this.rawHostWidth = 120;
      this.rawEventWidth = 176;
      this.rawDomainWidth = 288;
      this.applyRawEventColumnWidths();

      this.installHandlers();
      new ResizeObserver(() => this.invalidate()).observe(this.shell);
      requestAnimationFrame((timestamp) => this.frame(timestamp));
    }

    installHandlers() {
      this.canvas.addEventListener('wheel', (event) => {
        const rect = this.canvas.getBoundingClientRect();
        const x = event.clientX - rect.left;
        if (x < this.labelWidth) {
          return;
        }
        event.preventDefault();
        const deltaX = wheelDeltaToPixels(event.deltaX, event.deltaMode);
        const deltaY = wheelDeltaToPixels(event.deltaY, event.deltaMode);
        if (!event.ctrlKey && Math.abs(deltaX) > Math.abs(deltaY)) {
          this.setFollow(false);
          this.viewEnd += deltaX / this.pixelsPerMs();
          this.invalidate();
          return;
        }
        const ratio = clamp((x - this.labelWidth) / this.plotWidth(), 0, 1);
        const cursorTime = this.viewStart() + ratio * this.duration;
        const factor = Math.exp(deltaY * 0.0015);
        this.duration = clamp(this.duration * factor, minViewDuration, maxViewDuration);
        if (this.follow && this.isNowLineHitX(x)) {
          this.viewEnd = this.followEnd();
          this.invalidate();
          return;
        }
        this.setFollow(false);
        this.viewEnd = cursorTime + (1 - ratio) * this.duration;
        this.invalidate();
      }, { passive: false });

      this.canvas.addEventListener('mousedown', (event) => {
        const rect = this.canvas.getBoundingClientRect();
        const x = event.clientX - rect.left;
        const y = event.clientY - rect.top;
        if (this.isNowLineHitX(x) && y >= this.topPad) {
          event.preventDefault();
          event.stopPropagation();
          this.suppressCanvasClick = true;
          this.suppressCanvasDblClick = true;
          if (this.suppressCanvasDblClickTimer) window.clearTimeout(this.suppressCanvasDblClickTimer);
          this.suppressCanvasDblClickTimer = window.setTimeout(() => {
            this.suppressCanvasDblClick = false;
            this.suppressCanvasDblClickTimer = 0;
          }, 450);
          this.setFollow(true);
          this.setNowLineHovered(true);
          return;
        }
        this.dragging = true;
        this.dragLastX = event.clientX;
        this.dragLastY = event.clientY;
        this.dragMoved = false;
        this.canvas.style.cursor = 'grabbing';
        document.body.classList.add('vertical-panning');
      });

      window.addEventListener('mousemove', (event) => {
        if (this.columnResize) {
          this.resizeColumn(event);
          return;
        }
        if (this.rawPanelResize) {
          this.resizeRawEventPanel(event);
          return;
        }
        if (this.rawTableResize) {
          this.resizeRawEventColumn(event);
          return;
        }
        if (this.dragging) {
          const dx = event.clientX - this.dragLastX;
          const dy = event.clientY - this.dragLastY;
          this.dragLastX = event.clientX;
          this.dragLastY = event.clientY;
          if (Math.abs(dx) > 1 || Math.abs(dy) > 1) this.dragMoved = true;
          this.setFollow(false);
          this.viewEnd -= dx / this.pixelsPerMs();
          if (dy !== 0) this.shell.scrollTop -= dy;
          this.invalidate();
          return;
        }
        this.updateCanvasLaneHover(event);
        this.updateTooltip(event);
      });

      window.addEventListener('mouseup', () => {
        if (this.columnResize) {
          this.columnResize.handle?.classList.remove('active');
          this.columnResize = null;
          document.body.classList.remove('column-resizing');
        }
        if (this.rawPanelResize) {
          els.rawEventPanelResize?.classList.remove('active');
          this.rawPanelResize = null;
          document.body.classList.remove('panel-resizing');
        }
        if (this.rawTableResize) {
          this.rawTableResize.handle?.classList.remove('active');
          this.rawTableResize = null;
          document.body.classList.remove('column-resizing');
        }
        this.dragging = false;
        this.canvas.style.cursor = 'crosshair';
        document.body.classList.remove('vertical-panning');
      });

      this.canvas.addEventListener('mouseleave', () => {
        if (this.hoverLockedUntilMouseMove) return;
        this.hoverLockedUntilMouseMove = null;
        this.setNowLineHovered(false);
        this.setHoveredLane('');
        if (!this.dragging) this.hideTooltip();
      });

      this.canvas.addEventListener('click', (event) => {
        if (this.suppressCanvasClick || this.isNowLineHitEvent(event)) {
          event.preventDefault();
          event.stopPropagation();
          this.suppressCanvasClick = false;
          return;
        }
        if (this.dragMoved) return;
        const laneLayout = this.laneLayoutAtEvent(event);
        if (laneLayout) this.selectLane(laneLayout);
      });

      this.shell.addEventListener('scroll', () => {
        this.invalidate();
        this.hideTooltip();
      }, { passive: true });

      this.labelOverlay.addEventListener('mousedown', (event) => {
        const handle = event.target.closest('.column-resize-handle');
        if (!handle) return;
        event.preventDefault();
        this.columnResize = {
          column: handle.dataset.column,
          startX: event.clientX,
          startGroupWidth: this.groupLabelWidth,
          startUUIDWidth: this.uuidLabelWidth,
          startHostWidth: this.hostLabelWidth,
          handle,
        };
        handle.classList.add('active');
        document.body.classList.add('column-resizing');
      });

      this.labelOverlay.addEventListener('dblclick', (event) => {
        const handle = event.target.closest('.column-resize-handle');
        if (!handle) return;
        event.preventDefault();
        this.autoFitColumn(handle.dataset.column);
      });

      this.labelOverlay.addEventListener('mousemove', (event) => {
        if (this.shouldKeepHoverLock(event)) return;
        const row = event.target.closest('.label-row');
        this.hoverLockedUntilMouseMove = null;
        this.setHoveredLane(row?.dataset.laneId || '');
      });

      this.labelOverlay.addEventListener('mouseleave', () => {
        if (this.hoverLockedUntilMouseMove) return;
        this.hoverLockedUntilMouseMove = null;
        this.setHoveredLane('');
      });

      els.rawEventPanelResize?.addEventListener('mousedown', (event) => {
        event.preventDefault();
        this.rawPanelResize = {
          startY: event.clientY,
          startHeight: els.rawEventPanel.getBoundingClientRect().height,
        };
        els.rawEventPanelResize.classList.add('active');
        document.body.classList.add('panel-resizing');
      });

      els.rawEventColumns?.addEventListener('mousedown', (event) => {
        const handle = event.target.closest('.raw-column-resize-handle');
        if (!handle) return;
        event.preventDefault();
        this.rawTableResize = {
          column: handle.dataset.column,
          startX: event.clientX,
          startTimeWidth: this.rawTimeWidth,
          startHostWidth: this.rawHostWidth,
          startEventWidth: this.rawEventWidth,
          startDomainWidth: this.rawDomainWidth,
          handle,
        };
        handle.classList.add('active');
        document.body.classList.add('column-resizing');
      });

      els.rawEventColumns?.addEventListener('dblclick', (event) => {
        const handle = event.target.closest('.raw-column-resize-handle');
        if (!handle) return;
        event.preventDefault();
        this.autoFitRawEventColumn(handle.dataset.column);
      });

      this.canvas.addEventListener('dblclick', (event) => {
        if (this.suppressCanvasDblClick || this.isNowLineHitEvent(event)) {
          event.preventDefault();
          event.stopPropagation();
          this.suppressCanvasDblClick = false;
          if (this.suppressCanvasDblClickTimer) {
            window.clearTimeout(this.suppressCanvasDblClickTimer);
            this.suppressCanvasDblClickTimer = 0;
          }
          return;
        }
        if (this.dragMoved) return;
        const laneLayout = this.laneLayoutAtEvent(event);
        if (laneLayout && this.switchGroupingKeepingLane(laneLayout, event)) return;
        this.fitData();
      });
    }

    setHoveredLane(laneId) {
      const laneLayout = laneId ? this.currentLayout?.lanes.find((candidate) => candidate.id === laneId) : null;
      const groupId = laneLayout?.groupId || '';
      if (this.hoveredLaneId === laneId && this.hoveredGroupId === groupId) return;
      this.hoveredLaneId = laneId;
      this.hoveredGroupId = groupId;
      this.lastLabelHTML = '';
      this.invalidate();
    }

    selectLane(laneLayout) {
      if (!laneLayout) return;
      if (!detailsEnabled()) return;
      if (laneLayout.lane?.detail) {
        this.switchToDetailObservation(laneLayout.lane.detailField);
        return;
      }
      const grouping = els.grouping.value;
      const vmUUID = grouping === 'host-vm' ? laneLayout.lane.key : laneLayout.group.key;
      const host = grouping === 'host-vm' ? laneLayout.group.key : laneLayout.lane.key;
      const same = this.selectedVMUUID === vmUUID && this.selectedHost === host;
      this.selectedVMUUID = same ? '' : vmUUID;
      this.selectedHost = same ? '' : host;
      this.selectedSearchText = same ? '' : [vmUUID, host, laneLayout.group.label, laneLayout.group.subLabel, laneLayout.lane.label].join(' ');
      this.lastLabelHTML = '';
      this.invalidate();
      renderRawEventLog();
    }

    clearSelection() {
      if (!this.selectedVMUUID && !this.selectedHost) return;
      this.selectedVMUUID = '';
      this.selectedHost = '';
      this.selectedSearchText = '';
      this.lastLabelHTML = '';
      this.invalidate();
      renderRawEventLog();
    }

    switchToDetailObservation(field) {
      if (!field || els.field.value === field) return;
      els.field.value = field;
      syncHostBasisControl();
      this.lastLabelHTML = '';
      this.invalidate();
      renderRawEventLog();
    }

    detailSelection() {
      if (!detailsEnabled()) return null;
      if (!this.selectedVMUUID) return null;
      return {
        vmUUID: this.selectedVMUUID,
        host: this.selectedHost,
        searchText: this.selectedSearchText || this.selectedVMUUID,
      };
    }

    setNowLineHovered(hovered) {
      if (this.hoveredNowLine === hovered) return;
      this.hoveredNowLine = hovered;
      if (!this.dragging) this.canvas.style.cursor = hovered ? 'pointer' : 'crosshair';
      this.invalidate();
    }

    updateCanvasLaneHover(event) {
      if (this.shouldKeepHoverLock(event)) return;
      this.hoverLockedUntilMouseMove = null;
      const rect = this.canvas.getBoundingClientRect();
      const x = event.clientX - rect.left;
      const y = event.clientY - rect.top;
      this.setNowLineHovered(y >= this.topPad && this.isNowLineHitX(x));
      const laneLayout = this.laneLayoutAtEvent(event);
      this.setHoveredLane(laneLayout?.id || '');
    }

    isNowLineHitX(x) {
      const nowX = this.timeToX(Date.now());
      return Number.isFinite(nowX) && Math.abs(x - nowX) <= 12;
    }

    isNowLineHitEvent(event) {
      const rect = this.canvas.getBoundingClientRect();
      const x = event.clientX - rect.left;
      const y = event.clientY - rect.top;
      return y >= this.topPad && this.isNowLineHitX(x);
    }

    shouldKeepHoverLock(event) {
      if (!this.hoverLockedUntilMouseMove) return false;
      const dx = event.clientX - this.hoverLockedUntilMouseMove.x;
      const dy = event.clientY - this.hoverLockedUntilMouseMove.y;
      return Math.hypot(dx, dy) <= 2;
    }

    laneLayoutAtEvent(event) {
      const rect = this.canvas.getBoundingClientRect();
      const absoluteY = event.clientY - rect.top + this.shell.scrollTop;
      return this.currentLayout?.lanes.find((candidate) => absoluteY >= candidate.y && absoluteY < candidate.y + candidate.height) || null;
    }

    switchGroupingKeepingLane(laneLayout, event) {
      const currentGrouping = els.grouping.value;
      const nextGrouping = currentGrouping === 'host-vm' ? 'vm-host' : 'host-vm';
      const displayY = laneLayout.y - this.shell.scrollTop;
      const vmUUID = currentGrouping === 'host-vm' ? laneLayout.lane.key : laneLayout.group.key;
      const host = currentGrouping === 'host-vm' ? laneLayout.group.key : laneLayout.lane.key;
      const targetLaneId = nextGrouping === 'host-vm' ? `${host}\u001f${vmUUID}` : `${vmUUID}\u001f${host}`;

      els.grouping.value = nextGrouping;
      this.remapColumnWidthsForGrouping(nextGrouping);
      const rows = this.model.rows(nextGrouping, els.field.value, els.filter.value, this.detailSelection());
      const layout = this.computeLayout(rows);
      this.currentLayout = layout;
      const targetLane = layout.lanes.find((candidate) => candidate.id === targetLaneId);
      if (!targetLane) {
        this.invalidate();
        return true;
      }

      const layoutHeight = Math.max(this.shell.clientHeight, Math.ceil(layout.height));
      this.spacer.style.height = `${layoutHeight}px`;
      const maxScroll = Math.max(0, layoutHeight - this.shell.clientHeight);
      this.shell.scrollTop = clamp(targetLane.y - displayY, 0, maxScroll);
      this.hoveredLaneId = targetLane.id;
      this.hoveredGroupId = targetLane.groupId;
      this.hoverLockedUntilMouseMove = event ? { x: event.clientX, y: event.clientY } : null;
      this.flashLane(targetLane.id);
      this.lastLabelHTML = '';
      this.invalidate();
      renderRawEventLog();
      return true;
    }

    switchGroupingKeepingSelection() {
      if (!detailsEnabled() || !this.selectedVMUUID || !this.selectedHost) return false;
      if (this.dirty || !this.currentLayout) this.render();
      const grouping = els.grouping.value;
      const selectedLaneId = grouping === 'host-vm'
        ? `${this.selectedHost}${this.selectedVMUUID}`
        : `${this.selectedVMUUID}${this.selectedHost}`;
      const laneLayout = this.currentLayout?.lanes.find((candidate) => candidate.id === selectedLaneId && !candidate.lane?.detail);
      if (!laneLayout) return false;
      return this.switchGroupingKeepingLane(laneLayout, null);
    }

    flashLane(laneId) {
      const startedAt = performance.now();
      const durationMs = 1800;
      const expiresAt = startedAt + durationMs;
      this.focusedLane = { id: laneId, startedAt, durationMs, expiresAt };
      window.setTimeout(() => {
        if (this.focusedLane?.id === laneId && this.focusedLane.expiresAt === expiresAt) {
          this.focusedLane = null;
          this.invalidate();
        }
      }, durationMs);
      this.animateLaneFocus(laneId, expiresAt);
      this.invalidate();
    }

    animateLaneFocus(laneId, expiresAt) {
      if (this.laneFocusAnimationFrame) {
        cancelAnimationFrame(this.laneFocusAnimationFrame);
        this.laneFocusAnimationFrame = 0;
      }
      const tick = () => {
        this.laneFocusAnimationFrame = 0;
        if (!this.focusedLane || this.focusedLane.id !== laneId || this.focusedLane.expiresAt !== expiresAt) return;
        if (performance.now() >= expiresAt) return;
        this.invalidate();
        this.laneFocusAnimationFrame = requestAnimationFrame(tick);
      };
      this.laneFocusAnimationFrame = requestAnimationFrame(tick);
    }

    remapColumnWidthsForGrouping(nextGrouping) {
      const currentGrouping = this.columnGrouping || nextGrouping;
      if (currentGrouping === nextGrouping) return;
      const semantic = this.semanticColumnWidths(currentGrouping);
      if (nextGrouping === 'host-vm') {
        this.groupLabelWidth = semantic.host;
        this.uuidLabelWidth = semantic.vmName;
        this.hostLabelWidth = semantic.vmUUID;
      } else {
        this.groupLabelWidth = semantic.vmName;
        this.uuidLabelWidth = semantic.vmUUID;
        this.hostLabelWidth = semantic.host;
      }
      this.labelWidth = this.groupLabelWidth + this.uuidLabelWidth + this.hostLabelWidth;
      this.columnGrouping = nextGrouping;
      this.lastLabelHTML = '';
    }

    semanticColumnWidths(grouping) {
      if (grouping === 'host-vm') {
        return {
          host: this.groupLabelWidth,
          vmName: this.uuidLabelWidth,
          vmUUID: this.hostLabelWidth,
        };
      }
      return {
        vmName: this.groupLabelWidth,
        vmUUID: this.uuidLabelWidth,
        host: this.hostLabelWidth,
      };
    }

    focusRawLibvirtEvent(event) {
      const grouping = els.grouping.value;
      const rows = this.model.rows(grouping, els.field.value, els.filter.value, this.detailSelection());
      const laneId = rawEventVisibleLaneID(event, rows, grouping);
      if (!laneId) return false;
      if (this.dirty || !this.currentLayout) this.render();

      const laneLayout = this.currentLayout?.lanes.find((candidate) => candidate.id === laneId);
      if (!laneLayout) return false;

      const target = laneLayout.y - Math.max(this.topPad, this.shell.clientHeight * 0.35);
      const maxScroll = Math.max(0, this.spacer.scrollHeight - this.shell.clientHeight);
      this.shell.scrollTop = clamp(target, 0, maxScroll);

      const eventTime = parseTime(event.time || event.eventTime);
      const eventKey = Number.isFinite(eventTime) ? rawLibvirtEventKey(event, eventTime) : '';
      let pannedHorizontally = false;
      if (Number.isFinite(eventTime)) {
        const margin = Math.max(20, this.duration * 0.08);
        const start = this.viewStart();
        const end = this.viewEnd;
        if (eventTime < start) {
          this.viewEnd = eventTime + this.duration - margin;
          pannedHorizontally = true;
        } else if (eventTime > end) {
          this.viewEnd = eventTime + margin;
          pannedHorizontally = true;
        }
      }
      if (pannedHorizontally && this.follow) this.setFollow(false);
      if (eventKey) this.flashRawEvent(eventKey);
      this.setHoveredLane(laneLayout.id);
      return true;
    }

    flashRawEvent(key) {
      const startedAt = performance.now();
      const durationMs = 1800;
      const expiresAt = startedAt + durationMs;
      this.focusedRawEvent = { key, startedAt, durationMs, expiresAt };
      window.setTimeout(() => {
        if (this.focusedRawEvent?.key === key && this.focusedRawEvent.expiresAt === expiresAt) {
          this.focusedRawEvent = null;
          this.invalidate();
        }
      }, durationMs);
      this.animateRawEventFocus(key, expiresAt);
      this.invalidate();
    }

    animateRawEventFocus(key, expiresAt) {
      if (this.focusAnimationFrame) {
        cancelAnimationFrame(this.focusAnimationFrame);
        this.focusAnimationFrame = 0;
      }
      const tick = () => {
        this.focusAnimationFrame = 0;
        if (!this.focusedRawEvent || this.focusedRawEvent.key !== key || this.focusedRawEvent.expiresAt !== expiresAt) return;
        if (performance.now() >= expiresAt) return;
        this.invalidate();
        this.focusAnimationFrame = requestAnimationFrame(tick);
      };
      this.focusAnimationFrame = requestAnimationFrame(tick);
    }

    resizeRawEventPanel(event) {
      const dy = event.clientY - this.rawPanelResize.startY;
      const minHeight = 80;
      const maxHeight = Math.max(120, window.innerHeight * 0.65);
      const height = clamp(this.rawPanelResize.startHeight - dy, minHeight, maxHeight);
      document.documentElement.style.setProperty('--raw-event-panel-height', `${Math.round(height)}px`);
      this.invalidate();
    }

    resizeRawEventColumn(event) {
      const dx = event.clientX - this.rawTableResize.startX;
      if (this.rawTableResize.column === 'time') {
        this.rawTimeWidth = clamp(this.rawTableResize.startTimeWidth + dx, 90, 420);
      } else if (this.rawTableResize.column === 'host') {
        this.rawHostWidth = clamp(this.rawTableResize.startHostWidth + dx, 70, 320);
      } else if (this.rawTableResize.column === 'event') {
        this.rawEventWidth = clamp(this.rawTableResize.startEventWidth + dx, 80, 420);
      } else if (this.rawTableResize.column === 'domain') {
        this.rawDomainWidth = clamp(this.rawTableResize.startDomainWidth + dx, 100, 620);
      }
      this.applyRawEventColumnWidths();
    }

    autoFitRawEventColumn(column) {
      const font = `12px ${monoFont}`;
      const header = { time: 'time', host: 'host', event: 'event', domain: 'domain' }[column] || '';
      let width = measureText(this.ctx, header, `600 ${font}`) + 28;
      for (const event of rawLibvirtEvents.slice(0, 120)) {
        width = Math.max(width, measureText(this.ctx, rawEventColumnText(event, column), font) + 28);
      }
      if (column === 'time') {
        this.rawTimeWidth = clamp(width, 90, 420);
      } else if (column === 'host') {
        this.rawHostWidth = clamp(width, 70, 320);
      } else if (column === 'event') {
        this.rawEventWidth = clamp(width, 80, 420);
      } else if (column === 'domain') {
        this.rawDomainWidth = clamp(width, 100, 620);
      }
      this.applyRawEventColumnWidths();
    }

    applyRawEventColumnWidths() {
      const root = document.documentElement;
      root.style.setProperty('--raw-time-col-width', `${Math.round(this.rawTimeWidth)}px`);
      root.style.setProperty('--raw-host-col-width', `${Math.round(this.rawHostWidth)}px`);
      root.style.setProperty('--raw-event-col-width', `${Math.round(this.rawEventWidth)}px`);
      root.style.setProperty('--raw-domain-col-width', `${Math.round(this.rawDomainWidth)}px`);
    }

    resizeColumn(event) {
      const dx = event.clientX - this.columnResize.startX;
      if (this.columnResize.column === 'name') {
        this.setColumnWidths(this.columnResize.startGroupWidth + dx, this.uuidLabelWidth, this.hostLabelWidth, 'name');
      } else if (this.columnResize.column === 'uuid') {
        this.setColumnWidths(this.groupLabelWidth, this.columnResize.startUUIDWidth + dx, this.hostLabelWidth, 'uuid');
      } else if (this.columnResize.column === 'host') {
        this.setColumnWidths(this.groupLabelWidth, this.uuidLabelWidth, this.columnResize.startHostWidth + dx, 'host');
      }
    }

    setColumnWidths(groupWidth, uuidWidth, hostWidth, changedColumn = 'host') {
      const shellWidth = Math.max(600, this.shell.clientWidth);
      const maxLabelWidth = Math.max(330, shellWidth - this.rightPad - 120);
      const minGroupWidth = 80;
      const minUUIDWidth = 90;
      const minHostWidth = 70;
      let nextGroupWidth = clamp(groupWidth, minGroupWidth, maxLabelWidth - minUUIDWidth - minHostWidth);
      let nextUUIDWidth = clamp(uuidWidth, minUUIDWidth, maxLabelWidth - nextGroupWidth - minHostWidth);
      let nextHostWidth = clamp(hostWidth, minHostWidth, maxLabelWidth - nextGroupWidth - nextUUIDWidth);

      const excess = nextGroupWidth + nextUUIDWidth + nextHostWidth - maxLabelWidth;
      if (excess > 0) {
        if (changedColumn === 'name') {
          nextGroupWidth = Math.max(minGroupWidth, nextGroupWidth - excess);
        } else if (changedColumn === 'uuid') {
          nextUUIDWidth = Math.max(minUUIDWidth, nextUUIDWidth - excess);
        } else {
          nextHostWidth = Math.max(minHostWidth, nextHostWidth - excess);
        }
      }

      this.groupLabelWidth = Math.round(nextGroupWidth);
      this.uuidLabelWidth = Math.round(nextUUIDWidth);
      this.hostLabelWidth = Math.round(nextHostWidth);
      this.labelWidth = this.groupLabelWidth + this.uuidLabelWidth + this.hostLabelWidth;
      this.lastLabelHTML = '';
      this.invalidate();
    }

    autoFitColumn(column) {
      const grouping = els.grouping.value;
      const rows = this.model.rows(grouping, els.field.value, els.filter.value, this.detailSelection());
      const ctx = this.ctx;
      if (column === 'name') {
        let width = 80;
        for (const group of rows) {
          width = Math.max(width, measureText(ctx, group.label, `600 12px ${monoFont}`) + 24);
        }
        this.setColumnWidths(width, this.uuidLabelWidth, this.hostLabelWidth, 'name');
      } else if (column === 'uuid') {
        let width = 90;
        for (const group of rows) {
          if (grouping === 'host-vm') {
            for (const lane of group.lanes) {
              width = Math.max(width, measureText(ctx, lane.label, `11px ${monoFont}`) + 24);
            }
          } else if (group.subLabel) {
            width = Math.max(width, measureText(ctx, group.subLabel, `11px ${monoFont}`) + 24);
          }
        }
        this.setColumnWidths(this.groupLabelWidth, width, this.hostLabelWidth, 'uuid');
      } else if (column === 'host') {
        let width = 70;
        for (const group of rows) {
          for (const lane of group.lanes) {
            const text = grouping === 'host-vm' ? lane.key : lane.label;
            width = Math.max(width, measureText(ctx, text, `12px ${monoFont}`) + 28);
          }
        }
        this.setColumnWidths(this.groupLabelWidth, this.uuidLabelWidth, width, 'host');
      }
    }

    setFollow(enabled) {
      this.follow = enabled;
      els.follow.checked = enabled;
      if (enabled) {
        this.viewEnd = this.followEnd();
      }
      this.invalidate();
    }

    resetZoom() {
      this.duration = this.defaultDuration;
      if (this.follow) this.viewEnd = this.followEnd();
      this.invalidate();
    }

    fitData() {
      const range = this.visibleDataTimeRange();
      if (!range) return;
      this.setFollow(false);
      const span = Math.max(10 * 1000, range.max - range.min);
      this.duration = clamp(span * 1.12, minViewDuration, maxViewDuration);
      this.viewEnd = range.max + Math.min(span * 0.06, this.duration * 0.06);
      this.invalidate();
    }

    visibleDataTimeRange() {
      const rows = this.model.rows(els.grouping.value, els.field.value, els.filter.value, this.detailSelection());
      let min = Infinity;
      let max = -Infinity;
      const include = (value) => {
        if (!Number.isFinite(value)) return;
        min = Math.min(min, value);
        max = Math.max(max, value);
      };
      for (const group of rows) {
        for (const lane of group.lanes) {
          for (const box of lane.boxes || []) {
            include(box.start);
            include(boxRenderEnd(box));
            include(box.latestObserved);
          }
          for (const marker of lane.markers || []) {
            include(marker.time);
          }
        }
      }
      return Number.isFinite(min) && Number.isFinite(max) ? { min, max } : null;
    }

    followEnd() {
      const current = Date.now();
      return current + this.duration * 0.05;
    }

    viewStart() {
      return this.viewEnd - this.duration;
    }

    plotWidth() {
      return Math.max(100, this.canvas.clientWidth - this.labelWidth - this.rightPad);
    }

    pixelsPerMs() {
      return this.plotWidth() / this.duration;
    }

    timeToX(ms) {
      return this.labelWidth + (ms - this.viewStart()) * this.pixelsPerMs();
    }

    xToTime(x) {
      return this.viewStart() + (x - this.labelWidth) / this.pixelsPerMs();
    }

    invalidate() {
      this.dirty = true;
    }

    frame() {
      if (this.follow) {
        this.viewEnd = this.followEnd();
        this.dirty = true;
      } else if (els.smoothNow?.checked) {
        this.dirty = true;
      }
      if (this.dirty) this.render();
      requestAnimationFrame((nextTimestamp) => this.frame(nextTimestamp));
    }

    render() {
      this.dirty = false;
      const rows = this.model.rows(els.grouping.value, els.field.value, els.filter.value, this.detailSelection());
      const layout = this.computeLayout(rows);
      this.currentLayout = layout;
      this.visibleLaneCount = layout.lanes.length;
      this.resizeCanvas(layout.height);
      const scrollTop = this.shell.scrollTop;
      this.updateLabelOverlay(layout, scrollTop);
      this.debugDrawPlan(layout, scrollTop);

      const ctx = this.ctx;
      const dpr = window.devicePixelRatio || 1;
      ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
      ctx.clearRect(0, 0, this.canvas.clientWidth, this.canvas.clientHeight);
      ctx.fillStyle = '#0f1720';
      ctx.fillRect(0, 0, this.canvas.clientWidth, this.canvas.clientHeight);

      this.hits = [];
      this.drawTimeGrid(ctx);
      ctx.save();
      ctx.beginPath();
      ctx.rect(0, this.topPad, this.canvas.clientWidth, Math.max(0, this.canvas.clientHeight - this.topPad));
      ctx.clip();
      this.drawRows(ctx, layout, scrollTop);
      this.drawSelectionRanges(ctx, layout, scrollTop);
      ctx.restore();
      this.drawNowLine(ctx);
      this.updateStats(rows);
    }

    computeLayout(rows) {
      const groups = [];
      const lanes = [];
      let y = this.topPad;
      for (const group of rows) {
        const groupId = groupLayoutID(group);
        groups.push({ id: groupId, group, y });
        let firstLane = true;
        for (const lane of group.lanes) {
          lanes.push({ id: laneLayoutID(group, lane), groupId, group, lane, y, height: this.laneHeight, showGroupLabel: firstLane });
          y += this.laneHeight;
          firstLane = false;
        }
        y += this.groupGap;
      }
      return { groups, lanes, height: Math.max(560, y + 20) };
    }

    isSelectedLaneLayout(laneLayout) {
      if (!this.selectedVMUUID || !laneLayout || laneLayout.lane?.detail) return false;
      const grouping = els.grouping.value;
      if (grouping === 'vm-host') return laneLayout.group.key === this.selectedVMUUID;
      return laneLayout.group.key === this.selectedHost && laneLayout.lane.key === this.selectedVMUUID;
    }

    isSelectionDetailLane(laneLayout) {
      if (!this.selectedVMUUID || !laneLayout?.lane?.detail) return false;
      const grouping = els.grouping.value;
      if (grouping === 'vm-host') return laneLayout.group.key === this.selectedVMUUID;
      return laneLayout.group.key === this.selectedHost && laneLayout.lane.vmUUID === this.selectedVMUUID;
    }

    selectionRanges(layout) {
      const ranges = [];
      let current = null;
      for (const laneLayout of layout.lanes) {
        const selected = this.isSelectedLaneLayout(laneLayout) || this.isSelectionDetailLane(laneLayout);
        if (!selected) {
          if (current) {
            ranges.push(current);
            current = null;
          }
          continue;
        }
        if (!current) {
          current = { y1: laneLayout.y, y2: laneLayout.y + laneLayout.height };
        } else {
          current.y2 = laneLayout.y + laneLayout.height;
        }
      }
      if (current) ranges.push(current);
      return ranges;
    }

    resizeCanvas(cssHeight) {
      const dpr = window.devicePixelRatio || 1;
      const cssWidth = this.shell.clientWidth;
      const visibleHeight = this.shell.clientHeight;
      const width = Math.max(600, Math.floor(cssWidth));
      const height = Math.max(420, Math.floor(visibleHeight));
      this.spacer.style.height = `${Math.max(height, Math.ceil(cssHeight))}px`;
      this.canvas.style.width = `${width}px`;
      this.canvas.style.height = `${height}px`;
      this.canvas.style.transform = `translateY(${this.shell.scrollTop}px)`;
      this.labelOverlay.style.width = `${this.labelWidth}px`;
      this.labelOverlay.style.height = `${height}px`;
      this.labelOverlay.style.transform = `translateY(${this.shell.scrollTop}px)`;
      this.labelOverlay.style.setProperty('--name-col-width', `${this.groupLabelWidth}px`);
      this.labelOverlay.style.setProperty('--uuid-col-width', `${this.uuidLabelWidth}px`);
      this.labelOverlay.style.setProperty('--host-col-width', `${this.hostLabelWidth}px`);
      this.labelOverlay.style.setProperty('--label-width', `${this.labelWidth}px`);
      if (this.canvas.width !== Math.floor(width * dpr) || this.canvas.height !== Math.floor(height * dpr)) {
        this.canvas.width = Math.floor(width * dpr);
        this.canvas.height = Math.floor(height * dpr);
      }
    }

    updateLabelOverlay(layout, scrollTop) {
      const visibleBottom = this.canvas.clientHeight;
      const grouping = els.grouping.value;
      const rows = [];
      for (const laneLayout of layout.lanes) {
        const { id, groupId, group, lane, y, showGroupLabel } = laneLayout;
        const displayY = y - scrollTop;
        if (displayY > visibleBottom || displayY + this.laneHeight < this.topPad) continue;
        rows.push({ id, groupId, group, lane, displayY, showGroupLabel });
      }

      const rowsHTML = rows.map(({ id, groupId, group, lane, displayY, showGroupLabel }) => {
        const groupTitle = group.subLabel ? `${group.label} ${group.subLabel}` : group.label;
        const nameHTML = lane.detail ? '' : (showGroupLabel ? `<span class="label-name">${escapeHTML(group.label)}</span>` : '');
        const uuidHTML = lane.detail
          ? `<span class="label-uuid">detail</span>`
          : (grouping === 'host-vm'
          ? `<span class="label-uuid">${escapeHTML(lane.label)}</span>`
          : (showGroupLabel && group.subLabel ? `<span class="label-uuid">${escapeHTML(group.subLabel)}</span>` : ''));
        const laneHTML = lane.detail
          ? `↳ ${escapeHTML(lane.label)}`
          : (grouping === 'host-vm'
          ? `<span class="label-uuid">${escapeHTML(lane.key)}</span>`
          : escapeHTML(lane.label));
        const title = grouping === 'host-vm' ? `${groupTitle} / ${lane.label} / ${lane.key}` : `${groupTitle} / ${lane.label}`;
        const classes = ['label-row'];
        if (lane.detail) classes.push('detail-row');
        if (showGroupLabel) classes.push('group-start');
        if (groupId === this.hoveredGroupId) classes.push('group-hovered');
        if (id === this.hoveredLaneId) classes.push('hovered');
        if (this.isSelectedLaneLayout({ id, groupId, group, lane })) classes.push('selected');
        if (this.isSelectionDetailLane({ id, groupId, group, lane })) classes.push('selection-detail');
        return `<div class="${classes.join(' ')}" data-lane-id="${escapeHTML(id)}" style="top:${Math.round(displayY)}px;height:${this.laneHeight}px" title="${escapeHTML(title)}">` +
          `<span class="label-vm-name">${nameHTML}</span>` +
          `<span class="label-vm-uuid">${uuidHTML}</span>` +
          `<span class="label-host">${laneHTML}</span>` +
          `</div>`;
      }).join('');

      const html = rowsHTML +
        `<div class="column-resize-handle name-uuid" data-column="name" style="left:${this.groupLabelWidth}px" title="Drag to resize name column. Double-click to fit content."></div>` +
        `<div class="column-resize-handle uuid-host" data-column="uuid" style="left:${this.groupLabelWidth + this.uuidLabelWidth}px" title="Drag to resize UUID column. Double-click to fit content."></div>` +
        `<div class="column-resize-handle host-waveform" data-column="host" style="left:${this.labelWidth}px" title="Drag to resize host column. Double-click to fit content."></div>`;

      if (html !== this.lastLabelHTML) {
        this.labelOverlay.innerHTML = html;
        this.lastLabelHTML = html;
      }
    }

    drawTimeGrid(ctx) {
      const width = this.canvas.clientWidth;
      const height = this.canvas.clientHeight;
      const start = this.viewStart();
      const end = this.viewEnd;
      ctx.save();
      ctx.fillStyle = '#111b27';
      ctx.fillRect(0, 0, width, this.topPad);
      ctx.fillStyle = '#122030';
      ctx.fillRect(0, 0, this.labelWidth, height);
      ctx.strokeStyle = '#304357';
      ctx.beginPath();
      ctx.moveTo(this.groupLabelWidth + .5, 0);
      ctx.lineTo(this.groupLabelWidth + .5, height);
      ctx.moveTo(this.groupLabelWidth + this.uuidLabelWidth + .5, 0);
      ctx.lineTo(this.groupLabelWidth + this.uuidLabelWidth + .5, height);
      ctx.moveTo(this.labelWidth + .5, 0);
      ctx.lineTo(this.labelWidth + .5, height);
      ctx.moveTo(0, this.topPad + .5);
      ctx.lineTo(width, this.topPad + .5);
      ctx.stroke();

      const tick = chooseTick(this.duration);
      if (!Number.isFinite(start) || !Number.isFinite(end) || !Number.isFinite(tick) || tick <= 0 || end < start) {
        ctx.restore();
        return;
      }
      const first = Math.ceil(start / tick) * tick;
      if (!Number.isFinite(first)) {
        ctx.restore();
        return;
      }
      ctx.font = `12px ${monoFont}`;
      ctx.textBaseline = 'top';
      const maxTicks = 500;
      for (let t = first, count = 0; t <= end && count < maxTicks; t += tick, count++) {
        const x = this.timeToX(t);
        if (x < this.labelWidth || x > width) continue;
        ctx.strokeStyle = isMajorTick(t, tick) ? '#3b5167' : '#263648';
        ctx.beginPath();
        ctx.moveTo(Math.round(x) + .5, this.topPad);
        ctx.lineTo(Math.round(x) + .5, height);
        ctx.stroke();
        ctx.fillStyle = '#8da1b5';
        ctx.fillText(formatTick(t, this.duration), x + 4, 8);
      }
      ctx.restore();
    }

    drawRows(ctx, layout, scrollTop) {
      const visibleBottom = this.canvas.clientHeight;
      for (const laneLayout of layout.lanes) {
        const { id, groupId, lane, y } = laneLayout;
        const displayY = y - scrollTop;
        if (displayY > visibleBottom || displayY + this.laneHeight < this.topPad) continue;
        const mid = displayY + this.laneHeight / 2;
        if (groupId === this.hoveredGroupId) {
          ctx.fillStyle = 'rgb(98 184 255 / 5%)';
          ctx.fillRect(0, displayY, this.canvas.clientWidth, this.laneHeight);
        }
        if (this.isSelectedLaneLayout(laneLayout) || this.isSelectionDetailLane(laneLayout)) {
          ctx.fillStyle = lane.detail ? 'rgb(98 184 255 / 9%)' : 'rgb(98 184 255 / 7%)';
          ctx.fillRect(0, displayY, this.canvas.clientWidth, this.laneHeight);
        }
        if (id === this.hoveredLaneId) {
          ctx.fillStyle = 'rgb(98 184 255 / 10%)';
          ctx.fillRect(0, displayY, this.canvas.clientWidth, this.laneHeight);
        }
        ctx.strokeStyle = '#1c2a3a';
        ctx.beginPath();
        ctx.moveTo(0, displayY + this.laneHeight - .5);
        ctx.lineTo(this.labelWidth, displayY + this.laneHeight - .5);
        ctx.moveTo(this.labelWidth, displayY + this.laneHeight - .5);
        ctx.lineTo(this.canvas.clientWidth, displayY + this.laneHeight - .5);
        ctx.stroke();
        if (this.focusedLane?.id === id) {
          const age = performance.now() - this.focusedLane.startedAt;
          if (age >= 0 && age <= this.focusedLane.durationMs) {
            drawLaneFocusPulse(ctx, displayY, this.laneHeight, this.canvas.clientWidth, age / this.focusedLane.durationMs);
          }
        }
        this.drawLaneBoxes(ctx, lane, displayY, mid);
        this.drawLaneRawLibvirtEvents(ctx, lane, displayY);
        this.drawLaneMarkers(ctx, lane, mid);
      }
    }

    drawSelectionRanges(ctx, layout, scrollTop) {
      const visibleBottom = this.canvas.clientHeight;
      for (const range of this.selectionRanges(layout)) {
        const y1 = range.y1 - scrollTop;
        const y2 = range.y2 - scrollTop;
        if (y2 < this.topPad || y1 > visibleBottom) continue;
        const top = Math.max(this.topPad, y1);
        const bottom = Math.min(visibleBottom, y2);
        if (bottom <= top) continue;
        ctx.save();
        ctx.fillStyle = 'rgb(98 184 255 / 4%)';
        ctx.fillRect(0, top, this.canvas.clientWidth, bottom - top);
        ctx.strokeStyle = 'rgb(98 184 255 / 75%)';
        ctx.lineWidth = 1.5;
        ctx.strokeRect(Math.round(this.labelWidth) + .5, Math.round(top) + .5, Math.max(0, this.canvas.clientWidth - this.labelWidth - 1), Math.max(0, bottom - top - 1));
        ctx.strokeStyle = 'rgb(255 255 255 / 32%)';
        ctx.beginPath();
        ctx.moveTo(0, Math.round(top) + .5);
        ctx.lineTo(this.canvas.clientWidth, Math.round(top) + .5);
        ctx.moveTo(0, Math.round(bottom) + .5);
        ctx.lineTo(this.canvas.clientWidth, Math.round(bottom) + .5);
        ctx.stroke();
        ctx.restore();
      }
    }

    drawLaneRawLibvirtEvents(ctx, lane, laneY) {
      const markerY = laneY + 5;
      for (const rawEvent of lane.rawEvents || []) {
        if (rawEvent.time < this.viewStart() || rawEvent.time > this.viewEnd) continue;
        const x = this.timeToX(rawEvent.time);
        if (x < this.labelWidth || x > this.canvas.clientWidth) continue;
        drawRawLibvirtEventMarker(ctx, x, markerY);
        if (this.focusedRawEvent?.key === rawEvent.key) {
          const age = performance.now() - this.focusedRawEvent.startedAt;
          if (age >= 0 && age <= this.focusedRawEvent.durationMs) {
            drawRawLibvirtEventFocus(ctx, x, markerY, age / this.focusedRawEvent.durationMs);
          }
        }
        this.hits.push({ x1: x - 8, x2: x + 8, y1: markerY - 8, y2: markerY + 8, rawEvent });
      }
    }

    drawLaneMarkers(ctx, lane, mid) {
      for (const marker of lane.markers || []) {
        if (marker.field !== els.field.value) continue;
        if (marker.time < this.viewStart() || marker.time > this.viewEnd) continue;
        const x = this.timeToX(marker.time);
        if (x < this.labelWidth || x > this.canvas.clientWidth) continue;
        if (marker.kind === 'missed-libvirt-event') {
          drawMissedEventMarker(ctx, x, mid);
          this.hits.push({ x1: x - 10, x2: x + 10, y1: mid - 10, y2: mid + 10, marker });
        }
      }
    }

    debugDrawPlan(layout, scrollTop) {
      if (!dashboardDebugEnabled) return;
      const debugLanes = layout.lanes.filter(({ group, lane }) => {
        return group.key === debugVMUUID || lane.boxes.some((box) => box.vmUUID === debugVMUUID);
      });
      if (debugLanes.length === 0) return;

      const viewStart = this.viewStart();
      const viewEnd = this.viewEnd;
      const visibleBottom = this.canvas.clientHeight;
      const plan = debugLanes.map(({ group, lane, y }) => {
        const displayY = y - scrollTop;
        const visibleLane = !(displayY > visibleBottom || displayY + this.laneHeight < this.topPad);
        const boxes = lane.boxes
          .filter((box) => box.vmUUID === debugVMUUID && box.field === els.field.value)
          .map((box) => this.debugBoxDrawPlan(box, displayY, viewStart, viewEnd));
        const markers = (lane.markers || [])
          .filter((marker) => marker.vmUUID === debugVMUUID && marker.field === els.field.value)
          .map((marker) => ({
            kind: marker.kind,
            host: marker.host,
            prevValue: marker.prevValue,
            value: marker.value,
            src: marker.src,
            step: marker.step,
            time: formatDebugTime(marker.time),
            x: Math.round(this.timeToX(marker.time) * 10) / 10,
          }));
        const rawEvents = (lane.rawEvents || [])
          .filter((event) => event.vmUUID === debugVMUUID)
          .map((event) => ({
            eventName: event.eventName,
            host: event.host,
            summary: event.summary,
            time: formatDebugTime(event.time),
            x: Math.round(this.timeToX(event.time) * 10) / 10,
          }));
        return {
          group: group.label,
          groupKey: group.key,
          lane: lane.label,
          y: Math.round(displayY),
          visibleLane,
          boxes,
          markers,
          rawEvents,
        };
      });

      const signature = JSON.stringify({
        field: els.field.value,
        viewStart: Math.round(viewStart),
        viewEnd: Math.round(viewEnd),
        scrollTop: Math.round(scrollTop),
        plan,
      });
      if (signature === this.lastDebugDrawSignature) return;
      this.lastDebugDrawSignature = signature;

      console.info('[dashboard-debug] draw-plan', {
        version: appVersion,
        vmUUID: debugVMUUID,
        field: els.field.value,
        viewStart: formatDebugTime(viewStart),
        viewEnd: formatDebugTime(viewEnd),
        labelWidth: this.labelWidth,
        plotWidth: this.plotWidth(),
        lanes: plan,
      });
    }

    debugBoxDrawPlan(box, displayY, viewStart, viewEnd) {
      const displayStart = boxDisplayStart(box);
      const displayEnd = boxRenderEnd(box);
      const solidEnd = boxSolidEnd(box, this.model.novaApproxDelayMs());
      const x1 = this.timeToX(displayStart);
      const x2 = this.timeToX(displayEnd);
      const visibleBox = !(displayEnd < viewStart || displayStart > viewEnd);
      const clippedX1 = clamp(x1, this.labelWidth, this.canvas.clientWidth);
      let clippedX2 = clamp(x2, this.labelWidth, this.canvas.clientWidth);
      if (clippedX2 <= clippedX1 && x1 >= this.labelWidth && x1 <= this.canvas.clientWidth) {
        clippedX2 = Math.min(this.canvas.clientWidth, clippedX1 + minimumBoxWidth(box));
      }
      return {
        key: box.key,
        value: box.value,
        prevValue: box.prevValue,
        step: box.step,
        src: box.src,
        prevSrc: box.prevSrc,
        latestSrc: box.latestSrc,
        start: formatDebugTime(box.start),
        displayStart: formatDebugTime(displayStart),
        latestQueried: formatDebugTime(box.latestQueried),
        displayEnd: formatDebugTime(displayEnd),
        solidEnd: formatDebugTime(solidEnd),
        openEnded: Boolean(box.openEnded),
        cdcDelayMs: Math.round(this.model.novaApproxDelayMs()),
        latestObserved: formatDebugTime(box.latestObserved),
        visibleBox,
        x1: Math.round(x1 * 10) / 10,
        x2: Math.round(x2 * 10) / 10,
        clippedX1: Math.round(clippedX1 * 10) / 10,
        clippedX2: Math.round(clippedX2 * 10) / 10,
        y: Math.round(displayY),
        width: Math.round((clippedX2 - clippedX1) * 10) / 10,
        textDrawn: visibleBox && clippedX2 - clippedX1 > 42,
        eventDots: debugEventDots(box),
        samples: box.samples.map((sample) => ({
          queried: formatDebugTime(sample.queried),
          src: sample.src,
          x: Math.round(this.timeToX(sample.queried) * 10) / 10,
        })),
      };
    }

    drawLaneBoxes(ctx, lane, laneY, mid) {
      const startView = this.viewStart();
      const endView = this.viewEnd;
      const pxPerMs = this.pixelsPerMs();
      const latestLaneQueried = lane.boxes.reduce((latest, box) => Math.max(latest, box.latestQueried), -Infinity);
      for (const box of lane.boxes) {
        const displayStart = boxDisplayStart(box);
        const displayEnd = boxRenderEnd(box);
        const solidEnd = boxSolidEnd(box, this.model.novaApproxDelayMs());
        const ttlEnd = box.latestQueried + (Number.isFinite(box.ttlMs) ? box.ttlMs : 0);
        if (Math.max(displayEnd, ttlEnd) < startView || displayStart > endView) {
          continue;
        }

        const x1 = this.timeToX(displayStart);
        const x2 = this.timeToX(displayEnd);
        const solidX = this.timeToX(solidEnd);
        let clippedX1 = clamp(x1, this.labelWidth, this.canvas.clientWidth);
        let clippedX2 = clamp(x2, this.labelWidth, this.canvas.clientWidth);
        const color = colorFor(box.field, box.value);
        const y = mid - this.boxHeight / 2;

        if (displayStart > box.start && box.prevValue && box.prevValue !== 'unknown') {
          this.drawGapGradient(ctx, box.start, displayStart, y, box.prevValue, box.field);
        }

        if (clippedX2 <= clippedX1 && x1 >= this.labelWidth && x1 <= this.canvas.clientWidth) {
          clippedX2 = Math.min(this.canvas.clientWidth, clippedX1 + minimumBoxWidth(box));
        }
        if (clippedX2 > clippedX1) {
          ctx.save();
          ctx.globalAlpha = boxOpacity(box);
          roundRect(ctx, clippedX1, y, clippedX2 - clippedX1, this.boxHeight, 4);
          ctx.clip();
          const clippedSolidX = clamp(solidX, clippedX1, clippedX2);
          const solidW = clippedSolidX - clippedX1;
          if (solidW > 0) {
            ctx.fillStyle = color;
            ctx.fillRect(clippedX1, y, solidW, this.boxHeight);
          }
          if (clippedX2 > clippedSolidX) {
            const gradient = ctx.createLinearGradient(clippedSolidX, 0, clippedX2, 0);
            gradient.addColorStop(0, withAlpha(color, 0.78));
            gradient.addColorStop(1, withAlpha(color, 0.12));
            ctx.fillStyle = gradient;
            ctx.fillRect(clippedSolidX, y, clippedX2 - clippedSolidX, this.boxHeight);
          }
          if (box.openEnded && box.sourceKind === 'nova-cdc' && solidX > clippedX1 && solidX < clippedX2) {
            ctx.strokeStyle = 'rgb(255 255 255 / 32%)';
            ctx.lineWidth = 1;
            ctx.beginPath();
            ctx.moveTo(Math.round(solidX) + .5, y + 2);
            ctx.lineTo(Math.round(solidX) + .5, y + this.boxHeight - 2);
            ctx.stroke();
          }
          ctx.restore();

          ctx.save();
          roundRect(ctx, clippedX1, y, clippedX2 - clippedX1, this.boxHeight, 4);
          ctx.strokeStyle = '#0a1018';
          ctx.lineWidth = 1;
          ctx.stroke();
          ctx.restore();

          this.drawQueriedTicks(ctx, box, y, pxPerMs, displayStart);
          if (box.prevSrc === 'event' && x1 >= this.labelWidth && x1 <= this.canvas.clientWidth) {
            drawEventDot(ctx, x1, mid);
          }
          const latestEventX = this.timeToX(box.latestQueried);
          if (box.latestSrc === 'event' && latestEventX >= this.labelWidth && latestEventX <= this.canvas.clientWidth) {
            drawEventDot(ctx, latestEventX, mid);
          } else if (!box.openEnded && box.latestSrc === 'event' && x2 >= this.labelWidth && x2 <= this.canvas.clientWidth) {
            drawEventDot(ctx, x2, mid);
          }
          if (clippedX2 - clippedX1 > 42) {
            ctx.fillStyle = readableTextColor(color);
            ctx.font = `11px ${monoFont}`;
            ctx.textBaseline = 'middle';
            ctx.fillText(clipText(box.value, Math.floor((clippedX2 - clippedX1) / 7)), clippedX1 + 6, mid);
          }
          this.hits.push({ x1: clippedX1, x2: clippedX2, y1: y, y2: y + this.boxHeight, box });
        }
        if (!box.openEnded && box.step !== 'post' && box.step !== 'legacy' && box.latestQueried === latestLaneQueried) {
          this.drawTTLExpectationGradient(ctx, box, y);
        }
      }
    }

    drawTTLExpectationGradient(ctx, box, y) {
      if (!Number.isFinite(box.ttlMs) || box.ttlMs <= 0) return;
      const startX = this.timeToX(box.latestQueried);
      const endX = this.timeToX(box.latestQueried + box.ttlMs);
      if (endX <= this.labelWidth || startX >= this.canvas.clientWidth) return;
      const fillX = Math.max(startX, this.labelWidth);
      const fillW = Math.min(endX, this.canvas.clientWidth) - fillX;
      if (fillW <= 0) return;
      const color = colorFor(box.field, box.value);
      const gradient = ctx.createLinearGradient(startX, 0, endX, 0);
      gradient.addColorStop(0, withAlpha(color, 0.34));
      gradient.addColorStop(1, transparent(color));
      ctx.fillStyle = gradient;
      ctx.fillRect(fillX, y, fillW, this.boxHeight);
    }

    drawGapGradient(ctx, previousObserved, start, y, prevValue, field) {
      const gapStartX = this.timeToX(previousObserved);
      const startX = this.timeToX(start);
      if (startX <= this.labelWidth || gapStartX >= this.canvas.clientWidth) return;
      const fixedWidthPx = 46;
      const gradientStartX = startX - fixedWidthPx;
      const fillX = Math.max(gapStartX, gradientStartX, this.labelWidth);
      const fillW = Math.min(startX, this.canvas.clientWidth) - fillX;
      if (fillW <= 0) return;
      const color = colorFor(field, prevValue || 'unknown');
      const grad = ctx.createLinearGradient(gradientStartX, 0, startX, 0);
      grad.addColorStop(0, transparent(color));
      grad.addColorStop(1, withAlpha(color, 0.72));
      ctx.fillStyle = grad;
      ctx.fillRect(fillX, y, fillW, this.boxHeight);
    }

    drawQueriedTicks(ctx, box, y, pxPerMs, displayStart) {
      const latest = box.latestQueried;
      ctx.strokeStyle = 'rgb(255 255 255 / 58%)';
      ctx.lineWidth = 1;
      for (const sample of box.samples) {
        if (!box.openEnded && sample.queried >= latest) continue;
        if (sample.queried <= displayStart) continue;
        const x = this.timeToX(sample.queried);
        if (x < this.labelWidth || x > this.canvas.clientWidth) continue;
        ctx.beginPath();
        ctx.moveTo(Math.round(x) + .5, y + 2);
        ctx.lineTo(Math.round(x) + .5, y + this.boxHeight - 2);
        ctx.stroke();
        if (sample.src === 'event') {
          drawEventDot(ctx, x, y + this.boxHeight / 2);
        }
      }
    }

    drawNowLine(ctx) {
      const now = Date.now();
      const x = this.timeToX(now);
      if (x < this.labelWidth || x > this.canvas.clientWidth) return;
      ctx.save();
      if (this.hoveredNowLine) {
        ctx.strokeStyle = 'rgb(98 184 255 / 22%)';
        ctx.lineWidth = 11;
        ctx.beginPath();
        ctx.moveTo(Math.round(x) + .5, 0);
        ctx.lineTo(Math.round(x) + .5, this.canvas.clientHeight);
        ctx.stroke();
        ctx.strokeStyle = 'rgb(255 255 255 / 42%)';
        ctx.lineWidth = 4;
        ctx.beginPath();
        ctx.moveTo(Math.round(x) + .5, 0);
        ctx.lineTo(Math.round(x) + .5, this.canvas.clientHeight);
        ctx.stroke();
      }
      ctx.strokeStyle = '#62b8ff';
      ctx.lineWidth = this.hoveredNowLine ? 3 : 2;
      ctx.beginPath();
      ctx.moveTo(Math.round(x) + .5, 0);
      ctx.lineTo(Math.round(x) + .5, this.canvas.clientHeight);
      ctx.stroke();
      ctx.fillStyle = '#62b8ff';
      ctx.font = `600 11px ${monoFont}`;
      ctx.fillText(this.hoveredNowLine ? 'now · click to follow · wheel to zoom' : 'now', x + 5, this.topPad + 5);
      ctx.restore();
    }

    updateTooltip(event) {
      const rect = this.canvas.getBoundingClientRect();
      const x = event.clientX - rect.left;
      const y = event.clientY - rect.top;
      const hit = [...this.hits].reverse().find((candidate) => x >= candidate.x1 && x <= candidate.x2 && y >= candidate.y1 && y <= candidate.y2);
      if (!hit) {
        this.hideTooltip();
        return;
      }
      if (hit.marker) {
        this.showMarkerTooltip(event, hit.marker);
        return;
      }
      if (hit.rawEvent) {
        this.showRawLibvirtEventTooltip(event, hit.rawEvent);
        return;
      }
      const box = hit.box;
      const displayStart = boxDisplayStart(box);
      const cdcDelayText = box.openEnded && box.sourceKind === 'nova-cdc'
        ? `<span class="muted">CDC delay estimate: ~${escapeHTML(formatShortDuration(this.model.novaApproxDelayMs()))}; solid to now-delay, faded to now</span><br>`
        : '';
      this.tooltip.hidden = false;
      this.tooltip.style.left = `${Math.min(window.innerWidth - 420, event.clientX + 14)}px`;
      this.tooltip.style.top = `${event.clientY + 14}px`;
      this.tooltip.innerHTML = `
        <strong>${escapeHTML(box.value)}</strong> <span class="muted">${escapeHTML(box.field)}</span><br>
        VM: ${escapeHTML(bestVMLabel(box))}<br>
        Host: ${escapeHTML(this.model.displayHostForBox(box))}<br>
        ${box.sourceKind === 'nova-cdc' ? `<span class="muted">Nova host: ${escapeHTML(box.novaHost || box.host || '')} · libvirt host basis: ${escapeHTML(box.libvirtHost || '')}</span><br>` : ''}
        Current box: ${escapeHTML(formatDateTime(displayStart))} → ${escapeHTML(box.openEnded ? 'now' : formatDateTime(boxRenderEnd(box)))}<br>
        ${cdcDelayText}
        Latest CDC/sample: ${escapeHTML(formatDateTime(box.latestQueried))}<br>
        Boundary: ${escapeHTML(formatDateTime(box.start))}<br>
        ${escapeHTML(box.prevValue)} (${escapeHTML(box.prevSrc || 'unknown')}) → ${escapeHTML(box.step || 'pre')} → ${escapeHTML(box.transitionValue || box.value)} (${escapeHTML(box.src || 'unknown')})<br>
        Queried samples: ${box.samples.length}
      `;
    }

    showRawLibvirtEventTooltip(event, rawEvent) {
      this.tooltip.hidden = false;
      this.tooltip.style.left = `${Math.min(window.innerWidth - 480, event.clientX + 14)}px`;
      this.tooltip.style.top = `${event.clientY + 14}px`;
      const payloadSummary = summarizeRawPayload(rawEvent.payload);
      const decodedSummary = rawEventColumnText(rawEvent, 'summary');
      this.tooltip.innerHTML = `
        <strong class="raw-event-title">Raw libvirt event</strong> <span class="muted">${escapeHTML(rawEvent.eventName || 'event')}</span><br>
        VM: ${escapeHTML(bestVMLabel(rawEvent))}<br>
        Host: ${escapeHTML(rawEvent.host)}<br>
        Time: ${escapeHTML(formatDateTime(rawEvent.time))}<br>
        ${decodedSummary ? `Event type: ${escapeHTML(decodedSummary)}<br>` : ''}
        ${decodedSummary && rawEvent.summary && decodedSummary !== rawEvent.summary ? `<span class="muted">Raw: ${escapeHTML(rawEvent.summary)}</span><br>` : ''}
        ${rawEvent.callbackType ? `Callback: ${escapeHTML(rawEvent.callbackType)}<br>` : ''}
        ${payloadSummary ? `Payload: ${escapeHTML(payloadSummary)}<br>` : ''}
        ${rawEvent.namespace || rawEvent.name ? `<span class="muted">K8s event: ${escapeHTML([rawEvent.namespace, rawEvent.name].filter(Boolean).join('/'))}</span>` : ''}
      `;
    }

    showMarkerTooltip(event, marker) {
      this.tooltip.hidden = false;
      this.tooltip.style.left = `${Math.min(window.innerWidth - 420, event.clientX + 14)}px`;
      this.tooltip.style.top = `${event.clientY + 14}px`;
      this.tooltip.innerHTML = `
        <strong class="warning">Missed libvirt event candidate</strong><br>
        VM: ${escapeHTML(bestVMLabel(marker))}<br>
        Host: ${escapeHTML(marker.host)}<br>
        Transition: ${escapeHTML(marker.prevValue)} → ${escapeHTML(marker.value)}<br>
        Source: ${escapeHTML(marker.src || 'unknown')} · step: ${escapeHTML(marker.step || 'post')}<br>
        Time: ${escapeHTML(formatDateTime(marker.time))}
        ${Number.isFinite(marker.observed) && marker.observed !== marker.time ? `<br>Observed: ${escapeHTML(formatDateTime(marker.observed))}` : ''}
      `;
    }

    hideTooltip() {
      this.tooltip.hidden = true;
    }

    updateStats(rows) {
      const boxCount = Array.from(this.model.boxes.values()).filter((box) => box.field === els.field.value).length;
      els.eventCount.textContent = String(this.model.eventCount);
      els.boxCount.textContent = String(boxCount);
      els.laneCount.textContent = String(this.visibleLaneCount);
      els.rangeText.textContent = `${formatDateTime(this.viewStart())} → ${formatDateTime(this.viewEnd)}`;
      void rows;
    }
  }

  const model = new HeartbeatModel();
  const renderer = new TimelineRenderer(els.canvas, els.tooltip, model);
  let source = null;
  let rawEventSource = null;
  let novaEventSource = null;
  const heartbeatQueue = [];
  const novaInstanceQueue = [];
  let heartbeatDrainScheduled = false;
  let novaInstanceDrainScheduled = false;
  let rememberedCDCHostBasis = 'nova';
  let connectionGeneration = 0;
  let connectionState = 'disconnected';
  let connectingSlowTimer = 0;
  let connectionTimeoutTimer = 0;
  let activeConnection = null;
  const rawLibvirtEvents = [];

  els.appVersion.textContent = appVersion;
  console.info('dashboard app version', appVersion);

  document.addEventListener('visibilitychange', () => {
    if (document.hidden) {
      novaCDCDelayMeasurementPausedUntil = Number.POSITIVE_INFINITY;
      return;
    }
    novaCDCDelayMeasurementPausedUntil = Date.now() + novaCDCDelayVisibilityGraceMs;
  });

  els.connect.addEventListener('click', () => {
    if (connectionState === 'connected') {
      if (els.autoconnect) els.autoconnect.checked = false;
      disconnectClient('disconnected');
      return;
    }
    if (els.autoconnect) els.autoconnect.checked = true;
    startConnection(realStreamURL(), realRawEventURL(), realNovaInstanceURL(), { clearData: false });
  });
  els.fake.addEventListener('click', () => {
    if (els.autoconnect) els.autoconnect.checked = true;
    startConnection('/api/fake/stream?n=50', '/api/fake/libvirt-events', '', { clearData: true });
  });
  els.grouping.addEventListener('change', () => setGroupingMode(els.grouping.value));
  els.groupingCycle?.addEventListener('click', () => cycleGroupingMode());
  els.hostBasis.addEventListener('change', () => {
    if (isCDCField(els.field.value)) rememberedCDCHostBasis = novaHostBasis();
    renderer.invalidate();
    renderRawEventLog();
  });
  els.field.addEventListener('change', () => {
    syncHostBasisControl();
    renderer.invalidate();
    renderRawEventLog();
  });
  els.filter.addEventListener('input', () => {
    renderer.invalidate();
    renderRawEventLog();
  });
  els.follow.addEventListener('change', () => renderer.setFollow(els.follow.checked));
  els.autoconnect?.addEventListener('change', () => {
    if (!els.autoconnect.checked && connectionState === 'connecting') disconnectClient('disconnected');
  });
  els.smoothNow?.addEventListener('change', () => renderer.invalidate());
  els.details?.addEventListener('change', () => {
    if (!detailsEnabled()) renderer.clearSelection();
    renderer.invalidate();
    renderRawEventLog();
  });
  els.detailOptions?.addEventListener('click', (event) => {
    event.preventDefault();
    event.stopPropagation();
    toggleDetailOptionsPopover();
  });
  els.detailOptionsPopover?.addEventListener('click', (event) => {
    event.stopPropagation();
    const presetButton = event.target.closest('[data-detail-preset]');
    if (presetButton) {
      event.preventDefault();
      applyDetailPreset(presetButton.dataset.detailPreset);
    }
  });
  for (const input of detailOptionInputs()) {
    input.addEventListener('change', () => {
      renderer.invalidate();
      renderRawEventLog();
    });
  }
  document.addEventListener('click', () => closeDetailOptionsPopover());
  document.addEventListener('keydown', (event) => {
    if (event.key === 'Escape') closeDetailOptionsPopover();
  });
  window.addEventListener('resize', () => {
    if (!els.detailOptionsPopover?.hidden) positionDetailOptionsPopover();
  }, { passive: true });
  els.rawEvents.addEventListener('change', () => reconnectRawEvents());
  els.fit.addEventListener('click', () => renderer.fitData());
  els.reset.addEventListener('click', () => renderer.resetZoom());
  els.rawEventLog.addEventListener('click', (event) => {
    const row = event.target.closest('.raw-event-row[data-raw-event-index]');
    if (!row) return;
    const rawEvent = rawLibvirtEvents[Number.parseInt(row.dataset.rawEventIndex, 10)];
    if (!rawEvent) return;
    if (renderer.focusRawLibvirtEvent(rawEvent)) {
      row.classList.add('focused');
      window.setTimeout(() => row.classList.remove('focused'), 700);
    }
  });

  syncHostBasisControl();
  updateConnectButton('disconnected');
  if (els.autoconnect?.checked) startConnection(realStreamURL(), realRawEventURL(), realNovaInstanceURL(), { clearData: false });

  function realStreamURL() {
    const context = els.context.value.trim() || 'cc-b0-qa-de-1';
    return `/api/${encodeURIComponent(context)}/stream`;
  }

  function realRawEventURL() {
    const context = els.context.value.trim() || 'cc-b0-qa-de-1';
    return `/api/${encodeURIComponent(context)}/libvirt-events`;
  }

  function realNovaInstanceURL() {
    const context = cdcContextForUIContext(els.context.value.trim() || 'cc-b0-qa-de-1');
    return `/api/${encodeURIComponent(context)}/nova-instances`;
  }

  function cdcContextForUIContext(context) {
    if (context.startsWith('cc-b0-')) return context.slice('cc-b0-'.length);
    if (context.startsWith('cc-d0-')) return context.slice('cc-d0-'.length);
    return context;
  }

  function setGroupingMode(mode) {
    const next = groupingModes.includes(mode) ? mode : groupingModes[0];
    if (els.grouping.value !== next) els.grouping.value = next;
    renderer.remapColumnWidthsForGrouping(next);
    renderer.invalidate();
    renderRawEventLog();
  }

  function cycleGroupingMode() {
    if (renderer.switchGroupingKeepingSelection()) return;
    const currentIndex = groupingModes.indexOf(els.grouping.value);
    const next = groupingModes[(currentIndex + 1 + groupingModes.length) % groupingModes.length];
    setGroupingMode(next);
  }

  function novaHostBasis() {
    return els.hostBasis?.value === 'libvirt' ? 'libvirt' : 'nova';
  }

  function isCDCField(field) {
    return String(field || '').startsWith('nova.');
  }

  function isLibvirtField(field) {
    return field === 'status' || field === 'xmlHash';
  }

  function detailsEnabled() {
    return Boolean(els.details?.checked);
  }

  function detailOptionInputs() {
    return Array.from(els.detailOptionsPopover?.querySelectorAll('[data-detail-field]') || []);
  }

  function enabledDetailFields() {
    const selected = new Set(detailOptionInputs()
      .filter((input) => input.checked)
      .map((input) => input.dataset.detailField));
    return detailObservationFields.filter((field) => selected.has(field));
  }

  function toggleDetailOptionsPopover() {
    if (!els.detailOptionsPopover || !els.detailOptions) return;
    if (els.detailOptionsPopover.hidden) {
      openDetailOptionsPopover();
    } else {
      closeDetailOptionsPopover();
    }
  }

  function openDetailOptionsPopover() {
    if (!els.detailOptionsPopover || !els.detailOptions) return;
    els.detailOptionsPopover.hidden = false;
    els.detailOptions.setAttribute('aria-expanded', 'true');
    positionDetailOptionsPopover();
  }

  function closeDetailOptionsPopover() {
    if (!els.detailOptionsPopover || els.detailOptionsPopover.hidden) return;
    els.detailOptionsPopover.hidden = true;
    els.detailOptions?.setAttribute('aria-expanded', 'false');
  }

  function positionDetailOptionsPopover() {
    if (!els.detailOptionsPopover || !els.detailOptions) return;
    const toolbar = els.detailOptions.closest('.toolbar');
    const toolbarRect = toolbar?.getBoundingClientRect();
    const buttonRect = els.detailOptions.getBoundingClientRect();
    if (!toolbarRect) return;
    const popoverWidth = els.detailOptionsPopover.offsetWidth || 256;
    const left = clamp(buttonRect.left - toolbarRect.left, 0, Math.max(0, toolbarRect.width - popoverWidth - 8));
    const top = buttonRect.bottom - toolbarRect.top + 6;
    els.detailOptionsPopover.style.left = `${Math.round(left)}px`;
    els.detailOptionsPopover.style.top = `${Math.round(top)}px`;
  }

  function applyDetailPreset(name) {
    const preset = new Set(detailPresetFields[name] || []);
    for (const input of detailOptionInputs()) {
      input.checked = preset.has(input.dataset.detailField);
    }
    renderer.invalidate();
    renderRawEventLog();
  }

  function syncHostBasisControl() {
    if (!els.hostBasis) return;
    if (isCDCField(els.field.value)) {
      els.hostBasis.disabled = false;
      els.hostBasis.value = rememberedCDCHostBasis;
      els.hostBasis.title = 'Choose which host identity Nova CDC observations use for lane placement.';
      return;
    }
    els.hostBasis.disabled = true;
    els.hostBasis.value = 'libvirt';
    els.hostBasis.title = 'Heartbeat observations always use the libvirt-reported host.';
  }

  function startConnection(url, rawURL, novaURL, options = {}) {
    const generation = ++connectionGeneration;
    closeEventSources({ markNovaDisconnect: true });
    activeConnection = { url, rawURL, novaURL };
    heartbeatQueue.length = 0;
    novaInstanceQueue.length = 0;
    heartbeatDrainScheduled = false;
    novaInstanceDrainScheduled = false;
    if (options.clearData) {
      rawLibvirtEvents.length = 0;
      model.clearRawLibvirtEvents();
      model.clear();
      renderRawEventLog();
    }
    renderer.invalidate();
    setConnection(false, `connecting ${url}`);
    updateConnectButton('connecting');
    connectingSlowTimer = window.setTimeout(() => {
      if (generation === connectionGeneration && connectionState === 'connecting') {
        els.connect.textContent = 'connecting…';
        els.connect.classList.add('connecting');
      }
    }, 500);
    connectionTimeoutTimer = window.setTimeout(() => {
      if (generation !== connectionGeneration || connectionState !== 'connecting') return;
      closeEventSources({ markNovaDisconnect: true });
      activeConnection = null;
      setConnection(false, `connection timeout: ${url}`);
      updateConnectButton('disconnected');
      renderer.invalidate();
    }, 15000);

    source = new EventSource(url);
    source.addEventListener('open', () => {
      if (generation !== connectionGeneration) return;
      clearConnectionTimers();
      setConnection(true, url);
      updateConnectButton('connected');
    });
    source.addEventListener('error', () => {
      if (generation !== connectionGeneration) return;
      setConnection(false, `connection issue: ${url}`);
      if (!els.autoconnect?.checked) disconnectClient('disconnected');
    });
    source.addEventListener('meta', (event) => {
      console.info('stream meta', JSON.parse(event.data));
    });
    source.addEventListener('heartbeat', (event) => {
      enqueueHeartbeatData(event.data);
    });
    source.addEventListener('heartbeats', (event) => {
      enqueueHeartbeatData(event.data);
    });
    source.addEventListener('error', (event) => {
      if (event.data) console.error('stream error', event.data);
    });
    if (els.rawEvents.checked && rawURL) {
      connectRawEvents(rawURL);
    }
    if (novaURL) {
      connectNovaInstances(novaURL);
    }
  }

  function disconnectClient(message) {
    ++connectionGeneration;
    clearConnectionTimers();
    closeEventSources({ markNovaDisconnect: true });
    activeConnection = null;
    heartbeatQueue.length = 0;
    novaInstanceQueue.length = 0;
    heartbeatDrainScheduled = false;
    novaInstanceDrainScheduled = false;
    setConnection(false, message || 'disconnected');
    updateConnectButton('disconnected');
    renderer.invalidate();
  }

  function closeEventSources(options = {}) {
    if (source) source.close();
    if (rawEventSource) rawEventSource.close();
    if (novaEventSource) novaEventSource.close();
    source = null;
    rawEventSource = null;
    novaEventSource = null;
    if (options.markNovaDisconnect && model.noteNovaConnection(false)) renderer.invalidate();
  }

  function clearConnectionTimers() {
    if (connectingSlowTimer) window.clearTimeout(connectingSlowTimer);
    if (connectionTimeoutTimer) window.clearTimeout(connectionTimeoutTimer);
    connectingSlowTimer = 0;
    connectionTimeoutTimer = 0;
  }

  function updateConnectButton(state) {
    connectionState = state;
    els.connect.classList.toggle('connecting', state === 'connecting');
    if (state === 'connected') {
      els.connect.disabled = false;
      els.connect.textContent = 'Disconnect';
      return;
    }
    if (state === 'connecting') {
      els.connect.disabled = true;
      els.connect.textContent = 'Connect';
      return;
    }
    els.connect.disabled = false;
    els.connect.textContent = 'Connect';
  }

  function reconnectRawEvents() {
    if (rawEventSource) rawEventSource.close();
    rawEventSource = null;
    rawLibvirtEvents.length = 0;
    model.clearRawLibvirtEvents();
    renderer.invalidate();
    renderRawEventLog();
    if (!els.rawEvents.checked || !activeConnection) return;
    const rawURL = activeConnection.rawURL;
    if (!rawURL) return;
    connectRawEvents(rawURL);
  }

  function connectRawEvents(url) {
    rawEventSource = new EventSource(url);
    rawEventSource.addEventListener('meta', (event) => {
      console.info('raw libvirt event stream meta', JSON.parse(event.data));
    });
    rawEventSource.addEventListener('libvirt-event', (event) => {
      const rawEvent = JSON.parse(event.data);
      rawLibvirtEvents.unshift(rawEvent);
      if (rawLibvirtEvents.length > 250) rawLibvirtEvents.length = 250;
      if (model.ingestRawLibvirtEvent(rawEvent)) renderer.invalidate();
      renderRawEventLog();
    });
    rawEventSource.addEventListener('error', (event) => {
      if (event.data) console.error('raw libvirt event stream error', event.data);
    });
  }

  function connectNovaInstances(url) {
    novaEventSource = new EventSource(url);
    novaEventSource.addEventListener('open', () => {
      model.novaConnectionUp = true;
    });
    novaEventSource.addEventListener('meta', (event) => {
      console.info('nova instance stream meta', JSON.parse(event.data));
    });
    novaEventSource.addEventListener('nova-instance', (event) => {
      enqueueNovaInstanceData(event.data);
    });
    novaEventSource.addEventListener('nova-instances', (event) => {
      enqueueNovaInstanceData(event.data);
    });
    novaEventSource.addEventListener('error', (event) => {
      if (event.data) console.error('nova instance stream error', event.data);
      if (model.noteNovaConnection(false)) renderer.invalidate();
    });
  }

  function renderRawEventLog() {
    els.rawEventCount.textContent = String(rawLibvirtEvents.length);
    if (rawLibvirtEvents.length === 0) {
      els.rawEventLog.innerHTML = '<div class="raw-event-row"><span></span><span></span><span></span><span></span><span class="raw-event-summary">no raw libvirt events yet</span></div>';
      return;
    }
    const rows = model.rows(els.grouping.value, els.field.value, els.filter.value);
    const visibleEvents = visibleRawLibvirtEvents(rawLibvirtEvents, rows, els.grouping.value)
      .sort((a, b) => compareRawEventTimeDesc(a.event, b.event) || a.index - b.index)
      .slice(0, 120);
    if (visibleEvents.length === 0) {
      els.rawEventLog.innerHTML = '<div class="raw-event-row"><span></span><span></span><span></span><span></span><span class="raw-event-summary">no raw libvirt events for visible heartbeat lanes yet</span></div>';
      return;
    }
    els.rawEventLog.innerHTML = visibleEvents.map(({ event, index, laneId }) => {
      const time = rawEventColumnText(event, 'time');
      const domain = rawEventColumnText(event, 'domain');
      const eventName = rawEventColumnText(event, 'event');
      const summary = rawEventColumnText(event, 'summary');
      const focusable = Boolean(laneId);
      const classes = `raw-event-row${focusable ? ' attributed' : ''}`;
      const title = focusable ? `${event.note || summary}\nClick to scroll the matching lane into view.` : event.note || summary;
      const indexAttr = focusable ? ` data-raw-event-index="${index}"` : '';
      return `<div class="${classes}"${indexAttr} title="${escapeHTML(title)}">
        <span>${escapeHTML(time)}</span>
        <span>${escapeHTML(event.host || '')}</span>
        <span class="raw-event-name">${escapeHTML(eventName)}</span>
        <span class="raw-event-domain">${escapeHTML(domain)}</span>
        <span class="raw-event-summary">${escapeHTML(summary)}</span>
      </div>`;
    }).join('');
  }

  function rawEventColumnText(event, column) {
    if (column === 'time') return formatDateTime(parseTime(event.time));
    if (column === 'host') return event.host || '';
    if (column === 'event') return event.eventName || event.action || event.reason || 'event';
    if (column === 'domain') return event.vmName || event.vmUUID || '';
    if (column === 'summary') return prettyRawEventSummary(event) || event.callbackType || event.note || '';
    return '';
  }

  function compareRawEventTimeDesc(a, b) {
    const left = parseTime(a.time || a.eventTime);
    const right = parseTime(b.time || b.eventTime);
    if (Number.isFinite(left) && Number.isFinite(right)) return right - left;
    if (Number.isFinite(left)) return -1;
    if (Number.isFinite(right)) return 1;
    return 0;
  }

  function laneLayoutID(group, lane) {
    return `${group.key}\u001f${lane.key}`;
  }

  function rawEventLaneID(event, grouping) {
    if (!event?.vmUUID || !event?.host) return '';
    const groupKey = grouping === 'host-vm' ? event.host : event.vmUUID;
    const laneKey = grouping === 'host-vm' ? event.vmUUID : event.host;
    return `${groupKey}\u001f${laneKey}`;
  }

  function visibleRawLibvirtEvents(events, rows, grouping) {
    const visible = [];
    for (const [index, event] of events.entries()) {
      const laneId = rawEventLaneID(event, grouping);
      if (!laneId) {
        visible.push({ event, index, laneId: '' });
        continue;
      }
      if (laneIDExists(rows, laneId)) visible.push({ event, index, laneId });
    }
    return visible;
  }

  function rawEventVisibleLaneID(event, rows, grouping) {
    const laneId = rawEventLaneID(event, grouping);
    if (!laneId) return '';
    return laneIDExists(rows, laneId) ? laneId : '';
  }

  function laneIDExists(rows, laneId) {
    for (const group of rows) {
      for (const lane of group.lanes) {
        if (laneLayoutID(group, lane) === laneId) return true;
      }
    }
    return false;
  }

  function groupLayoutID(group) {
    return String(group.key);
  }

  function compareGroups(a, b, grouping) {
    if (grouping === 'host-vm') {
      return compareHostNames(a.key, b.key) || String(a.label).localeCompare(String(b.label));
    }
    return String(a.label).localeCompare(String(b.label));
  }

  function compareLanes(a, b, grouping) {
    if (grouping === 'vm-host') {
      return compareHostNames(a.key, b.key) || String(a.label).localeCompare(String(b.label));
    }
    return String(a.label).localeCompare(String(b.label));
  }

  function compareHostNames(a, b) {
    const left = parseBBNodeHost(a);
    const right = parseBBNodeHost(b);
    if (left && right) {
      return left.bb - right.bb || left.node - right.node || String(a).localeCompare(String(b));
    }
    return String(a).localeCompare(String(b));
  }

  function parseBBNodeHost(value) {
    const match = /^node(\d+)-bb(\d+)$/.exec(String(value || ''));
    if (!match) return null;
    return { node: Number.parseInt(match[1], 10), bb: Number.parseInt(match[2], 10) };
  }

  function enqueueHeartbeatData(data) {
    heartbeatQueue.push(data);
    scheduleHeartbeatDrain();
  }

  function scheduleHeartbeatDrain() {
    if (heartbeatDrainScheduled) return;
    heartbeatDrainScheduled = true;
    requestAnimationFrame(() => drainHeartbeatQueue());
  }

  function drainHeartbeatQueue() {
    heartbeatDrainScheduled = false;
    const deadline = performance.now() + 8;
    let changed = false;

    while (heartbeatQueue.length > 0 && performance.now() < deadline) {
      const entry = heartbeatQueue.shift();
      const payload = typeof entry === 'string' ? JSON.parse(entry) : entry;
      if (Array.isArray(payload)) {
        let index = 0;
        for (; index < payload.length && performance.now() < deadline; index++) {
          model.ingest(payload[index]);
          changed = true;
        }
        if (index < payload.length) {
          heartbeatQueue.unshift(payload.slice(index));
          break;
        }
      } else {
        model.ingest(payload);
        changed = true;
      }
    }

    if (changed) renderer.invalidate();
    if (heartbeatQueue.length > 0) scheduleHeartbeatDrain();
  }

  function enqueueNovaInstanceData(data) {
    novaInstanceQueue.push(data);
    scheduleNovaInstanceDrain();
  }

  function scheduleNovaInstanceDrain() {
    if (novaInstanceDrainScheduled) return;
    novaInstanceDrainScheduled = true;
    requestAnimationFrame(() => drainNovaInstanceQueue());
  }

  function drainNovaInstanceQueue() {
    novaInstanceDrainScheduled = false;
    const deadline = performance.now() + 8;
    let changed = false;

    while (novaInstanceQueue.length > 0 && performance.now() < deadline) {
      const entry = novaInstanceQueue.shift();
      const payload = typeof entry === 'string' ? JSON.parse(entry) : entry;
      if (Array.isArray(payload)) {
        let index = 0;
        for (; index < payload.length && performance.now() < deadline; index++) {
          model.ingestNovaInstance(payload[index]);
          changed = true;
        }
        if (index >= payload.length && payload.length > 0 && payload.every((item) => item?.snapshot)) {
          model.finishNovaReconnectSnapshot();
        }
        if (index < payload.length) {
          novaInstanceQueue.unshift(payload.slice(index));
          break;
        }
      } else {
        model.ingestNovaInstance(payload);
        if (payload?.snapshot) model.finishNovaReconnectSnapshot();
        changed = true;
      }
    }

    if (changed) renderer.invalidate();
    if (novaInstanceQueue.length > 0) scheduleNovaInstanceDrain();
  }

  function novaObservationRecord(field, event) {
    const after = event.after || event;
    const before = event.before || null;
    const value = novaObservationValue(field, after, event);
    if (value === '') return null;
    const prevValue = before ? novaObservationValue(field, before, event) : 'unknown';
    const observed = event.snapshot ? new Date().toISOString() : novaObservationTime(event, after);
    const queried = observed;
    const prevObserved = event.snapshot
      ? (formatNovaTime(after.updatedAt || event.updatedAt) || observed)
      : (before ? (formatNovaTime(before.updatedAt) || observed) : observed);
    const changed = before && prevValue !== value;
    return {
      value,
      queried,
      observed,
      src: event.snapshot ? 'nova-snapshot' : 'nova-cdc',
      step: changed ? 'post' : 'pre',
      prevValue: prevValue || 'unknown',
      prevSrc: before ? 'nova-cdc' : 'nova-snapshot',
      prevQueried: prevObserved,
      prevObserved,
    };
  }

  function novaObservationValue(field, row, event) {
    if (!row && event) row = event;
    if (!row) return '';
    if (field === 'nova.vm_state') return String(row.vmState || row.vm_state || 'unknown');
    if (field === 'nova.task_state') return String(row.taskState || row.task_state || 'none');
    if (field === 'nova.power_state') return novaPowerStateLabel(row.powerState ?? row.power_state);
    if (field === 'nova.host') return String(row.host || row.node || event?.hypervisor || event?.host || 'unknown-host');
    return '';
  }

  function novaObservationTime(event, row) {
    return event.observed || formatNovaTime(row?.updatedAt || row?.updated_at || event.updatedAt) || new Date().toISOString();
  }

  function novaRemovalTime(event) {
    const row = event.after || event.before || event;
    return parseTime(event.observed || formatNovaTime(row?.deletedAt || row?.deleted_at || row?.updatedAt || row?.updated_at || event.updatedAt)) || Date.now();
  }

  function novaEventRemoved(event) {
    if (event?.removed) return true;
    const row = event?.after || event;
    if (!row) return false;
    const deleted = Number(row.deleted ?? row.Deleted ?? 0);
    return Boolean(
      deleted ||
      row.deletedAt || row.deleted_at ||
      row.terminatedAt || row.terminated_at ||
      String(row.vmState || row.vm_state || '').toLowerCase() === 'deleted'
    );
  }

  function formatNovaTime(value) {
    if (!value) return '';
    const text = String(value);
    const mysql = /^(\d{4}-\d{2}-\d{2}) (\d{2}:\d{2}:\d{2})(?:\.(\d+))?$/.exec(text);
    if (mysql) {
      const millis = mysql[3] ? `.${mysql[3].slice(0, 3).padEnd(3, '0')}` : '';
      return `${mysql[1]}T${mysql[2]}${millis}Z`;
    }
    const parsed = Date.parse(text);
    return Number.isFinite(parsed) ? new Date(parsed).toISOString() : '';
  }

  function novaPowerStateLabel(value) {
    const number = Number(value);
    if (!Number.isFinite(number)) return 'unknown';
    const label = {
      0: 'nostate',
      1: 'running',
      3: 'paused',
      4: 'shutdown',
      6: 'crashed',
      7: 'suspended',
    }[number] || 'unknown';
    return `${number} ${label}`;
  }

  function setConnection(connected, text) {
    els.dot.classList.toggle('connected', connected);
    els.connectionText.textContent = text;
  }

  function addSample(box, queried, src) {
    if (!Number.isFinite(queried)) return;
    const key = String(Math.round(queried * 1000) / 1000);
    if (box.sampleMap.has(key)) {
      const existing = box.sampleMap.get(key);
      if (existing && existing.src !== 'event' && src === 'event') existing.src = src;
      return;
    }
    const sample = { queried, src };
    box.sampleMap.set(key, sample);
    box.samples.push(sample);
  }

  function debugEventDots(box) {
    const dots = [];
    if (box.prevSrc === 'event') {
      dots.push({ edge: 'left', time: formatDebugTime(box.start) });
    }
    for (const sample of box.samples) {
      if (sample.src === 'event' && sample.queried > box.start && sample.queried < box.latestQueried) {
        dots.push({ edge: 'internal', time: formatDebugTime(sample.queried) });
      }
    }
    if (box.latestSrc === 'event') {
      dots.push({ edge: 'right', time: formatDebugTime(box.latestQueried) });
    }
    return dots;
  }

  function isMissedLibvirtEvent(field, observation, step) {
    if (field !== 'status') return false;
    if (step !== 'post') return false;
    if ((observation.src || '').toLowerCase() !== 'poll') return false;
    return String(observation.value || '') !== String(observation.prevValue || '');
  }

  function debugObservation(field, event, observation, step, missedEvent) {
    if (!dashboardDebugEnabled) return;
    if ((event.vmUUID || '') !== debugVMUUID || field !== 'status') return;
    console.debug('[dashboard-debug] observation', {
      object: event.name,
      host: event.host,
      field,
      step,
      value: observation.value,
      prevValue: observation.prevValue,
      src: observation.src,
      prevSrc: observation.prevSrc,
      prevObserved: observation.prevObserved,
      prevQueried: observation.prevQueried,
      queried: observation.queried,
      observed: observation.observed,
      missedEvent,
    });
  }

  function debugBoxRenderInput(box, window) {
    if (!dashboardDebugEnabled) return;
    if (box.vmUUID !== debugVMUUID || box.field !== 'status') return;
    console.debug('[dashboard-debug] render-box', {
      key: box.key,
      host: box.host,
      value: box.value,
      prevValue: box.prevValue,
      step: box.step,
      src: box.src,
      prevSrc: box.prevSrc,
      start: formatDebugTime(box.start),
      latestQueried: formatDebugTime(box.latestQueried),
      latestObserved: formatDebugTime(box.latestObserved),
      latestSrc: box.latestSrc,
      transitionValue: box.transitionValue,
      incomingWindow: {
        value: window.value,
        step: window.step,
        src: window.src,
        start: formatDebugTime(window.start),
        end: formatDebugTime(window.end),
        queried: formatDebugTime(window.queried),
        observed: formatDebugTime(window.observed),
        missedEvent: window.missedEvent,
        missedEventTime: formatDebugTime(window.missedEventTime),
      },
    });
  }

  function debugDiagnosticMarker(marker) {
    if (!dashboardDebugEnabled) return;
    if (marker.vmUUID !== debugVMUUID || marker.field !== 'status') return;
    console.info('[dashboard-debug] diagnostic-marker', {
      key: marker.key,
      kind: marker.kind,
      host: marker.host,
      prevValue: marker.prevValue,
      value: marker.value,
      src: marker.src,
      prevSrc: marker.prevSrc,
      step: marker.step,
      time: formatDebugTime(marker.time),
      queried: formatDebugTime(marker.queried),
      observed: formatDebugTime(marker.observed),
    });
  }

  function rawLibvirtEventKey(event, time) {
    if (event.name || event.resourceVersion) {
      return [event.namespace || '', event.name || '', event.resourceVersion || '', event.vmUUID || '', event.host || '', Math.round(time * 1000) / 1000].join('|');
    }
    return [
      event.context || '',
      event.vmUUID || '',
      event.host || '',
      event.eventName || event.action || event.reason || '',
      event.callbackType || '',
      event.summary || '',
      Math.round(time * 1000) / 1000,
    ].join('|');
  }

  function summarizeRawPayload(payload) {
    if (!payload || typeof payload !== 'object') return '';
    const parts = [];
    for (const [key, value] of Object.entries(payload).slice(0, 6)) {
      if (value == null) continue;
      if (typeof value === 'object') {
        parts.push(`${key}=${JSON.stringify(value).slice(0, 80)}`);
      } else {
        parts.push(`${key}=${String(value)}`);
      }
    }
    return parts.join(', ');
  }

  function prettyRawEventSummary(event) {
    const summary = event.summary || '';
    const lifecycle = decodeLifecycleSummary(summary, event.payload);
    if (lifecycle) return lifecycle;
    return summary;
  }

  function decodeLifecycleSummary(summary, payload) {
    const values = lifecycleNumbers(summary, payload);
    if (!values) return '';
    const eventName = lifecycleEventNames[values.event] || `event-${values.event}`;
    const detailNames = lifecycleDetailNames[values.event] || {};
    const detailName = detailNames[values.detail] || `detail-${values.detail}`;
    return `lifecycle ${eventName} ${detailName} (event=${values.event} detail=${values.detail})`;
  }

  function lifecycleNumbers(summary, payload) {
    const fromPayload = lifecycleNumbersFromPayload(payload);
    if (fromPayload) return fromPayload;
    const match = String(summary || '').match(/\bevent=(\d+)\s+detail=(\d+)\b/);
    if (!match) return null;
    return { event: Number(match[1]), detail: Number(match[2]) };
  }

  function lifecycleNumbersFromPayload(payload) {
    if (!payload || typeof payload !== 'object') return null;
    const candidates = [payload, payload.Msg, payload.msg];
    for (const candidate of candidates) {
      if (!candidate || typeof candidate !== 'object') continue;
      const event = candidate.Event ?? candidate.event;
      const detail = candidate.Detail ?? candidate.detail;
      if (Number.isFinite(Number(event)) && Number.isFinite(Number(detail))) {
        return { event: Number(event), detail: Number(detail) };
      }
    }
    return null;
  }

  const lifecycleEventNames = {
    0: 'defined',
    1: 'undefined',
    2: 'started',
    3: 'suspended',
    4: 'resumed',
    5: 'stopped',
    6: 'shutdown',
    7: 'pm-suspended',
    8: 'crashed',
  };

  const lifecycleDetailNames = {
    0: { 0: 'added', 1: 'updated', 2: 'renamed', 3: 'snapshot' },
    1: { 0: 'removed', 1: 'renamed' },
    2: { 0: 'booted', 1: 'migrated', 2: 'restored', 3: 'from-snapshot', 4: 'wakeup' },
    3: { 0: 'paused', 1: 'migrated', 2: 'io-error', 3: 'watchdog', 4: 'restored', 5: 'from-snapshot', 6: 'api-error', 7: 'postcopy', 8: 'postcopy-failed' },
    4: { 0: 'unpaused', 1: 'migrated', 2: 'from-snapshot', 3: 'postcopy' },
    5: { 0: 'shutdown', 1: 'destroyed', 2: 'crashed', 3: 'migrated', 4: 'saved', 5: 'failed', 6: 'from-snapshot' },
    6: { 0: 'finished', 1: 'guest', 2: 'host' },
    7: { 0: 'memory', 1: 'disk' },
    8: { 0: 'panicked', 1: 'crashloaded' },
  };

  function formatDebugTime(ms) {
    if (!Number.isFinite(ms)) return null;
    return new Date(ms).toISOString();
  }

  function parseTime(value) {
    if (!value) return NaN;
    const ms = Date.parse(value);
    return Number.isFinite(ms) ? ms : NaN;
  }

  function parseDuration(value) {
    if (!value) return NaN;
    if (typeof value === 'number') return Number.isFinite(value) ? value : NaN;
    const input = String(value).trim();
    if (!input) return NaN;
    let total = 0;
    let matched = false;
    const re = /(-?\d+(?:\.\d+)?)(ns|µs|us|ms|s|m|h)/g;
    let match;
    while ((match = re.exec(input)) !== null) {
      matched = true;
      const amount = Number(match[1]);
      const unit = match[2];
      const factor = {
        ns: 1e-6,
        'µs': 1e-3,
        us: 1e-3,
        ms: 1,
        s: 1000,
        m: 60 * 1000,
        h: 60 * 60 * 1000,
      }[unit];
      total += amount * factor;
    }
    return matched && Number.isFinite(total) ? total : NaN;
  }

  function vmSearchText(box) {
    return [box.vmUUID, box.vmName, box.novaName, box.objectName].join(' ').toLowerCase();
  }

  function bestVMLabel(box) {
    return box.novaName || box.vmName || box.vmUUID || box.objectName || 'unknown-vm';
  }

  function observationLabel(field) {
    return observationLabels.get(field) || field || 'observation';
  }

  function colorFor(field, value) {
    if (field === 'status') return statusColors.get(value) || statusColors.get('invalid');
    if (field === 'nova.vm_state') return novaVMStateColors.get(value) || novaVMStateColors.get('unknown');
    if (field === 'nova.power_state') return novaPowerStateColors.get(value) || novaPowerStateColors.get('unknown');
    if (field === 'nova.task_state' && value === 'none') return '#667085';
    return hashColor(value || 'unknown');
  }

  function boxDisplayStart(box) {
    return box.start;
  }

  function boxRenderEnd(box) {
    if (box.openEnded) return Date.now();
    if (Number.isFinite(box.openUntil)) return box.openUntil;
    return box.latestQueried;
  }

  function boxSolidEnd(box, cdcDelayMs) {
    const renderEnd = boxRenderEnd(box);
    if (!(box.openEnded && box.sourceKind === 'nova-cdc')) return renderEnd;
    const delayedNow = Date.now() - clamp(cdcDelayMs, 0, novaCDCDelayMaxMs);
    const latestConfirmed = Number.isFinite(box.latestQueried) ? box.latestQueried : boxDisplayStart(box);
    return clamp(Math.max(delayedNow, latestConfirmed), boxDisplayStart(box), renderEnd);
  }

  function boxOpacity(box) {
    if (box.field === 'status' && box.value === 'gone') return 0.42;
    if (box.field === 'nova.task_state' && box.value === 'none') return 0.58;
    return 1;
  }

  function minimumBoxWidth(box) {
    if (box.field === 'status' && box.value === 'gone') return 5;
    return 3;
  }

  function hashColor(value) {
    let hash = 0;
    for (let i = 0; i < value.length; i++) hash = ((hash << 5) - hash + value.charCodeAt(i)) | 0;
    const hue = Math.abs(hash) % 360;
    return `hsl(${hue} 68% 55%)`;
  }

  function chooseTick(duration) {
    if (!Number.isFinite(duration) || duration <= 0) return 1000;
    const candidates = [
      1, 2, 5, 10, 25, 50, 100, 250, 500,
      1000, 2000, 5000, 10_000, 30_000,
      60_000, 5 * 60_000, 10 * 60_000, 30 * 60_000,
      60 * 60_000, 3 * 60 * 60_000, 6 * 60 * 60_000,
    ];
    const target = duration / 8;
    return candidates.find((candidate) => candidate >= target) || Math.max(12 * 60 * 60_000, target);
  }

  function isMajorTick(t, tick) {
    return t % (tick * 2) === 0;
  }

  function formatTick(ms, duration) {
    const date = new Date(ms);
    if (duration <= 10 * 1000) {
      return date.toLocaleTimeString([], {
        hour: '2-digit', minute: '2-digit', second: '2-digit', fractionalSecondDigits: 3,
      });
    }
    if (duration <= 60 * 60 * 1000) {
      return date.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit', second: '2-digit' });
    }
    return date.toLocaleString([], { month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit' });
  }

  function formatDateTime(ms) {
    if (!Number.isFinite(ms)) return 'no data';
    return new Date(ms).toLocaleString([], {
      month: '2-digit', day: '2-digit',
      hour: '2-digit', minute: '2-digit', second: '2-digit', fractionalSecondDigits: 3,
    });
  }

  function formatShortDuration(ms) {
    if (!Number.isFinite(ms)) return 'unknown';
    if (ms < 1000) return `${Math.round(ms)}ms`;
    if (ms < 60_000) return `${(ms / 1000).toFixed(ms < 10_000 ? 1 : 0)}s`;
    return `${(ms / 60_000).toFixed(1)}m`;
  }

  function clamp(value, min, max) {
    return Math.max(min, Math.min(max, value));
  }

  function wheelDeltaToPixels(delta, mode) {
    if (!Number.isFinite(delta)) return 0;
    if (mode === WheelEvent.DOM_DELTA_LINE) return delta * 16;
    if (mode === WheelEvent.DOM_DELTA_PAGE) return delta * window.innerHeight;
    return delta;
  }

  function roundRect(ctx, x, y, w, h, r) {
    const radius = Math.min(r, w / 2, h / 2);
    ctx.beginPath();
    ctx.moveTo(x + radius, y);
    ctx.lineTo(x + w - radius, y);
    ctx.quadraticCurveTo(x + w, y, x + w, y + radius);
    ctx.lineTo(x + w, y + h - radius);
    ctx.quadraticCurveTo(x + w, y + h, x + w - radius, y + h);
    ctx.lineTo(x + radius, y + h);
    ctx.quadraticCurveTo(x, y + h, x, y + h - radius);
    ctx.lineTo(x, y + radius);
    ctx.quadraticCurveTo(x, y, x + radius, y);
  }

  function drawEventDot(ctx, x, y) {
    ctx.save();
    ctx.beginPath();
    ctx.arc(x, y, 3, 0, Math.PI * 2);
    ctx.fillStyle = '#f8fbff';
    ctx.fill();
    ctx.lineWidth = 1.2;
    ctx.strokeStyle = '#07111f';
    ctx.stroke();
    ctx.restore();
  }

  function drawCDCUpdateBar(ctx, x, y, height) {
    ctx.save();
    ctx.strokeStyle = 'rgb(255 255 255 / 68%)';
    ctx.lineWidth = 1;
    ctx.beginPath();
    ctx.moveTo(Math.round(x) + .5, y + 2);
    ctx.lineTo(Math.round(x) + .5, y + height - 2);
    ctx.stroke();
    ctx.restore();
  }

  function drawMissedEventMarker(ctx, x, y) {
    ctx.save();
    ctx.beginPath();
    ctx.moveTo(x, y - 8);
    ctx.lineTo(x + 8, y + 7);
    ctx.lineTo(x - 8, y + 7);
    ctx.closePath();
    ctx.fillStyle = '#ff4dff';
    ctx.fill();
    ctx.lineWidth = 1.6;
    ctx.strokeStyle = '#07111f';
    ctx.stroke();
    ctx.strokeStyle = '#ffffff';
    ctx.lineWidth = 1.3;
    ctx.beginPath();
    ctx.moveTo(x, y - 2.5);
    ctx.lineTo(x, y + 2.5);
    ctx.moveTo(x, y + 5);
    ctx.lineTo(x, y + 5.2);
    ctx.stroke();
    ctx.restore();
  }

  function drawRawLibvirtEventMarker(ctx, x, y) {
    ctx.save();
    ctx.beginPath();
    ctx.arc(x, y, 3, 0, Math.PI * 2);
    ctx.fillStyle = '#39d6ff';
    ctx.fill();
    ctx.lineWidth = 1.2;
    ctx.strokeStyle = '#07111f';
    ctx.stroke();
    ctx.restore();
  }

  function drawRawLibvirtEventFocus(ctx, x, y, progress) {
    const p = clamp(progress, 0, 1);
    const fade = 1 - p;
    const ease = 1 - Math.pow(1 - p, 3);
    const scale = 2.5;
    ctx.save();

    const glow = ctx.createRadialGradient(x, y, 2 * scale, x, y, (24 + 10 * ease) * scale);
    glow.addColorStop(0, `rgb(57 214 255 / ${0.22 * fade})`);
    glow.addColorStop(0.45, `rgb(57 214 255 / ${0.12 * fade})`);
    glow.addColorStop(1, 'rgb(57 214 255 / 0)');
    ctx.fillStyle = glow;
    ctx.beginPath();
    ctx.arc(x, y, (26 + 8 * ease) * scale, 0, Math.PI * 2);
    ctx.fill();

    ctx.lineCap = 'round';
    for (const offset of [0, 0.38]) {
      const wave = (p + offset) % 1;
      const waveFade = (1 - wave) * fade;
      ctx.beginPath();
      ctx.arc(x, y, (7 + 22 * wave) * scale, 0, Math.PI * 2);
      ctx.strokeStyle = `rgb(57 214 255 / ${0.75 * waveFade})`;
      ctx.lineWidth = (2.4 - 1.2 * wave) * scale;
      ctx.stroke();
    }

    ctx.beginPath();
    ctx.arc(x, y, (5 + 2 * Math.sin(p * Math.PI * 4)) * scale, 0, Math.PI * 2);
    ctx.strokeStyle = `rgb(255 255 255 / ${0.9 * fade})`;
    ctx.lineWidth = 1.8 * scale;
    ctx.stroke();

    ctx.restore();
  }

  function drawLaneFocusPulse(ctx, y, height, width, progress) {
    const t = clamp(progress, 0, 1);
    const fade = Math.pow(1 - t, 1.4);
    const wave = Math.sin(t * Math.PI);
    const inset = 10 + t * 34;
    const top = Math.round(y) + .5;
    const bottom = Math.round(y + height) + .5;
    const alpha = 0.88 * fade;

    ctx.save();
    ctx.shadowColor = `rgb(57 214 255 / ${0.55 * fade})`;
    ctx.shadowBlur = 8 + 22 * wave;
    ctx.lineCap = 'round';

    ctx.strokeStyle = `rgb(57 214 255 / ${alpha})`;
    ctx.lineWidth = 2 + 3 * wave;
    ctx.beginPath();
    ctx.moveTo(inset, top);
    ctx.lineTo(width - inset, top);
    ctx.moveTo(inset, bottom);
    ctx.lineTo(width - inset, bottom);
    ctx.stroke();

    ctx.shadowBlur = 0;
    ctx.strokeStyle = `rgb(255 255 255 / ${0.7 * fade})`;
    ctx.lineWidth = 1;
    ctx.beginPath();
    ctx.moveTo(0, top);
    ctx.lineTo(width, top);
    ctx.moveTo(0, bottom);
    ctx.lineTo(width, bottom);
    ctx.stroke();

    ctx.restore();
  }

  function clipText(text, chars) {
    const value = String(text || '');
    if (value.length <= chars) return value;
    return `${value.slice(0, Math.max(0, chars - 1))}…`;
  }

  function measureText(ctx, text, font) {
    ctx.save();
    ctx.font = font;
    const width = ctx.measureText(String(text || '')).width;
    ctx.restore();
    return width;
  }

  function fixedSizeLabelColumnDefaults(ctx) {
    return {
      vmName: 160,
      vmUUID: Math.ceil(measureText(ctx, '00000000-0000-0000-0000-000000000000', `11px ${monoFont}`) + 26),
      host: Math.ceil(measureText(ctx, 'node000-bb000', `12px ${monoFont}`) + 28),
    };
  }

  function transparent(color) {
    return withAlpha(color, 0);
  }

  function withAlpha(color, alpha) {
    if (color.startsWith('#')) {
      const { r, g, b } = hexToRGB(color);
      return `rgb(${r} ${g} ${b} / ${alpha})`;
    }
    if (color.startsWith('hsl(')) {
      return color.replace('hsl(', 'hsl(').replace(')', ` / ${alpha})`);
    }
    return color;
  }

  function hexToRGB(hex) {
    const raw = hex.slice(1);
    const value = Number.parseInt(raw.length === 3 ? raw.split('').map((c) => c + c).join('') : raw, 16);
    return { r: (value >> 16) & 255, g: (value >> 8) & 255, b: value & 255 };
  }

  function readableTextColor(color) {
    if (!color.startsWith('#')) return '#07111f';
    const { r, g, b } = hexToRGB(color);
    const luminance = (0.299 * r + 0.587 * g + 0.114 * b) / 255;
    return luminance > 0.52 ? '#07111f' : '#ffffff';
  }

  function escapeHTML(value) {
    return String(value).replace(/[&<>'"]/g, (char) => ({
      '&': '&amp;', '<': '&lt;', '>': '&gt;', "'": '&#39;', '"': '&quot;',
    }[char]));
  }
})();
