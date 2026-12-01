package hardwaretelemetrycontroller

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	jsonpatch "github.com/evanphx/json-patch/v5"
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
		ProjectResource: "ProjectList", DeviceResource: "DeviceList", secrets: "SecretList", configMaps: "ConfigMapList", deployments: "DeploymentList", pods: "PodList",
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

func sharedDeployment(name string) *unstructured.Unstructured {
	deployment := object("apps/v1", "Deployment", "workers", name, name+"-uid")
	deployment.SetAnnotations(map[string]string{controllerLabel: "test-controller", "operator": "untouched"})
	deployment.SetGeneration(1)
	deployment.Object["spec"] = map[string]any{
		"replicas": int64(1), "strategy": map[string]any{"type": "Recreate"}, "selector": map[string]any{"matchLabels": map[string]any{"app": name}},
		"template": map[string]any{"metadata": map[string]any{"labels": map[string]any{"app": name}, "annotations": map[string]any{"operator": "untouched"}}, "spec": map[string]any{
			"nodeSelector": map[string]any{"site": "synthetic"},
			"containers":   []any{map[string]any{"name": name, "image": "operator-owned:synthetic", "volumeMounts": []any{map[string]any{"name": "generation", "mountPath": "/run/telemetry", "readOnly": true}}}},
			"volumes":      []any{map[string]any{"name": "generation", "secret": map[string]any{"secretName": "baseline", "defaultMode": int64(0440)}}},
		}},
	}
	return deployment
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	config := Config{Authority: "milo.example.test", Scopes: []Scope{{Project: "project-a", Namespaces: []string{"inventory"}}}, PollIntervalSeconds: 1, RefreshIntervalSeconds: 3600, DiscoveryTimeoutSeconds: 10, MaxTargets: 10,
		BaselineSecret: "baseline", SourceDeployment: Workload{Name: "source", Volume: "generation"}, CollectorDeployment: Workload{Name: "collector", Volume: "generation"},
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
	localObjects := []runtime.Object{credential, baseline, sharedDeployment("source"), sharedDeployment("collector")}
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

func (fixture *fixture) rollout(t *testing.T) {
	t.Helper()
	for _, name := range []string{"source", "collector"} {
		update(t, fixture.local.Resource(deployments).Namespace("workers"), name, func(deployment *unstructured.Unstructured) {
			deployment.SetGeneration(deployment.GetGeneration() + 1)
			deployment.Object["status"] = map[string]any{"observedGeneration": deployment.GetGeneration(), "replicas": int64(1), "updatedReplicas": int64(1), "readyReplicas": int64(1), "availableReplicas": int64(1)}
		})
		deployment, _ := fixture.local.Resource(deployments).Namespace("workers").Get(context.Background(), name, metav1.GetOptions{})
		revision, _, _ := unstructured.NestedString(deployment.Object, "spec", "template", "metadata", "annotations", generationAnnotation)
		_ = fixture.local.Resource(pods).Namespace("workers").Delete(context.Background(), name+"-pod", metav1.DeleteOptions{})
		pod := object("v1", "Pod", "workers", name+"-pod", name+"-pod-uid")
		pod.SetLabels(map[string]string{"app": name})
		pod.SetAnnotations(map[string]string{generationAnnotation: revision})
		pod.Object["status"] = map[string]any{"phase": "Running", "conditions": []any{map[string]any{"type": "Ready", "status": "True"}}}
		if _, err := fixture.local.Resource(pods).Namespace("workers").Create(context.Background(), pod, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
}

func (fixture *fixture) reconcile(t *testing.T) {
	t.Helper()
	for attempt := 0; attempt < 15; attempt++ {
		err := fixture.controller.Reconcile(context.Background())
		if err == nil {
			return
		}
		if !errors.Is(err, ErrPending) {
			t.Fatal(err)
		}
		fixture.rollout(t)
	}
	t.Fatal("rollout did not converge")
}

func (fixture *fixture) running(t *testing.T, expected int) {
	t.Helper()
	deployment, err := fixture.local.Resource(deployments).Namespace("workers").Get(context.Background(), "source", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	volumes, _, _ := unstructured.NestedSlice(deployment.Object, "spec", "template", "spec", "volumes")
	name, _, _ := unstructured.NestedString(volumes[0].(map[string]any), "secret", "secretName")
	_, files, err := fixture.controller.secret(context.Background(), name)
	if err != nil {
		t.Fatal(err)
	}
	var config map[string]any
	if json.Unmarshal(files["config.json"], &config) != nil {
		t.Fatal("bad config")
	}
	qualified, _ := config["qualified"].(map[string]any)
	if len(qualified) != expected {
		t.Fatalf("qualified=%d want=%d", len(qualified), expected)
	}
	if !reflect.DeepEqual(config["targets"].(map[string]any)["raw"], map[string]any{"endpoint": "https://raw.example.test", "password": "synthetic-raw"}) {
		t.Fatal("raw target changed")
	}
}

func TestStagedRolloutPreservesWorkloadsAndSurvivesRestart(t *testing.T) {
	fixture := newFixture(t)
	if err := fixture.controller.Reconcile(context.Background()); !errors.Is(err, ErrPending) {
		t.Fatal(err)
	}
	site, _ := fixture.controller.site(context.Background())
	if site.Stage != "collector-raw" || site.Applied != "" {
		t.Fatal("premature applied state")
	}
	fixture.running(t, 0)
	if err := fixture.controller.Reconcile(context.Background()); !errors.Is(err, ErrPending) {
		t.Fatal(err)
	}
	restarted, err := New(fixture.controller.config, fixture.controller.clients, fixture.discover)
	if err != nil {
		t.Fatal(err)
	}
	restarted.now = fixture.controller.now
	fixture.controller = restarted
	fixture.reconcile(t)
	fixture.running(t, 1)
	if fixture.discoveries != 1 {
		t.Fatal("restart rediscovered")
	}
	var patched []string
	for _, action := range fixture.local.Actions() {
		if action.GetResource().Resource == "vmscrapeconfigs" {
			t.Fatal("federation API called")
		}
		if action.GetResource() == deployments && action.GetVerb() == "patch" {
			patched = append(patched, action.(clienttesting.PatchAction).GetName())
		}
		if action.GetResource() == deployments && (action.GetVerb() == "create" || action.GetVerb() == "delete") {
			t.Fatal("workload lifecycle owned")
		}
	}
	if !reflect.DeepEqual(patched, []string{"collector", "source", "collector"}) {
		t.Fatalf("patch order %v", patched)
	}
	for _, name := range []string{"source", "collector"} {
		deployment, _ := fixture.local.Resource(deployments).Namespace("workers").Get(context.Background(), name, metav1.GetOptions{})
		containers, _, _ := unstructured.NestedSlice(deployment.Object, "spec", "template", "spec", "containers")
		if containers[0].(map[string]any)["image"] != "operator-owned:synthetic" || deployment.GetAnnotations()["operator"] != "untouched" {
			t.Fatal("operator fields changed")
		}
	}
	objects, _ := fixture.local.Resource(configMaps).Namespace("workers").List(context.Background(), metav1.ListOptions{})
	for _, object := range objects.Items {
		body, _ := json.Marshal(object.Object)
		if strings.Contains(string(body), "synthetic-password") {
			t.Fatal("plaintext credential in ConfigMap")
		}
	}
}

func TestPreflightBothAndCollision(t *testing.T) {
	for _, scenario := range []string{"unopted", "operator-owned", "rolling", "subpath", "items", "collision"} {
		t.Run(scenario, func(t *testing.T) {
			fixture := newFixture(t)
			if scenario == "collision" {
				inputs, _ := fixture.controller.baseline(context.Background())
				versions, _ := fixture.controller.tlsVersions(context.Background())
				raw, files, _ := fixture.controller.compile(inputs, nil, versions)
				if err := fixture.controller.ensureSecret(context.Background(), raw.Name, fixture.controller.siteKey(), "generation", files); err != nil {
					t.Fatal(err)
				}
				update(t, fixture.local.Resource(secrets).Namespace("workers"), raw.Name, func(secret *unstructured.Unstructured) { secret.SetLabels(nil) })
			} else {
				update(t, fixture.local.Resource(deployments).Namespace("workers"), "source", func(deployment *unstructured.Unstructured) {
					switch scenario {
					case "operator-owned":
						controlling := true
						deployment.SetOwnerReferences([]metav1.OwnerReference{{APIVersion: "opentelemetry.io/v1beta1", Kind: "OpenTelemetryCollector", Name: "operator-collector", UID: "operator-uid", Controller: &controlling}})
					case "unopted":
						deployment.SetAnnotations(nil)
					case "rolling":
						_ = unstructured.SetNestedField(deployment.Object, "RollingUpdate", "spec", "strategy", "type")
					case "subpath":
						containers, _, _ := unstructured.NestedSlice(deployment.Object, "spec", "template", "spec", "containers")
						containers[0].(map[string]any)["volumeMounts"].([]any)[0].(map[string]any)["subPath"] = "config.json"
						_ = unstructured.SetNestedSlice(deployment.Object, containers, "spec", "template", "spec", "containers")
					case "items":
						volumes, _, _ := unstructured.NestedSlice(deployment.Object, "spec", "template", "spec", "volumes")
						volumes[0].(map[string]any)["secret"].(map[string]any)["items"] = []any{}
						_ = unstructured.SetNestedSlice(deployment.Object, volumes, "spec", "template", "spec", "volumes")
					}
				})
			}
			if err := fixture.controller.Reconcile(context.Background()); err == nil {
				t.Fatal("invalid ownership accepted")
			}
			for _, action := range fixture.local.Actions() {
				if action.GetResource() == deployments && action.GetVerb() == "patch" {
					t.Fatal("preflight changed workload")
				}
			}
		})
	}
}

func TestOldPodAndLostPatchResponseRemainPending(t *testing.T) {
	fixture := newFixture(t)
	once := true
	fixture.local.PrependReactor("patch", "deployments", func(action clienttesting.Action) (bool, runtime.Object, error) {
		if once {
			once = false
			return true, nil, errors.New("synthetic timeout")
		}
		return false, nil, nil
	})
	if err := fixture.controller.Reconcile(context.Background()); err == nil {
		t.Fatal("unknown patch succeeded")
	}
	site, _ := fixture.controller.site(context.Background())
	if site.Applied != "" {
		t.Fatal("unknown applied")
	}
	_ = fixture.controller.Reconcile(context.Background())
	fixture.rollout(t)
	old := object("v1", "Pod", "workers", "old-collector", "old-uid")
	old.SetLabels(map[string]string{"app": "collector"})
	old.Object["status"] = map[string]any{"phase": "Running"}
	_, _ = fixture.local.Resource(pods).Namespace("workers").Create(context.Background(), old, metav1.CreateOptions{})
	if err := fixture.controller.Reconcile(context.Background()); !errors.Is(err, ErrPending) {
		t.Fatal(err)
	}
	site, _ = fixture.controller.site(context.Background())
	if site.Stage != "collector-raw" {
		t.Fatal("old pod ignored")
	}
	_ = fixture.local.Resource(pods).Namespace("workers").Delete(context.Background(), old.GetName(), metav1.DeleteOptions{})
	fixture.reconcile(t)
}

func TestRemovalDespiteUnrelatedInventoryFailureAndLedgerQuarantine(t *testing.T) {
	fixture := newFixture(t)
	fixture.reconcile(t)
	states, _ := fixture.controller.states(context.Background())
	var retained *state
	for _, value := range states {
		retained = value
	}
	fixture.controller.config.Scopes = append(fixture.controller.config.Scopes, Scope{Project: "unknown", Namespaces: []string{"inventory"}})
	fixture.root.PrependReactor("get", "projects", func(action clienttesting.Action) (bool, runtime.Object, error) {
		if action.(clienttesting.GetAction).GetName() == "unknown" {
			return true, nil, errors.New("unavailable")
		}
		return false, nil, nil
	})
	_ = fixture.project.Resource(DeviceResource).Namespace("inventory").Delete(context.Background(), "server-a", metav1.DeleteOptions{})
	for attempt := 0; attempt < 10; attempt++ {
		if err := fixture.controller.Reconcile(context.Background()); err == nil {
			t.Fatal("inventory error hidden")
		}
		fixture.rollout(t)
	}
	fixture.running(t, 0)
	states, _ = fixture.controller.states(context.Background())
	if !reflect.DeepEqual(states[stateKey(retained.Device)].Ledger, retained.Ledger) {
		t.Fatal("ledger reset on removal")
	}
	_ = fixture.local.Resource(configMaps).Namespace("workers").Delete(context.Background(), retained.object.GetName(), metav1.DeleteOptions{})
	if err := fixture.controller.Reconcile(context.Background()); !errors.Is(err, ErrLedgerMissing) {
		t.Fatal(err)
	}
}

func TestIdentityChangeDiscoveryFailureWithdrawsAndConcurrency(t *testing.T) {
	fixture := newFixture(t)
	fixture.reconcile(t)
	fixture.discoveryError = true
	update(t, fixture.project.Resource(DeviceResource).Namespace("inventory"), "server-a", func(device *unstructured.Unstructured) {
		_ = unstructured.SetNestedField(device.Object, "https://new-bmc.example.test", "spec", "bmc", "endpoint")
	})
	for attempt := 0; attempt < 10; attempt++ {
		_ = fixture.controller.Reconcile(context.Background())
		fixture.rollout(t)
	}
	fixture.running(t, 0)
	var wait sync.WaitGroup
	for index := 0; index < 5; index++ {
		wait.Add(1)
		go func() { defer wait.Done(); _ = fixture.controller.Reconcile(context.Background()) }()
	}
	wait.Wait()
}

func TestIncompleteInventoryWithholdsNewAndReplacementDiscovery(t *testing.T) {
	for _, scenario := range []string{"new", "endpoint", "uuid"} {
		t.Run(scenario, func(t *testing.T) {
			fixture := newFixture(t)
			if scenario != "new" {
				fixture.reconcile(t)
			}
			before := fixture.discoveries
			fixture.controller.config.Scopes = append(fixture.controller.config.Scopes, Scope{Project: "unavailable", Namespaces: []string{"inventory"}})
			fixture.root.PrependReactor("get", "projects", func(action clienttesting.Action) (bool, runtime.Object, error) {
				if action.(clienttesting.GetAction).GetName() == "unavailable" {
					return true, nil, errors.New("synthetic scope failure")
				}
				return false, nil, nil
			})
			if scenario == "endpoint" {
				update(t, fixture.project.Resource(DeviceResource).Namespace("inventory"), "server-a", func(device *unstructured.Unstructured) {
					_ = unstructured.SetNestedField(device.Object, "https://replacement.example.test", "spec", "bmc", "endpoint")
				})
				update(t, fixture.local.Resource(secrets).Namespace("workers"), "credential", func(secret *unstructured.Unstructured) {
					_ = unstructured.SetNestedField(secret.Object, base64.StdEncoding.EncodeToString([]byte("https://replacement.example.test")), "data", "endpoint")
				})
			}
			if scenario == "uuid" {
				update(t, fixture.project.Resource(DeviceResource).Namespace("inventory"), "server-a", func(device *unstructured.Unstructured) {
					_ = unstructured.SetNestedField(device.Object, "aaaaaaaa-1234-4234-8234-123456789abc", "spec", "identity", "systemUUID")
				})
			}
			for attempt := 0; attempt < 10; attempt++ {
				if err := fixture.controller.Reconcile(context.Background()); err == nil {
					t.Fatal("failed scope hidden")
				}
				fixture.rollout(t)
			}
			if fixture.discoveries != before {
				t.Fatal("partial inventory triggered discovery")
			}
			fixture.running(t, 0)
		})
	}
}

func TestUnavailableInventoryStillWithdrawsChangedCredentials(t *testing.T) {
	for _, scenario := range []string{"unchanged", "deleted", "rotated", "rebound"} {
		t.Run(scenario, func(t *testing.T) {
			fixture := newFixture(t)
			fixture.reconcile(t)
			before := fixture.discoveries
			fixture.project.PrependReactor("list", "devices", func(clienttesting.Action) (bool, runtime.Object, error) {
				return true, nil, errors.New("synthetic inventory failure")
			})
			switch scenario {
			case "deleted":
				if err := fixture.local.Resource(secrets).Namespace("workers").Delete(context.Background(), "credential", metav1.DeleteOptions{}); err != nil {
					t.Fatal(err)
				}
			case "rotated":
				update(t, fixture.local.Resource(secrets).Namespace("workers"), "credential", func(secret *unstructured.Unstructured) {
					_ = unstructured.SetNestedField(secret.Object, base64.StdEncoding.EncodeToString([]byte("rotated-synthetic")), "data", "password")
				})
			case "rebound":
				update(t, fixture.local.Resource(secrets).Namespace("workers"), "credential", func(secret *unstructured.Unstructured) {
					annotations := secret.GetAnnotations()
					annotations[prefix+"device-uid"] = "other-device-uid"
					secret.SetAnnotations(annotations)
				})
			}
			for attempt := 0; attempt < 10; attempt++ {
				if err := fixture.controller.Reconcile(context.Background()); err == nil {
					t.Fatal("inventory failure hidden")
				}
				fixture.rollout(t)
			}
			if fixture.discoveries != before {
				t.Fatal("unavailable inventory triggered replacement discovery")
			}
			expected := 0
			if scenario == "unchanged" {
				expected = 1
			}
			fixture.running(t, expected)
		})
	}
}

func TestLedgerWriteFailureDoesNotPublishNewMapping(t *testing.T) {
	fixture := newFixture(t)
	fixture.local.PrependReactor("create", "configmaps", func(action clienttesting.Action) (bool, runtime.Object, error) {
		object := action.(clienttesting.CreateAction).GetObject().(*unstructured.Unstructured)
		if object.GetLabels()[roleLabel] == "state" {
			return true, nil, errors.New("synthetic persistence failure")
		}
		return false, nil, nil
	})
	if err := fixture.controller.Reconcile(context.Background()); err == nil {
		t.Fatal("mapping persistence failed open")
	}
	for _, action := range fixture.local.Actions() {
		if action.GetResource() == secrets && action.GetVerb() == "create" {
			secret := action.(clienttesting.CreateAction).GetObject().(*unstructured.Unstructured)
			if secret.GetLabels()[roleLabel] == "credential-cache" {
				t.Fatal("effects before ledger")
			}
		}
	}
}

func TestCredentialRotationAndRevocation(t *testing.T) {
	fixture := newFixture(t)
	fixture.reconcile(t)
	states, _ := fixture.controller.states(context.Background())
	var prior *state
	for _, retained := range states {
		prior = retained
	}
	update(t, fixture.local.Resource(secrets).Namespace("workers"), "credential", func(secret *unstructured.Unstructured) {
		_ = unstructured.SetNestedField(secret.Object, base64.StdEncoding.EncodeToString([]byte("rotated-synthetic")), "data", "password")
	})
	fixture.reconcile(t)
	states, _ = fixture.controller.states(context.Background())
	current := states[stateKey(prior.Device)]
	if current.CredentialSecret == prior.CredentialSecret || !reflect.DeepEqual(current.Ledger, prior.Ledger) {
		t.Fatal("credential rotation lost ledger or retained credential")
	}
	_ = fixture.local.Resource(secrets).Namespace("workers").Delete(context.Background(), "credential", metav1.DeleteOptions{})
	fixture.reconcile(t)
	fixture.running(t, 0)
}

func TestCommittedPatchLostResponseRetriesWithoutReplay(t *testing.T) {
	fixture := newFixture(t)
	once := true
	fixture.local.PrependReactor("patch", "deployments", func(action clienttesting.Action) (bool, runtime.Object, error) {
		if !once {
			return false, nil, nil
		}
		once = false
		request := action.(clienttesting.PatchAction)
		current, err := fixture.local.Tracker().Get(deployments, "workers", request.GetName())
		if err != nil {
			t.Fatal(err)
		}
		body, _ := json.Marshal(current)
		patch, err := jsonpatch.DecodePatch(request.GetPatch())
		if err != nil {
			t.Fatal(err)
		}
		body, err = patch.Apply(body)
		if err != nil {
			t.Fatal(err)
		}
		updated := &unstructured.Unstructured{}
		if json.Unmarshal(body, &updated.Object) != nil {
			t.Fatal("invalid patched object")
		}
		if err := fixture.local.Tracker().Update(deployments, updated, "workers"); err != nil {
			t.Fatal(err)
		}
		return true, nil, errors.New("synthetic response lost after commit")
	})
	if err := fixture.controller.Reconcile(context.Background()); err == nil {
		t.Fatal("uncertain patch was success")
	}
	fixture.reconcile(t)
	patches := 0
	for _, action := range fixture.local.Actions() {
		if action.GetResource() == deployments && action.GetVerb() == "patch" {
			patches++
		}
	}
	if patches != 3 {
		t.Fatalf("replayed committed patch: %d", patches)
	}
}

func TestPatchTestsUIDAndResourceVersion(t *testing.T) {
	fixture := newFixture(t)
	fixture.local.PrependReactor("patch", "deployments", func(action clienttesting.Action) (bool, runtime.Object, error) {
		request := action.(clienttesting.PatchAction)
		var operations []map[string]any
		if json.Unmarshal(request.GetPatch(), &operations) != nil || len(operations) != 4 {
			t.Fatal("not a two-field guarded patch")
		}
		if operations[0]["op"] != "test" || operations[0]["path"] != "/metadata/uid" || operations[1]["op"] != "test" || operations[1]["path"] != "/metadata/resourceVersion" {
			t.Fatal("missing identity/version guards")
		}
		current, _ := fixture.local.Tracker().Get(deployments, "workers", request.GetName())
		changed := current.(*unstructured.Unstructured).DeepCopy()
		changed.SetResourceVersion("2")
		body, _ := json.Marshal(changed.Object)
		patch, err := jsonpatch.DecodePatch(request.GetPatch())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := patch.Apply(body); err == nil {
			t.Fatal("concurrent update overwritten")
		}
		return true, nil, errors.New("synthetic resourceVersion conflict")
	})
	if err := fixture.controller.Reconcile(context.Background()); err == nil {
		t.Fatal("conflict hidden")
	}
	site, _ := fixture.controller.site(context.Background())
	if site.Applied != "" || site.Stage != "collector-raw" {
		t.Fatal("conflict advanced site")
	}
}

func TestWorkloadUIDReplacementIsNotAdopted(t *testing.T) {
	fixture := newFixture(t)
	fixture.reconcile(t)
	fixture.local.ClearActions()
	update(t, fixture.local.Resource(deployments).Namespace("workers"), "source", func(object *unstructured.Unstructured) { object.SetUID("replacement-uid") })
	if err := fixture.controller.Reconcile(context.Background()); !errors.Is(err, ErrOwnership) {
		t.Fatal(err)
	}
	for _, action := range fixture.local.Actions() {
		if action.GetResource() == deployments && action.GetVerb() == "patch" {
			t.Fatal("replacement adopted")
		}
	}
}
