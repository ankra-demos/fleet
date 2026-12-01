package hardwaretelemetrycontroller

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"go.datum.net/fleet/internal/hardwarequalification"
	"go.datum.net/fleet/internal/hardwaretelemetrydiscovery"
	"go.datum.net/fleet/internal/hardwaretelemetryrender"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/dynamic/fake"
	clienttesting "k8s.io/client-go/testing"
)

type fixture struct {
	controller           *Controller
	root, project, local *fake.FakeDynamicClient
	discoveries          int
	discoveryError       bool
	now                  time.Time
}

func newFake(objects ...runtime.Object) *fake.FakeDynamicClient {
	return fake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		ProjectResource: "ProjectList", DeviceResource: "DeviceList", secrets: "SecretList", configMaps: "ConfigMapList", deployments: "DeploymentList", pods: "PodList", federations: "VMScrapeConfigList",
	}, objects...)
}

func object(apiVersion, kind, namespace, name, uid string) *unstructured.Unstructured {
	result := &unstructured.Unstructured{Object: map[string]any{"apiVersion": apiVersion, "kind": kind}}
	result.SetNamespace(namespace)
	result.SetName(name)
	result.SetUID(types.UID(uid))
	result.SetResourceVersion("1")
	return result
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	config := Config{Authority: "milo.example.test", Scopes: []Scope{{Project: "project-a", Namespaces: []string{"inventory"}}}, PollIntervalSeconds: 1, RefreshIntervalSeconds: 3600, DiscoveryTimeoutSeconds: 10, MaxTargets: 10,
		Render: hardwaretelemetryrender.Config{Namespace: "workers", FederationNamespace: "metrics", ControllerID: "test-controller", SourceImage: "source.example.test/source@sha256:" + strings.Repeat("a", 64), CollectorImage: "source.example.test/collector@sha256:" + strings.Repeat("b", 64), ServerTLSSecret: "server-tls", ClientTLSSecret: "client-tls", ServerName: "source.example.test", ClientURISAN: "spiffe://example.test/collector", RemoteWriteURL: "http://metrics.example.test/api/v1/write", FederationTarget: "metrics.example.test:8481", MaxSampleAgeSeconds: 90}}
	project := object("resourcemanager.miloapis.com/v1alpha1", "Project", "", "project-a", "project-uid")
	device := object("fleet.datumapis.com/v1alpha1", "Device", "inventory", "server-a", "device-uid")
	device.Object["spec"] = map[string]any{"lifecycle": "Active", "identity": map[string]any{"systemUUID": "12345678-1234-4234-8234-123456789abc"}, "bmc": map[string]any{"endpoint": "https://bmc.example.test"}}
	credential := object("v1", "Secret", "workers", "credential", "credential-uid")
	credential.SetLabels(map[string]string{credentialLabel: "true"})
	credential.SetAnnotations(map[string]string{prefix + "project": "project-a", prefix + "project-uid": "project-uid", prefix + "device-namespace": "inventory", prefix + "device-name": "server-a", prefix + "device-uid": "device-uid"})
	data := map[string]string{"username": "reader", "password": "synthetic-password", "tlsPublicKeySHA256": strings.Repeat("a", 64), "endpoint": "https://bmc.example.test"}
	for name, value := range data {
		data[name] = base64.StdEncoding.EncodeToString([]byte(value))
	}
	if err := unstructured.SetNestedStringMap(credential.Object, data, "data"); err != nil {
		t.Fatal(err)
	}
	localObjects := []runtime.Object{credential}
	for _, name := range []string{"server-tls", "client-tls"} {
		tls := object("v1", "Secret", "workers", name, name+"-uid")
		tls.Object["data"] = map[string]any{"tls.crt": "c3ludGhldGlj", "tls.key": "c3ludGhldGlj", "ca.crt": "c3ludGhldGlj"}
		localObjects = append(localObjects, tls)
	}
	fixture := &fixture{root: newFake(project), project: newFake(device), local: newFake(localObjects...), now: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}
	controller, err := New(config, Clients{Root: fixture.root, Local: fixture.local, Project: func(name string) (dynamic.Interface, error) {
		if name != "project-a" {
			return nil, errors.New("unexpected project")
		}
		return fixture.project, nil
	}}, fixture.discover)
	if err != nil {
		t.Fatal(err)
	}
	fixture.controller = controller
	controller.now = func() time.Time { return fixture.now }
	return fixture
}

func (fixture *fixture) discover(_ context.Context, device hardwaretelemetrydiscovery.Device, _ hardwaretelemetrydiscovery.Credential, ledger hardwaretelemetrydiscovery.Ledger) (hardwarequalification.Assignment, hardwaretelemetrydiscovery.Ledger, error) {
	fixture.discoveries++
	if fixture.discoveryError {
		return hardwarequalification.Assignment{}, ledger, errors.New("sensitive upstream failure")
	}
	if ledger.Next == nil {
		ledger.Next = map[string]uint32{hardwarequalification.TemperatureFamily: 1}
		ledger.Entries = map[string]uint32{"sensor-one": 0}
	}
	assignment := hardwarequalification.Assignment{Target: device.Target, ProjectAuthority: device.ProjectAuthority, Project: device.Project, ProjectUID: device.ProjectUID, Namespace: device.Namespace, Device: device.Name, DeviceUID: device.UID, PhysicalID: device.SystemUUID, SystemUUID: device.SystemUUID, Endpoint: device.Endpoint, SystemPath: "/redfish/v1/Systems/System.Embedded.1", ChassisPath: "/redfish/v1/Chassis/System.Embedded.1", ThermalPath: "/redfish/v1/Chassis/System.Embedded.1/Thermal", Sensors: []hardwarequalification.SensorMapping{{Family: hardwarequalification.TemperatureFamily, Component: 0, ID: "sensor-one", Name: "CPU", Context: "CPU", Units: "celsius"}}}
	return assignment, ledger, nil
}

func (fixture *fixture) reconcile(t *testing.T) {
	t.Helper()
	if err := fixture.controller.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func (fixture *fixture) count(t *testing.T, resource schema.GroupVersionResource, namespace string) int {
	t.Helper()
	objects, err := fixture.local.Resource(resource).Namespace(namespace).List(context.Background(), metav1.ListOptions{LabelSelector: managedLabel + "=true," + roleLabel + "=worker"})
	if err != nil {
		t.Fatal(err)
	}
	return len(objects.Items)
}

func (fixture *fixture) running(t *testing.T, expected int) {
	t.Helper()
	if got := fixture.count(t, deployments, "workers"); got != expected {
		t.Fatalf("deployments=%d, want %d", got, expected)
	}
	if got := fixture.count(t, federations, "metrics"); got != expected {
		t.Fatalf("federations=%d, want %d", got, expected)
	}
}

func update(t *testing.T, client dynamic.ResourceInterface, name string, mutate func(*unstructured.Unstructured)) {
	t.Helper()
	current, err := client.Get(context.Background(), name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	mutate(current)
	if _, err := client.Update(context.Background(), current, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
}

func TestInitialRestartRefreshAndLedgerOrdering(t *testing.T) {
	fixture := newFixture(t)
	fixture.local.PrependReactor("create", "deployments", func(action clienttesting.Action) (bool, runtime.Object, error) {
		objects, err := fixture.local.Tracker().List(configMaps, schema.GroupVersionKind{Version: "v1", Kind: "ConfigMap"}, "workers")
		if err != nil {
			t.Fatal("workload before durable state", err)
		}
		items := objects.(*unstructured.UnstructuredList).Items
		if len(items) != 1 {
			t.Fatal("workload before retained state")
		}
		for _, item := range items {
			body, _, _ := unstructured.NestedString(item.Object, "data", "state.json")
			var retained state
			if err := json.Unmarshal([]byte(body), &retained); err != nil {
				t.Fatal(err)
			}
			if len(retained.Ledger.Entries) != 1 || len(retained.Resources) != 3 {
				t.Fatal("ledger and exact effects must precede worker")
			}
		}
		return false, nil, nil
	})
	fixture.reconcile(t)
	fixture.running(t, 1)
	if fixture.discoveries != 1 {
		t.Fatal(fixture.discoveries)
	}
	restarted, err := New(fixture.controller.config, fixture.controller.clients, fixture.discover)
	if err != nil {
		t.Fatal(err)
	}
	restarted.now = func() time.Time { return fixture.now }
	fixture.controller = restarted
	fixture.reconcile(t)
	if fixture.discoveries != 1 {
		t.Fatal("restart should reuse persisted discovery")
	}
	fixture.now = fixture.now.Add(2 * time.Hour)
	fixture.reconcile(t)
	if fixture.discoveries != 2 {
		t.Fatal("refresh did not occur")
	}
	fixture.running(t, 1)
	states, _ := fixture.controller.states(context.Background())
	for _, retained := range states {
		if retained.Ledger.Next[hardwarequalification.TemperatureFamily] != 1 {
			t.Fatal("ledger reset")
		}
	}
}

func TestObservedIneligibilityWithdraws(t *testing.T) {
	for _, scenario := range []string{"delete", "retire", "deleting", "uuid", "endpoint", "credential-missing", "credential-deleting", "credential-incomplete", "credential-duplicate", "project-delete", "project-replaced", "scope-removed"} {
		t.Run(scenario, func(t *testing.T) {
			fixture := newFixture(t)
			fixture.reconcile(t)
			devices := fixture.project.Resource(DeviceResource).Namespace("inventory")
			credentials := fixture.local.Resource(secrets).Namespace("workers")
			switch scenario {
			case "delete":
				if err := devices.Delete(context.Background(), "server-a", metav1.DeleteOptions{}); err != nil {
					t.Fatal(err)
				}
			case "retire":
				update(t, devices, "server-a", func(device *unstructured.Unstructured) {
					_ = unstructured.SetNestedField(device.Object, "Retired", "spec", "lifecycle")
				})
			case "deleting":
				update(t, devices, "server-a", func(device *unstructured.Unstructured) { now := metav1.Now(); device.SetDeletionTimestamp(&now) })
			case "uuid":
				update(t, devices, "server-a", func(device *unstructured.Unstructured) {
					_ = unstructured.SetNestedField(device.Object, "NOT-A-UUID", "spec", "identity", "systemUUID")
				})
			case "endpoint":
				update(t, devices, "server-a", func(device *unstructured.Unstructured) {
					_ = unstructured.SetNestedField(device.Object, "https://changed.example.test", "spec", "bmc", "endpoint")
				})
			case "credential-missing":
				if err := credentials.Delete(context.Background(), "credential", metav1.DeleteOptions{}); err != nil {
					t.Fatal(err)
				}
			case "credential-deleting":
				update(t, credentials, "credential", func(secret *unstructured.Unstructured) { now := metav1.Now(); secret.SetDeletionTimestamp(&now) })
			case "credential-incomplete":
				update(t, credentials, "credential", func(secret *unstructured.Unstructured) {
					unstructured.RemoveNestedField(secret.Object, "data", "password")
				})
			case "credential-duplicate":
				duplicate, _ := credentials.Get(context.Background(), "credential", metav1.GetOptions{})
				duplicate.SetName("duplicate")
				duplicate.SetUID("duplicate")
				if _, err := credentials.Create(context.Background(), duplicate, metav1.CreateOptions{}); err != nil {
					t.Fatal(err)
				}
			case "project-delete":
				if err := fixture.root.Resource(ProjectResource).Delete(context.Background(), "project-a", metav1.DeleteOptions{}); err != nil {
					t.Fatal(err)
				}
			case "project-replaced":
				update(t, fixture.root.Resource(ProjectResource), "project-a", func(project *unstructured.Unstructured) { project.SetUID("new-project-uid") })
			case "scope-removed":
				fixture.controller.config.Scopes = []Scope{{Project: "project-a", Namespaces: []string{"other"}}}
			}
			fixture.reconcile(t)
			fixture.running(t, 0)
			if fixture.discoveries != 1 {
				t.Fatal("ineligible target rediscovered")
			}
			states, err := fixture.controller.states(context.Background())
			if err != nil || len(states) != 1 {
				t.Fatal("retained ledger missing", err)
			}
		})
	}
}

func TestUnknownAPIsNeverBecomeEmptyInventory(t *testing.T) {
	for _, scenario := range []string{"root", "device-list", "credential-list"} {
		t.Run(scenario, func(t *testing.T) {
			fixture := newFixture(t)
			fixture.reconcile(t)
			fail := func(clienttesting.Action) (bool, runtime.Object, error) { return true, nil, errors.New("unavailable") }
			switch scenario {
			case "root":
				fixture.root.PrependReactor("get", "projects", fail)
			case "device-list":
				fixture.project.PrependReactor("list", "devices", fail)
			case "credential-list":
				fixture.local.PrependReactor("list", "secrets", fail)
			}
			if err := fixture.controller.Reconcile(context.Background()); err == nil {
				t.Fatal("unknown API state reported success")
			}
			fixture.running(t, 1)
			if fixture.discoveries != 1 {
				t.Fatal("API failure triggered discovery")
			}
		})
	}
}

func TestObservedChangesWithdrawDespiteOtherScopeFailure(t *testing.T) {
	for _, scenario := range []struct {
		name  string
		value string
		path  []string
	}{
		{"retirement", "Retired", []string{"spec", "lifecycle"}},
		{"endpoint", "https://replacement.example.test", []string{"spec", "bmc", "endpoint"}},
		{"system-uuid", "00000000-0000-4000-8000-000000000002", []string{"spec", "identity", "systemUUID"}},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			fixture := newFixture(t)
			fixture.reconcile(t)
			fixture.controller.config.Scopes[0].Namespaces = append(fixture.controller.config.Scopes[0].Namespaces, "unavailable")
			update(t, fixture.project.Resource(DeviceResource).Namespace("inventory"), "server-a", func(device *unstructured.Unstructured) {
				if err := unstructured.SetNestedField(device.Object, scenario.value, scenario.path...); err != nil {
					t.Fatal(err)
				}
			})
			fixture.project.PrependReactor("list", "devices", func(action clienttesting.Action) (bool, runtime.Object, error) {
				if action.GetNamespace() == "unavailable" {
					return true, nil, errors.New("unavailable")
				}
				return false, nil, nil
			})
			if err := fixture.controller.Reconcile(context.Background()); err == nil {
				t.Fatal("expected incomplete snapshot")
			}
			fixture.running(t, 0)
			if fixture.discoveries != 1 {
				t.Fatal("incomplete inventory allowed replacement discovery")
			}
		})
	}
}

func TestRotationWaitsForPodsBeforeDiscoveryOrReplacement(t *testing.T) {
	for _, scenario := range []string{"credential", "tls-version", "renderer"} {
		t.Run(scenario, func(t *testing.T) {
			fixture := newFixture(t)
			fixture.reconcile(t)
			states, _ := fixture.controller.states(context.Background())
			var key string
			for current := range states {
				key = current
			}
			pod := object("v1", "Pod", "workers", "old-worker", "old-pod")
			pod.SetLabels(fixture.controller.labels(key, "worker"))
			if _, err := fixture.local.Resource(pods).Namespace("workers").Create(context.Background(), pod, metav1.CreateOptions{}); err != nil {
				t.Fatal(err)
			}
			switch scenario {
			case "credential":
				update(t, fixture.local.Resource(secrets).Namespace("workers"), "credential", func(secret *unstructured.Unstructured) {
					_ = unstructured.SetNestedField(secret.Object, base64.StdEncoding.EncodeToString([]byte("rotated-secret")), "data", "password")
					secret.SetResourceVersion("2")
				})
			case "tls-version":
				update(t, fixture.local.Resource(secrets).Namespace("workers"), "server-tls", func(secret *unstructured.Unstructured) { secret.SetResourceVersion("2") })
			case "renderer":
				fixture.controller.config.Render.CollectorImage = "source.example.test/collector@sha256:" + strings.Repeat("c", 64)
			}
			if err := fixture.controller.Reconcile(context.Background()); !errors.Is(err, ErrPending) {
				t.Fatalf("expected termination wait, got %v", err)
			}
			fixture.running(t, 0)
			if fixture.discoveries != 1 {
				t.Fatal("discovery before old Pods absent")
			}
			if err := fixture.local.Resource(pods).Namespace("workers").Delete(context.Background(), "old-worker", metav1.DeleteOptions{}); err != nil {
				t.Fatal(err)
			}
			fixture.reconcile(t)
			fixture.running(t, 1)
			if fixture.discoveries != 2 {
				t.Fatal("changed generation not rediscovered")
			}
		})
	}
}

func TestUIDReplacementRequiresNewCredentialBinding(t *testing.T) {
	fixture := newFixture(t)
	fixture.reconcile(t)
	update(t, fixture.project.Resource(DeviceResource).Namespace("inventory"), "server-a", func(device *unstructured.Unstructured) { device.SetUID("successor-device") })
	fixture.reconcile(t)
	fixture.running(t, 0)
	update(t, fixture.local.Resource(secrets).Namespace("workers"), "credential", func(secret *unstructured.Unstructured) {
		annotations := secret.GetAnnotations()
		annotations[prefix+"device-uid"] = "successor-device"
		secret.SetAnnotations(annotations)
	})
	fixture.reconcile(t)
	fixture.running(t, 1)
	states, err := fixture.controller.states(context.Background())
	if err != nil || len(states) != 2 {
		t.Fatal("incarnation states not isolated", err)
	}
}

func TestPartialWritesAndFailureBoundaries(t *testing.T) {
	for _, scenario := range []string{"ledger-write", "federation-create", "deployment-delete", "pod-list", "federation-finalizer"} {
		t.Run(scenario, func(t *testing.T) {
			fixture := newFixture(t)
			failing := true
			switch scenario {
			case "ledger-write":
				fixture.local.PrependReactor("create", "configmaps", func(clienttesting.Action) (bool, runtime.Object, error) {
					if failing {
						return true, nil, errors.New("conflict")
					}
					return false, nil, nil
				})
			case "federation-create":
				fixture.local.PrependReactor("create", "vmscrapeconfigs", func(clienttesting.Action) (bool, runtime.Object, error) {
					if failing {
						return true, nil, errors.New("unavailable")
					}
					return false, nil, nil
				})
			default:
				fixture.reconcile(t)
				update(t, fixture.local.Resource(secrets).Namespace("workers"), "credential", func(secret *unstructured.Unstructured) { secret.SetResourceVersion("2") })
				if scenario == "deployment-delete" {
					fixture.local.PrependReactor("delete", "deployments", func(clienttesting.Action) (bool, runtime.Object, error) {
						if failing {
							return true, nil, errors.New("unavailable")
						}
						return false, nil, nil
					})
				}
				if scenario == "pod-list" {
					fixture.local.PrependReactor("list", "pods", func(clienttesting.Action) (bool, runtime.Object, error) {
						if failing {
							return true, nil, errors.New("unavailable")
						}
						return false, nil, nil
					})
				}
				if scenario == "federation-finalizer" {
					fixture.local.PrependReactor("delete", "vmscrapeconfigs", func(clienttesting.Action) (bool, runtime.Object, error) {
						if failing {
							return true, nil, nil
						}
						return false, nil, nil
					})
				}
			}
			if err := fixture.controller.Reconcile(context.Background()); err == nil {
				t.Fatal("uncertain effect treated as complete")
			}
			if scenario == "ledger-write" {
				fixture.running(t, 0)
			}
			if scenario == "federation-create" && fixture.count(t, federations, "metrics") != 0 {
				t.Fatal("failed federation appears active")
			}
			if scenario == "deployment-delete" && fixture.discoveries != 1 {
				t.Fatal("replacement before predecessor deletion")
			}
			failing = false
			fixture.reconcile(t)
			fixture.running(t, 1)
		})
	}
}

func TestForeignOwnershipNeverMutated(t *testing.T) {
	fixture := newFixture(t)
	fixture.reconcile(t)
	objects, _ := fixture.local.Resource(deployments).Namespace("workers").List(context.Background(), metav1.ListOptions{})
	name := objects.Items[0].GetName()
	update(t, fixture.local.Resource(deployments).Namespace("workers"), name, func(deployment *unstructured.Unstructured) {
		labels := deployment.GetLabels()
		labels[controllerLabel] = "foreign"
		deployment.SetLabels(labels)
	})
	update(t, fixture.project.Resource(DeviceResource).Namespace("inventory"), "server-a", func(device *unstructured.Unstructured) {
		_ = unstructured.SetNestedField(device.Object, "Retired", "spec", "lifecycle")
	})
	if err := fixture.controller.Reconcile(context.Background()); !errors.Is(err, ErrOwnership) {
		t.Fatalf("got %v", err)
	}
	remaining, err := fixture.local.Resource(deployments).Namespace("workers").Get(context.Background(), name, metav1.GetOptions{})
	if err != nil || remaining.GetLabels()[controllerLabel] != "foreign" {
		t.Fatal("foreign Deployment modified", err)
	}
	if fixture.count(t, federations, "metrics") != 0 {
		t.Fatal("owned federation not withdrawn")
	}
}

func TestSecondControllerCannotTakeOverState(t *testing.T) {
	fixture := newFixture(t)
	fixture.reconcile(t)
	fixture.controller.config.Render.ControllerID = "other-controller"
	if err := fixture.controller.Reconcile(context.Background()); err == nil {
		t.Fatal("cross-controller state takeover succeeded")
	}
	objects, _ := fixture.local.Resource(deployments).Namespace("workers").List(context.Background(), metav1.ListOptions{})
	if len(objects.Items) != 1 || objects.Items[0].GetLabels()[controllerLabel] != "test-controller" {
		t.Fatal("original owner changed")
	}
}

func TestMissingStateQuarantinesRatherThanResetsLedger(t *testing.T) {
	fixture := newFixture(t)
	fixture.reconcile(t)
	states, _ := fixture.controller.states(context.Background())
	for _, retained := range states {
		if err := fixture.local.Resource(configMaps).Namespace("workers").Delete(context.Background(), retained.object.GetName(), metav1.DeleteOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	for attempt := 0; attempt < 2; attempt++ {
		if err := fixture.controller.Reconcile(context.Background()); !errors.Is(err, ErrLedgerMissing) {
			t.Fatalf("missing ledger not quarantined: %v", err)
		}
		fixture.running(t, 0)
	}
	if fixture.discoveries != 1 {
		t.Fatal("missing ledger silently reset")
	}
	quarantines, err := fixture.local.Resource(configMaps).Namespace("workers").List(context.Background(), metav1.ListOptions{LabelSelector: roleLabel + "=quarantine"})
	if err != nil || len(quarantines.Items) != 1 {
		t.Fatal("quarantine not retained", err)
	}
}

func TestRefreshFailureKeepsUnchangedAssignmentWithoutLeakingError(t *testing.T) {
	fixture := newFixture(t)
	fixture.reconcile(t)
	fixture.now = fixture.now.Add(2 * time.Hour)
	fixture.discoveryError = true
	err := fixture.controller.Reconcile(context.Background())
	if err == nil || strings.Contains(err.Error(), "sensitive") {
		t.Fatalf("unsafe error: %v", err)
	}
	fixture.running(t, 1)
}

func TestEndpointAndUUIDCollisionRejectBothTargets(t *testing.T) {
	for _, scenario := range []string{"endpoint", "uuid"} {
		t.Run(scenario, func(t *testing.T) {
			fixture := newFixture(t)
			fixture.reconcile(t)
			device, _ := fixture.project.Resource(DeviceResource).Namespace("inventory").Get(context.Background(), "server-a", metav1.GetOptions{})
			device.SetName("server-b")
			device.SetUID("device-b")
			if scenario == "endpoint" {
				_ = unstructured.SetNestedField(device.Object, "22345678-1234-4234-8234-123456789abc", "spec", "identity", "systemUUID")
			} else {
				_ = unstructured.SetNestedField(device.Object, "https://second.example.test", "spec", "bmc", "endpoint")
			}
			if _, err := fixture.project.Resource(DeviceResource).Namespace("inventory").Create(context.Background(), device, metav1.CreateOptions{}); err != nil {
				t.Fatal(err)
			}
			fixture.reconcile(t)
			fixture.running(t, 0)
			if fixture.discoveries != 1 {
				t.Fatal("conflicting targets discovered")
			}
		})
	}
}

func TestDriftRepairUsesTerminationBarrier(t *testing.T) {
	fixture := newFixture(t)
	fixture.reconcile(t)
	objects, _ := fixture.local.Resource(deployments).Namespace("workers").List(context.Background(), metav1.ListOptions{})
	deployment := objects.Items[0]
	update(t, fixture.local.Resource(deployments).Namespace("workers"), deployment.GetName(), func(current *unstructured.Unstructured) {
		_ = unstructured.SetNestedField(current.Object, int64(2), "spec", "replicas")
	})
	pod := object("v1", "Pod", "workers", "survivor", "pod-uid")
	pod.SetLabels(deployment.GetLabels())
	if _, err := fixture.local.Resource(pods).Namespace("workers").Create(context.Background(), pod, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := fixture.controller.Reconcile(context.Background()); !errors.Is(err, ErrPending) {
		t.Fatalf("drift repaired without barrier: %v", err)
	}
	fixture.running(t, 0)
}

func TestConfigRejectsUnboundedOrAmbiguousScopes(t *testing.T) {
	fixture := newFixture(t)
	for index, mutate := range []func(*Config){func(config *Config) { config.Scopes = nil }, func(config *Config) { config.MaxTargets = 0 }, func(config *Config) { config.Scopes[0].Namespaces = []string{""} }, func(config *Config) { config.Render.ControllerID = "" }} {
		t.Run(fmt.Sprint(index), func(t *testing.T) {
			config := fixture.controller.config
			config.Scopes = append([]Scope(nil), config.Scopes...)
			mutate(&config)
			if config.Validate() == nil {
				t.Fatal("invalid config accepted")
			}
		})
	}
}

func TestAPIDefaultsDoNotCauseReplacementButListDriftDoes(t *testing.T) {
	fixture := newFixture(t)
	fixture.reconcile(t)
	objects, _ := fixture.local.Resource(deployments).Namespace("workers").List(context.Background(), metav1.ListOptions{})
	name := objects.Items[0].GetName()
	update(t, fixture.local.Resource(deployments).Namespace("workers"), name, func(current *unstructured.Unstructured) {
		current.SetCreationTimestamp(metav1.NewTime(fixture.now))
		containers, _, _ := unstructured.NestedSlice(current.Object, "spec", "template", "spec", "containers")
		for _, container := range containers {
			container.(map[string]any)["terminationMessagePath"] = "/dev/termination-log"
			container.(map[string]any)["terminationMessagePolicy"] = "File"
		}
		_ = unstructured.SetNestedSlice(current.Object, containers, "spec", "template", "spec", "containers")
		volumes, _, _ := unstructured.NestedSlice(current.Object, "spec", "template", "spec", "volumes")
		for _, volume := range volumes {
			secret, ok := volume.(map[string]any)["secret"].(map[string]any)
			if ok {
				secret["optional"] = false
			}
		}
		_ = unstructured.SetNestedSlice(current.Object, volumes, "spec", "template", "spec", "volumes")
		_ = unstructured.SetNestedField(current.Object, "ClusterFirst", "spec", "template", "spec", "dnsPolicy")
	})
	actionsBefore := len(fixture.local.Actions())
	fixture.reconcile(t)
	for _, action := range fixture.local.Actions()[actionsBefore:] {
		if action.GetVerb() == "delete" {
			t.Fatalf("API defaults triggered deletion: %s", action.GetResource().Resource)
		}
	}
	for _, change := range []string{"image", "extra-container", "volume"} {
		t.Run(change, func(t *testing.T) {
			mutated, _ := fixture.local.Resource(deployments).Namespace("workers").Get(context.Background(), name, metav1.GetOptions{})
			containers, _, _ := unstructured.NestedSlice(mutated.Object, "spec", "template", "spec", "containers")
			volumes, _, _ := unstructured.NestedSlice(mutated.Object, "spec", "template", "spec", "volumes")
			switch change {
			case "image":
				containers[0].(map[string]any)["image"] = "unexpected-image"
			case "extra-container":
				containers = append(containers, map[string]any{"name": "extra"})
			case "volume":
				volumes[0].(map[string]any)["name"] = "wrong-volume"
			}
			original, _ := fixture.local.Resource(deployments).Namespace("workers").Get(context.Background(), name, metav1.GetOptions{})
			_ = unstructured.SetNestedSlice(mutated.Object, containers, "spec", "template", "spec", "containers")
			_ = unstructured.SetNestedSlice(mutated.Object, volumes, "spec", "template", "spec", "volumes")
			if containsDesired(mutated.Object, original.Object) {
				t.Fatal("genuine ordered list drift ignored")
			}
		})
	}
}
