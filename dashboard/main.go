// SPDX-FileCopyrightText: 2026 cobaltcore-dev contributors
//
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bufio"
	"bytes"
	"context"
	"embed"
	"encoding/base64"
	"encoding/json"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/cobaltcore-dev/libvirt-kubernetes-exporter/pkg/crdmeta"
	corev1 "k8s.io/api/core/v1"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/restmapper"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/client-go/tools/portforward"
	"k8s.io/client-go/tools/remotecommand"
	"k8s.io/client-go/transport/spdy"
)

const (
	defaultAddr       = "127.0.0.1:8865"
	defaultResource   = "lvdhbi748122"
	defaultCDCBaseURL = "http://127.0.0.1:8000"
	labelUUID         = "libvirt.kvm.cloud.sap/uuid"
	labelHost         = "libvirt.kvm.cloud.sap/host"
	labelDomainName   = "libvirt.kvm.cloud.sap/name"
	labelNovaName     = "libvirt.kvm.cloud.sap/nova-name"
	labelEventSource  = "libvirt.kvm.cloud.sap/event-source"
	novaNamespace     = "monsoon3"
	novaDBDeployment  = "nova-mariadb"
	novaDBContainer   = "mariadb"
	cdcServiceName    = "cdc"
	cdcHTTPPort       = 8000
	novaCDCPath       = "/cdc/monsoon3-nova-cdc/nova/instances/**"
)

var novaHostSuffixes = []string{"-bb086", "-bb087", "-bb088", "-bb089", "-bb271"}

var allowedKubernetesContexts = map[string]struct{}{
	"cc-b0-qa-de-1": {},
	"cc-d0-qa-de-1": {},
}

//go:embed static/*
var embeddedStatic embed.FS

type config struct {
	addr             string
	resource         string
	heartbeatCluster string
	novaDBCluster    string
	cdcCluster       string
	cdcPortForward   bool
	cdcBaseURL       string
}

func main() {
	cfg := config{}
	flag.StringVar(&cfg.addr, "addr", defaultAddr, "HTTP listen address")
	flag.StringVar(&cfg.resource, "resource", defaultResource, "heartbeat CRD resource/shortname to watch")
	flag.StringVar(&cfg.heartbeatCluster, "heartbeat-cluster", "cc-b0-qa-de-1", "KUBECONFIG context/cluster for heartbeat CRDs and raw libvirt events")
	flag.StringVar(&cfg.novaDBCluster, "nova-db-cluster", "qa-de-1", "KUBECONFIG context/cluster for the Nova DB snapshot exec")
	flag.StringVar(&cfg.cdcCluster, "cdc-cluster", "qa-de-1", "KUBECONFIG context/cluster for the managed CDC service port-forward and Nova CDC endpoint name")
	flag.BoolVar(&cfg.cdcPortForward, "cdc-port-forward", true, "start a local port-forward to svc/cdc in the CDC cluster")
	flag.StringVar(&cfg.cdcBaseURL, "cdc-base-url", defaultCDCBaseURL, "CDC HTTP base URL used by experimental Nova instance streams")
	flag.Parse()
	if cfg.cdcPortForward {
		stopForward, err := startCDCPortForward(context.Background(), cfg)
		if err != nil {
			if strings.Contains(err.Error(), "address already in use") {
				log.Printf("CDC port-forward not started: %v; using existing %s", err, cfg.cdcBaseURL)
			} else {
				log.Printf("CDC port-forward not started: %v; Nova CDC will use %s", err, cfg.cdcBaseURL)
			}
		} else {
			defer stopForward()
		}
	}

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
	log.Printf("nova CDC endpoint: http://%s/api/%s/nova-instances", cfg.addr, cfg.cdcCluster)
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
		if !heartbeatContextAllowed(cfg, contextName) {
			http.Error(w, "unsupported heartbeat context", http.StatusBadRequest)
			return
		}
		serveKubectlLibvirtEventStream(cfg, contextName, w, r)
		return
	}
	if endpoint == "nova-instances" || endpoint == "cdc-instances" {
		if contextName == "fake" {
			http.Error(w, "unsupported context", http.StatusBadRequest)
			return
		}
		if !cdcContextAllowed(cfg, contextName) {
			http.Error(w, "unsupported CDC context", http.StatusBadRequest)
			return
		}
		serveNovaInstanceStream(cfg, contextName, w, r)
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
	if !heartbeatContextAllowed(cfg, contextName) {
		http.Error(w, "unsupported heartbeat context", http.StatusBadRequest)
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
	dyn, err := dynamicClientForContext(cfg.heartbeatCluster)
	if err != nil {
		sendSSE(w, flusher, "error", map[string]string{"error": err.Error()})
		return
	}

	eventGVR := schema.GroupVersionResource{Group: "events.k8s.io", Version: "v1", Resource: "events"}
	eventClient := dyn.Resource(eventGVR).Namespace(metav1.NamespaceAll)
	listOpts := metav1.ListOptions{LabelSelector: selector}
	listed, err := eventClient.List(r.Context(), listOpts)
	if err != nil {
		sendSSE(w, flusher, "error", map[string]string{"error": err.Error()})
		return
	}
	watcher, err := eventClient.Watch(r.Context(), listOpts)
	if err != nil {
		sendSSE(w, flusher, "error", map[string]string{"error": err.Error()})
		return
	}
	defer watcher.Stop()

	sendSSE(w, flusher, "meta", map[string]string{"mode": "client-go-events", "context": contextName, "kubeContext": cfg.heartbeatCluster, "selector": selector})
	for i := range listed.Items {
		for _, event := range collectUnstructuredLibvirtEvents(contextName, &listed.Items[i]) {
			sendSSE(w, flusher, "libvirt-event", event)
		}
	}

	for {
		select {
		case <-r.Context().Done():
			return
		case event, ok := <-watcher.ResultChan():
			if !ok {
				sendSSE(w, flusher, "error", map[string]string{"error": "libvirt event watch closed"})
				return
			}
			obj, ok := event.Object.(*unstructured.Unstructured)
			if !ok || obj == nil {
				continue
			}
			for _, libvirtEvent := range collectUnstructuredLibvirtEvents(contextName, obj) {
				sendSSE(w, flusher, "libvirt-event", libvirtEvent)
			}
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

func heartbeatContextAllowed(cfg config, contextName string) bool {
	if contextName == cfg.heartbeatCluster {
		return true
	}
	_, ok := allowedKubernetesContexts[contextName]
	return ok
}

func cdcContextAllowed(cfg config, contextName string) bool {
	return contextName == cfg.cdcCluster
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

func restConfigForContext(contextName string) (*rest.Config, error) {
	rules := clientcmd.NewDefaultClientConfigLoadingRules()
	overrides := &clientcmd.ConfigOverrides{CurrentContext: contextName}
	cfg, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(rules, overrides).ClientConfig()
	if err != nil {
		return nil, fmt.Errorf("load kubeconfig context %q: %w", contextName, err)
	}
	return cfg, nil
}

func startCDCPortForward(ctx context.Context, cfg config) (func(), error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	host, localPort, err := cdcBaseURLListen(cfg.cdcBaseURL)
	if err != nil {
		return nil, err
	}

	restCfg, err := restConfigForContext(cfg.cdcCluster)
	if err != nil {
		return nil, err
	}
	clientset, err := kubernetes.NewForConfig(restCfg)
	if err != nil {
		return nil, fmt.Errorf("create Kubernetes client for CDC context %q: %w", cfg.cdcCluster, err)
	}
	podName, remotePort, err := cdcServicePodAndPort(ctx, clientset)
	if err != nil {
		return nil, err
	}

	transport, upgrader, err := spdy.RoundTripperFor(restCfg)
	if err != nil {
		return nil, fmt.Errorf("create CDC port-forward transport: %w", err)
	}
	req := clientset.CoreV1().RESTClient().Post().
		Resource("pods").
		Namespace(novaNamespace).
		Name(podName).
		SubResource("portforward")
	dialer := spdy.NewDialer(upgrader, &http.Client{Transport: transport}, http.MethodPost, req.URL())
	stopCh := make(chan struct{})
	readyCh := make(chan struct{})
	var out, errOut bytes.Buffer
	forwarder, err := portforward.NewOnAddresses(
		dialer,
		[]string{host},
		[]string{fmt.Sprintf("%d:%d", localPort, remotePort)},
		stopCh,
		readyCh,
		&out,
		&errOut,
	)
	if err != nil {
		return nil, fmt.Errorf("create CDC port-forward: %w", err)
	}

	errCh := make(chan error, 1)
	go func() {
		errCh <- forwarder.ForwardPorts()
	}()

	select {
	case <-readyCh:
		log.Printf("CDC port-forward ready: %s -> %s/%s:%d via context %s", cfg.cdcBaseURL, novaNamespace, cdcServiceName, remotePort, cfg.cdcCluster)
	case err := <-errCh:
		if errOut.Len() > 0 {
			return nil, fmt.Errorf("start CDC port-forward: %w: %s", err, strings.TrimSpace(errOut.String()))
		}
		return nil, fmt.Errorf("start CDC port-forward: %w", err)
	case <-time.After(15 * time.Second):
		close(stopCh)
		return nil, fmt.Errorf("start CDC port-forward: timed out waiting for readiness")
	}

	return func() { close(stopCh) }, nil
}

func cdcBaseURLListen(baseURL string) (string, int, error) {
	parsed, err := url.Parse(baseURL)
	if err != nil {
		return "", 0, fmt.Errorf("parse CDC base URL %q: %w", baseURL, err)
	}
	if parsed.Scheme != "http" {
		return "", 0, fmt.Errorf("CDC port-forward requires an http:// base URL, got %q", baseURL)
	}
	if parsed.Path != "" && parsed.Path != "/" {
		return "", 0, fmt.Errorf("CDC port-forward base URL must not include a path: %q", baseURL)
	}
	host := parsed.Hostname()
	if host == "" {
		host = "127.0.0.1"
	}
	portText := parsed.Port()
	if portText == "" {
		return "", 0, fmt.Errorf("CDC port-forward base URL must include a port: %q", baseURL)
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port <= 0 || port > 65535 {
		return "", 0, fmt.Errorf("CDC port-forward base URL has invalid port %q", portText)
	}
	return host, port, nil
}

func cdcServicePodAndPort(ctx context.Context, clientset *kubernetes.Clientset) (string, int32, error) {
	svc, err := clientset.CoreV1().Services(novaNamespace).Get(ctx, cdcServiceName, metav1.GetOptions{})
	if err != nil {
		return "", 0, fmt.Errorf("get CDC service %s/%s: %w", novaNamespace, cdcServiceName, err)
	}
	remotePort := int32(cdcHTTPPort)
	for _, port := range svc.Spec.Ports {
		if port.Port == cdcHTTPPort || port.Name == "http" || port.Name == "api" {
			if port.TargetPort.IntVal > 0 {
				remotePort = port.TargetPort.IntVal
			} else {
				remotePort = port.Port
			}
			break
		}
	}
	podName, err := servicePodName(ctx, clientset, svc)
	if err != nil {
		return "", 0, err
	}
	return podName, remotePort, nil
}

func servicePodName(ctx context.Context, clientset *kubernetes.Clientset, svc *corev1.Service) (string, error) {
	if len(svc.Spec.Selector) > 0 {
		selector := labelsFromMap(svc.Spec.Selector)
		pods, err := clientset.CoreV1().Pods(svc.Namespace).List(ctx, metav1.ListOptions{LabelSelector: selector})
		if err != nil {
			return "", fmt.Errorf("list pods for CDC service %s/%s: %w", svc.Namespace, svc.Name, err)
		}
		for _, pod := range pods.Items {
			if pod.DeletionTimestamp == nil && pod.Status.Phase == corev1.PodRunning && podReady(pod) {
				return pod.Name, nil
			}
		}
		for _, pod := range pods.Items {
			if pod.DeletionTimestamp == nil && pod.Status.Phase == corev1.PodRunning {
				return pod.Name, nil
			}
		}
	}

	endpoints, err := clientset.CoreV1().Endpoints(svc.Namespace).Get(ctx, svc.Name, metav1.GetOptions{})
	if err != nil {
		return "", fmt.Errorf("find pod for CDC service %s/%s: %w", svc.Namespace, svc.Name, err)
	}
	for _, subset := range endpoints.Subsets {
		for _, addr := range subset.Addresses {
			if addr.TargetRef != nil && addr.TargetRef.Kind == "Pod" && addr.TargetRef.Name != "" {
				return addr.TargetRef.Name, nil
			}
		}
	}
	return "", fmt.Errorf("no running pod found for CDC service %s/%s", svc.Namespace, svc.Name)
}

func labelsFromMap(values map[string]string) string {
	parts := make([]string, 0, len(values))
	for key, value := range values {
		parts = append(parts, key+"="+value)
	}
	return strings.Join(parts, ",")
}

func dynamicClientForContext(contextName string) (dynamic.Interface, error) {
	cfg, err := restConfigForContext(contextName)
	if err != nil {
		return nil, err
	}
	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("create dynamic client for %q: %w", contextName, err)
	}
	return dyn, nil
}

func dynamicClientAndMapperForContext(contextName string) (dynamic.Interface, apimeta.RESTMapper, error) {
	cfg, err := restConfigForContext(contextName)
	if err != nil {
		return nil, nil, err
	}
	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return nil, nil, fmt.Errorf("create dynamic client for %q: %w", contextName, err)
	}
	discoveryClient, err := discovery.NewDiscoveryClientForConfig(cfg)
	if err != nil {
		return nil, nil, fmt.Errorf("create discovery client for %q: %w", contextName, err)
	}
	resources, err := restmapper.GetAPIGroupResources(discoveryClient)
	if err != nil {
		return nil, nil, fmt.Errorf("discover API resources for %q: %w", contextName, err)
	}
	mapper := restmapper.NewDiscoveryRESTMapper(resources)
	return dyn, restmapper.NewShortcutExpander(mapper, discoveryClient, func(string) {}), nil
}

func dynamicResource(dyn dynamic.Interface, resource schema.GroupVersionResource, scopeName string) dynamic.ResourceInterface {
	client := dyn.Resource(resource)
	if scopeName == "root" {
		return client
	}
	return client.Namespace(metav1.NamespaceAll)
}

func collectUnstructuredHeartbeats(contextName string, items []unstructured.Unstructured) []dashboardEvent {
	if len(items) == 0 {
		return nil
	}
	rawItems := make([]json.RawMessage, 0, len(items))
	for i := range items {
		raw, err := json.Marshal(items[i].Object)
		if err == nil {
			rawItems = append(rawItems, raw)
		}
	}
	if len(rawItems) == 0 {
		return nil
	}
	raw, err := json.Marshal(kubeEnvelope{Items: rawItems})
	if err != nil {
		return nil
	}
	return collectKubernetesJSON(contextName, raw)
}

func collectUnstructuredLibvirtEvents(contextName string, obj *unstructured.Unstructured) []dashboardLibvirtEvent {
	if obj == nil {
		return nil
	}
	raw, err := json.Marshal(obj.Object)
	if err != nil {
		return nil
	}
	return collectKubernetesLibvirtEvents(contextName, raw)
}

func serveKubectlStream(cfg config, contextName string, w http.ResponseWriter, r *http.Request) {
	flusher, ok := setupSSE(w)
	if !ok {
		return
	}

	dyn, mapper, err := dynamicClientAndMapperForContext(cfg.heartbeatCluster)
	if err != nil {
		sendSSE(w, flusher, "error", map[string]string{"error": err.Error()})
		return
	}
	mapping, err := mapper.RESTMapping(schema.GroupKind{Group: crdmeta.Group, Kind: crdmeta.LibvirtDomainHeartbeatKind()}, crdmeta.Version)
	resource := schema.GroupVersionResource{}
	scopeName := ""
	if err != nil {
		var resourceErr error
		resource, resourceErr = mapper.ResourceFor(schema.GroupVersionResource{Group: crdmeta.Group, Version: crdmeta.Version, Resource: cfg.resource})
		if resourceErr != nil {
			sendSSE(w, flusher, "error", map[string]string{"error": fmt.Sprintf("resolve heartbeat resource %q: %v; kind lookup: %v", cfg.resource, resourceErr, err)})
			return
		}
		// Heartbeat CRDs are cluster-scoped. This fallback keeps --resource usable
		// when the API server knows the resource but kind-based mapping failed.
		scopeName = "root"
	} else {
		resource = mapping.Resource
		scopeName = string(mapping.Scope.Name())
	}

	resourceClient := dynamicResource(dyn, resource, scopeName)
	listed, err := resourceClient.List(r.Context(), metav1.ListOptions{})
	if err != nil {
		sendSSE(w, flusher, "error", map[string]string{"error": err.Error()})
		return
	}
	watcher, err := resourceClient.Watch(r.Context(), metav1.ListOptions{})
	if err != nil {
		sendSSE(w, flusher, "error", map[string]string{"error": err.Error()})
		return
	}
	defer watcher.Stop()

	sendSSE(w, flusher, "meta", map[string]string{"mode": "client-go", "context": contextName, "kubeContext": cfg.heartbeatCluster, "resource": resource.String()})
	sendHeartbeatEvents(w, flusher, collectUnstructuredHeartbeats(contextName, listed.Items))

	for {
		select {
		case <-r.Context().Done():
			return
		case event, ok := <-watcher.ResultChan():
			if !ok {
				sendSSE(w, flusher, "error", map[string]string{"error": "heartbeat watch closed"})
				return
			}
			obj, ok := event.Object.(*unstructured.Unstructured)
			if !ok || obj == nil {
				continue
			}
			sendHeartbeatEvents(w, flusher, collectUnstructuredHeartbeats(contextName, []unstructured.Unstructured{*obj}))
		}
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

func sendNovaInstanceEvents(w http.ResponseWriter, flusher http.Flusher, eventName string, events []dashboardNovaInstanceEvent) {
	const chunkSize = 200
	if len(events) == 0 {
		return
	}
	if len(events) == 1 && eventName == "nova-instance" {
		sendSSE(w, flusher, eventName, events[0])
		return
	}
	for start := 0; start < len(events); start += chunkSize {
		end := min(start+chunkSize, len(events))
		sendSSE(w, flusher, "nova-instances", events[start:end])
	}
}

type novaInstanceState struct {
	UUID             string `json:"uuid"`
	DisplayName      string `json:"displayName,omitempty"`
	Hostname         string `json:"hostname,omitempty"`
	Host             string `json:"host,omitempty"`
	Node             string `json:"node,omitempty"`
	LaunchedOn       string `json:"launchedOn,omitempty"`
	AvailabilityZone string `json:"availabilityZone,omitempty"`
	VMState          string `json:"vmState,omitempty"`
	TaskState        string `json:"taskState,omitempty"`
	PowerState       int    `json:"powerState"`
	UpdatedAt        string `json:"updatedAt,omitempty"`
	Deleted          int    `json:"deleted,omitempty"`
	DeletedAt        string `json:"deletedAt,omitempty"`
	TerminatedAt     string `json:"terminatedAt,omitempty"`
}

type dashboardNovaInstanceEvent struct {
	Context        string             `json:"context"`
	Name           string             `json:"name"`
	VMUUID         string             `json:"vmUUID"`
	VMName         string             `json:"vmName,omitempty"`
	Host           string             `json:"host,omitempty"`
	Hypervisor     string             `json:"hypervisor,omitempty"`
	Node           string             `json:"node,omitempty"`
	VMState        string             `json:"vmState,omitempty"`
	TaskState      string             `json:"taskState,omitempty"`
	PowerState     int                `json:"powerState"`
	UpdatedAt      string             `json:"updatedAt,omitempty"`
	Observed       string             `json:"observed,omitempty"`
	Snapshot       bool               `json:"snapshot,omitempty"`
	Removed        bool               `json:"removed,omitempty"`
	Source         string             `json:"source"`
	Key            string             `json:"key,omitempty"`
	EventID        string             `json:"eventID,omitempty"`
	Duplicate      bool               `json:"duplicate,omitempty"`
	Op             string             `json:"op,omitempty"`
	TsMS           int64              `json:"tsMs,omitempty"`
	ZenohTimestamp string             `json:"zenohTimestamp,omitempty"`
	BinlogFile     string             `json:"binlogFile,omitempty"`
	BinlogPos      int64              `json:"binlogPos,omitempty"`
	BinlogRow      int64              `json:"binlogRow,omitempty"`
	Before         *novaInstanceState `json:"before,omitempty"`
	After          *novaInstanceState `json:"after,omitempty"`
}

type novaCDCStreamItem struct {
	Event dashboardNovaInstanceEvent
	Err   error
}

type cdcSSEMessage struct {
	Key       string `json:"key"`
	Value     string `json:"value"`
	Encoding  string `json:"encoding"`
	Timestamp string `json:"timestamp"`
}

type cdcEnvelope struct {
	Before  map[string]any `json:"before"`
	After   map[string]any `json:"after"`
	Source  cdcSource      `json:"source"`
	Op      string         `json:"op"`
	TsMS    int64          `json:"ts_ms"`
	EventID string         `json:"event_id"`
}

type cdcSource struct {
	Connector string `json:"connector"`
	DB        string `json:"db"`
	Table     string `json:"table"`
	File      string `json:"file"`
	Pos       int64  `json:"pos"`
	Row       int64  `json:"row"`
	TsMS      int64  `json:"ts_ms"`
}

func serveNovaInstanceStream(cfg config, contextName string, w http.ResponseWriter, r *http.Request) {
	flusher, ok := setupSSE(w)
	if !ok {
		return
	}

	cdcURL := strings.TrimRight(cfg.cdcBaseURL, "/") + novaCDCPath
	cdcItems := make(chan novaCDCStreamItem, 4096)
	cdcReady := make(chan error, 1)
	go readNovaCDCStream(r.Context(), cdcURL, contextName, cdcItems, cdcReady)

	select {
	case err := <-cdcReady:
		if err != nil {
			sendSSE(w, flusher, "error", map[string]string{"error": err.Error()})
			return
		}
	case <-time.After(15 * time.Second):
		sendSSE(w, flusher, "error", map[string]string{"error": "cdc stream did not connect within 15s"})
		return
	case <-r.Context().Done():
		return
	}

	sendSSE(w, flusher, "meta", map[string]any{
		"mode":         "nova-cdc",
		"context":      contextName,
		"kubeContext":  cfg.novaDBCluster,
		"namespace":    novaNamespace,
		"snapshot":     "mysql nova.instances",
		"cdcURL":       cdcURL,
		"hostSuffixes": novaHostSuffixes,
	})

	snapshot, err := queryNovaInstanceSnapshot(r.Context(), cfg)
	if err != nil {
		sendSSE(w, flusher, "error", map[string]string{"error": err.Error()})
		return
	}

	state := make(map[string]novaInstanceState, len(snapshot))
	for _, instance := range snapshot {
		state[instance.UUID] = instance
	}

	seen := map[string]struct{}{}
	drainBufferedNovaCDC(cdcItems, state, seen)

	initial := make([]dashboardNovaInstanceEvent, 0, len(state))
	for _, instance := range state {
		initial = append(initial, novaInstanceSnapshotEvent(contextName, instance))
	}
	sortNovaInstanceEvents(initial)
	sendNovaInstanceEvents(w, flusher, "nova-instances", initial)

	for {
		select {
		case <-r.Context().Done():
			return
		case item, ok := <-cdcItems:
			if !ok {
				return
			}
			if item.Err != nil {
				sendSSE(w, flusher, "error", map[string]string{"error": item.Err.Error()})
				return
			}
			if event, ok := applyNovaInstanceCDCEvent(state, seen, item.Event); ok {
				sendNovaInstanceEvents(w, flusher, "nova-instance", []dashboardNovaInstanceEvent{event})
			}
		}
	}
}

func drainBufferedNovaCDC(cdcItems <-chan novaCDCStreamItem, state map[string]novaInstanceState, seen map[string]struct{}) {
	for {
		select {
		case item, ok := <-cdcItems:
			if !ok {
				return
			}
			if item.Err != nil {
				return
			}
			_, _ = applyNovaInstanceCDCEvent(state, seen, item.Event)
		default:
			return
		}
	}
}

func queryNovaInstanceSnapshot(ctx context.Context, cfg config) ([]novaInstanceState, error) {
	query := novaInstanceSnapshotSQL()
	execCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	restCfg, err := restConfigForContext(cfg.novaDBCluster)
	if err != nil {
		return nil, err
	}
	clientset, err := kubernetes.NewForConfig(restCfg)
	if err != nil {
		return nil, fmt.Errorf("create Kubernetes client for %q: %w", cfg.novaDBCluster, err)
	}
	podName, err := deploymentPodName(execCtx, clientset, novaNamespace, novaDBDeployment)
	if err != nil {
		return nil, err
	}
	output, stderr, err := execInPod(execCtx, restCfg, clientset, novaNamespace, podName, novaDBContainer,
		[]string{"mysql", "nova", "--batch", "--raw", "--skip-column-names", "-e", query})
	if err != nil {
		return nil, fmt.Errorf("query nova.instances snapshot: %w: %s", err, strings.TrimSpace(stderr))
	}
	return parseNovaInstanceSnapshotTSV(output)
}

func deploymentPodName(ctx context.Context, clientset kubernetes.Interface, namespace, deploymentName string) (string, error) {
	deployment, err := clientset.AppsV1().Deployments(namespace).Get(ctx, deploymentName, metav1.GetOptions{})
	if err != nil {
		return "", fmt.Errorf("get deployment %s/%s: %w", namespace, deploymentName, err)
	}
	selector := metav1.FormatLabelSelector(deployment.Spec.Selector)
	if selector == "" {
		return "", fmt.Errorf("deployment %s/%s has empty selector", namespace, deploymentName)
	}
	pods, err := clientset.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{LabelSelector: selector})
	if err != nil {
		return "", fmt.Errorf("list pods for deployment %s/%s: %w", namespace, deploymentName, err)
	}
	for _, pod := range pods.Items {
		if pod.DeletionTimestamp == nil && pod.Status.Phase == corev1.PodRunning && podReady(pod) {
			return pod.Name, nil
		}
	}
	for _, pod := range pods.Items {
		if pod.DeletionTimestamp == nil && pod.Status.Phase == corev1.PodRunning {
			return pod.Name, nil
		}
	}
	return "", fmt.Errorf("no running pod found for deployment %s/%s", namespace, deploymentName)
}

func podReady(pod corev1.Pod) bool {
	for _, condition := range pod.Status.Conditions {
		if condition.Type == corev1.PodReady && condition.Status == corev1.ConditionTrue {
			return true
		}
	}
	return false
}

func execInPod(ctx context.Context, restCfg *rest.Config, clientset kubernetes.Interface, namespace, podName, container string, command []string) (string, string, error) {
	req := clientset.CoreV1().RESTClient().Post().
		Resource("pods").
		Name(podName).
		Namespace(namespace).
		SubResource("exec").
		VersionedParams(&corev1.PodExecOptions{
			Container: container,
			Command:   command,
			Stdout:    true,
			Stderr:    true,
		}, scheme.ParameterCodec)
	executor, err := remotecommand.NewSPDYExecutor(restCfg, http.MethodPost, req.URL())
	if err != nil {
		return "", "", fmt.Errorf("create pod exec executor for %s/%s: %w", namespace, podName, err)
	}
	var stdout, stderr bytes.Buffer
	err = executor.StreamWithContext(ctx, remotecommand.StreamOptions{Stdout: &stdout, Stderr: &stderr})
	return stdout.String(), stderr.String(), err
}

func novaInstanceSnapshotSQL() string {
	hostPredicates := make([]string, 0, len(novaHostSuffixes)*2)
	for _, suffix := range novaHostSuffixes {
		pattern := "node%" + suffix
		hostPredicates = append(hostPredicates, "host LIKE '"+pattern+"'", "node LIKE '"+pattern+"'")
	}
	return "SELECT uuid,display_name,hostname,host,node,launched_on,availability_zone,vm_state,task_state,power_state,updated_at,deleted,deleted_at,terminated_at " +
		"FROM instances WHERE deleted = 0 AND (" + strings.Join(hostPredicates, " OR ") + ") ORDER BY host,uuid"
}

func parseNovaInstanceSnapshotTSV(output string) ([]novaInstanceState, error) {
	var instances []novaInstanceState
	scanner := bufio.NewScanner(strings.NewReader(output))
	for scanner.Scan() {
		line := strings.TrimRight(scanner.Text(), "\r")
		if line == "" {
			continue
		}
		fields := strings.Split(line, "\t")
		if len(fields) != 14 {
			if !strings.Contains(line, "\t") {
				// u8s may print kubeconfig-sync status lines to stdout before the
				// kubectl/mysql output. Ignore lines that clearly are not MySQL TSV.
				continue
			}
			return nil, fmt.Errorf("snapshot row has %d fields, want 14: %q", len(fields), line)
		}
		instance := novaInstanceState{
			UUID:             mysqlNullString(fields[0]),
			DisplayName:      mysqlNullString(fields[1]),
			Hostname:         mysqlNullString(fields[2]),
			Host:             mysqlNullString(fields[3]),
			Node:             mysqlNullString(fields[4]),
			LaunchedOn:       mysqlNullString(fields[5]),
			AvailabilityZone: mysqlNullString(fields[6]),
			VMState:          mysqlNullString(fields[7]),
			TaskState:        mysqlNullString(fields[8]),
			PowerState:       intFromString(fields[9]),
			UpdatedAt:        mysqlNullString(fields[10]),
			Deleted:          intFromString(fields[11]),
			DeletedAt:        mysqlNullString(fields[12]),
			TerminatedAt:     mysqlNullString(fields[13]),
		}
		if instance.UUID != "" && novaInstanceHostAllowed(instance) {
			instances = append(instances, instance)
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return instances, nil
}

func readNovaCDCStream(ctx context.Context, cdcURL, contextName string, out chan<- novaCDCStreamItem, ready chan<- error) {
	defer close(out)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, cdcURL, nil)
	if err != nil {
		ready <- err
		return
	}
	req.Header.Set("Accept", "text/event-stream")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		ready <- err
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		ready <- fmt.Errorf("cdc stream returned %s", resp.Status)
		return
	}
	ready <- nil

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 64*1024), 16*1024*1024)
	eventType := ""
	var dataLines []string
	flush := func() bool {
		if len(dataLines) == 0 {
			return true
		}
		item, ok := decodeNovaCDCMessage(contextName, eventType, strings.Join(dataLines, "\n"))
		eventType = ""
		dataLines = nil
		if !ok {
			return true
		}
		select {
		case out <- item:
			return true
		case <-ctx.Done():
			return false
		}
	}
	for scanner.Scan() {
		line := strings.TrimRight(scanner.Text(), "\r")
		if line == "" {
			if !flush() {
				return
			}
			continue
		}
		if strings.HasPrefix(line, "event:") {
			eventType = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
			continue
		}
		if strings.HasPrefix(line, "data:") {
			dataLines = append(dataLines, strings.TrimSpace(strings.TrimPrefix(line, "data:")))
		}
	}
	if ctx.Err() != nil {
		return
	}
	if err := scanner.Err(); err != nil {
		out <- novaCDCStreamItem{Err: err}
	}
}

func decodeNovaCDCMessage(contextName, sseEvent, data string) (novaCDCStreamItem, bool) {
	var msg cdcSSEMessage
	if err := json.Unmarshal([]byte(data), &msg); err != nil || msg.Value == "" {
		return novaCDCStreamItem{}, false
	}
	decoded, err := base64.StdEncoding.DecodeString(msg.Value)
	if err != nil {
		return novaCDCStreamItem{Err: err}, true
	}
	var envelope cdcEnvelope
	if err := json.Unmarshal(decoded, &envelope); err != nil {
		return novaCDCStreamItem{Err: err}, true
	}
	if envelope.Source.DB != "nova" || envelope.Source.Table != "instances" {
		return novaCDCStreamItem{}, false
	}
	var before *novaInstanceState
	if len(envelope.Before) > 0 {
		state := novaInstanceStateFromMap(envelope.Before)
		before = &state
	}
	var after *novaInstanceState
	if len(envelope.After) > 0 {
		state := novaInstanceStateFromMap(envelope.After)
		after = &state
	}
	if (after == nil || !novaInstanceHostAllowed(*after)) && (before == nil || !novaInstanceHostAllowed(*before)) {
		return novaCDCStreamItem{}, false
	}
	current := after
	if current == nil {
		current = before
	}
	if current == nil || current.UUID == "" {
		return novaCDCStreamItem{}, false
	}
	event := novaInstanceEventFromState(contextName, *current)
	event.Source = "nova-cdc"
	event.Key = msg.Key
	event.EventID = envelope.EventID
	event.Op = envelope.Op
	event.TsMS = envelope.TsMS
	event.ZenohTimestamp = msg.Timestamp
	event.BinlogFile = envelope.Source.File
	event.BinlogPos = envelope.Source.Pos
	event.BinlogRow = envelope.Source.Row
	event.Before = before
	event.After = after
	event.Removed = after == nil || !novaInstanceHostAllowed(*after) || novaInstanceDeleted(*after)
	if sseEvent != "" && event.Op == "" {
		event.Op = sseEvent
	}
	return novaCDCStreamItem{Event: event}, true
}

func novaInstanceDeleted(state novaInstanceState) bool {
	return state.Deleted != 0 || strings.EqualFold(state.VMState, "deleted") || state.DeletedAt != "" || state.TerminatedAt != ""
}

func applyNovaInstanceCDCEvent(state map[string]novaInstanceState, seen map[string]struct{}, event dashboardNovaInstanceEvent) (dashboardNovaInstanceEvent, bool) {
	dedupKey := event.Key + "\x00" + event.EventID
	if event.EventID != "" {
		if _, ok := seen[dedupKey]; ok {
			event.Duplicate = true
			return event, false
		}
		seen[dedupKey] = struct{}{}
	}
	if event.After == nil || event.Removed {
		delete(state, event.VMUUID)
		return event, true
	}
	if current, ok := state[event.VMUUID]; ok && novaInstanceStateAfter(current, *event.After) {
		return event, false
	}
	state[event.VMUUID] = *event.After
	return event, true
}

func novaInstanceStateAfter(current, next novaInstanceState) bool {
	currentTime, currentOK := parseNovaDBTime(current.UpdatedAt)
	nextTime, nextOK := parseNovaDBTime(next.UpdatedAt)
	if currentOK && nextOK {
		return currentTime.After(nextTime)
	}
	return false
}

func novaInstanceSnapshotEvent(contextName string, state novaInstanceState) dashboardNovaInstanceEvent {
	event := novaInstanceEventFromState(contextName, state)
	event.Snapshot = true
	event.Source = "nova-db-snapshot"
	after := state
	event.After = &after
	return event
}

func novaInstanceEventFromState(contextName string, state novaInstanceState) dashboardNovaInstanceEvent {
	observed := formatNovaObservedTime(state.UpdatedAt)
	return dashboardNovaInstanceEvent{
		Context:    contextName,
		Name:       "nova-" + state.UUID,
		VMUUID:     state.UUID,
		VMName:     firstNonEmpty(state.DisplayName, state.Hostname),
		Host:       firstNonEmpty(state.Host, state.Node),
		Hypervisor: firstNonEmpty(state.Node, state.Host),
		Node:       state.Node,
		VMState:    state.VMState,
		TaskState:  state.TaskState,
		PowerState: state.PowerState,
		UpdatedAt:  state.UpdatedAt,
		Observed:   observed,
		Source:     "nova",
	}
}

func novaInstanceStateFromMap(row map[string]any) novaInstanceState {
	return novaInstanceState{
		UUID:             stringFromAny(row["uuid"]),
		DisplayName:      stringFromAny(row["display_name"]),
		Hostname:         stringFromAny(row["hostname"]),
		Host:             stringFromAny(row["host"]),
		Node:             stringFromAny(row["node"]),
		LaunchedOn:       stringFromAny(row["launched_on"]),
		AvailabilityZone: stringFromAny(row["availability_zone"]),
		VMState:          stringFromAny(row["vm_state"]),
		TaskState:        stringFromAny(row["task_state"]),
		PowerState:       intFromAny(row["power_state"]),
		UpdatedAt:        stringFromAny(row["updated_at"]),
		Deleted:          intFromAny(row["deleted"]),
		DeletedAt:        stringFromAny(row["deleted_at"]),
		TerminatedAt:     stringFromAny(row["terminated_at"]),
	}
}

func novaInstanceHostAllowed(state novaInstanceState) bool {
	return novaHostAllowed(state.Host) || novaHostAllowed(state.Node)
}

func novaHostAllowed(host string) bool {
	if !strings.HasPrefix(host, "node") {
		return false
	}
	for _, suffix := range novaHostSuffixes {
		if strings.HasSuffix(host, suffix) {
			return true
		}
	}
	return false
}

func mysqlNullString(value string) string {
	if value == "NULL" || value == "<nil>" {
		return ""
	}
	return value
}

func stringFromAny(value any) string {
	switch typed := value.(type) {
	case nil:
		return ""
	case string:
		return typed
	case json.Number:
		return typed.String()
	default:
		return fmt.Sprint(typed)
	}
}

func intFromAny(value any) int {
	switch typed := value.(type) {
	case nil:
		return 0
	case int:
		return typed
	case int64:
		return int(typed)
	case float64:
		return int(typed)
	case json.Number:
		parsed, _ := typed.Int64()
		return int(parsed)
	case string:
		return intFromString(typed)
	default:
		return 0
	}
}

func intFromString(value string) int {
	parsed, _ := strconv.Atoi(mysqlNullString(value))
	return parsed
}

func parseNovaDBTime(value string) (time.Time, bool) {
	value = mysqlNullString(value)
	if value == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{"2006-01-02 15:04:05.999999", "2006-01-02 15:04:05", time.RFC3339Nano, time.RFC3339} {
		if parsed, err := time.ParseInLocation(layout, value, time.UTC); err == nil {
			return parsed.UTC(), true
		}
	}
	return time.Time{}, false
}

func formatNovaObservedTime(value string) string {
	if parsed, ok := parseNovaDBTime(value); ok {
		return formatTime(parsed)
	}
	return ""
}

func sortNovaInstanceEvents(events []dashboardNovaInstanceEvent) {
	for i := 1; i < len(events); i++ {
		for j := i; j > 0; j-- {
			left, right := events[j-1], events[j]
			if left.Host < right.Host || left.Host == right.Host && left.VMUUID <= right.VMUUID {
				break
			}
			events[j-1], events[j] = events[j], events[j-1]
		}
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
