package hardwaretelemetryrender

import (
	"bytes"
	"encoding/json"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"

	"go.datum.net/fleet/internal/hardwareotelconfig"
	"go.datum.net/fleet/internal/hardwarequalification"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/validation"
)

func fixture() (Config, hardwarequalification.Assignment, Credential) {
	return Config{
			Namespace: "fleet-telemetry", FederationNamespace: "datum-system", ControllerID: "synthetic-controller",
			SourceImage:     "example.invalid/source@sha256:" + strings.Repeat("0", 64),
			CollectorImage:  "example.invalid/collector:0.164.0@sha256:" + strings.Repeat("1", 64),
			ServerTLSSecret: "source-server-v1", ClientTLSSecret: "collector-client-v1", ServerName: "source.example.invalid",
			ClientURISAN: "spiffe://telemetry.example.invalid/collector", RemoteWriteURL: "http://remote-write.example.invalid:8429/api/v1/write",
			FederationTarget: "vmselect.example.invalid:8481", MaxSampleAgeSeconds: 60,
		}, hardwarequalification.Assignment{
			Target: "asset-a", ProjectAuthority: "api.example.invalid", Project: "owner", ProjectUID: "project-1",
			Namespace: "inventory", Device: "server-1", DeviceUID: "device-1", PhysicalID: "physical-1",
			SystemUUID: "11111111-2222-3333-4444-555555555555", Endpoint: "https://bmc.example.invalid",
			SystemPath: "/redfish/v1/Systems/Self", ChassisPath: "/redfish/v1/Chassis/Self", ThermalPath: "/redfish/v1/Chassis/Self/Thermal",
			Sensors: []hardwarequalification.SensorMapping{
				{Family: hardwarequalification.FanFamily, Component: 2, ID: "fan-1", Name: "Fan", Units: "rpm"},
				{Family: hardwarequalification.TemperatureFamily, Component: 3, ID: "temp-1", Name: "Inlet", Units: "celsius", Context: "CPU"},
			},
		}, Credential{Username: "synthetic-reader", Password: "synthetic-not-a-secret", SPKISHA256: strings.Repeat("2", 64)}
}

func renderFixture(t *testing.T) (Resources, corev1.Secret, appsv1.Deployment) {
	t.Helper()
	config, assignment, credential := fixture()
	result, err := Render(config, assignment, credential)
	if err != nil {
		t.Fatal(err)
	}
	secret, deployment := typedObjects(t, result)
	return result, secret, deployment
}

func typedObjects(t *testing.T, result Resources) (corev1.Secret, appsv1.Deployment) {
	t.Helper()
	if len(result.Objects) != 3 {
		t.Fatal("expected exactly Secret, Deployment, VMScrapeConfig")
	}
	var secret corev1.Secret
	var deployment appsv1.Deployment
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(result.Objects[0].Object, &secret); err != nil {
		t.Fatal(err)
	}
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(result.Objects[1].Object, &deployment); err != nil {
		t.Fatal(err)
	}
	return secret, deployment
}

func document(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var result map[string]any
	if err := json.Unmarshal(body, &result); err != nil {
		t.Fatal(err)
	}
	return result
}

func TestDeterministicConcurrentRendering(t *testing.T) {
	config, assignment, credential := fixture()
	want, err := Render(config, assignment, credential)
	if err != nil {
		t.Fatal(err)
	}
	original, _ := json.Marshal(assignment)
	var wait sync.WaitGroup
	for index := 0; index < 24; index++ {
		wait.Add(1)
		go func() {
			defer wait.Done()
			got, err := Render(config, assignment, credential)
			if err != nil || !reflect.DeepEqual(want, got) {
				t.Error("render is not deterministic")
			}
		}()
	}
	wait.Wait()
	after, _ := json.Marshal(assignment)
	if !bytes.Equal(original, after) {
		t.Fatal("assignment mutated")
	}
	want.Objects[0].SetLabels(map[string]string{"changed": "true"})
	again, err := Render(config, assignment, credential)
	if err != nil || again.Objects[0].GetLabels()[controllerLabel] != config.ControllerID {
		t.Fatal("render results share mutable state")
	}
}

func TestRevisionBindsEveryConfigAndCredentialField(t *testing.T) {
	config, assignment, credential := fixture()
	baseline, err := Render(config, assignment, credential)
	if err != nil {
		t.Fatal(err)
	}
	changes := map[string]func(*Config, *hardwarequalification.Assignment, *Credential){
		"Namespace": func(config *Config, _ *hardwarequalification.Assignment, _ *Credential) { config.Namespace = "other" },
		"FederationNamespace": func(config *Config, _ *hardwarequalification.Assignment, _ *Credential) {
			config.FederationNamespace = "other"
		},
		"ControllerID": func(config *Config, _ *hardwarequalification.Assignment, _ *Credential) {
			config.ControllerID = "other"
		},
		"SourceImage": func(config *Config, _ *hardwarequalification.Assignment, _ *Credential) {
			config.SourceImage = strings.Replace(config.SourceImage, "sha256:0", "sha256:2", 1)
		},
		"CollectorImage": func(config *Config, _ *hardwarequalification.Assignment, _ *Credential) {
			config.CollectorImage = strings.Replace(config.CollectorImage, "sha256:1", "sha256:2", 1)
		},
		"ServerTLSSecret": func(config *Config, _ *hardwarequalification.Assignment, _ *Credential) {
			config.ServerTLSSecret = "server-v2"
		},
		"ClientTLSSecret": func(config *Config, _ *hardwarequalification.Assignment, _ *Credential) {
			config.ClientTLSSecret = "client-v2"
		},
		"ServerName": func(config *Config, _ *hardwarequalification.Assignment, _ *Credential) {
			config.ServerName = "other.example.invalid"
		},
		"ClientURISAN": func(config *Config, _ *hardwarequalification.Assignment, _ *Credential) {
			config.ClientURISAN += "/other"
		},
		"RemoteWriteURL": func(config *Config, _ *hardwarequalification.Assignment, _ *Credential) {
			config.RemoteWriteURL += "/other"
		},
		"FederationTarget": func(config *Config, _ *hardwarequalification.Assignment, _ *Credential) {
			config.FederationTarget = "other.example.invalid:8481"
		},
		"MaxSampleAgeSeconds": func(config *Config, _ *hardwarequalification.Assignment, _ *Credential) { config.MaxSampleAgeSeconds++ },
		"username": func(_ *Config, _ *hardwarequalification.Assignment, credential *Credential) {
			credential.Username += "2"
		},
		"password": func(_ *Config, _ *hardwarequalification.Assignment, credential *Credential) {
			credential.Password += "2"
		},
		"pin": func(_ *Config, _ *hardwarequalification.Assignment, credential *Credential) {
			credential.SPKISHA256 = strings.Repeat("3", 64)
		},
		"assignment": func(_ *Config, assignment *hardwarequalification.Assignment, _ *Credential) { assignment.Target += "2" },
	}
	configType := reflect.TypeOf(config)
	for index := 0; index < configType.NumField(); index++ {
		if changes[configType.Field(index).Name] == nil {
			t.Fatal("Config field lacks revision test", configType.Field(index).Name)
		}
	}
	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			config, assignment, credential := fixture()
			change(&config, &assignment, &credential)
			got, err := Render(config, assignment, credential)
			if err != nil {
				t.Fatal(err)
			}
			if got.Name != baseline.Name || got.Revision == baseline.Revision || got.Objects[0].GetName() == baseline.Objects[0].GetName() {
				t.Fatal("change did not rotate generation while preserving worker identity")
			}
			_, deployment := typedObjects(t, got)
			if deployment.Spec.Template.Annotations[revisionKey] != got.Revision {
				t.Fatal("pod does not bind changed generation")
			}
		})
	}
}

func TestWorkerIdentityScopes(t *testing.T) {
	seen := map[string]bool{}
	for _, field := range []string{"original", "authority", "projectUID", "deviceUID"} {
		config, assignment, credential := fixture()
		switch field {
		case "authority":
			assignment.ProjectAuthority = "other.example.invalid"
		case "projectUID":
			assignment.ProjectUID = "other-project"
		case "deviceUID":
			assignment.DeviceUID = "other-device"
		}
		result, err := Render(config, assignment, credential)
		if err != nil || seen[result.Name] {
			t.Fatal("identity scope collision", field, err)
		}
		seen[result.Name] = true
	}
	config, assignment, credential := fixture()
	baseline, _ := Render(config, assignment, credential)
	assignment.Project, assignment.Device = "renamed-owner", "renamed-device"
	result, err := Render(config, assignment, credential)
	if err != nil || result.Name != baseline.Name || result.Revision == baseline.Revision {
		t.Fatal("display names must rotate generation, not worker identity")
	}
}

func TestKubernetesSecurityAndGenerationStructure(t *testing.T) {
	result, secret, deployment := renderFixture(t)
	config, _, credential := fixture()
	if secret.Immutable == nil || !*secret.Immutable || secret.Type != corev1.SecretTypeOpaque || len(secret.Data) != 3 || len(secret.StringData) != 0 || secret.Name != result.Name+"-"+result.Revision {
		t.Fatal("configuration must be one immutable complete generation Secret")
	}
	if len(validation.IsDNS1123Subdomain(secret.Name)) != 0 || len(validation.IsDNS1123Label(result.Name)) != 0 || !regexp.MustCompile(`^[a-f0-9]{64}$`).MatchString(result.Revision) {
		t.Fatal("invalid generated identity")
	}
	for index, kind := range []string{"Secret", "Deployment", "VMScrapeConfig"} {
		object := result.Objects[index]
		if object.GetKind() != kind || object.GetLabels()[controllerLabel] != config.ControllerID || object.GetLabels()[workerLabel] != result.Name || object.GetAnnotations()[revisionKey] != result.Revision {
			t.Fatal("unowned or incorrectly typed resource", kind)
		}
		expectedNamespace := config.Namespace
		if kind == "VMScrapeConfig" {
			expectedNamespace = config.FederationNamespace
		}
		if object.GetNamespace() != expectedNamespace {
			t.Fatal("wrong namespace", kind)
		}
		if !reflect.DeepEqual(object, object.DeepCopy()) {
			t.Fatal("invalid unstructured JSON representation")
		}
	}
	if deployment.APIVersion != "apps/v1" || secret.APIVersion != "v1" || result.Objects[2].GetAPIVersion() != "operator.victoriametrics.com/v1beta1" {
		t.Fatal("wrong Kubernetes API versions")
	}
	if *deployment.Spec.Replicas != 1 || deployment.Spec.Strategy.Type != appsv1.RecreateDeploymentStrategyType || !reflect.DeepEqual(deployment.Spec.Selector.MatchLabels, deployment.Spec.Template.Labels) || len(deployment.Spec.Selector.MatchLabels) != 2 {
		t.Fatal("worker must be an exclusively selected Recreate singleton")
	}
	pod := deployment.Spec.Template.Spec
	if pod.AutomountServiceAccountToken == nil || *pod.AutomountServiceAccountToken || pod.HostNetwork || pod.HostPID || pod.HostIPC || len(pod.InitContainers) != 0 || len(pod.Containers) != 2 {
		t.Fatal("unexpected pod privilege or service account credential")
	}
	security := pod.SecurityContext
	if !*security.RunAsNonRoot || *security.RunAsUser != 65532 || *security.RunAsGroup != 65532 || *security.FSGroup != 65532 || security.SeccompProfile.Type != corev1.SeccompProfileTypeRuntimeDefault {
		t.Fatal("missing pod security context")
	}
	wantKeys := map[string][]string{"source-config": {"config.json", "assignment.json"}, "collector-config": {"collector.json"}, "server-tls": {"ca.crt", "tls.crt", "tls.key"}, "client-tls": {"ca.crt", "tls.crt", "tls.key"}}
	if len(pod.Volumes) != len(wantKeys) {
		t.Fatal("unexpected volumes")
	}
	for _, volume := range pod.Volumes {
		if volume.Secret == nil || *volume.Secret.DefaultMode != 0440 || *volume.Secret.Optional {
			t.Fatal("only restricted mandatory Secret projections allowed")
		}
		wantName := secret.Name
		if volume.Name == "server-tls" {
			wantName = config.ServerTLSSecret
		}
		if volume.Name == "client-tls" {
			wantName = config.ClientTLSSecret
		}
		if volume.Secret.SecretName != wantName {
			t.Fatal("mixed generation or TLS identity")
		}
		var keys []string
		for _, item := range volume.Secret.Items {
			if item.Key != item.Path || strings.Contains(item.Path, "/") {
				t.Fatal("unexpected projection path")
			}
			keys = append(keys, item.Key)
		}
		if !reflect.DeepEqual(keys, wantKeys[volume.Name]) {
			t.Fatal("incomplete generation or excessive TLS key projection")
		}
	}
	for index, container := range pod.Containers {
		security := container.SecurityContext
		if !*security.RunAsNonRoot || *security.RunAsUser != 65532 || *security.RunAsGroup != 65532 || *security.AllowPrivilegeEscalation || !*security.ReadOnlyRootFilesystem || !reflect.DeepEqual(security.Capabilities.Drop, []corev1.Capability{"ALL"}) || security.SeccompProfile.Type != corev1.SeccompProfileTypeRuntimeDefault {
			t.Fatal("missing container isolation")
		}
		if len(container.Env) != 0 || len(container.EnvFrom) != 0 || len(container.Ports) != 0 || len(container.VolumeMounts) != 2 || len(container.Command) != 0 {
			t.Fatal("unexpected credential, port, mount, or entrypoint override")
		}
		for _, mount := range container.VolumeMounts {
			if !mount.ReadOnly || mount.SubPath != "" || mount.SubPathExpr != "" {
				t.Fatal("configuration must use complete read-only directory projections")
			}
		}
		if index == 0 {
			if container.Image != config.SourceImage || !reflect.DeepEqual(container.Args, []string{"--config=/run/telemetry/config.json", "--listen=127.0.0.1:9348", "--timeout=45s"}) || container.VolumeMounts[1].Name != "server-tls" {
				t.Fatal("wrong source invocation")
			}
		} else if container.Image != config.CollectorImage || !reflect.DeepEqual(container.Args, []string{"--config=/run/collector/collector.json"}) || container.VolumeMounts[1].Name != "client-tls" {
			t.Fatal("wrong Collector invocation")
		}
	}
	public, _ := json.Marshal(result.Objects[1:])
	if bytes.Contains(public, []byte(credential.Password)) || bytes.Contains(public, []byte(credential.Username)) {
		t.Fatal("credentials escaped their Secret")
	}
	for _, forbidden := range []string{"ca.key", "kubeconfig", "signing", "serviceAccountToken", "ConfigMap", "OpenTelemetryCollector"} {
		if bytes.Contains(public, []byte(forbidden)) {
			t.Fatal("unexpected secret or resource dependency", forbidden)
		}
	}
}

func TestSourceSchemaAndOpaqueCredentialEncoding(t *testing.T) {
	config, assignment, credential := fixture()
	credential.Username = "synthetic-\"reader\\${USER}\n雪"
	credential.Password = "synthetic-\"password\\${env:SECRET}\n\x00雪"
	result, err := Render(config, assignment, credential)
	if err != nil {
		t.Fatal(err)
	}
	secret, _ := typedObjects(t, result)
	type target struct {
		Endpoint          string `json:"endpoint"`
		Username          string `json:"username"`
		Password          string `json:"password"`
		SPKISHA256        string `json:"spki_sha256"`
		ReadOnlyQualified bool   `json:"read_only_qualified"`
		SystemPath        string `json:"system_path"`
		ChassisPath       string `json:"chassis_path"`
	}
	var source struct {
		Targets   map[string]target `json:"targets"`
		Qualified map[string]struct {
			AssignmentFile      string `json:"assignment_file"`
			MaxSampleAgeSeconds int    `json:"max_sample_age_seconds"`
		} `json:"qualified"`
		Listener struct {
			Listen          string `json:"listen"`
			CertificateFile string `json:"certificate_file"`
			KeyFile         string `json:"key_file"`
			ClientCAFile    string `json:"client_ca_file"`
			ClientURISAN    string `json:"client_uri_san"`
		} `json:"qualified_listener"`
	}
	decoder := json.NewDecoder(bytes.NewReader(secret.Data["config.json"]))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&source); err != nil {
		t.Fatal(err)
	}
	got := source.Targets[assignment.Target]
	if len(source.Targets) != 1 || len(source.Qualified) != 1 || got.Username != credential.Username || got.Password != credential.Password || got.SPKISHA256 != credential.SPKISHA256 || !got.ReadOnlyQualified || got.Endpoint != assignment.Endpoint || got.SystemPath != assignment.SystemPath || got.ChassisPath != assignment.ChassisPath {
		t.Fatal("source schema or opaque credentials changed")
	}
	qualified := source.Qualified[assignment.Target]
	if qualified.AssignmentFile != "/run/telemetry/assignment.json" || qualified.MaxSampleAgeSeconds != config.MaxSampleAgeSeconds {
		t.Fatal("wrong qualified source assignment")
	}
	if source.Listener.Listen != "127.0.0.1:9349" || source.Listener.CertificateFile != "/run/telemetry-server/tls.crt" || source.Listener.KeyFile != "/run/telemetry-server/tls.key" || source.Listener.ClientCAFile != "/run/telemetry-server/ca.crt" || source.Listener.ClientURISAN != config.ClientURISAN {
		t.Fatal("incorrect mTLS listener schema")
	}
	var decoded hardwarequalification.Assignment
	if json.Unmarshal(secret.Data["assignment.json"], &decoded) != nil || !reflect.DeepEqual(decoded, assignment) {
		t.Fatal("assignment must be exact, including raw temperature context")
	}
	if bytes.Contains(secret.Data["collector.json"], []byte("synthetic-")) {
		t.Fatal("Collector configuration contains BMC credentials")
	}
}

func TestCompilerCompositionAndTemperatureNormalization(t *testing.T) {
	config, assignment, _ := fixture()
	_, secret, _ := renderFixture(t)
	expected, err := hardwareotelconfig.CompileAssignmentMTLS(assignment, "https://127.0.0.1:9349", hardwareotelconfig.MTLS{CAFile: "/run/telemetry-client/ca.crt", CertFile: "/run/telemetry-client/tls.crt", KeyFile: "/run/telemetry-client/tls.key", ServerName: config.ServerName})
	if err != nil {
		t.Fatal(err)
	}
	collector := document(t, secret.Data["collector.json"])
	if !reflect.DeepEqual(collector["receivers"], document(t, expected)["receivers"]) {
		t.Fatal("receiver differs from exact assignment mTLS compiler")
	}
	receiver := collector["receivers"].(map[string]any)["prometheus/fleet_hardware_candidate"].(map[string]any)
	job := receiver["config"].(map[string]any)["scrape_configs"].([]any)[0].(map[string]any)
	if job["scheme"] != "https" || job["metrics_path"] != "/scrape/qualified" || job["follow_redirects"] != false || job["honor_timestamps"] != true || job["honor_labels"] != false {
		t.Fatal("unsafe receiver")
	}
	params := job["params"].(map[string]any)
	if params["revision"].([]any)[0] != assignment.Revision() || params["target"].([]any)[0] != assignment.Target {
		t.Fatal("assignment generation mismatch")
	}
	if target := job["static_configs"].([]any)[0].(map[string]any)["targets"].([]any)[0]; target != "127.0.0.1:9349" {
		t.Fatal("receiver not loopback")
	}
	rules := job["metric_relabel_configs"].([]any)
	labels := map[string]string{"__name__": hardwarequalification.TemperatureFamily, "id": "temp-1", "name": "Inlet", "units": "celsius", "context": "cpu", "hostname": "untrusted", "rack": "untrusted", "component": "999", "project_uid": "untrusted"}
	got := applyRelabel(t, rules, labels, "source_labels", "target_label")
	if len(got) != 8 || got["component"] != "3" || got["__name__"] != "datum_fleet_device_hardware_temperature_celsius" || got["project_uid"] != assignment.ProjectUID || got["hostname"] != "" || got["rack"] != "" {
		t.Fatal("temperature normalization or seven-label boundary failed", got)
	}
	labels["context"] = "CPU"
	if applyRelabel(t, rules, labels, "source_labels", "target_label") != nil {
		t.Fatal("raw case accepted instead of exact upstream emission")
	}
	if len(collector) != 4 {
		t.Fatal("unexpected stock Collector configuration sections")
	}
	exporter := collector["exporters"].(map[string]any)["prometheusremotewrite"].(map[string]any)
	if exporter["endpoint"] != config.RemoteWriteURL || exporter["translation_strategy"] != "UnderscoreEscapingWithoutSuffixes" || exporter["disable_scope_info"] != true || exporter["send_metadata"] != false || exporter["timeout"] != "2s" {
		t.Fatal("remote-write behavior differs from proven staging runtime")
	}
	for _, disabled := range []string{"target_info", "resource_to_telemetry_conversion", "remote_write_queue", "retry_on_failure"} {
		if exporter[disabled].(map[string]any)["enabled"] != false {
			t.Fatal("unexpected exporter behavior", disabled)
		}
	}
	processors := collector["processors"].(map[string]any)
	if len(processors) != 2 || processors["filter/output"].(map[string]any)["error_mode"] != "propagate" || processors["transform/cleanup"].(map[string]any)["error_mode"] != "propagate" {
		t.Fatal("processing must fail closed")
	}
	conditions := processors["filter/output"].(map[string]any)["metric_conditions"].([]any)
	if !reflect.DeepEqual(conditions, []any{`metric.name != "datum_fleet_device_hardware_fan_speed_rpm" and metric.name != "datum_fleet_device_hardware_temperature_celsius"`, `metric.name == "datum_fleet_device_hardware_fan_speed_rpm" and datapoint.value_double < 0`, `datapoint.value_double != datapoint.value_double`, `datapoint.value_double == Double("+Inf") or datapoint.value_double == Double("-Inf")`}) {
		t.Fatal("missing two-family/nonfinite/negative-fan filters")
	}
	if !reflect.DeepEqual(processors["transform/cleanup"].(map[string]any)["metric_statements"], []any{`keep_keys(resource.attributes, [])`, `keep_keys(scope.attributes, [])`, `set(scope.name, "")`, `set(scope.version, "")`}) {
		t.Fatal("missing resource/scope cleanup")
	}
	service := collector["service"].(map[string]any)
	if service["telemetry"].(map[string]any)["metrics"].(map[string]any)["level"] != "none" {
		t.Fatal("unexpected telemetry listener")
	}
	pipeline := service["pipelines"].(map[string]any)["metrics"].(map[string]any)
	if !reflect.DeepEqual(pipeline["receivers"], []any{"prometheus/fleet_hardware_candidate"}) || !reflect.DeepEqual(pipeline["processors"], []any{"filter/output", "transform/cleanup"}) || !reflect.DeepEqual(pipeline["exporters"], []any{"prometheusremotewrite"}) {
		t.Fatal("incorrect pipeline wiring")
	}
}

func applyRelabel(t *testing.T, rules []any, incoming map[string]string, sourceKey, targetKey string) map[string]string {
	t.Helper()
	labels := map[string]string{}
	for key, value := range incoming {
		labels[key] = value
	}
	for _, item := range rules {
		rule := item.(map[string]any)
		pattern, _ := rule["regex"].(string)
		if pattern == "" {
			pattern = "(.*)"
		}
		expression := regexp.MustCompile("^(?:" + pattern + ")$")
		var values []string
		if sources, ok := rule[sourceKey].([]any); ok {
			for _, source := range sources {
				values = append(values, labels[source.(string)])
			}
		}
		input := strings.Join(values, ";")
		switch rule["action"] {
		case "keep":
			if !expression.MatchString(input) {
				return nil
			}
		case "replace":
			if expression.MatchString(input) {
				labels[rule[targetKey].(string)] = expression.ReplaceAllString(input, rule["replacement"].(string))
			}
		case "labelkeep", "labeldrop":
			for key := range labels {
				if expression.MatchString(key) == (rule["action"] == "labeldrop") {
					delete(labels, key)
				}
			}
		default:
			t.Fatal("unexpected relabel action")
		}
	}
	return labels
}

func TestFederationNarrowSelectionAndEscaping(t *testing.T) {
	config, assignment, credential := fixture()
	assignment.Project, assignment.ProjectUID, assignment.ProjectAuthority = "owner.one", "project.1", "api.example.invalid:6443"
	assignment.Device, assignment.DeviceUID = "server.one", "device.1"
	result, err := Render(config, assignment, credential)
	if err != nil {
		t.Fatal(err)
	}
	spec := result.Objects[2].Object["spec"].(map[string]any)
	if spec["path"] != "/select/0/prometheus/federate" || spec["honorLabels"] != false || spec["honorTimestamps"] != true || spec["scrapeInterval"] != "30s" || spec["scrapeTimeout"] != "25s" {
		t.Fatal("wrong federation API structure")
	}
	selector := spec["params"].(map[string]any)["match[]"].([]any)
	want := `{__name__=~"datum_fleet_device_hardware_(temperature_celsius|fan_speed_rpm)",resourcemanager_datumapis_com_project_name="owner.one",project_uid="project.1",project_authority="api.example.invalid:6443",visibility="inventory_owner",device="server.one",device_uid="device.1"}`
	if !reflect.DeepEqual(selector, []any{want}) {
		t.Fatal("non-exact federation match[]", selector)
	}
	if spec["staticConfigs"].([]any)[0].(map[string]any)["targets"].([]any)[0] != config.FederationTarget {
		t.Fatal("incorrect federation target")
	}
	rules := spec["metricRelabelConfigs"].([]any)
	input := map[string]string{"__name__": "datum_fleet_device_hardware_temperature_celsius", "resourcemanager_datumapis_com_project_name": assignment.Project, "project_uid": assignment.ProjectUID, "project_authority": assignment.ProjectAuthority, "visibility": "inventory_owner", "device": assignment.Device, "device_uid": assignment.DeviceUID, "component": "3", "job": "extra", "rack": "untrusted", "hostname": "untrusted"}
	if got := applyRelabel(t, rules, input, "sourceLabels", "targetLabel"); len(got) != 8 || got["component"] != "3" || got["hostname"] != "" || got["rack"] != "" {
		t.Fatal("federation label boundary failed", got)
	}
	for key, value := range map[string]string{"__name__": "datum_fleet_device_hardware_power_watts", "resourcemanager_datumapis_com_project_name": "ownerXone", "project_uid": "projectX1", "project_authority": "apiXexample.invalid:6443", "visibility": "other", "device": "serverXone", "device_uid": "deviceX1", "component": "3evil"} {
		old := input[key]
		input[key] = value
		if applyRelabel(t, rules, input, "sourceLabels", "targetLabel") != nil {
			t.Fatal("federation accepted mismatched identity", key)
		}
		input[key] = old
	}
}

func TestUnsafeInputsRejectedWithoutSensitiveErrors(t *testing.T) {
	changes := map[string]func(*Config, *hardwarequalification.Assignment, *Credential){
		"namespace path": func(config *Config, _ *hardwarequalification.Assignment, _ *Credential) {
			config.Namespace = "../other"
		},
		"federation namespace": func(config *Config, _ *hardwarequalification.Assignment, _ *Credential) {
			config.FederationNamespace = ""
		},
		"empty controller": func(config *Config, _ *hardwarequalification.Assignment, _ *Credential) { config.ControllerID = "" },
		"label injection": func(config *Config, _ *hardwarequalification.Assignment, _ *Credential) {
			config.ControllerID = "bad/value"
		},
		"source digest": func(config *Config, _ *hardwarequalification.Assignment, _ *Credential) {
			config.SourceImage = "example.invalid/source:latest"
		},
		"collector digest": func(config *Config, _ *hardwarequalification.Assignment, _ *Credential) {
			config.CollectorImage = "example.invalid/collector@sha256:abc"
		},
		"secret path": func(config *Config, _ *hardwarequalification.Assignment, _ *Credential) {
			config.ServerTLSSecret = "../tls"
		},
		"shared TLS identity": func(config *Config, _ *hardwarequalification.Assignment, _ *Credential) {
			config.ServerTLSSecret = config.ClientTLSSecret
		},
		"client secret":     func(config *Config, _ *hardwarequalification.Assignment, _ *Credential) { config.ClientTLSSecret = "" },
		"empty server name": func(config *Config, _ *hardwarequalification.Assignment, _ *Credential) { config.ServerName = "" },
		"server name path": func(config *Config, _ *hardwarequalification.Assignment, _ *Credential) {
			config.ServerName = "example.invalid/path"
		},
		"max age low": func(config *Config, _ *hardwarequalification.Assignment, _ *Credential) {
			config.MaxSampleAgeSeconds = 0
		},
		"max age high": func(config *Config, _ *hardwarequalification.Assignment, _ *Credential) {
			config.MaxSampleAgeSeconds = 601
		},
		"empty username": func(_ *Config, _ *hardwarequalification.Assignment, credential *Credential) { credential.Username = "" },
		"username colon": func(_ *Config, _ *hardwarequalification.Assignment, credential *Credential) {
			credential.Username = "synthetic:invalid"
		},
		"empty password": func(_ *Config, _ *hardwarequalification.Assignment, credential *Credential) { credential.Password = "" },
		"invalid utf8": func(_ *Config, _ *hardwarequalification.Assignment, credential *Credential) {
			credential.Password = string([]byte{255})
		},
		"bad pin": func(_ *Config, _ *hardwarequalification.Assignment, credential *Credential) {
			credential.SPKISHA256 = "not-a-pin"
		},
		"assignment path": func(_ *Config, assignment *hardwarequalification.Assignment, _ *Credential) {
			assignment.SystemPath = "/redfish/v1/../secret"
		},
		"assignment identity injection": func(_ *Config, assignment *hardwarequalification.Assignment, _ *Credential) {
			assignment.ProjectAuthority = "bad\"} or vector(1)"
		},
		"assignment endpoint": func(_ *Config, assignment *hardwarequalification.Assignment, _ *Credential) {
			assignment.Endpoint = "http://bmc.example.invalid"
		},
		"collector interpolation": func(_ *Config, assignment *hardwarequalification.Assignment, _ *Credential) {
			assignment.Sensors[0].Name = "${env:SECRET}"
		},
	}
	for _, remote := range []string{"file:///tmp/config", "https://user:password@example.invalid/write", "http://example.invalid:0/write", "http://example.invalid:65536/write", "http://example.invalid:/write", "http://example.invalid/write?", "http://example.invalid/write?token=value", "http://example.invalid/write#fragment", "http://example.invalid/write#", "http://example.invalid/../write", "http://example.invalid//write", "http://example.invalid/%2e/write", "http://example.invalid/${env:SECRET}", "http://example.invalid"} {
		changes["remote "+remote] = func(config *Config, _ *hardwarequalification.Assignment, _ *Credential) {
			config.RemoteWriteURL = remote
		}
	}
	for _, target := range []string{"https://example.invalid:8481", "example.invalid", "example.invalid:0", "user@example.invalid:8481", "example.invalid:8481/path", "${env:HOST}:8481"} {
		changes["federation "+target] = func(config *Config, _ *hardwarequalification.Assignment, _ *Credential) {
			config.FederationTarget = target
		}
	}
	for _, uri := range []string{"relative", "spiffe://user@example.invalid/client", "spiffe://example.invalid/client?", "spiffe://example.invalid/../client", "spiffe://example.invalid/client#fragment", "spiffe://example.invalid/client#"} {
		changes["client URI "+uri] = func(config *Config, _ *hardwarequalification.Assignment, _ *Credential) { config.ClientURISAN = uri }
	}
	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			config, assignment, credential := fixture()
			change(&config, &assignment, &credential)
			result, err := Render(config, assignment, credential)
			if err == nil || !reflect.DeepEqual(result, Resources{}) {
				t.Fatal("unsafe input produced resources")
			}
			if err.Error() != "invalid hardware telemetry render input" {
				t.Fatal("error could expose sensitive inputs")
			}
		})
	}
}

func TestExactSecretByteLimit(t *testing.T) {
	config, assignment, credential := fixture()
	result, err := Render(config, assignment, credential)
	if err != nil {
		t.Fatal(err)
	}
	secret, _ := typedObjects(t, result)
	used := 0
	for _, body := range secret.Data {
		used += len(body)
	}
	credential.Password += strings.Repeat("x", corev1.MaxSecretSize-used)
	result, err = Render(config, assignment, credential)
	if err != nil {
		t.Fatal("exact Secret data limit rejected", err)
	}
	secret, _ = typedObjects(t, result)
	used = 0
	for _, body := range secret.Data {
		used += len(body)
	}
	if used != corev1.MaxSecretSize || len(secret.Data["config.json"]) > 1<<20 || len(secret.Data["assignment.json"]) > 2<<20 {
		t.Fatal("incorrect source or Kubernetes byte limits")
	}
	credential.Password += "x"
	if result, err := Render(config, assignment, credential); err == nil || len(result.Objects) != 0 {
		t.Fatal("oversized Secret accepted")
	}
	credential.Password = strings.Repeat("\x00", corev1.MaxSecretSize/2)
	if _, err := Render(config, assignment, credential); err == nil {
		t.Fatal("JSON expansion bypassed byte bounds")
	}
}
