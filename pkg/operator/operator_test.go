// SPDX-FileCopyrightText: 2026 cobaltcore-dev contributors
// SPDX-License-Identifier: Apache-2.0

package operator

import (
	"testing"

	"github.com/cobaltcore-dev/libvirt-kubernetes-exporter/pkg/types"
)

func TestRoutesForUpdate(t *testing.T) {
	tests := []struct {
		name          string
		updateType    types.UpdateType
		wantDomain    bool
		wantHeartbeat bool
	}{
		{
			name:          "created writes data only",
			updateType:    types.UpdateCreated,
			wantDomain:    true,
			wantHeartbeat: false,
		},
		{
			name:          "data changed writes data and heartbeat",
			updateType:    types.UpdateDataChanged,
			wantDomain:    true,
			wantHeartbeat: true,
		},
		{
			name:          "heartbeat writes heartbeat only",
			updateType:    types.UpdateHeartbeat,
			wantDomain:    false,
			wantHeartbeat: true,
		},
		{
			name:          "unknown writes neither",
			updateType:    types.UpdateType(99),
			wantDomain:    false,
			wantHeartbeat: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gotDomain, gotHeartbeat := routesForUpdate(tc.updateType)
			if gotDomain != tc.wantDomain || gotHeartbeat != tc.wantHeartbeat {
				t.Fatalf("routesForUpdate(%v) = domain:%v heartbeat:%v, want domain:%v heartbeat:%v",
					tc.updateType, gotDomain, gotHeartbeat, tc.wantDomain, tc.wantHeartbeat)
			}
		})
	}
}
