package hardwaretelemetrycontroller

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"go.datum.net/fleet/internal/projectdiscovery"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
	clienttesting "k8s.io/client-go/testing"
)

func TestHTTPRootIdentityAndExactProjectRoute(t *testing.T) {
	fixture := newFixture(t)
	device, err := fixture.project.Resource(DeviceResource).Namespace("inventory").Get(context.Background(), "server-a", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	project, err := fixture.root.Resource(ProjectResource).Get(context.Background(), "project-a", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var failList, emptyList atomic.Bool
	var lock sync.Mutex
	var requests []string
	rootPath := "/apis/resourcemanager.miloapis.com/v1alpha1/projects/project-a"
	devicePath := rootPath + "/control-plane/apis/fleet.datumapis.com/v1alpha1/namespaces/inventory/devices"
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		lock.Lock()
		requests = append(requests, request.Method+" "+request.URL.Path)
		lock.Unlock()
		writer.Header().Set("Content-Type", "application/json")
		if request.Method != http.MethodGet || request.Header.Get("Authorization") != "Bearer synthetic-reader" {
			writer.WriteHeader(http.StatusForbidden)
			return
		}
		switch request.URL.Path {
		case rootPath:
			_ = json.NewEncoder(writer).Encode(project.Object)
		case devicePath:
			if failList.Load() {
				writer.WriteHeader(http.StatusServiceUnavailable)
				_ = json.NewEncoder(writer).Encode(map[string]any{"apiVersion": "v1", "kind": "Status", "status": "Failure", "reason": "ServiceUnavailable", "code": 503})
				return
			}
			items := []any{device.Object}
			if emptyList.Load() {
				items = []any{}
			}
			_ = json.NewEncoder(writer).Encode(map[string]any{"apiVersion": "fleet.datumapis.com/v1alpha1", "kind": "DeviceList", "metadata": map[string]any{"resourceVersion": "3"}, "items": items})
		default:
			writer.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	config := &rest.Config{Host: server.URL, BearerToken: "synthetic-reader"}
	root, err := dynamic.NewForConfig(config)
	if err != nil {
		t.Fatal(err)
	}
	routed, err := projectdiscovery.ProjectRESTConfig(config, "project-a")
	if err != nil {
		t.Fatal(err)
	}
	client, err := dynamic.NewForConfig(routed)
	if err != nil {
		t.Fatal(err)
	}
	fixture.controller.clients.Root = root
	fixture.controller.clients.Project = func(name string) (dynamic.Interface, error) {
		if name != "project-a" {
			t.Fatalf("unexpected project %q", name)
		}
		return client, nil
	}
	fixture.reconcile(t)
	fixture.running(t, 1)
	failList.Store(true)
	if err := fixture.controller.Reconcile(context.Background()); err == nil {
		t.Fatal("503 treated as empty inventory")
	}
	fixture.running(t, 1)
	failList.Store(false)
	emptyList.Store(true)
	fixture.reconcile(t)
	fixture.running(t, 0)
	lock.Lock()
	defer lock.Unlock()
	if len(requests) < 6 || len(requests)%2 != 0 {
		t.Fatalf("expected one root get and one scoped list each cycle, got %v", requests)
	}
	for index, request := range requests {
		want := "GET " + rootPath
		if index%2 == 1 {
			want = "GET " + devicePath
		}
		if request != want {
			t.Fatalf("request %q, want %q", request, want)
		}
	}
}

func TestIncompletePaginationDoesNotRetireExistingTarget(t *testing.T) {
	fixture := newFixture(t)
	fixture.reconcile(t)
	fixture.project.PrependReactor("list", "devices", func(action clienttesting.Action) (bool, runtime.Object, error) {
		options := action.(clienttesting.ListActionImpl).GetListOptions()
		if options.Continue == "" {
			page := &unstructured.UnstructuredList{}
			page.SetAPIVersion("fleet.datumapis.com/v1alpha1")
			page.SetKind("DeviceList")
			page.SetContinue("next")
			return true, page, nil
		}
		return true, nil, safeError("second inventory page")
	})
	if err := fixture.controller.Reconcile(context.Background()); err == nil {
		t.Fatal("partial list accepted")
	}
	fixture.running(t, 1)
}

func TestMissingTLSWithdrawsButUnknownTLSReadPreserves(t *testing.T) {
	for _, missing := range []bool{false, true} {
		t.Run(map[bool]string{false: "unknown", true: "missing"}[missing], func(t *testing.T) {
			fixture := newFixture(t)
			fixture.reconcile(t)
			if missing {
				if err := fixture.local.Resource(secrets).Namespace("workers").Delete(context.Background(), "server-tls", metav1.DeleteOptions{}); err != nil {
					t.Fatal(err)
				}
			} else {
				fixture.local.PrependReactor("get", "secrets", func(action clienttesting.Action) (bool, runtime.Object, error) {
					if action.(clienttesting.GetAction).GetName() == "server-tls" {
						return true, nil, safeError("TLS read")
					}
					return false, nil, nil
				})
			}
			if err := fixture.controller.Reconcile(context.Background()); err == nil {
				t.Fatal("expected incomplete TLS state")
			}
			if missing {
				for attempt := 0; attempt < 10; attempt++ {
					fixture.rollout(t)
					_ = fixture.controller.Reconcile(context.Background())
				}
			}
			want := 1
			if missing {
				want = 0
			}
			fixture.running(t, want)
		})
	}
}

func TestCredentialMustBeExplicitlyDedicatedAndBound(t *testing.T) {
	for _, scenario := range []string{"unlabeled", "wrong-project", "wrong-project-uid", "wrong-device-namespace", "wrong-device-name", "wrong-device-uid", "wrong-endpoint", "invalid-base64"} {
		t.Run(scenario, func(t *testing.T) {
			fixture := newFixture(t)
			update(t, fixture.local.Resource(secrets).Namespace("workers"), "credential", func(secret *unstructured.Unstructured) {
				switch scenario {
				case "unlabeled":
					secret.SetLabels(nil)
				case "wrong-endpoint":
					_ = unstructured.SetNestedField(secret.Object, "d3Jvbmc=", "data", "endpoint")
				case "invalid-base64":
					_ = unstructured.SetNestedField(secret.Object, "%%%", "data", "password")
				default:
					annotations := secret.GetAnnotations()
					annotations[prefix+strings.TrimPrefix(scenario, "wrong-")] = "different"
					secret.SetAnnotations(annotations)
				}
			})
			fixture.reconcile(t)
			fixture.running(t, 0)
			if fixture.discoveries != 0 {
				t.Fatal("non-dedicated credential contacted BMC")
			}
		})
	}
}

func TestUnsetLifecycleUsesInventoryDefault(t *testing.T) {
	fixture := newFixture(t)
	update(t, fixture.project.Resource(DeviceResource).Namespace("inventory"), "server-a", func(device *unstructured.Unstructured) {
		unstructured.RemoveNestedField(device.Object, "spec", "lifecycle")
	})
	fixture.reconcile(t)
	fixture.running(t, 1)
}
