// SPDX-FileCopyrightText: 2026 cobaltcore-dev contributors
//
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bufio"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"math/rand/v2"
	"net/http"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

const (
	defaultAddr      = "127.0.0.1:8865"
	defaultResource  = "lvdhbi748122"
	labelUUID        = "libvirt.kvm.cloud.sap/uuid"
	labelHost        = "libvirt.kvm.cloud.sap/host"
	labelDomainName  = "libvirt.kvm.cloud.sap/name"
	labelNovaName    = "libvirt.kvm.cloud.sap/nova-name"
	labelEventSource = "libvirt.kvm.cloud.sap/event-source"
)

//go:embed static/*
var embeddedStatic embed.FS

type config struct {
	addr       string
	resource   string
	kubectlBin string
}

func main() {
	cfg := config{}
	flag.StringVar(&cfg.addr, "addr", defaultAddr, "HTTP listen address")
	flag.StringVar(&cfg.resource, "resource", defaultResource, "heartbeat CRD resource/shortname to watch")
	flag.StringVar(&cfg.kubectlBin, "kubectl-bin", "u8s", "wrapper binary used as: <bin> kubectl -- --context ...")
	flag.Parse()

	staticFS, err := fs.Sub(embeddedStatic, "static")
	if err != nil {
		log.Fatalf("static fs: %v", err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		handleAPI(cfg, w, r)
	})
	mux.Handle("/", noStore(http.FileServer(http.FS(staticFS))))

	log.Printf("dashboard listening on http://%s", cfg.addr)
	log.Printf("live stream endpoint: http://%s/api/cc-b0-qa-de-1/stream", cfg.addr)
	log.Printf("fake stream endpoint: http://%s/api/fake/stream", cfg.addr)
	server := &http.Server{
		Addr:              cfg.addr,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}
	if err := server.ListenAndServe(); err != nil {
		log.Fatal(err)
	}
}

func noStore(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

func handleAPI(cfg config, w http.ResponseWriter, r *http.Request) {
	contextName, ok := strings.CutPrefix(r.URL.Path, "/api/")
	if !ok {
		http.NotFound(w, r)
		return
	}
	contextName, endpoint, ok := strings.Cut(contextName, "/")
	if !ok || contextName == "" || !safePathToken(contextName) {
		http.NotFound(w, r)
		return
	}

	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	if endpoint == "libvirt-events" {
		if contextName == "fake" || r.URL.Query().Get("fake") == "1" {
			serveFakeLibvirtEventStream(w, r)
			return
		}
		serveKubectlLibvirtEventStream(cfg, contextName, w, r)
		return
	}
	if endpoint != "stream" {
		http.NotFound(w, r)
		return
	}
	if contextName == "fake" || r.URL.Query().Get("fake") == "1" {
		serveFakeStream(w, r)
		return
	}
	serveKubectlStream(cfg, contextName, w, r)
}

func serveKubectlLibvirtEventStream(cfg config, contextName string, w http.ResponseWriter, r *http.Request) {
	flusher, ok := setupSSE(w)
	if !ok {
		return
	}

	selector := labelEventSource + "=libvirt"
	//nolint:gosec // Local diagnostic dashboard: context/resource tokens are validated and intentionally passed to u8s/kubectl.
	cmd := exec.CommandContext(r.Context(), cfg.kubectlBin, "kubectl", "--", "--context", contextName,
		"get", "events.events.k8s.io", "-A", "-l", selector, "-ojson", "-w")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		sendSSE(w, flusher, "error", map[string]string{"error": err.Error()})
		return
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		sendSSE(w, flusher, "error", map[string]string{"error": err.Error()})
		return
	}
	if err := cmd.Start(); err != nil {
		sendSSE(w, flusher, "error", map[string]string{"error": err.Error()})
		return
	}
	defer cleanupKubectlProcess(r.Context(), contextName+"/libvirt-events", cmd)

	go logStderr(r.Context(), contextName+"/libvirt-events", stderr)
	sendSSE(w, flusher, "meta", map[string]string{"mode": "kubectl-events", "context": contextName, "selector": selector})

	decoder := json.NewDecoder(stdout)
	for {
		var raw json.RawMessage
		if err := decoder.Decode(&raw); err != nil {
			if errors.Is(err, io.EOF) || r.Context().Err() != nil {
				return
			}
			sendSSE(w, flusher, "error", map[string]string{"error": err.Error()})
			return
		}
		for _, event := range collectKubernetesLibvirtEvents(contextName, raw) {
			sendSSE(w, flusher, "libvirt-event", event)
		}
	}
}

func safePathToken(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.' {
			continue
		}
		return false
	}
	return true
}

func setupSSE(w http.ResponseWriter) (http.Flusher, bool) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return nil, false
	}
	return flusher, true
}

func serveKubectlStream(cfg config, contextName string, w http.ResponseWriter, r *http.Request) {
	flusher, ok := setupSSE(w)
	if !ok {
		return
	}

	//nolint:gosec // Local diagnostic dashboard: context/resource tokens are validated and intentionally passed to u8s/kubectl.
	cmd := exec.CommandContext(r.Context(), cfg.kubectlBin, "kubectl", "--", "--context", contextName, "get", cfg.resource, "-ojson", "-w")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		sendSSE(w, flusher, "error", map[string]string{"error": err.Error()})
		return
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		sendSSE(w, flusher, "error", map[string]string{"error": err.Error()})
		return
	}

	if err := cmd.Start(); err != nil {
		sendSSE(w, flusher, "error", map[string]string{"error": err.Error()})
		return
	}
	defer cleanupKubectlProcess(r.Context(), contextName, cmd)

	go logStderr(r.Context(), contextName, stderr)
	sendSSE(w, flusher, "meta", map[string]string{"mode": "kubectl", "context": contextName, "resource": cfg.resource})

	decoder := json.NewDecoder(stdout)
	for {
		var raw json.RawMessage
		if err := decoder.Decode(&raw); err != nil {
			if errors.Is(err, io.EOF) || r.Context().Err() != nil {
				return
			}
			sendSSE(w, flusher, "error", map[string]string{"error": err.Error()})
			return
		}
		sendHeartbeatEvents(w, flusher, collectKubernetesJSON(contextName, raw))
	}
}

func logStderr(ctx context.Context, contextName string, stderr io.Reader) {
	scanner := bufio.NewScanner(stderr)
	for scanner.Scan() {
		select {
		case <-ctx.Done():
			return
		default:
			log.Printf("kubectl[%s]: %s", contextName, scanner.Text())
		}
	}
}

func cleanupKubectlProcess(ctx context.Context, contextName string, cmd *exec.Cmd) {
	if cmd.Process != nil {
		if err := cmd.Process.Kill(); err != nil && ctx.Err() == nil {
			log.Printf("kubectl[%s]: kill failed: %v", contextName, err)
		}
	}
	if err := cmd.Wait(); err != nil && ctx.Err() == nil {
		log.Printf("kubectl[%s]: wait failed: %v", contextName, err)
	}
}

func sendSSE(w http.ResponseWriter, flusher http.Flusher, event string, payload any) {
	data, err := json.Marshal(payload)
	if err != nil {
		data = []byte(`{"error":` + strconv.Quote(err.Error()) + `}`)
		event = "error"
	}
	_, _ = fmt.Fprintf(w, "event: %s\n", event)
	_, _ = fmt.Fprintf(w, "data: %s\n\n", data)
	flusher.Flush()
}

func sendHeartbeatEvents(w http.ResponseWriter, flusher http.Flusher, events []dashboardEvent) {
	const chunkSize = 200
	if len(events) == 0 {
		return
	}
	if len(events) == 1 {
		sendSSE(w, flusher, "heartbeat", events[0])
		return
	}
	for start := 0; start < len(events); start += chunkSize {
		end := min(start+chunkSize, len(events))
		sendSSE(w, flusher, "heartbeats", events[start:end])
	}
}

type kubeEnvelope struct {
	Items  []json.RawMessage `json:"items"`
	Object json.RawMessage   `json:"object"`
}

func emitKubernetesJSON(contextName string, raw json.RawMessage, emit func(dashboardEvent)) {
	for _, event := range collectKubernetesJSON(contextName, raw) {
		emit(event)
	}
}

func collectKubernetesJSON(contextName string, raw json.RawMessage) []dashboardEvent {
	var envelope kubeEnvelope
	if err := json.Unmarshal(raw, &envelope); err == nil {
		if len(envelope.Items) > 0 {
			events := make([]dashboardEvent, 0, len(envelope.Items))
			for _, item := range envelope.Items {
				events = append(events, collectKubernetesJSON(contextName, item)...)
			}
			return events
		}
		if len(envelope.Object) > 0 && string(envelope.Object) != "null" {
			return collectKubernetesJSON(contextName, envelope.Object)
		}
	}

	event, ok := normalizeHeartbeat(contextName, raw)
	if ok {
		return []dashboardEvent{event}
	}
	return nil
}

type heartbeatObject struct {
	Metadata struct {
		Name            string            `json:"name"`
		UID             string            `json:"uid"`
		ResourceVersion string            `json:"resourceVersion"`
		Labels          map[string]string `json:"labels"`
	} `json:"metadata"`
	Status struct {
		Observed string            `json:"observed"`
		TTL      string            `json:"ttl"`
		Host     string            `json:"host"`
		Driver   string            `json:"driver"`
		Status   observationRecord `json:"status"`
		XMLHash  observationRecord `json:"xmlHash"`
	} `json:"status"`
}

type observationRecord struct {
	Value        string `json:"value"`
	Queried      string `json:"queried"`
	Observed     string `json:"observed"`
	Src          string `json:"src"`
	Step         string `json:"step"`
	PrevValue    string `json:"prevValue"`
	PrevSrc      string `json:"prevSrc"`
	PrevQueried  string `json:"prevQueried"`
	PrevObserved string `json:"prevObserved"`
}

type dashboardEvent struct {
	Context         string            `json:"context"`
	Name            string            `json:"name"`
	UID             string            `json:"uid,omitempty"`
	ResourceVersion string            `json:"resourceVersion,omitempty"`
	VMUUID          string            `json:"vmUUID"`
	VMName          string            `json:"vmName,omitempty"`
	NovaName        string            `json:"novaName,omitempty"`
	Host            string            `json:"host"`
	Driver          string            `json:"driver,omitempty"`
	TTL             string            `json:"ttl,omitempty"`
	Observed        string            `json:"observed,omitempty"`
	Labels          map[string]string `json:"labels,omitempty"`
	Status          observationRecord `json:"status"`
	XMLHash         observationRecord `json:"xmlHash"`
}

type k8sEventObject struct {
	Metadata struct {
		Name            string            `json:"name"`
		Namespace       string            `json:"namespace"`
		ResourceVersion string            `json:"resourceVersion"`
		Labels          map[string]string `json:"labels"`
		Annotations     map[string]string `json:"annotations"`
	} `json:"metadata"`
	EventTime           string `json:"eventTime"`
	ReportingController string `json:"reportingController"`
	ReportingInstance   string `json:"reportingInstance"`
	Action              string `json:"action"`
	Reason              string `json:"reason"`
	Note                string `json:"note"`
	Type                string `json:"type"`
	Regarding           struct {
		Kind string `json:"kind"`
		Name string `json:"name"`
	} `json:"regarding"`
}

type dashboardLibvirtEvent struct {
	Context         string         `json:"context"`
	Name            string         `json:"name"`
	Namespace       string         `json:"namespace,omitempty"`
	ResourceVersion string         `json:"resourceVersion,omitempty"`
	Time            string         `json:"time"`
	Host            string         `json:"host,omitempty"`
	VMUUID          string         `json:"vmUUID,omitempty"`
	VMName          string         `json:"vmName,omitempty"`
	EventID         string         `json:"eventID,omitempty"`
	EventName       string         `json:"eventName,omitempty"`
	Action          string         `json:"action,omitempty"`
	Reason          string         `json:"reason,omitempty"`
	Summary         string         `json:"summary,omitempty"`
	CallbackType    string         `json:"callbackType,omitempty"`
	Note            string         `json:"note,omitempty"`
	Payload         map[string]any `json:"payload,omitempty"`
}

func collectKubernetesLibvirtEvents(contextName string, raw json.RawMessage) []dashboardLibvirtEvent {
	var envelope kubeEnvelope
	if err := json.Unmarshal(raw, &envelope); err == nil {
		if len(envelope.Items) > 0 {
			events := make([]dashboardLibvirtEvent, 0, len(envelope.Items))
			for _, item := range envelope.Items {
				events = append(events, collectKubernetesLibvirtEvents(contextName, item)...)
			}
			return events
		}
		if len(envelope.Object) > 0 && string(envelope.Object) != "null" {
			return collectKubernetesLibvirtEvents(contextName, envelope.Object)
		}
	}

	event, ok := normalizeKubernetesLibvirtEvent(contextName, raw)
	if ok {
		return []dashboardLibvirtEvent{event}
	}
	return nil
}

func normalizeKubernetesLibvirtEvent(contextName string, raw json.RawMessage) (dashboardLibvirtEvent, bool) {
	var obj k8sEventObject
	if err := json.Unmarshal(raw, &obj); err != nil || obj.Metadata.Name == "" {
		return dashboardLibvirtEvent{}, false
	}
	if obj.Metadata.Labels[labelEventSource] != "libvirt" {
		return dashboardLibvirtEvent{}, false
	}
	event := dashboardLibvirtEvent{
		Context:         contextName,
		Name:            obj.Metadata.Name,
		Namespace:       obj.Metadata.Namespace,
		ResourceVersion: obj.Metadata.ResourceVersion,
		Time:            obj.EventTime,
		Host:            obj.Metadata.Labels[labelHost],
		VMUUID:          obj.Metadata.Labels[labelUUID],
		EventName:       obj.Metadata.Labels["libvirt.kvm.cloud.sap/libvirt-event"],
		Action:          obj.Action,
		Reason:          obj.Reason,
		Note:            obj.Note,
	}
	if event.Host == "" {
		event.Host = obj.ReportingInstance
	}
	if event.Time == "" {
		event.Time = time.Now().UTC().Format(time.RFC3339Nano)
	}
	rawNote := obj.Metadata.Annotations["libvirt.kvm.cloud.sap/raw-json"]
	if rawNote == "" {
		rawNote = obj.Note
	}
	var note struct {
		Host         string         `json:"host"`
		ReceivedAt   string         `json:"receivedAt"`
		EventID      string         `json:"eventID"`
		EventName    string         `json:"eventName"`
		CallbackType string         `json:"callbackType"`
		DomainName   string         `json:"domainName"`
		DomainUUID   string         `json:"domainUUID"`
		Summary      string         `json:"summary"`
		Payload      map[string]any `json:"payload"`
	}
	if err := json.Unmarshal([]byte(rawNote), &note); err == nil {
		if note.ReceivedAt != "" {
			event.Time = note.ReceivedAt
		}
		event.Host = firstNonEmpty(note.Host, event.Host)
		event.VMUUID = firstNonEmpty(note.DomainUUID, event.VMUUID)
		event.VMName = note.DomainName
		event.EventID = note.EventID
		event.EventName = firstNonEmpty(note.EventName, event.EventName)
		event.Summary = note.Summary
		event.CallbackType = note.CallbackType
		event.Payload = note.Payload
	}
	return event, true
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

func normalizeHeartbeat(contextName string, raw json.RawMessage) (dashboardEvent, bool) {
	var obj heartbeatObject
	if err := json.Unmarshal(raw, &obj); err != nil {
		return dashboardEvent{}, false
	}
	if obj.Metadata.Name == "" || obj.Status.Host == "" {
		return dashboardEvent{}, false
	}
	labels := obj.Metadata.Labels
	if labels == nil {
		labels = map[string]string{}
	}
	vmUUID := labels[labelUUID]
	if vmUUID == "" {
		vmUUID = obj.Metadata.Name
	}
	return dashboardEvent{
		Context:         contextName,
		Name:            obj.Metadata.Name,
		UID:             obj.Metadata.UID,
		ResourceVersion: obj.Metadata.ResourceVersion,
		VMUUID:          vmUUID,
		VMName:          labels[labelDomainName],
		NovaName:        labels[labelNovaName],
		Host:            obj.Status.Host,
		Driver:          obj.Status.Driver,
		TTL:             obj.Status.TTL,
		Observed:        obj.Status.Observed,
		Labels:          labels,
		Status:          obj.Status.Status,
		XMLHash:         obj.Status.XMLHash,
	}, true
}

type fakeDomain struct {
	UUID           string
	Name           string
	NovaName       string
	Host           string
	Value          string
	PrevValue      string
	Src            string
	Step           string
	PrevSrc        string
	PrevObserved   time.Time
	PrevQueried    time.Time
	Observed       time.Time
	Queried        time.Time
	Hash           string
	HashPrevValue  string
	HashSrc        string
	HashStep       string
	HashPrevSrc    string
	HashPrevStart  time.Time
	HashPrevQuery  time.Time
	HashObserved   time.Time
	HashQueried    time.Time
	ResourceSerial int
}

func serveFakeStream(w http.ResponseWriter, r *http.Request) {
	flusher, ok := setupSSE(w)
	if !ok {
		return
	}
	n := 16
	if rawN := r.URL.Query().Get("n"); rawN != "" {
		if parsed, err := strconv.Atoi(rawN); err == nil && parsed > 0 && parsed <= 250 {
			n = parsed
		}
	}

	now := time.Now().UTC()
	domains := makeFakeDomains(n, now)
	sendSSE(w, flusher, "meta", map[string]string{"mode": "fake", "context": "fake", "resource": defaultResource})
	for _, domain := range domains {
		sendSSE(w, flusher, "heartbeat", fakeEvent(domain))
	}

	ticker := time.NewTicker(900 * time.Millisecond)
	defer ticker.Stop()
	step := 0
	for {
		select {
		case <-r.Context().Done():
			return
		case t := <-ticker.C:
			step++
			updates := max(1, n/12)
			for i := range updates {
				idx := (step*updates + i) % len(domains)
				advanceFakeDomain(&domains[idx], t.UTC(), step+idx)
				sendSSE(w, flusher, "heartbeat", fakeEvent(domains[idx]))
			}
		}
	}
}

func serveFakeLibvirtEventStream(w http.ResponseWriter, r *http.Request) {
	flusher, ok := setupSSE(w)
	if !ok {
		return
	}
	sendSSE(w, flusher, "meta", map[string]string{"mode": "fake-libvirt-events", "context": "fake"})
	ticker := time.NewTicker(1500 * time.Millisecond)
	defer ticker.Stop()
	idx := 0
	for {
		select {
		case <-r.Context().Done():
			return
		case t := <-ticker.C:
			idx++
			sendSSE(w, flusher, "libvirt-event", fakeLibvirtEvent(idx, t.UTC()))
		}
	}
}

func fakeLibvirtEvent(idx int, now time.Time) dashboardLibvirtEvent {
	names := []string{"lifecycle", "migration-iteration", "job-completed"}
	eventName := names[idx%len(names)]
	uuid := fmt.Sprintf("4135644a-43ea-4d47-ac13-7b5501a%03d", idx%50)
	summary := eventName
	payload := map[string]any{
		"index": idx,
		"note":  "fake raw libvirt event",
	}
	if eventName == "lifecycle" {
		summary = "lifecycle event=1 detail=0"
		payload["Msg"] = map[string]any{"Event": 1, "Detail": 0}
	}
	return dashboardLibvirtEvent{
		Context:      "fake",
		Name:         fmt.Sprintf("fake-libvirt-event-%d", idx),
		Namespace:    "fake",
		Time:         formatTime(now),
		Host:         fmt.Sprintf("node%03d-bb088", 7+idx%5),
		VMUUID:       uuid,
		VMName:       "instance-" + uuid,
		EventID:      "DomainEventID" + fakeEventIDName(eventName),
		EventName:    eventName,
		Action:       eventName,
		Reason:       "LibvirtFake",
		Summary:      summary,
		CallbackType: "fake.Callback",
		Payload:      payload,
	}
}

func fakeEventIDName(eventName string) string {
	var b strings.Builder
	upperNext := true
	for _, r := range eventName {
		if r == '-' || r == '_' || r == ' ' {
			upperNext = true
			continue
		}
		if upperNext && r >= 'a' && r <= 'z' {
			r -= 'a' - 'A'
		}
		b.WriteRune(r)
		upperNext = false
	}
	return b.String()
}

//nolint:gosec // Fake dashboard data is non-security test/demo data; deterministic-quality randomness is unnecessary.
func makeFakeDomains(n int, now time.Time) []fakeDomain {
	states := []string{"running", "running", "running", "paused", "shutoff"}
	domains := make([]fakeDomain, n)
	for i := range n {
		queried := now.Add(time.Duration(-rand.IntN(30)) * time.Second)
		prev := queried.Add(time.Duration(-rand.IntN(9*60)) * time.Second)
		host := fmt.Sprintf("node%03d-bb088", 7+i%5)
		value := states[rand.IntN(len(states))]
		domains[i] = fakeDomain{
			UUID:          fmt.Sprintf("4135644a-43ea-4d47-ac13-7b5501a%03d", i),
			Name:          fmt.Sprintf("instance-%03d", i),
			NovaName:      fmt.Sprintf("kks-demo-vm-%03d", i),
			Host:          host,
			Value:         value,
			PrevValue:     "unknown",
			Src:           "poll",
			Step:          "pre",
			PrevSrc:       "poll",
			PrevObserved:  prev,
			PrevQueried:   prev,
			Observed:      queried,
			Queried:       queried,
			Hash:          fmt.Sprintf("%016x", rand.Uint64()),
			HashPrevValue: "unknown",
			HashSrc:       "poll",
			HashStep:      "pre",
			HashPrevSrc:   "poll",
			HashPrevStart: prev,
			HashPrevQuery: prev,
			HashObserved:  queried,
			HashQueried:   queried,
		}
	}
	return domains
}

//nolint:gosec // Fake dashboard data is non-security test/demo data; deterministic-quality randomness is unnecessary.
func advanceFakeDomain(d *fakeDomain, now time.Time, step int) {
	d.ResourceSerial++
	switch {
	case step%19 == 0:
		values := []string{"running", "paused", "shutoff", "running", "gone"}
		oldValue := d.Value
		for d.Value == oldValue {
			d.Value = values[rand.IntN(len(values))]
		}
		if d.Step == "post" {
			d.PrevSrc = d.Src
			d.PrevObserved = d.Observed
			d.PrevQueried = d.Queried
		}
		d.PrevValue = oldValue
		d.Step = "post"
		d.Src = "event"
		if step%57 == 0 {
			d.Src = "poll"
		}
		d.Observed = now
		d.Queried = now
		if rand.IntN(3) == 0 {
			d.Host = fmt.Sprintf("node%03d-bb088", 7+rand.IntN(5))
		}
	case step%23 == 0:
		if d.Step == "post" {
			d.PrevSrc = d.Src
			d.PrevObserved = d.Observed
			d.PrevQueried = d.Queried
			d.Step = "pre"
		}
		d.Src = "event"
		d.Observed = now
		d.Queried = now
	default:
		if d.Step == "post" {
			d.PrevSrc = d.Src
			d.PrevObserved = d.Observed
			d.PrevQueried = d.Queried
			d.Step = "pre"
		}
		d.Src = "poll"
		d.Observed = now
		d.Queried = now
	}

	if step%37 == 0 {
		if d.HashStep == "post" {
			d.HashPrevSrc = d.HashSrc
			d.HashPrevStart = d.HashObserved
			d.HashPrevQuery = d.HashQueried
		}
		d.HashPrevValue = d.Hash
		d.HashStep = "post"
		d.Hash = fmt.Sprintf("%016x", rand.Uint64())
		d.HashSrc = "poll"
		d.HashObserved = now
		d.HashQueried = now
	} else {
		if d.HashStep == "post" {
			d.HashPrevSrc = d.HashSrc
			d.HashPrevStart = d.HashObserved
			d.HashPrevQuery = d.HashQueried
			d.HashStep = "pre"
		}
		d.HashSrc = "poll"
		d.HashObserved = now
		d.HashQueried = now
	}
}

func fakeEvent(d fakeDomain) dashboardEvent {
	labels := map[string]string{
		labelUUID:       d.UUID,
		labelDomainName: d.Name,
		labelNovaName:   d.NovaName,
	}
	return dashboardEvent{
		Context:         "fake",
		Name:            d.Host + "-" + d.UUID,
		ResourceVersion: strconv.Itoa(d.ResourceSerial),
		VMUUID:          d.UUID,
		VMName:          d.Name,
		NovaName:        d.NovaName,
		Host:            d.Host,
		Driver:          "fake",
		TTL:             "1m10s",
		Observed:        formatTime(d.Observed),
		Labels:          labels,
		Status: observationRecord{
			Value:        d.Value,
			Queried:      formatTime(d.Queried),
			Observed:     formatTime(d.Observed),
			Src:          d.Src,
			Step:         d.Step,
			PrevValue:    d.PrevValue,
			PrevSrc:      d.PrevSrc,
			PrevQueried:  formatTime(d.PrevQueried),
			PrevObserved: formatTime(d.PrevObserved),
		},
		XMLHash: observationRecord{
			Value:        d.Hash,
			Queried:      formatTime(d.HashQueried),
			Observed:     formatTime(d.HashObserved),
			Src:          d.HashSrc,
			Step:         d.HashStep,
			PrevValue:    d.HashPrevValue,
			PrevSrc:      d.HashPrevSrc,
			PrevQueried:  formatTime(d.HashPrevQuery),
			PrevObserved: formatTime(d.HashPrevStart),
		},
	}
}

func formatTime(t time.Time) string {
	return t.UTC().Format(time.RFC3339Nano)
}
