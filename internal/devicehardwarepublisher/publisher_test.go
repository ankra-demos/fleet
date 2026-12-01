package devicehardwarepublisher

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	projection "go.datum.net/fleet/internal/devicehardwaremetrics"
	"k8s.io/client-go/rest"
)

func fixtureConfig() Config {
	return Config{MiloKubeconfig: "/protected/kubeconfig", Project: "owner", ProjectUID: "project-1", ProjectAuthority: "milo-staging", Namespace: "inventory", PrometheusURL: "http://prometheus.invalid", Job: "qualified", Cluster: "central", TimeoutSeconds: 5, MaxSampleAgeSeconds: 120, MaxResponseBytes: 1 << 20, Devices: []DeviceMapping{{Name: "server-1", UID: "device-1", PhysicalID: "asset-1", TargetID: "collector-1", Instance: "internal-target", Revision: "mapping-1", EvidenceRef: "reviewed-evidence-1", QualifiedAt: time.Now().Add(-time.Hour), Sensors: []SensorMapping{{Family: projection.FanFamily, Component: 0, ID: "fan-1", Name: "Fan", Units: "rpm"}, {Family: projection.TemperatureFamily, Component: 1, ID: "temp-1", Name: "Inlet", Units: "celsius", Context: ""}}}}}
}
func sourceFixture(c Config, stamp time.Time, mutate func([]map[string]any)) []byte {
	ts := float64(stamp.UnixMilli()) / 1000
	entries := []map[string]any{}
	for _, v := range []struct{ family, value string }{{"up", "1"}, {successFamily, "1"}, {coverageFamily, "0"}, {startedFamily, fmt.Sprint(ts + 0.001)}, {projection.FanFamily, "0"}, {projection.TemperatureFamily, "-4"}} {
		labels := map[string]string{"__name__": v.family, "job": c.Job, "cluster": c.Cluster, "device_uid": c.Devices[0].UID, "instance": c.Devices[0].Instance, "project_uid": "forged", "visibility": "forged"}
		for _, sensor := range c.Devices[0].Sensors {
			if sensor.Family == v.family {
				labels["id"] = sensor.ID
				labels["name"] = sensor.Name
				labels["units"] = sensor.Units
				if sensor.Family == projection.TemperatureFamily {
					labels["context"] = sensor.Context
				}
			}
		}
		entries = append(entries, map[string]any{"metric": labels, "values": [][]any{{ts, v.value}}})
	}
	if mutate != nil {
		mutate(entries)
	}
	b, _ := json.Marshal(map[string]any{"status": "success", "data": map[string]any{"resultType": "matrix", "result": entries}})
	return b
}
func binding(c Config) projection.Binding {
	return projection.Binding{Device: projection.Device{UID: "device-1", OwnershipID: "session-1", OwnedSince: time.Now().Add(-time.Minute)}, Project: projection.Project{UID: c.ProjectUID, AuthorityID: c.ProjectAuthority}, Mapping: projection.Mapping{ValidSince: c.Devices[0].QualifiedAt}}
}
func TestSourceTimestampsAndMissingness(t *testing.T) {
	c := fixtureConfig()
	stamp := time.Now().Add(-time.Second).Truncate(time.Millisecond)
	tests := []struct {
		name   string
		mutate func([]map[string]any)
		want   int
		fail   bool
	}{
		{name: "partial coverage and real zero", want: 2},
		{name: "missing in latest scrape", want: 1, mutate: func(e []map[string]any) {
			e[4]["values"] = [][]any{{float64(stamp.Add(-time.Second).UnixMilli()) / 1000, "100"}}
		}},
		{name: "failed collection", fail: true, mutate: func(e []map[string]any) { e[1]["values"] = [][]any{{float64(stamp.UnixMilli()) / 1000, "0"}} }},
		{name: "failed exporter scrape", fail: true, mutate: func(e []map[string]any) { e[0]["values"] = [][]any{{float64(stamp.UnixMilli()) / 1000, "0"}} }},
		{name: "new up cannot reuse old success", fail: true, mutate: func(e []map[string]any) {
			e[1]["values"] = [][]any{{float64(stamp.Add(-time.Second).UnixMilli()) / 1000, "1"}}
		}},
		{name: "wrong target", fail: true, mutate: func(e []map[string]any) { e[4]["metric"].(map[string]string)["device_uid"] = "other" }},
		{name: "wrong sensor", fail: true, mutate: func(e []map[string]any) { e[4]["metric"].(map[string]string)["id"] = "other" }},
		{name: "future collection", fail: true, mutate: func(e []map[string]any) {
			e[3]["values"] = [][]any{{float64(stamp.UnixMilli()) / 1000, fmt.Sprint(float64(time.Now().Add(time.Hour).Unix()))}}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				query := r.URL.Query().Get("query")
				if r.URL.Path != "/api/v1/query" || !strings.HasSuffix(query, "[120s]") || !strings.Contains(query, `device_uid="device-1"`) {
					t.Errorf("unsafe query %s", r.URL)
				}
				w.Write(sourceFixture(c, stamp, tt.mutate))
			}))
			defer server.Close()
			c.PrometheusURL = server.URL
			readings, err := readSource(context.Background(), server.Client(), c, c.Devices[0], binding(c), time.Now())
			if (err != nil) != tt.fail {
				t.Fatalf("error=%v", err)
			}
			if tt.fail {
				return
			}
			if len(readings) != tt.want {
				t.Fatalf("got %d readings", len(readings))
			}
			for _, r := range readings {
				if r.ObservedAt.UnixMilli() != stamp.UnixMilli() {
					t.Fatalf("lost stored timestamp %v != %v", r.ObservedAt, stamp)
				}
				if r.ProjectUID != "project-1" {
					t.Fatal("trusted raw project")
				}
			}
		})
	}
}

type apiFixture struct {
	mu                              sync.Mutex
	projectUID, deviceUID, revision string
	deleted, fail, flip             bool
	gets                            []string
}

func (a *apiFixture) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.gets = append(a.gets, r.Method+" "+r.URL.Path)
	if a.fail {
		http.Error(w, "unavailable", 500)
		return
	}
	if r.Method != "GET" {
		http.Error(w, "read only", 403)
		return
	}
	meta := map[string]any{"name": "owner", "uid": a.projectUID, "resourceVersion": "1"}
	kind, version := "Project", "resourcemanager.miloapis.com/v1alpha1"
	switch r.URL.Path {
	case "/apis/resourcemanager.miloapis.com/v1alpha1/projects/owner":
	case "/apis/resourcemanager.miloapis.com/v1alpha1/projects/owner/control-plane/apis/fleet.datumapis.com/v1alpha1/namespaces/inventory/devices/server-1":
		meta = map[string]any{"name": "server-1", "namespace": "inventory", "uid": a.deviceUID, "resourceVersion": a.revision}
		kind, version = "Device", "fleet.datumapis.com/v1alpha1"
		if a.flip {
			a.revision = "2"
		}
	default:
		http.NotFound(w, r)
		return
	}
	if a.deleted {
		meta["deletionTimestamp"] = time.Now().UTC().Format(time.RFC3339)
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"apiVersion": version, "kind": kind, "metadata": meta})
}
func newTestPublisher(t *testing.T) (*Publisher, *apiFixture, *time.Time) {
	t.Helper()
	c := fixtureConfig()
	api := &apiFixture{projectUID: c.ProjectUID, deviceUID: c.Devices[0].UID, revision: "1"}
	server := httptest.NewTLSServer(api)
	t.Cleanup(server.Close)
	c.ProjectAuthority = strings.TrimPrefix(server.URL, "https://")
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	a, err := authorityFromConfig(c, &rest.Config{Host: server.URL, BearerToken: "synthetic-reader", TLSClientConfig: rest.TLSClientConfig{CAData: ca}})
	if err != nil {
		t.Fatal(err)
	}
	stamp := time.Now().Add(-time.Second).Truncate(time.Millisecond)
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(sourceFixture(c, stamp, nil)) }))
	t.Cleanup(source.Close)
	c.PrometheusURL = source.URL
	b, _ := json.Marshal(c)
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, b, 0600); err != nil {
		t.Fatal(err)
	}
	return &Publisher{config: c, configPath: path, configBytes: b, authority: a, http: source.Client()}, api, &stamp
}
func scrape(p *Publisher) *httptest.ResponseRecorder {
	r := httptest.NewRecorder()
	p.ServeHTTP(r, httptest.NewRequest("GET", "/metrics", nil))
	return r
}
func prime(t *testing.T, p *Publisher) {
	t.Helper()
	if r := scrape(p); r.Code != 200 || r.Body.Len() != 0 {
		t.Fatalf("session backfill: %d %s", r.Code, r.Body.String())
	}
	p.since = time.Now().Add(-time.Minute)
}
func TestPublisherAuthenticatedOutputAndLifetime(t *testing.T) {
	for _, change := range []string{"none", "project recreation", "device replacement", "deletion", "api failure", "mid-read revision", "config change"} {
		t.Run(change, func(t *testing.T) {
			p, a, stamp := newTestPublisher(t)
			prime(t, p)
			a.mu.Lock()
			switch change {
			case "project recreation":
				a.projectUID = "project-2"
			case "device replacement":
				a.deviceUID = "device-2"
			case "deletion":
				a.deleted = true
			case "api failure":
				a.fail = true
			case "mid-read revision":
				a.flip = true
			case "config change":
				os.WriteFile(p.configPath, append(p.configBytes, ' '), 0600)
			}
			a.mu.Unlock()
			r := scrape(p)
			if change != "none" {
				if r.Code != 503 || strings.Contains(r.Body.String(), "datum_fleet") {
					t.Fatalf("did not fail closed: %d %s", r.Code, r.Body.String())
				}
				if p.session != "" {
					t.Fatal("failed session retained")
				}
				return
			}
			if r.Code != 200 {
				t.Fatalf("%d %s", r.Code, r.Body.String())
			}
			lines := strings.Split(strings.TrimSpace(r.Body.String()), "\n")
			if len(lines) != 2 {
				t.Fatalf("%s", r.Body.String())
			}
			for _, line := range lines {
				if !strings.HasSuffix(line, fmt.Sprint(stamp.UnixMilli())) || strings.Count(line, "=") != 7 || strings.Contains(line, "forged") || !strings.Contains(line, `visibility="inventory_owner"`) {
					t.Fatalf("bad output %s", line)
				}
			}
			if !strings.Contains(lines[0], "} 0 ") {
				t.Fatal("valid zero lost")
			}
			a.mu.Lock()
			defer a.mu.Unlock()
			for _, path := range a.gets {
				if strings.Contains(path, "allocation") || strings.Contains(path, "custody") || strings.Contains(path, "secrets") {
					t.Fatal(path)
				}
			}
		})
	}
}
func TestSessionDoesNotBackfill(t *testing.T) {
	p, _, _ := newTestPublisher(t)
	r := scrape(p)
	if r.Code != 200 || r.Body.Len() != 0 {
		t.Fatal(r)
	}
	r = scrape(p)
	if r.Code != 503 || strings.Contains(r.Body.String(), "datum_fleet") {
		t.Fatal("old sample accepted")
	}
}
func TestConcurrentScrapes(t *testing.T) {
	p, _, _ := newTestPublisher(t)
	prime(t, p)
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r := scrape(p)
			if r.Code != 200 && r.Code != 503 {
				t.Errorf("status %d", r.Code)
			}
		}()
	}
	wg.Wait()
}
func TestConfigValidation(t *testing.T) {
	c := fixtureConfig()
	b, _ := json.Marshal(c)
	if _, err := ParseConfig(b); err != nil {
		t.Fatal(err)
	}
	for _, modify := range []func(*Config){func(c *Config) { c.PrometheusURL = "http://user:password@host" }, func(c *Config) { c.Devices = append(c.Devices, c.Devices[0]) }, func(c *Config) { c.Devices[0].Sensors = append(c.Devices[0].Sensors, c.Devices[0].Sensors[0]) }, func(c *Config) { c.TimeoutSeconds = 0 }, func(c *Config) { c.MaxResponseBytes = 1 << 30 }, func(c *Config) { c.Devices[0].EvidenceRef = "" }} {
		c := fixtureConfig()
		modify(&c)
		if c.Validate() == nil {
			t.Fatal("invalid config accepted")
		}
	}
	if _, err := ParseConfig(append(b, []byte(` {}`)...)); err == nil {
		t.Fatal("trailing JSON accepted")
	}
	if _, err := ParseConfig([]byte(strings.Replace(string(b), `"project":`, `"unknown":`, 1))); err == nil {
		t.Fatal("unknown field accepted")
	}
}
func TestHTTPBoundsAndRedirect(t *testing.T) {
	c := fixtureConfig()
	targetCalls := 0
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { targetCalls++ }))
	defer target.Close()
	for _, mode := range []string{"redirect", "oversize", "vector", "timeout"} {
		t.Run(mode, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch mode {
				case "redirect":
					http.Redirect(w, r, target.URL, 302)
				case "oversize":
					fmt.Fprint(w, strings.Repeat("x", 2048))
				case "vector":
					fmt.Fprint(w, `{"status":"success","data":{"resultType":"vector","result":[]}}`)
				case "timeout":
					<-r.Context().Done()
				}
			}))
			defer server.Close()
			c.PrometheusURL = server.URL
			c.MaxResponseBytes = 1024
			h := &http.Client{Timeout: 50 * time.Millisecond, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
			if _, err := readSource(context.Background(), h, c, c.Devices[0], binding(c), time.Now()); err == nil {
				t.Fatal("invalid HTTP response accepted")
			}
		})
	}
	if targetCalls != 0 {
		t.Fatal("redirect followed")
	}
}

func TestMalformedAndConflictingSource(t *testing.T) {
	c := fixtureConfig()
	stamp := time.Now().Add(-time.Second).Truncate(time.Millisecond)
	for _, mode := range []string{"duplicate up", "duplicate success", "unordered", "bad pair", "nonmatrix", "new failed after success"} {
		t.Run(mode, func(t *testing.T) {
			var data map[string]any
			json.Unmarshal(sourceFixture(c, stamp, nil), &data)
			body := data["data"].(map[string]any)
			entries := body["result"].([]any)
			switch mode {
			case "duplicate up":
				body["result"] = append(entries[:5], entries[0])
			case "duplicate success":
				body["result"] = append(entries[:5], entries[1])
			case "unordered":
				entries[4].(map[string]any)["values"] = [][]any{{float64(stamp.UnixMilli()) / 1000, "1"}, {float64(stamp.Add(-time.Second).UnixMilli()) / 1000, "1"}}
			case "bad pair":
				entries[4].(map[string]any)["values"] = [][]any{{"not-a-time", "1"}}
			case "nonmatrix":
				body["resultType"] = "vector"
			case "new failed after success":
				entries[1].(map[string]any)["values"] = [][]any{{float64(stamp.Add(-time.Second).UnixMilli()) / 1000, "1"}, {float64(stamp.UnixMilli()) / 1000, "0"}}
			}
			payload, _ := json.Marshal(data)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(payload) }))
			defer server.Close()
			c.PrometheusURL = server.URL
			if _, err := readSource(context.Background(), server.Client(), c, c.Devices[0], binding(c), time.Now()); err == nil {
				t.Fatal("accepted malformed/conflicting evidence")
			}
		})
	}
}
func TestSelectorEscaping(t *testing.T) {
	c := fixtureConfig()
	c.Job = "quoted\"job\\\n"
	c.Cluster = "cluster\"}"
	c.Devices[0].Instance = "target\"\\"
	stamp := time.Now().Add(-time.Second)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query().Get("query")
		if strings.Contains(query, "\n") || !strings.Contains(query, `job="quoted\"job\\\n"`) {
			t.Errorf("unsafe selector %q", query)
		}
		w.Write(sourceFixture(c, stamp, nil))
	}))
	defer server.Close()
	c.PrometheusURL = server.URL
	if _, err := readSource(context.Background(), server.Client(), c, c.Devices[0], binding(c), time.Now()); err != nil {
		t.Fatal(err)
	}
}
func TestAuthorityEndpointBinding(t *testing.T) {
	c := fixtureConfig()
	for _, entry := range []struct {
		host, authority string
		insecure        bool
		wantErr         bool
	}{
		{"https://api.example.invalid", "api.example.invalid", false, false},
		{"https://api.example.invalid", "arbitrary-alias", false, true},
		{"https://api.example.invalid", "api.example.invalid", true, true},
		{"http://api.example.invalid", "api.example.invalid", false, true},
		{"https://api.example.invalid/path", "api.example.invalid", false, true},
	} {
		cfg := fmt.Sprintf("apiVersion: v1\nkind: Config\nclusters:\n- name: root\n  cluster:\n    server: %s\n    insecure-skip-tls-verify: %t\ncontexts:\n- name: root\n  context:\n    cluster: root\n    user: reader\ncurrent-context: root\nusers:\n- name: reader\n  user:\n    token: synthetic-test-token\n", entry.host, entry.insecure)
		c.MiloKubeconfig = filepath.Join(t.TempDir(), "kubeconfig")
		c.ProjectAuthority = entry.authority
		os.WriteFile(c.MiloKubeconfig, []byte(cfg), 0600)
		_, err := newAuthority(c)
		if (err != nil) != entry.wantErr {
			t.Fatalf("%s authority %s: %v", entry.host, entry.authority, err)
		}
	}
}

func TestStaleSourceAndTimestampDiagnostics(t *testing.T) {
	for _, mode := range []string{"stale", "mismatch"} {
		t.Run(mode, func(t *testing.T) {
			c := fixtureConfig()
			stamp := time.Now().Add(-time.Second).Truncate(time.Millisecond)
			if mode == "stale" {
				stamp = stamp.Add(-time.Hour)
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				payload := sourceFixture(c, stamp, func(entries []map[string]any) {
					if mode == "mismatch" {
						entries[2]["values"] = [][]any{{float64(stamp.Add(-time.Second).UnixMilli()) / 1000, "0"}}
					}
				})
				w.Write(payload)
			}))
			defer server.Close()
			c.PrometheusURL = server.URL
			_, err := readSource(context.Background(), server.Client(), c, c.Devices[0], binding(c), time.Now())
			if err == nil {
				t.Fatal("stale/incoherent source accepted")
			}
			if mode == "mismatch" && err != ErrSourceTimestampMismatch {
				t.Fatalf("missing reason: %v", err)
			}
		})
	}
}

func TestPrometheusBaseURL(t *testing.T) {
	for _, suffix := range []string{"/api/v1", "/api/v1/query", "/api/v1/query/", "/select/0/prometheus/api/v1/query", "/select/0/prometheus/api/v1/query_range"} {
		c := fixtureConfig()
		c.PrometheusURL = "http://prometheus.invalid" + suffix
		if err := c.Validate(); err == nil {
			t.Fatalf("accepted API endpoint as base URL: %s", suffix)
		}
	}
	for _, prefix := range []string{"", "/select/0/prometheus", "/select/0/prometheus/"} {
		t.Run(prefix, func(t *testing.T) {
			c := fixtureConfig()
			stamp := time.Now().Add(-time.Second).Truncate(time.Millisecond)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != strings.TrimRight(prefix, "/")+"/api/v1/query" {
					t.Errorf("unexpected query path: %s", r.URL.Path)
				}
				w.Write(sourceFixture(c, stamp, nil))
			}))
			defer server.Close()
			c.PrometheusURL = server.URL + prefix
			if err := c.Validate(); err != nil {
				t.Fatal(err)
			}
			readings, err := readSource(context.Background(), server.Client(), c, c.Devices[0], binding(c), time.Now())
			if err != nil || len(readings) != 2 {
				t.Fatalf("base URL source read: readings=%d err=%v", len(readings), err)
			}
		})
	}
}
