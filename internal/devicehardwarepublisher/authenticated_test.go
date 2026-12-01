package devicehardwarepublisher

import (
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestAuthenticatedPublisherRecovery(t *testing.T) {
	config := fixtureConfig()
	fixture := &apiFixture{projectUID: config.ProjectUID, deviceUID: config.Devices[0].UID, revision: "1"}
	var denied atomic.Bool
	var inventoryCalls atomic.Int64
	inventoryServer := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		inventoryCalls.Add(1)
		if request.Header.Get("Authorization") != "Bearer synthetic-inventory-reader" {
			t.Error("inventory request missing reader authentication")
			writer.WriteHeader(http.StatusUnauthorized)
			return
		}
		if denied.Load() {
			http.Error(writer, "private-inventory-error-sentinel", http.StatusForbidden)
			return
		}
		fixture.ServeHTTP(writer, request)
	}))
	defer inventoryServer.Close()
	stamp := time.Now().Add(-time.Second).Truncate(time.Millisecond)
	var sourceFailed atomic.Bool
	var sourceCalls atomic.Int64
	sourceServer := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		sourceCalls.Add(1)
		if request.Header.Get("Authorization") != "" {
			t.Error("inventory credential leaked to source")
		}
		if request.Method != http.MethodGet || request.URL.Path != "/api/v1/query" || len(request.URL.Query()) != 3 || strings.Contains(request.URL.RawQuery, "attacker") {
			t.Error("incoming parameters changed source request")
		}
		if sourceFailed.Load() {
			http.Error(writer, "private-source-error-sentinel", http.StatusBadGateway)
			return
		}
		writer.Write(sourceFixture(config, stamp, nil))
	}))
	defer sourceServer.Close()
	config.PrometheusURL = sourceServer.URL
	config.ProjectAuthority = strings.TrimPrefix(inventoryServer.URL, "https://")
	config.MiloKubeconfig = filepath.Join(t.TempDir(), "kubeconfig")
	certificate := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: inventoryServer.Certificate().Raw})
	kubeconfig := fmt.Sprintf("apiVersion: v1\nkind: Config\nclusters:\n- name: root\n  cluster:\n    server: %s\n    certificate-authority-data: %s\ncontexts:\n- name: root\n  context:\n    cluster: root\n    user: reader\ncurrent-context: root\nusers:\n- name: reader\n  user:\n    token: synthetic-inventory-reader\n", inventoryServer.URL, base64.StdEncoding.EncodeToString(certificate))
	if err := os.WriteFile(config.MiloKubeconfig, []byte(kubeconfig), 0600); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(t.TempDir(), "config.json")
	contents, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, contents, 0600); err != nil {
		t.Fatal(err)
	}
	publisher, err := New(configPath)
	if err != nil {
		t.Fatal(err)
	}
	prime(t, publisher)
	if sourceCalls.Load() != 0 || inventoryCalls.Load() != 2 {
		t.Fatal("priming did not exclusively read Project and Device")
	}
	response := httptest.NewRecorder()
	publisher.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/metrics?query=attacker&target=http://attacker.invalid", nil))
	want := fmt.Sprintf("datum_fleet_device_hardware_fan_speed_rpm{component=\"0\",device=\"server-1\",device_uid=\"device-1\",project_authority=%q,project_uid=\"project-1\",resourcemanager_datumapis_com_project_name=\"owner\",visibility=\"inventory_owner\"} 0 %d\n", config.ProjectAuthority, stamp.UnixMilli())
	want += fmt.Sprintf("datum_fleet_device_hardware_temperature_celsius{component=\"1\",device=\"server-1\",device_uid=\"device-1\",project_authority=%q,project_uid=\"project-1\",resourcemanager_datumapis_com_project_name=\"owner\",visibility=\"inventory_owner\"} -4 %d\n", config.ProjectAuthority, stamp.UnixMilli())
	if response.Code != http.StatusOK || response.Body.String() != want || response.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("unexpected authenticated output: %d %s", response.Code, response.Body.String())
	}
	for _, failure := range []struct {
		name string
		flag *atomic.Bool
	}{{name: "inventory forbidden", flag: &denied}, {name: "source unavailable", flag: &sourceFailed}} {
		t.Run(failure.name, func(t *testing.T) {
			failure.flag.Store(true)
			response := scrape(publisher)
			if response.Code != http.StatusServiceUnavailable || response.Body.String() != "hardware evidence unavailable\n" || publisher.session != "" {
				t.Fatalf("failure leaked data or retained session: %d %s", response.Code, response.Body.String())
			}
			failure.flag.Store(false)
			if response := scrape(publisher); response.Code != http.StatusOK || response.Body.Len() != 0 {
				t.Fatal("recovery reused old publication")
			}
			if response := scrape(publisher); response.Code != http.StatusServiceUnavailable {
				t.Fatal("recovery backfilled the previous session sample")
			}
			prime(t, publisher)
			if response := scrape(publisher); response.Code != http.StatusOK || response.Body.String() != want {
				t.Fatal("fresh observation session did not recover")
			}
		})
	}
	before := inventoryCalls.Load()
	for _, request := range []*http.Request{
		httptest.NewRequest(http.MethodPost, "/metrics", nil),
		httptest.NewRequest(http.MethodGet, "/other", nil),
	} {
		response := httptest.NewRecorder()
		publisher.ServeHTTP(response, request)
		if response.Code != http.StatusMethodNotAllowed && response.Code != http.StatusNotFound {
			t.Fatal("unexpected endpoint accepted")
		}
	}
	if inventoryCalls.Load() != before {
		t.Fatal("invalid endpoint triggered authority reads")
	}
}
