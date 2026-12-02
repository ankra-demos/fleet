package hardwaretelemetrycontroller

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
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
		ProjectResource: "ProjectList", DeviceResource: "DeviceList", secrets: "SecretList", configMaps: "ConfigMapList",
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

func encode(values map[string]string) map[string]any {
	result := map[string]any{}
	for key, value := range values {
		result[key] = base64.StdEncoding.EncodeToString([]byte(value))
	}
	return result
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	config := Config{Authority: "milo.example.test", Scopes: []Scope{{Project: "project-a", Namespaces: []string{"inventory"}}}, ReconcileIntervalSeconds: 1, RefreshIntervalSeconds: 3600, DiscoveryTimeoutSeconds: 10, MaxTargets: 10,
		BaselineSecret: "baseline", DesiredSourceSecret: "source", DesiredCollectorSecret: "collector",
		Render: hardwaretelemetryrender.Config{Namespace: "workers", ControllerID: "test-controller", SourceURL: "https://source.example.test:9349", ServerTLSSecret: "server-tls", ClientTLSSecret: "client-tls", ServerName: "source.example.test", ClientURISAN: "spiffe://example.test/collector", RemoteWriteURL: "https://metrics.example.test/api/v1/write", MaxSampleAgeSeconds: 90}}
	project := object("resourcemanager.miloapis.com/v1alpha1", "Project", "", "project-a", "project-uid")
	device := object("fleet.datumapis.com/v1alpha1", "Device", "inventory", "server-a", "device-uid")
	device.Object["spec"] = map[string]any{"lifecycle": "Active", "identity": map[string]any{"systemUUID": "12345678-1234-4234-8234-123456789abc"}, "bmc": map[string]any{"endpoint": "https://bmc.example.test"}}
	credential := object("v1", "Secret", "workers", "credential", "credential-uid")
	credential.SetLabels(map[string]string{credentialLabel: "true"})
	credential.SetAnnotations(map[string]string{prefix + "project": "project-a", prefix + "project-uid": "project-uid", prefix + "device-namespace": "inventory", prefix + "device-name": "server-a", prefix + "device-uid": "device-uid"})
	credential.Object["data"] = encode(map[string]string{"username": "reader", "password": "synthetic-password", "tlsPublicKeySHA256": strings.Repeat("a", 64), "endpoint": "https://bmc.example.test"})
	baseline := object("v1", "Secret", "workers", "baseline", "baseline-uid")
	baseline.Object["immutable"] = true
	baseline.Object["data"] = encode(map[string]string{"config.json": `{"targets":{"raw":{"endpoint":"https://raw.example.test","password":"synthetic-raw"}},"timeout":20}`, "collector.json": `{"receivers":{"otlp":{}},"exporters":{"debug":{}},"service":{"pipelines":{"logs":{"receivers":["otlp"],"exporters":["debug"]}}}}`, "raw-ca.pem": "synthetic-ca"})
	localObjects := []runtime.Object{credential, baseline}
	for _, name := range []string{"server-tls", "client-tls"} {
		secret := object("v1", "Secret", "workers", name, name+"-uid")
		secret.Object["data"] = encode(map[string]string{"tls.crt": "synthetic", "tls.key": "synthetic", "ca.crt": "synthetic"})
		localObjects = append(localObjects, secret)
	}
	fixture := &fixture{root: newFake(project), project: newFake(device), local: newFake(localObjects...), now: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}
	controller, err := New(config, Clients{Root: fixture.root, Local: fixture.local, Project: func(string) (dynamic.Interface, error) { return fixture.project, nil }}, fixture.discover)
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
	assignment := hardwarequalification.Assignment{Target: device.Target, ProjectAuthority: device.ProjectAuthority, Project: device.Project, ProjectUID: device.ProjectUID, Namespace: device.Namespace, Device: device.Name, DeviceUID: device.UID, PhysicalID: device.SystemUUID, SystemUUID: device.SystemUUID, Endpoint: device.Endpoint, SystemPath: "/redfish/v1/Systems/Self", ChassisPath: "/redfish/v1/Chassis/Self", ThermalPath: "/redfish/v1/Chassis/Self/Thermal", Sensors: []hardwarequalification.SensorMapping{{Family: hardwarequalification.TemperatureFamily, Component: 0, ID: "sensor-one", Name: "CPU", Context: "CPU", Units: "celsius"}}}
	return assignment, ledger, nil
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

func (fixture *fixture) reconcile(t *testing.T) {
	t.Helper()
	if err := fixture.controller.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func (fixture *fixture) output(t *testing.T, name string) map[string]string {
	t.Helper()
	secret, err := fixture.local.Resource(secrets).Namespace("workers").Get(context.Background(), name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	encoded, _, _ := unstructured.NestedStringMap(secret.Object, "data")
	files := map[string]string{}
	for key, value := range encoded {
		body, err := base64.StdEncoding.DecodeString(value)
		if err != nil {
			t.Fatal(err)
		}
		files[key] = string(body)
	}
	return files
}

func (fixture *fixture) running(t *testing.T, count int) {
	t.Helper()
	var config map[string]any
	if err := json.Unmarshal([]byte(fixture.output(t, "source")["config.json"]), &config); err != nil {
		t.Fatal(err)
	}
	qualified, _ := config["qualified"].(map[string]any)
	if len(qualified) != count {
		t.Fatalf("desired targets %d, want %d", len(qualified), count)
	}
}

func TestDesiredOutputsSeparateCredentialsAndDoNotAccumulate(t *testing.T) {
	fixture := newFixture(t)
	fixture.reconcile(t)
	fixture.running(t, 1)
	collector := fixture.output(t, "collector")
	if len(collector) != 1 || collector["collector.json"] == "" || strings.Contains(collector["collector.json"], "synthetic-password") {
		t.Fatal("Collector output crossed source credential boundary")
	}
	if fixture.output(t, "source")["raw-ca.pem"] != "synthetic-ca" {
		t.Fatal("source baseline lost")
	}
	before := fixture.discoveries
	fixture.reconcile(t)
	if fixture.discoveries != before {
		t.Fatal("unchanged inputs rediscovered")
	}
	update(t, fixture.local.Resource(secrets).Namespace("workers"), "credential", func(secret *unstructured.Unstructured) {
		_ = unstructured.SetNestedField(secret.Object, base64.StdEncoding.EncodeToString([]byte("rotated-password")), "data", "password")
	})
	fixture.reconcile(t)
	if body := fixture.output(t, "source")["config.json"]; strings.Contains(body, "synthetic-password") || !strings.Contains(body, "rotated-password") {
		t.Fatal("rotation retained stale credential")
	}
	if err := fixture.local.Resource(secrets).Namespace("workers").Delete(context.Background(), "credential", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	fixture.reconcile(t)
	fixture.running(t, 0)
	if strings.Contains(fixture.output(t, "source")["config.json"], "rotated-password") {
		t.Fatal("revoked credential retained")
	}
	owned, err := fixture.local.Resource(secrets).Namespace("workers").List(context.Background(), metav1.ListOptions{LabelSelector: managedLabel + "=true"})
	if err != nil || len(owned.Items) != 2 {
		t.Fatalf("owned Secret history accumulated: %v %d", err, len(owned.Items))
	}
	for _, action := range fixture.local.Actions() {
		if action.GetResource().Resource == "deployments" || action.GetResource().Resource == "pods" {
			t.Fatal("workload orchestration attempted")
		}
	}
	states, err := fixture.controller.states(context.Background())
	if err != nil || len(states) != 1 {
		t.Fatal("stable ledger not retained")
	}
	for _, retained := range states {
		body, _ := json.Marshal(retained)
		if strings.Contains(string(body), "password") {
			t.Fatal("credential in ConfigMap")
		}
	}
}

func TestPartialInventoryRevokesButDoesNotActivateChangedInput(t *testing.T) {
	for _, scenario := range []string{"revoked", "rotated", "unknown"} {
		t.Run(scenario, func(t *testing.T) {
			fixture := newFixture(t)
			fixture.reconcile(t)
			fixture.project.PrependReactor("list", "devices", func(clienttesting.Action) (bool, runtime.Object, error) { return true, nil, errors.New("unavailable") })
			if scenario == "revoked" {
				if err := fixture.local.Resource(secrets).Namespace("workers").Delete(context.Background(), "credential", metav1.DeleteOptions{}); err != nil {
					t.Fatal(err)
				}
			}
			if scenario == "rotated" {
				update(t, fixture.local.Resource(secrets).Namespace("workers"), "credential", func(secret *unstructured.Unstructured) { secret.SetResourceVersion("2") })
			}
			if err := fixture.controller.Reconcile(context.Background()); err == nil {
				t.Fatal("unknown inventory accepted")
			}
			want := 0
			if scenario == "unknown" {
				want = 1
			}
			fixture.running(t, want)
			if fixture.discoveries != 1 {
				t.Fatal("discovery activated during partial inventory")
			}
		})
	}
}

func TestRemovalAndMissingLedger(t *testing.T) {
	fixture := newFixture(t)
	fixture.reconcile(t)
	if err := fixture.project.Resource(DeviceResource).Namespace("inventory").Delete(context.Background(), "server-a", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	fixture.reconcile(t)
	fixture.running(t, 0)
	states, _ := fixture.controller.states(context.Background())
	for _, retained := range states {
		if err := fixture.local.Resource(configMaps).Namespace("workers").Delete(context.Background(), retained.object.GetName(), metav1.DeleteOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	if err := fixture.controller.Reconcile(context.Background()); !errors.Is(err, ErrLedgerMissing) {
		t.Fatalf("missing stable mappings accepted: %v", err)
	}
}

func TestLegacyOutputsRequireExplicitMigration(t *testing.T) {
	fixture := newFixture(t)
	legacy := object("v1", "Secret", "workers", "legacy", "legacy-uid")
	legacy.SetLabels(fixture.controller.labels("old", "credential-cache"))
	if _, err := fixture.local.Resource(secrets).Namespace("workers").Create(context.Background(), legacy, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := fixture.controller.Reconcile(context.Background()); !errors.Is(err, ErrLegacyOutputs) {
		t.Fatalf("legacy credential copies ignored: %v", err)
	}
	if fixture.discoveries != 0 {
		t.Fatal("discovered before migration")
	}
}

func TestDiscoveryFailureCannotActivateChangedCredentials(t *testing.T) {
	fixture := newFixture(t)
	fixture.reconcile(t)
	fixture.discoveryError = true
	update(t, fixture.local.Resource(secrets).Namespace("workers"), "credential", func(secret *unstructured.Unstructured) { secret.SetResourceVersion("2") })
	if err := fixture.controller.Reconcile(context.Background()); err == nil {
		t.Fatal("discovery failure ignored")
	}
	fixture.running(t, 0)
}

func TestDesiredOutputWriteFailureIsNotSuccessfulWithdrawal(t *testing.T) {
	fixture := newFixture(t)
	fixture.reconcile(t)
	if err := fixture.local.Resource(secrets).Namespace("workers").Delete(context.Background(), "credential", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	fixture.local.PrependReactor("update", "secrets", func(action clienttesting.Action) (bool, runtime.Object, error) {
		if action.(clienttesting.UpdateAction).GetObject().(*unstructured.Unstructured).GetName() == "source" {
			return true, nil, errors.New("write unavailable")
		}
		return false, nil, nil
	})
	if err := fixture.controller.Reconcile(context.Background()); err == nil {
		t.Fatal("failed desired withdrawal reported success")
	}
	source, _ := fixture.local.Resource(secrets).Namespace("workers").Get(context.Background(), "source", metav1.GetOptions{})
	collector, _ := fixture.local.Resource(secrets).Namespace("workers").Get(context.Background(), "collector", metav1.GetOptions{})
	if source.GetAnnotations()[revisionAnnotation] == collector.GetAnnotations()[revisionAnnotation] {
		t.Fatal("partial desired update indistinguishable from matching pair")
	}
	fixture.local.ReactionChain = fixture.local.ReactionChain[1:]
	fixture.reconcile(t)
	fixture.running(t, 0)
	if strings.Contains(fixture.output(t, "source")["config.json"], "synthetic-password") {
		t.Fatal("successful retry retained revoked credential")
	}
}

func TestUnknownCredentialsSuspendAndRecoverWithoutRediscovery(t *testing.T) {
	fixture := newFixture(t)
	fixture.reconcile(t)
	fixture.local.PrependReactor("list", "secrets", func(action clienttesting.Action) (bool, runtime.Object, error) {
		if action.(clienttesting.ListAction).GetListRestrictions().Labels.String() == credentialLabel+"=true" {
			return true, nil, errors.New("read unavailable")
		}
		return false, nil, nil
	})
	if err := fixture.controller.Reconcile(context.Background()); err == nil {
		t.Fatal("unknown credential read accepted")
	}
	fixture.running(t, 0)
	fixture.local.ReactionChain = fixture.local.ReactionChain[1:]
	fixture.reconcile(t)
	fixture.running(t, 1)
	if fixture.discoveries != 1 {
		t.Fatal("uncertainty erased retained discovery")
	}
}

func TestForeignOutputIsNeverAdopted(t *testing.T) {
	fixture := newFixture(t)
	foreign := object("v1", "Secret", "workers", "source", "foreign")
	foreign.Object["data"] = encode(map[string]string{"private": "untouched"})
	if _, err := fixture.local.Resource(secrets).Namespace("workers").Create(context.Background(), foreign, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := fixture.controller.Reconcile(context.Background()); !errors.Is(err, ErrOwnership) {
		t.Fatalf("foreign output accepted: %v", err)
	}
	if fixture.output(t, "source")["private"] != "untouched" {
		t.Fatal("foreign Secret changed")
	}
}
