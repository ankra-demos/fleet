package manager

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"go.datum.net/fleet/internal/hardwaretelemetrycontroller"
	"go.datum.net/fleet/internal/hardwaretelemetryrender"
	"k8s.io/client-go/rest"
	ctrlconfig "sigs.k8s.io/controller-runtime/pkg/config"
	ctrlmanager "sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

type telemetryManager struct {
	ctrlmanager.Manager
	config    *rest.Config
	runnables []ctrlmanager.Runnable
}

func (manager *telemetryManager) GetConfig() *rest.Config { return manager.config }
func (manager *telemetryManager) GetLogger() logr.Logger  { return logr.Discard() }
func (manager *telemetryManager) GetControllerOptions() ctrlconfig.Controller {
	return ctrlconfig.Controller{}
}
func (manager *telemetryManager) Add(runnable ctrlmanager.Runnable) error {
	manager.runnables = append(manager.runnables, runnable)
	return nil
}

func telemetryConfig() hardwaretelemetrycontroller.Config {
	return hardwaretelemetrycontroller.Config{
		Authority: "authority", Scopes: []hardwaretelemetrycontroller.Scope{{Project: "not-a-metal-consumer", Namespaces: []string{"inventory"}}},
		BaselineSecret: "baseline", DesiredSourceSecret: "source", DesiredCollectorSecret: "collector",
		ReconcileIntervalSeconds: 30, RefreshIntervalSeconds: 300, DiscoveryTimeoutSeconds: 10, MaxTargets: 10,
		Render: hardwaretelemetryrender.Config{Namespace: "telemetry", ControllerID: "manager-test", SourceURL: "https://source.example.test:9349", ServerTLSSecret: "server-tls", ClientTLSSecret: "client-tls", ServerName: "source.example.test", ClientURISAN: "spiffe://example.test/collector", RemoteWriteURL: "https://metrics.example.test/api/v1/write", MaxSampleAgeSeconds: 90},
	}
}

func TestHardwareTelemetryDisabledAndStrictConfig(t *testing.T) {
	config, err := LoadHardwareTelemetryConfig("", "authority")
	if err != nil || config != nil {
		t.Fatal("telemetry enabled by default")
	}
	if err := SetupHardwareTelemetry(nil, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	valid := telemetryConfig()
	for _, scenario := range []string{"valid", "unknown", "trailing", "authority", "unbounded", "outputs-overlap"} {
		t.Run(scenario, func(t *testing.T) {
			current := valid
			if scenario == "authority" {
				current.Authority = "wrong"
			}
			if scenario == "unbounded" {
				current.ReconcileIntervalSeconds = 3601
			}
			if scenario == "outputs-overlap" {
				current.DesiredCollectorSecret = current.DesiredSourceSecret
			}
			body, _ := json.Marshal(current)
			if scenario == "unknown" {
				body = []byte(strings.TrimSuffix(string(body), "}") + `,"pollIntervalSeconds":1}`)
			}
			if scenario == "trailing" {
				body = append(body, []byte(" {}")...)
			}
			path := filepath.Join(t.TempDir(), "telemetry.json")
			if err := os.WriteFile(path, body, 0600); err != nil {
				t.Fatal(err)
			}
			_, err := LoadHardwareTelemetryConfig(path, "authority")
			if (err == nil) != (scenario == "valid") {
				t.Fatalf("unexpected validation: %v", err)
			}
		})
	}
}

type telemetryAttempt struct {
	calls int
	err   error
}

func (attempt *telemetryAttempt) Reconcile(context.Context) error {
	attempt.calls++
	return attempt.err
}

func TestHardwareTelemetryCadenceIncludesIncompleteAttempts(t *testing.T) {
	for _, failure := range []error{nil, errors.New("unknown inventory")} {
		attempt := &telemetryAttempt{err: failure}
		reconciler := hardwareTelemetryReconciler{controller: attempt, interval: 30 * time.Second}
		result, err := reconciler.Reconcile(context.Background(), reconcile.Request{})
		wantInterval := 30 * time.Second
		if failure != nil {
			wantInterval = 0
		}
		if !errors.Is(err, failure) || result.RequeueAfter != wantInterval || attempt.calls != 1 {
			t.Fatalf("incorrect telemetry cadence: %+v %v", result, err)
		}
	}
}

func TestHardwareTelemetryRegistersWithExistingManagerAndRunsWithoutConsumerEngagement(t *testing.T) {
	outputs := make(chan string, 2)
	requests := make(chan string, 32)
	encode := func(text string) string { return base64.StdEncoding.EncodeToString([]byte(text)) }
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		requests <- request.Method + " " + request.URL.Path
		writer.Header().Set("Content-Type", "application/json")
		path := request.URL.Path
		if strings.HasSuffix(path, "/projects/not-a-metal-consumer") {
			_ = json.NewEncoder(writer).Encode(map[string]any{"apiVersion": "resourcemanager.miloapis.com/v1alpha1", "kind": "Project", "metadata": map[string]any{"name": "not-a-metal-consumer", "uid": "project-uid"}})
			return
		}
		if strings.HasSuffix(path, "/devices") {
			_ = json.NewEncoder(writer).Encode(map[string]any{"apiVersion": "fleet.datumapis.com/v1alpha1", "kind": "DeviceList", "items": []any{}})
			return
		}
		if request.Method == http.MethodPost {
			var object map[string]any
			if json.NewDecoder(request.Body).Decode(&object) != nil {
				writer.WriteHeader(400)
				return
			}
			_ = json.NewEncoder(writer).Encode(object)
			outputs <- object["metadata"].(map[string]any)["name"].(string)
			return
		}
		if strings.HasSuffix(path, "/secrets") || strings.HasSuffix(path, "/configmaps") {
			kind := "SecretList"
			if strings.HasSuffix(path, "/configmaps") {
				kind = "ConfigMapList"
			}
			_ = json.NewEncoder(writer).Encode(map[string]any{"apiVersion": "v1", "kind": kind, "items": []any{}})
			return
		}
		name := filepath.Base(path)
		if name == "baseline" || name == "server-tls" || name == "client-tls" {
			data := map[string]string{"tls.crt": encode("synthetic"), "tls.key": encode("synthetic"), "ca.crt": encode("synthetic")}
			if name == "baseline" {
				data = map[string]string{"config.json": encode(`{"targets":{"raw":{"endpoint":"https://raw.example.test"}}}`), "collector.json": encode(`{"receivers":{"otlp":{}},"exporters":{"debug":{}},"service":{"pipelines":{"logs":{"receivers":["otlp"],"exporters":["debug"]}}}}`)}
			}
			_ = json.NewEncoder(writer).Encode(map[string]any{"apiVersion": "v1", "kind": "Secret", "immutable": true, "metadata": map[string]any{"name": name, "uid": name, "resourceVersion": "1"}, "data": data})
			return
		}
		writer.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(writer).Encode(map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "NotFound", "code": 404})
	}))
	defer server.Close()
	manager := &telemetryManager{config: &rest.Config{Host: server.URL}}
	config := telemetryConfig()
	if err := SetupHardwareTelemetry(manager, manager.config, manager.config, &config); err != nil {
		t.Fatal(err)
	}
	if len(manager.runnables) != 1 {
		t.Fatalf("registered %d controllers", len(manager.runnables))
	}
	if leader, ok := manager.runnables[0].(ctrlmanager.LeaderElectionRunnable); !ok || !leader.NeedLeaderElection() {
		t.Fatal("telemetry not using manager leader election")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- manager.runnables[0].Start(ctx) }()
	for range 2 {
		select {
		case <-outputs:
		case err := <-done:
			t.Fatalf("controller stopped before outputs: %v", err)
		case <-time.After(5 * time.Second):
			t.Fatal("initial event did not produce desired outputs")
		}
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	close(requests)
	routed := false
	for request := range requests {
		if strings.Contains(request, "serviceconsumers") || strings.Contains(request, "deployments") || strings.Contains(request, "pods") {
			t.Fatalf("unexpected scope/workload dependency: %s", request)
		}
		if strings.Contains(request, "/projects/not-a-metal-consumer/control-plane/apis/fleet.datumapis.com/v1alpha1/namespaces/inventory/devices") {
			routed = true
		}
	}
	if !routed {
		t.Fatal("inventory did not use explicitly configured independent Project route")
	}
}
