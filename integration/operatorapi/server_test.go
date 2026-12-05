// SPDX-FileCopyrightText: 2026 cobaltcore-dev contributors
// SPDX-License-Identifier: Apache-2.0

package operatorapi

import (
	"testing"
	"time"

	"github.com/cobaltcore-dev/libvirt-kubernetes-exporter/pkg/types"
)

func TestObservedJSONInitialPreviousValueIsUnknown(t *testing.T) {
	now := time.Now()

	var status types.ObservedValue[types.LibvirtState]
	status.Update(types.StateRunning, now, now, types.SourcePoll)
	statusJSON := observedStateToJSON(status)

	if statusJSON.PrevValue != types.StateUnknown.String() {
		t.Errorf("initial status prevValue = %q, want %q", statusJSON.PrevValue, types.StateUnknown.String())
	}
	if statusJSON.Step != string(types.StepPre) {
		t.Errorf("initial status step = %q, want %q", statusJSON.Step, types.StepPre)
	}
	if statusJSON.PrevSource != string(types.SourcePoll) {
		t.Errorf("initial status prevSource = %q, want %q", statusJSON.PrevSource, string(types.SourcePoll))
	}
	if statusJSON.PrevQueried == "" {
		t.Error("initial status should expose prevQueried as first query anchor")
	}
	if statusJSON.PrevObserved == "" {
		t.Error("initial status should expose prevObserved as first observation anchor")
	}

	var xmlHash types.ObservedValue[string]
	xmlHash.Update("hash-v1", now, now, types.SourcePoll)
	xmlHashJSON := observedStringToJSON(xmlHash)

	if xmlHashJSON.PrevValue != string(types.SourceUnknown) {
		t.Errorf("initial xmlHash prevValue = %q, want %q", xmlHashJSON.PrevValue, string(types.SourceUnknown))
	}
	if xmlHashJSON.Step != string(types.StepPre) {
		t.Errorf("initial xmlHash step = %q, want %q", xmlHashJSON.Step, types.StepPre)
	}
	if xmlHashJSON.PrevSource != string(types.SourcePoll) {
		t.Errorf("initial xmlHash prevSource = %q, want %q", xmlHashJSON.PrevSource, string(types.SourcePoll))
	}
	if xmlHashJSON.PrevQueried == "" {
		t.Error("initial xmlHash should expose prevQueried as first query anchor")
	}
	if xmlHashJSON.PrevObserved == "" {
		t.Error("initial xmlHash should expose prevObserved as first observation anchor")
	}
}
