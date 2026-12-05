// SPDX-FileCopyrightText: 2026 cobaltcore-dev contributors
// SPDX-License-Identifier: Apache-2.0

// Package k8sevents writes diagnostic Kubernetes Event objects.
package k8sevents

import (
	"context"
	"encoding/json"
	"strings"
	"time"
	"unicode"

	corev1 "k8s.io/api/core/v1"
	eventsv1 "k8s.io/api/events/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/cobaltcore-dev/libvirt-kubernetes-exporter/pkg/libvirt"
)

const (
	LabelEventSource = "libvirt.kvm.cloud.sap/event-source"
	LabelHost        = "libvirt.kvm.cloud.sap/host"
	LabelUUID        = "libvirt.kvm.cloud.sap/uuid"
	LabelEventName   = "libvirt.kvm.cloud.sap/libvirt-event"

	EventSourceLibvirt = "libvirt"
	AnnotationRawJSON  = "libvirt.kvm.cloud.sap/raw-json"
)

// Writer writes raw libvirt diagnostics as events.k8s.io/v1 Event resources.
type Writer struct {
	client       kubernetes.Interface
	namespace    string
	maxNoteBytes int
}

// NewWriter creates an Event writer.
func NewWriter(client kubernetes.Interface, namespace string, maxNoteBytes int) *Writer {
	if maxNoteBytes <= 0 {
		maxNoteBytes = 8192
	}
	return &Writer{client: client, namespace: namespace, maxNoteBytes: maxNoteBytes}
}

// HandleRawLibvirtEvent implements libvirt.RawEventSink.
func (w *Writer) HandleRawLibvirtEvent(ctx context.Context, raw libvirt.RawEvent) error {
	rawJSON := w.note(raw)
	event := &eventsv1.Event{
		ObjectMeta: metav1.ObjectMeta{
			GenerateName: "libvirt-raw-",
			Namespace:    w.namespace,
			Labels:       labels(raw),
			Annotations: map[string]string{
				"libvirt.kvm.cloud.sap/callback-type": raw.CallbackType,
				"libvirt.kvm.cloud.sap/event-id":      raw.EventID,
				"libvirt.kvm.cloud.sap/domain-name":   raw.DomainName,
				AnnotationRawJSON:                     rawJSON,
			},
		},
		EventTime:           metav1.MicroTime{Time: receivedAt(raw)},
		ReportingController: "libvirt-kubernetes-exporter/raw-libvirt-events",
		ReportingInstance:   raw.Host,
		Action:              raw.EventName,
		Reason:              reason(raw.EventName),
		Regarding: corev1.ObjectReference{
			APIVersion: "v1",
			Kind:       "Node",
			Name:       raw.Host,
			Namespace:  w.namespace,
		},
		Note: truncate(raw.Summary, 1024),
		Type: corev1.EventTypeNormal,
	}
	_, err := w.client.EventsV1().Events(w.namespace).Create(ctx, event, metav1.CreateOptions{})
	return err
}

func (w *Writer) note(raw libvirt.RawEvent) string {
	data, err := json.Marshal(raw)
	if err != nil {
		return truncate(raw.Summary, w.maxNoteBytes)
	}
	if len(data) <= w.maxNoteBytes {
		return string(data)
	}
	compact := raw
	compact.Summary = raw.Summary + " (payload truncated)"
	compact.Payload = json.RawMessage(`{"truncated":true}`)
	data, err = json.Marshal(compact)
	if err == nil && len(data) <= w.maxNoteBytes {
		return string(data)
	}
	return truncate(string(data), w.maxNoteBytes)
}

func labels(raw libvirt.RawEvent) map[string]string {
	labels := map[string]string{
		LabelEventSource: EventSourceLibvirt,
		LabelEventName:   labelValue(raw.EventName),
	}
	if raw.Host != "" {
		labels[LabelHost] = labelValue(raw.Host)
	}
	if raw.DomainUUID != "" && raw.DomainUUID != "00000000-0000-0000-0000-000000000000" {
		labels[LabelUUID] = labelValue(raw.DomainUUID)
	}
	return labels
}

func reason(eventName string) string {
	var b strings.Builder
	b.WriteString("Libvirt")
	upperNext := true
	for _, r := range eventName {
		if r == '-' || r == '_' || r == '.' {
			upperNext = true
			continue
		}
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			continue
		}
		if upperNext {
			b.WriteRune(unicode.ToUpper(r))
			upperNext = false
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func labelValue(value string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(value) {
		switch {
		case r >= 'a' && r <= 'z' || r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == '-' || r == '_' || r == '.':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-_.")
	if len(out) > 63 {
		out = strings.Trim(out[:63], "-_.")
	}
	if out == "" {
		return "unknown"
	}
	return out
}

func truncate(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	const suffix = "…"
	if maxBytes <= len(suffix) {
		return s[:maxBytes]
	}
	cut := maxBytes - len(suffix)
	for cut > 0 && (s[cut]&0xc0) == 0x80 {
		cut--
	}
	return s[:cut] + suffix
}

// Ensure event timestamps are never zero in tests or unusual callers.
func receivedAt(raw libvirt.RawEvent) time.Time {
	if raw.ReceivedAt.IsZero() {
		return time.Now().UTC()
	}
	return raw.ReceivedAt.UTC()
}
