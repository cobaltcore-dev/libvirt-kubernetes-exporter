// SPDX-FileCopyrightText: 2026 cobaltcore-dev contributors
// SPDX-License-Identifier: Apache-2.0

package libvirt

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"time"

	golibvirt "github.com/digitalocean/go-libvirt"
	"github.com/digitalocean/go-libvirt/socket/dialers"
)

// RawEvent is a best-effort normalized representation of a libvirt domain event.
// It is intentionally diagnostic: it preserves the concrete callback type and a
// raw JSON payload instead of trying to make every libvirt event part of the
// operator state model.
type RawEvent struct {
	Host         string          `json:"host"`
	ReceivedAt   time.Time       `json:"receivedAt"`
	EventID      string          `json:"eventID"`
	EventName    string          `json:"eventName"`
	CallbackType string          `json:"callbackType"`
	DomainName   string          `json:"domainName,omitempty"`
	DomainUUID   string          `json:"domainUUID,omitempty"`
	Summary      string          `json:"summary,omitempty"`
	Payload      json.RawMessage `json:"payload,omitempty"`
}

// RawEventSink receives normalized libvirt events.
type RawEventSink interface {
	HandleRawLibvirtEvent(context.Context, RawEvent) error
}

// RawEventBridge subscribes to libvirt domain events and forwards them to a sink.
type RawEventBridge struct {
	socketPath string
	libvirtURI string
	hostname   string
	sink       RawEventSink
	eventIDs   []golibvirt.DomainEventID
}

// NewRawEventBridge creates a diagnostic raw event bridge.
func NewRawEventBridge(socketPath, libvirtURI, hostname string, sink RawEventSink) *RawEventBridge {
	return &RawEventBridge{
		socketPath: socketPath,
		libvirtURI: libvirtURI,
		hostname:   hostname,
		sink:       sink,
		eventIDs:   defaultRawEventIDs(),
	}
}

// Run starts the raw event bridge and reconnects on listener failure.
func (b *RawEventBridge) Run(ctx context.Context) error {
	for {
		if err := b.runOnce(ctx); err != nil && ctx.Err() == nil {
			logger.Warn("raw libvirt event bridge error, reconnecting", "err", err)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Second):
		}
	}
}

func (b *RawEventBridge) runOnce(ctx context.Context) error {
	if b.sink == nil {
		return errors.New("raw event sink is nil")
	}

	l := golibvirt.NewWithDialer(dialers.NewLocal(dialers.WithSocket(b.socketPath)))
	logger.Debug("connecting raw libvirt event bridge", "socket", b.socketPath, "uri", b.libvirtURI)
	if err := l.ConnectToURI(golibvirt.ConnectURI(b.libvirtURI)); err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	defer func() {
		if err := l.Disconnect(); err != nil {
			logger.Warn("raw event bridge disconnect error", "err", err)
		}
	}()

	subCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	rawCh := make(chan RawEvent, 100)
	var wg sync.WaitGroup
	subscribed := 0
	for _, eventID := range b.eventIDs {
		events, err := l.SubscribeEvents(subCtx, eventID, golibvirt.OptDomain{})
		if err != nil {
			logger.Warn("raw libvirt event subscription failed", "event_id", eventID.String(), "err", err)
			continue
		}
		subscribed++
		wg.Add(1)
		go func(eventID golibvirt.DomainEventID, events <-chan any) {
			defer wg.Done()
			for callback := range events {
				raw := normalizeRawLibvirtEvent(b.hostname, eventID, callback, time.Now().UTC())
				select {
				case rawCh <- raw:
				case <-subCtx.Done():
					return
				}
			}
		}(eventID, events)
	}
	if subscribed == 0 {
		return errors.New("no raw libvirt event subscriptions succeeded")
	}
	logger.Info("raw libvirt event bridge subscribed", "subscriptions", subscribed)

	go func() {
		wg.Wait()
		close(rawCh)
	}()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case raw, ok := <-rawCh:
			if !ok {
				return errors.New("raw libvirt event subscriptions closed")
			}
			if err := b.sink.HandleRawLibvirtEvent(ctx, raw); err != nil {
				logger.Warn("failed to write raw libvirt event", "event_id", raw.EventID, "domain", raw.DomainName, "uuid", raw.DomainUUID, "err", err)
			}
		}
	}
}

func normalizeRawLibvirtEvent(host string, eventID golibvirt.DomainEventID, callback any, receivedAt time.Time) RawEvent {
	payload, err := json.Marshal(callback)
	if err != nil {
		payload = nil
	}
	dom, _ := findLibvirtDomain(reflect.ValueOf(callback))
	callbackType := "<nil>"
	if t := reflect.TypeOf(callback); t != nil {
		callbackType = strings.TrimPrefix(t.String(), "*")
	}
	return RawEvent{
		Host:         host,
		ReceivedAt:   receivedAt,
		EventID:      eventID.String(),
		EventName:    rawEventName(eventID),
		CallbackType: callbackType,
		DomainName:   dom.Name,
		DomainUUID:   uuidToString(dom.UUID),
		Summary:      rawEventSummary(eventID, callback),
		Payload:      payload,
	}
}

func rawEventSummary(eventID golibvirt.DomainEventID, callback any) string {
	switch ev := callback.(type) {
	case *golibvirt.DomainEventCallbackLifecycleMsg:
		return fmt.Sprintf("%s event=%d detail=%d", rawEventName(eventID), ev.Msg.Event, ev.Msg.Detail)
	case *golibvirt.DomainEventCallbackMigrationIterationMsg:
		return fmt.Sprintf("%s iteration=%d", rawEventName(eventID), ev.Iteration)
	case *golibvirt.DomainEventCallbackJobCompletedMsg:
		return fmt.Sprintf("%s params=%d", rawEventName(eventID), len(ev.Params))
	default:
		return rawEventName(eventID)
	}
}

func findLibvirtDomain(v reflect.Value) (golibvirt.Domain, bool) {
	if !v.IsValid() {
		return golibvirt.Domain{}, false
	}
	if v.Kind() == reflect.Pointer || v.Kind() == reflect.Interface {
		if v.IsNil() {
			return golibvirt.Domain{}, false
		}
		return findLibvirtDomain(v.Elem())
	}
	if v.Type() == reflect.TypeFor[golibvirt.Domain]() && v.CanInterface() {
		return v.Interface().(golibvirt.Domain), true
	}
	if v.Kind() != reflect.Struct {
		return golibvirt.Domain{}, false
	}
	for _, field := range v.Fields() {
		if !field.CanInterface() {
			continue
		}
		if dom, ok := findLibvirtDomain(field); ok {
			return dom, true
		}
	}
	return golibvirt.Domain{}, false
}

func rawEventName(eventID golibvirt.DomainEventID) string {
	name := strings.TrimPrefix(eventID.String(), "DomainEventID")
	if name == "" {
		return "unknown"
	}
	var b strings.Builder
	for i, r := range name {
		if i > 0 && r >= 'A' && r <= 'Z' {
			b.WriteByte('-')
		}
		b.WriteRune(r)
	}
	return strings.ToLower(b.String())
}

func defaultRawEventIDs() []golibvirt.DomainEventID {
	return []golibvirt.DomainEventID{
		golibvirt.DomainEventIDLifecycle,
		golibvirt.DomainEventIDReboot,
		golibvirt.DomainEventIDRtcChange,
		golibvirt.DomainEventIDWatchdog,
		golibvirt.DomainEventIDIoError,
		golibvirt.DomainEventIDGraphics,
		golibvirt.DomainEventIDIoErrorReason,
		golibvirt.DomainEventIDControlError,
		golibvirt.DomainEventIDBlockJob,
		golibvirt.DomainEventIDDiskChange,
		golibvirt.DomainEventIDTrayChange,
		golibvirt.DomainEventIDPmwakeup,
		golibvirt.DomainEventIDPmsuspend,
		golibvirt.DomainEventIDBalloonChange,
		golibvirt.DomainEventIDPmsuspendDisk,
		golibvirt.DomainEventIDDeviceRemoved,
		golibvirt.DomainEventIDBlockJob2,
		golibvirt.DomainEventIDTunable,
		golibvirt.DomainEventIDAgentLifecycle,
		golibvirt.DomainEventIDDeviceAdded,
		golibvirt.DomainEventIDMigrationIteration,
		golibvirt.DomainEventIDJobCompleted,
		golibvirt.DomainEventIDDeviceRemovalFailed,
		golibvirt.DomainEventIDMetadataChange,
		golibvirt.DomainEventIDBlockThreshold,
		golibvirt.DomainEventIDMemoryFailure,
		golibvirt.DomainEventIDMemoryDeviceSizeChange,
		golibvirt.DomainEventIDNicMacChange,
	}
}
