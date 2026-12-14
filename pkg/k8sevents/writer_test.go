// SPDX-FileCopyrightText: 2026 cobaltcore-dev contributors
// SPDX-License-Identifier: Apache-2.0

package k8sevents

import (
	"context"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/cobaltcore-dev/libvirt-kubernetes-exporter/pkg/libvirt"
)

func TestWriterSetsRegardingNamespace(t *testing.T) {
	ctx := context.Background()
	client := fake.NewSimpleClientset()
	writer := NewWriter(client, "test-namespace", 8192)

	err := writer.HandleRawLibvirtEvent(ctx, libvirt.RawEvent{
		Host:         "node001-bb088",
		ReceivedAt:   time.Date(2026, 12, 5, 3, 0, 0, 0, time.UTC),
		EventID:      "DomainEventIDLifecycle",
		EventName:    "lifecycle",
		CallbackType: "libvirt.DomainEventCallbackLifecycleMsg",
		DomainName:   "instance-test",
		DomainUUID:   "11111111-2222-3333-4444-555555555555",
		Summary:      "lifecycle event=2 detail=3",
	})
	if err != nil {
		t.Fatalf("HandleRawLibvirtEvent returned error: %v", err)
	}

	events, err := client.EventsV1().Events("test-namespace").List(ctx, metav1.ListOptions{})
	if err != nil {
		t.Fatalf("list events: %v", err)
	}
	if len(events.Items) != 1 {
		t.Fatalf("expected one event, got %d", len(events.Items))
	}
	if events.Items[0].Regarding.Namespace != "test-namespace" {
		t.Fatalf("regarding namespace = %q, want test-namespace", events.Items[0].Regarding.Namespace)
	}
}
