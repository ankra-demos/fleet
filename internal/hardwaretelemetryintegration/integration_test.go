package hardwaretelemetryintegration

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync/atomic"
	"testing"

	inventoryapi "go.datum.net/fleet/internal/api/inventory/v1alpha1"
	controller "go.datum.net/fleet/internal/hardwaretelemetrycontroller"
	discovery "go.datum.net/fleet/internal/hardwaretelemetrydiscovery"
	render "go.datum.net/fleet/internal/hardwaretelemetryrender"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/dynamic/fake"
)

var (
	secretResource     = schema.GroupVersionResource{Version: "v1", Resource: "secrets"}
	deploymentResource = schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"}
	podResource        = schema.GroupVersionResource{Version: "v1", Resource: "pods"}
)

func TestRegisteredDevicesConfigureExistingSharedPipeline(t *testing.T) {
	ctx := context.Background()
	project := object("resourcemanager.miloapis.com/v1alpha1", "Project", "", "owner", "project-1")
	root := fakeClient(project)
	inventory := fakeClient()
	baseline := object("v1", "Secret", "telemetry", "baseline", "baseline-uid")
	baseline.Object["immutable"] = true
	baseline.Object["data"] = encoded(map[string]string{
		"config.json":    `{"targets":{"operator-raw":{"endpoint":"https://raw.example.invalid","username":"raw","password":"synthetic"}}}`,
		"collector.json": `{"receivers":{"otlp":{"protocols":{"grpc":{}}}},"exporters":{"debug":{}},"service":{"pipelines":{"logs":{"receivers":["otlp"],"exporters":["debug"]}}}}`,
		"raw-ca.pem":     "synthetic baseline trust",
	})
	local := fakeClient(tlsSecret("server-tls"), tlsSecret("client-tls"), baseline, sharedDeployment("source"), sharedDeployment("collector"))
	config := controller.Config{
		Authority: "inventory.example.invalid", Scopes: []controller.Scope{{Project: "owner", Namespaces: []string{"inventory"}}},
		PollIntervalSeconds: 5, RefreshIntervalSeconds: 3600, DiscoveryTimeoutSeconds: 10, MaxTargets: 10,
		BaselineSecret: "baseline", SourceDeployment: controller.Workload{Name: "source", Volume: "generation"},
		CollectorDeployment: controller.Workload{Name: "collector", Volume: "generation"},
		Render: render.Config{
			Namespace: "telemetry", ControllerID: "site-one", GenerationName: "site-hardware",
			SourceURL:       "https://source.example.invalid:9349",
			ServerTLSSecret: "server-tls", ClientTLSSecret: "client-tls", ServerName: "source.example.invalid",
			ClientURISAN: "spiffe://example.invalid/telemetry", RemoteWriteURL: "http://remote-write.telemetry.svc:8429/api/v1/write",
			MaxSampleAgeSeconds: 120,
		},
	}
	newController := func() *controller.Controller {
		t.Helper()
		result, err := controller.New(config, controller.Clients{Root: root, Local: local, Project: func(project string) (dynamic.Interface, error) {
			if project != "owner" {
				return nil, fmt.Errorf("unexpected Project route")
			}
			return inventory, nil
		}}, discovery.Discover)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	reconciler := newController()
	reconcile := func() {
		t.Helper()
		for attempt := 0; attempt < 20; attempt++ {
			err := reconciler.Reconcile(ctx)
			if err == nil {
				return
			}
			if !errors.Is(err, controller.ErrPending) {
				t.Fatal(err)
			}
			completeSharedRollouts(t, ctx, local)
		}
		t.Fatal("shared configuration did not converge")
	}
	assertTargets := func(count int) {
		t.Helper()
		objects, err := local.Resource(deploymentResource).Namespace("telemetry").List(ctx, metav1.ListOptions{})
		if err != nil || len(objects.Items) != 2 {
			t.Fatalf("existing shared workloads changed: %v", err)
		}
		for _, deployment := range objects.Items {
			if string(deployment.GetUID()) != deployment.GetName()+"-uid" {
				t.Fatal("existing workload replaced")
			}
			containers, _, _ := unstructured.NestedSlice(deployment.Object, "spec", "template", "spec", "containers")
			original, _, _ := unstructured.NestedSlice(sharedDeployment(deployment.GetName()).Object, "spec", "template", "spec", "containers")
			if !reflect.DeepEqual(containers, original) {
				t.Fatal("existing container or mount settings changed")
			}
		}
		source := appliedConfiguration(t, ctx, local, "source", "config.json")
		targets := source["targets"].(map[string]any)
		if len(targets) != count+1 || !reflect.DeepEqual(targets["operator-raw"], map[string]any{"endpoint": "https://raw.example.invalid", "username": "raw", "password": "synthetic"}) {
			t.Fatal("wrong target count or altered raw target")
		}
		qualified, _ := source["qualified"].(map[string]any)
		if len(qualified) != count {
			t.Fatalf("qualified target count %d, wanted %d", len(qualified), count)
		}
		collectorConfig := appliedConfiguration(t, ctx, local, "collector", "collector.json")
		receivers := collectorConfig["receivers"].(map[string]any)
		hardware, configured := receivers["prometheus/fleet_hardware"].(map[string]any)
		if configured != (count > 0) {
			t.Fatal("generated receiver presence disagrees with targets")
		}
		if configured {
			jobs := hardware["config"].(map[string]any)["scrape_configs"].([]any)
			if len(jobs) != count {
				t.Fatal("Collector job count disagrees with exporter targets")
			}
			for _, value := range jobs {
				job := value.(map[string]any)
				parameters := job["params"].(map[string]any)
				target := parameters["target"].([]any)[0].(string)
				if qualified[target] == nil || parameters["revision"].([]any)[0] == "" {
					t.Fatal("Collector job has no matching qualified source")
				}
			}
		}
		pipelines := collectorConfig["service"].(map[string]any)["pipelines"].(map[string]any)
		if !reflect.DeepEqual(pipelines["logs"], map[string]any{"receivers": []any{"otlp"}, "exporters": []any{"debug"}}) {
			t.Fatal("unrelated Collector pipeline changed")
		}
		for _, action := range local.Actions() {
			if action.GetResource().Resource == "vmscrapeconfigs" || action.GetResource() == deploymentResource && (action.GetVerb() == "create" || action.GetVerb() == "delete") {
				t.Fatal("controller attempted workload or federation management")
			}
		}
	}
	register := func(name, uuid string) (*unstructured.Unstructured, *atomic.Int32) {
		t.Helper()
		endpoint, pin, requests := redfish(t, uuid)
		typed := &inventoryapi.Device{
			TypeMeta:   metav1.TypeMeta{APIVersion: "fleet.datumapis.com/v1alpha1", Kind: "Device"},
			ObjectMeta: metav1.ObjectMeta{Namespace: "inventory", Name: name, UID: types.UID(name + "-uid"), ResourceVersion: "1"},
			Spec:       inventoryapi.DeviceSpec{Lifecycle: inventoryapi.DeviceActive, Identity: inventoryapi.DeviceIdentity{SystemUUID: uuid, Model: "synthetic"}, BMC: &inventoryapi.BMC{Endpoint: endpoint}},
		}
		body, err := runtime.DefaultUnstructuredConverter.ToUnstructured(typed)
		if err != nil {
			t.Fatal(err)
		}
		device := &unstructured.Unstructured{Object: body}
		created, err := inventory.Resource(controller.DeviceResource).Namespace("inventory").Create(ctx, device, metav1.CreateOptions{})
		if err != nil {
			t.Fatal(err)
		}
		credential := object("v1", "Secret", "telemetry", name+"-credential", name+"-credential-uid")
		credential.SetLabels(map[string]string{"fleet.datumapis.com/telemetry-credential": "true"})
		credential.SetAnnotations(map[string]string{
			"fleet.datumapis.com/project": "owner", "fleet.datumapis.com/project-uid": "project-1",
			"fleet.datumapis.com/device-namespace": "inventory", "fleet.datumapis.com/device-name": name, "fleet.datumapis.com/device-uid": name + "-uid",
		})
		credential.Object["data"] = encoded(map[string]string{"endpoint": endpoint, "username": "synthetic", "password": "synthetic", "tlsPublicKeySHA256": pin})
		if _, err := local.Resource(secretResource).Namespace("telemetry").Create(ctx, credential, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
		return created, requests
	}
	first, firstRequests := register("server-one", "00000000-0000-4000-8000-000000000001")
	reconcile()
	assertTargets(1)
	if firstRequests.Load() == 0 {
		t.Fatal("target configured without real discovery")
	}
	beforeRestart := firstRequests.Load()
	reconciler = newController()
	reconcile()
	assertTargets(1)
	if firstRequests.Load() != beforeRestart {
		t.Fatal("restart lost persisted discovery state")
	}
	_, secondRequests := register("server-two", "00000000-0000-4000-8000-000000000002")
	reconcile()
	assertTargets(2)
	if secondRequests.Load() == 0 {
		t.Fatal("new registration not discovered")
	}
	if err := unstructured.SetNestedField(first.Object, "Retired", "spec", "lifecycle"); err != nil {
		t.Fatal(err)
	}
	if _, err := inventory.Resource(controller.DeviceResource).Namespace("inventory").Update(ctx, first, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	reconcile()
	assertTargets(1)
	if err := inventory.Resource(controller.DeviceResource).Namespace("inventory").Delete(ctx, "server-two", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	reconcile()
	assertTargets(0)
	if firstRequests.Load() != beforeRestart {
		t.Fatal("retirement triggered new hardware reads")
	}
}

func sharedDeployment(name string) *unstructured.Unstructured {
	deployment := object("apps/v1", "Deployment", "telemetry", name, name+"-uid")
	deployment.SetGeneration(1)
	deployment.SetAnnotations(map[string]string{"fleet.datumapis.com/telemetry-controller": "site-one"})
	deployment.Object["spec"] = map[string]any{
		"replicas": int64(1), "strategy": map[string]any{"type": "Recreate"},
		"selector": map[string]any{"matchLabels": map[string]any{"app": name}},
		"template": map[string]any{
			"metadata": map[string]any{"labels": map[string]any{"app": name}},
			"spec": map[string]any{
				"containers": []any{map[string]any{"name": name, "image": "synthetic:unchanged", "volumeMounts": []any{map[string]any{"name": "generation", "mountPath": "/run/telemetry", "readOnly": true}}}},
				"volumes":    []any{map[string]any{"name": "generation", "secret": map[string]any{"secretName": "baseline"}}},
			},
		},
	}
	return deployment
}

func completeSharedRollouts(t *testing.T, ctx context.Context, local *fake.FakeDynamicClient) {
	t.Helper()
	for _, name := range []string{"source", "collector"} {
		deployment, err := local.Resource(deploymentResource).Namespace("telemetry").Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		deployment.Object["status"] = map[string]any{"observedGeneration": deployment.GetGeneration(), "replicas": int64(1), "updatedReplicas": int64(1), "readyReplicas": int64(1), "availableReplicas": int64(1), "unavailableReplicas": int64(0)}
		if _, err := local.Resource(deploymentResource).Namespace("telemetry").UpdateStatus(ctx, deployment, metav1.UpdateOptions{}); err != nil {
			t.Fatal(err)
		}
		annotations, _, _ := unstructured.NestedStringMap(deployment.Object, "spec", "template", "metadata", "annotations")
		pod := object("v1", "Pod", "telemetry", name+"-pod", name+"-pod-uid")
		pod.SetLabels(map[string]string{"app": name})
		pod.SetAnnotations(annotations)
		pod.Object["status"] = map[string]any{"phase": "Running", "conditions": []any{map[string]any{"type": "Ready", "status": "True"}}, "containerStatuses": []any{map[string]any{"name": name, "ready": true}}}
		pod.Object["spec"], _, _ = unstructured.NestedMap(deployment.Object, "spec", "template", "spec")
		if err := local.Tracker().Update(podResource, pod, "telemetry"); err != nil {
			if err := local.Tracker().Create(podResource, pod, "telemetry"); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func appliedConfiguration(t *testing.T, ctx context.Context, local *fake.FakeDynamicClient, workload, filename string) map[string]any {
	t.Helper()
	deployment, err := local.Resource(deploymentResource).Namespace("telemetry").Get(ctx, workload, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	volumes, _, _ := unstructured.NestedSlice(deployment.Object, "spec", "template", "spec", "volumes")
	name := volumes[0].(map[string]any)["secret"].(map[string]any)["secretName"].(string)
	secret, err := local.Resource(secretResource).Namespace("telemetry").Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	data, _, _ := unstructured.NestedStringMap(secret.Object, "data")
	content, err := base64.StdEncoding.DecodeString(data[filename])
	if err != nil {
		t.Fatal(err)
	}
	var result map[string]any
	if err := json.Unmarshal(content, &result); err != nil {
		t.Fatal(err)
	}
	return result
}

func object(apiVersion, kind, namespace, name, uid string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{"apiVersion": apiVersion, "kind": kind, "metadata": map[string]any{"namespace": namespace, "name": name, "uid": uid, "resourceVersion": "1"}}}
}

func encoded(values map[string]string) map[string]any {
	result := map[string]any{}
	for name, value := range values {
		result[name] = base64.StdEncoding.EncodeToString([]byte(value))
	}
	return result
}

func tlsSecret(name string) *unstructured.Unstructured {
	secret := object("v1", "Secret", "telemetry", name, name+"-uid")
	secret.Object["data"] = encoded(map[string]string{"tls.crt": "synthetic", "tls.key": "synthetic", "ca.crt": "synthetic"})
	return secret
}

func fakeClient(objects ...runtime.Object) *fake.FakeDynamicClient {
	return fake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		controller.DeviceResource: "DeviceList", controller.ProjectResource: "ProjectList", secretResource: "SecretList",
		deploymentResource:                      "DeploymentList",
		{Version: "v1", Resource: "configmaps"}: "ConfigMapList", {Version: "v1", Resource: "pods"}: "PodList",
	}, objects...)
}

func redfish(t *testing.T, uuid string) (string, string, *atomic.Int32) {
	t.Helper()
	responses := map[string]string{
		"/redfish/v1/":                     `{"Systems":{"@odata.id":"/redfish/v1/Systems"},"Chassis":{"@odata.id":"/redfish/v1/Chassis"}}`,
		"/redfish/v1/Systems":              `{"Members":[{"@odata.id":"/redfish/v1/Systems/Self"}],"Members@odata.count":1}`,
		"/redfish/v1/Chassis":              `{"Members":[{"@odata.id":"/redfish/v1/Chassis/Self"}],"Members@odata.count":1}`,
		"/redfish/v1/Systems/Self":         `{"UUID":"` + uuid + `","Links":{"Chassis":[{"@odata.id":"/redfish/v1/Chassis/Self"}]}}`,
		"/redfish/v1/Chassis/Self":         `{"Thermal":{"@odata.id":"/redfish/v1/Chassis/Self/Thermal"},"Links":{"ComputerSystems":[{"@odata.id":"/redfish/v1/Systems/Self"}]}}`,
		"/redfish/v1/Chassis/Self/Thermal": `{"Fans":[{"MemberId":"17","Name":"Fan","ReadingUnits":"RPM","Reading":0}],"Temperatures":[{"MemberId":"cpu","Name":"CPU","PhysicalContext":"CPU","ReadingCelsius":-5},{"MemberId":"absent","Name":"Absent","PhysicalContext":"SystemBoard","ReadingCelsius":null,"Status":{"State":"Absent"}}]}`,
	}
	requests := &atomic.Int32{}
	server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		requests.Add(1)
		username, password, ok := request.BasicAuth()
		if request.Method != http.MethodGet || !ok || username != "synthetic" || password != "synthetic" {
			writer.WriteHeader(http.StatusForbidden)
			return
		}
		body, exists := responses[request.URL.Path]
		if !exists {
			writer.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = io.WriteString(writer, body)
	}))
	t.Cleanup(server.Close)
	pin := sha256.Sum256(server.Certificate().RawSubjectPublicKeyInfo)
	return server.URL, hex.EncodeToString(pin[:]), requests
}
