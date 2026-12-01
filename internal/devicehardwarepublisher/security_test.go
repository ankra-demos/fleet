package devicehardwarepublisher

import (
	"context"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"k8s.io/client-go/rest"
)

func TestInventoryRedirectsRejected(t *testing.T) {
	for _, destinationTLS := range []bool{false, true} {
		for _, redirectDevice := range []bool{false, true} {
			config := fixtureConfig()
			var reached atomic.Bool
			destination := httptest.NewUnstartedServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				reached.Store(true)
			}))
			if destinationTLS {
				destination.StartTLS()
			} else {
				destination.Start()
			}
			api := &apiFixture{projectUID: config.ProjectUID, deviceUID: config.Devices[0].UID, revision: "1"}
			origin := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				if redirectDevice && request.URL.Path == "/apis/resourcemanager.miloapis.com/v1alpha1/projects/owner" {
					api.ServeHTTP(writer, request)
					return
				}
				http.Redirect(writer, request, destination.URL, http.StatusFound)
			}))
			ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: origin.Certificate().Raw})
			config.ProjectAuthority = strings.TrimPrefix(origin.URL, "https://")
			reader, err := authorityFromConfig(config, &rest.Config{Host: origin.URL, BearerToken: "synthetic-reader", TLSClientConfig: rest.TLSClientConfig{CAData: ca}})
			if err != nil {
				t.Fatal(err)
			}
			_, err = reader.read(context.Background(), config)
			origin.Close()
			destination.Close()
			if err == nil || reached.Load() {
				t.Fatalf("redirect followed: device=%t tls=%t err=%v", redirectDevice, destinationTLS, err)
			}
		}
	}
}

func TestAllImpersonationFieldsRejected(t *testing.T) {
	for _, field := range []string{"as: user", "as-uid: uid", "as-groups: [group]", "as-user-extra: {key: [value]}"} {
		config := fixtureConfig()
		config.ProjectAuthority = "api.example.invalid"
		config.MiloKubeconfig = filepath.Join(t.TempDir(), "kubeconfig")
		contents := "apiVersion: v1\nkind: Config\nclusters:\n- name: root\n  cluster:\n    server: https://api.example.invalid\ncontexts:\n- name: root\n  context:\n    cluster: root\n    user: reader\ncurrent-context: root\nusers:\n- name: reader\n  user:\n    token: synthetic-reader\n    " + field + "\n"
		if err := os.WriteFile(config.MiloKubeconfig, []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := newAuthority(config); err == nil {
			t.Fatalf("accepted impersonation %s", field)
		}
	}
}

func TestConfigChangeLatchesUntilRestart(t *testing.T) {
	publisher, _, _ := newTestPublisher(t)
	prime(t, publisher)
	if err := os.WriteFile(publisher.configPath, append(append([]byte(nil), publisher.configBytes...), ' '), 0600); err != nil {
		t.Fatal(err)
	}
	if response := scrape(publisher); response.Code != http.StatusServiceUnavailable {
		t.Fatal("changed configuration accepted")
	}
	if err := os.WriteFile(publisher.configPath, publisher.configBytes, 0600); err != nil {
		t.Fatal(err)
	}
	for attempt := 0; attempt < 3; attempt++ {
		if response := scrape(publisher); response.Code != http.StatusServiceUnavailable {
			t.Fatal("restored configuration cleared restart latch")
		}
	}
}

func TestSharedCollectorInstanceWithDistinctDevices(t *testing.T) {
	config := fixtureConfig()
	second := config.Devices[0]
	second.Name = "server-2"
	second.UID = "device-2"
	second.PhysicalID = "asset-2"
	second.TargetID = "collector-2"
	config.Devices = append(config.Devices, second)
	if err := config.Validate(); err != nil {
		t.Fatalf("distinct devices sharing a collector endpoint rejected: %v", err)
	}
	config.Devices[1].UID = config.Devices[0].UID
	if err := config.Validate(); err == nil {
		t.Fatal("duplicate Device UID accepted")
	}
}
