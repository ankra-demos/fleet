package hardwaretelemetryrender

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"sync"
	"testing"

	"go.datum.net/fleet/internal/hardwareotelconfig"
	"go.datum.net/fleet/internal/hardwarequalification"
)

func fixture() (Config, hardwarequalification.Assignment, Credential) {
	return Config{
			Namespace: "fleet-telemetry", ControllerID: "synthetic-controller", GenerationName: "shared-hardware",
			SourceURL: "https://source.example.invalid:9349", ServerTLSSecret: "source-server-v1", ClientTLSSecret: "collector-client-v1", ServerName: "source.example.invalid",
			ClientURISAN: "spiffe://telemetry.example.invalid/collector", RemoteWriteURL: "https://metrics.example.invalid/api/v1/write", MaxSampleAgeSeconds: 120,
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

func baseline() Inputs {
	return Inputs{
		SourceConfig: []byte(`{"targets":{"raw":{"endpoint":"https://raw.example.invalid","username":"raw-reader","password":"synthetic-raw-password","read_only_qualified":true}}}`),
		CollectorConfig: []byte(`{
			"receivers":{"otlp/raw":{"protocols":{"http":{"endpoint":"127.0.0.1:14318"}}}},
			"processors":{"batch/raw":{}},"exporters":{"debug/raw":{"verbosity":"basic"}},
			"extensions":{"health_check":{"endpoint":"127.0.0.1:13133"}},
			"service":{"extensions":["health_check"],"telemetry":{"metrics":{"level":"none"}},"pipelines":{
				"metrics/raw":{"receivers":["otlp/raw"],"processors":["batch/raw"],"exporters":["debug/raw"]},
				"logs/raw":{"receivers":["otlp/raw"],"exporters":["debug/raw"]}}}}`),
		Files: map[string][]byte{"raw-ca.pem": []byte("synthetic-opaque-baseline-file")},
	}
}

func twoTargets() []Target {
	_, assignment, credential := fixture()
	other := assignment
	other.Target, other.DeviceUID, other.PhysicalID, other.Endpoint = "asset-b", "device-2", "physical-2", "https://bmc2.example.invalid"
	other.Project, other.ProjectUID, other.Device = "other-owner", "project-2", "server-2"
	other.SystemUUID = "22222222-2222-3333-4444-555555555555"
	return []Target{{assignment, credential}, {other, credential}}
}

func decode(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var result map[string]any
	if err := json.Unmarshal(body, &result); err != nil {
		t.Fatal(err)
	}
	return result
}

func encode(t *testing.T, value any) []byte {
	t.Helper()
	body, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func TestSharedComposition(t *testing.T) {
	config, _, _ := fixture()
	inputs, targets := baseline(), twoTargets()
	result, err := Render(config, inputs, targets)
	if err != nil {
		t.Fatal(err)
	}
	if result.Name != config.GenerationName || len(result.Revision) != 64 || len(result.Files) != 5 {
		t.Fatal("unexpected generation contract")
	}
	source := decode(t, result.Files["config.json"])
	before := decode(t, inputs.SourceConfig)
	if !reflect.DeepEqual(before["targets"].(map[string]any)["raw"], source["targets"].(map[string]any)["raw"]) || !bytes.Equal(result.Files["raw-ca.pem"], inputs.Files["raw-ca.pem"]) {
		t.Fatal("raw baseline changed")
	}
	collector := decode(t, result.Files["collector.json"])
	base := decode(t, inputs.CollectorConfig)
	for _, group := range []string{"receivers", "processors", "exporters", "extensions"} {
		for name, value := range base[group].(map[string]any) {
			if !reflect.DeepEqual(collector[group].(map[string]any)[name], value) {
				t.Fatalf("baseline %s changed", group)
			}
		}
	}
	service, baseService := collector["service"].(map[string]any), base["service"].(map[string]any)
	for _, name := range []string{"extensions", "telemetry"} {
		if !reflect.DeepEqual(service[name], baseService[name]) {
			t.Fatal("service baseline changed")
		}
	}
	for name, pipeline := range baseService["pipelines"].(map[string]any) {
		if !reflect.DeepEqual(service["pipelines"].(map[string]any)[name], pipeline) {
			t.Fatal("unrelated pipeline changed")
		}
	}
	jobs := collector["receivers"].(map[string]any)[receiverName].(map[string]any)["config"].(map[string]any)["scrape_configs"].([]any)
	if len(jobs) != 2 || jobs[0].(map[string]any)["job_name"] == jobs[1].(map[string]any)["job_name"] {
		t.Fatal("expected distinct jobs")
	}
	for index, target := range targets {
		compiled, err := hardwareotelconfig.CompileAssignmentMTLS(target.Assignment, config.SourceURL, hardwareotelconfig.MTLS{
			CAFile: clientDirectory + "/ca.crt", CertFile: clientDirectory + "/tls.crt", KeyFile: clientDirectory + "/tls.key", ServerName: config.ServerName,
		})
		if err != nil {
			t.Fatal(err)
		}
		want := decode(t, compiled)["receivers"].(map[string]any)["prometheus/fleet_hardware_candidate"].(map[string]any)["config"].(map[string]any)["scrape_configs"].([]any)[0].(map[string]any)
		actual := jobs[index].(map[string]any)
		want["job_name"] = actual["job_name"]
		if !reflect.DeepEqual(want, actual) {
			t.Fatal("assignment compiler contract changed")
		}
		qualified := source["qualified"].(map[string]any)[target.Assignment.Target].(map[string]any)
		filename := strings.TrimPrefix(qualified["assignment_file"].(string), sourceDirectory+"/")
		if !safeFilename(filename) || !bytes.Equal(result.Files[filename], encode(t, target.Assignment)) {
			t.Fatal("unsafe or mismatched assignment projection")
		}
	}
	if bytes.Contains(result.Files["collector.json"], []byte("synthetic-not-a-secret")) || bytes.Contains(result.Files["collector.json"], []byte("synthetic-raw-password")) {
		t.Fatal("BMC credentials leaked into Collector")
	}
}

func TestDeterminismWithdrawalAndIsolation(t *testing.T) {
	config, _, _ := fixture()
	inputs, targets := baseline(), twoTargets()
	original := encode(t, inputs)
	want, err := Render(config, inputs, targets)
	if err != nil {
		t.Fatal(err)
	}
	var wait sync.WaitGroup
	for index := 0; index < 16; index++ {
		wait.Add(1)
		go func() {
			defer wait.Done()
			actual, err := Render(config, inputs, []Target{targets[1], targets[0]})
			if err != nil || !reflect.DeepEqual(actual, want) {
				t.Error("nondeterministic generation")
			}
		}()
	}
	wait.Wait()
	if !bytes.Equal(original, encode(t, inputs)) {
		t.Fatal("inputs mutated")
	}
	want.Files["raw-ca.pem"][0] = '!'
	if !bytes.Equal(original, encode(t, inputs)) {
		t.Fatal("aliased input bytes")
	}
	withdrawn, err := Render(config, inputs, nil)
	if err != nil || len(withdrawn.Files) != 3 || withdrawn.Revision == want.Revision {
		t.Fatal("withdrawal failed")
	}
	if !reflect.DeepEqual(decode(t, withdrawn.Files["config.json"]), decode(t, inputs.SourceConfig)) || !reflect.DeepEqual(decode(t, withdrawn.Files["collector.json"]), decode(t, inputs.CollectorConfig)) {
		t.Fatal("withdrawal did not restore operator baseline")
	}
	single, err := Render(config, inputs, targets[1:])
	if err != nil || len(single.Files) != 4 || bytes.Contains(single.Files["collector.json"], []byte(`"asset-a"`)) {
		t.Fatal("removed target survived reconciliation")
	}
}

func TestRevisionBindsAllGenerationInputs(t *testing.T) {
	config, _, _ := fixture()
	initial, err := Render(config, baseline(), twoTargets())
	if err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*Config, *Inputs, []Target){
		func(config *Config, _ *Inputs, _ []Target) { config.ClientTLSSecret = "client-v2" },
		func(config *Config, _ *Inputs, _ []Target) { config.ServerTLSSecret = "server-v2" },
		func(config *Config, _ *Inputs, _ []Target) { config.ControllerID = "other-controller" },
		func(_ *Config, inputs *Inputs, _ []Target) { inputs.Files["raw-ca.pem"] = []byte("rotated") },
		func(_ *Config, _ *Inputs, targets []Target) { targets[0].Credential.Password = "synthetic-rotated" },
		func(_ *Config, _ *Inputs, targets []Target) { targets[0].Assignment.ProjectUID = "new-owner" },
	} {
		candidate, inputs, targets := config, baseline(), twoTargets()
		change(&candidate, &inputs, targets)
		changed, err := Render(candidate, inputs, targets)
		if err != nil || changed.Revision == initial.Revision {
			t.Fatal("generation inputs not bound", err)
		}
	}
}

func TestExistingRemoteWritePreservesOptions(t *testing.T) {
	config, _, _ := fixture()
	inputs := baseline()
	first, err := Render(config, inputs, twoTargets())
	if err != nil {
		t.Fatal(err)
	}
	exporter := decode(t, first.Files["collector.json"])["exporters"].(map[string]any)[exporterName].(map[string]any)
	exporter["auth"] = map[string]any{"authenticator": "basicauth/platform"}
	exporter["tls"] = map[string]any{"ca_file": "/existing/platform-ca.pem"}
	exporter["headers"] = map[string]any{"X-Tenant": "${env:PLATFORM_TENANT}"}
	base := decode(t, inputs.CollectorConfig)
	base["exporters"].(map[string]any)["prometheusremotewrite/platform"] = exporter
	inputs.CollectorConfig = encode(t, base)
	config.RemoteWriteExporter = "prometheusremotewrite/platform"
	result, err := Render(config, inputs, twoTargets())
	if err != nil {
		t.Fatal(err)
	}
	actual := decode(t, result.Files["collector.json"])["exporters"].(map[string]any)[config.RemoteWriteExporter]
	if !reflect.DeepEqual(exporter, actual) {
		t.Fatal("existing exporter auth/TLS/options changed")
	}
	for _, key := range []string{"endpoint", "translation_strategy", "external_labels", "resource_to_telemetry_conversion", "namespace", "disable_scope_info", "target_info"} {
		modified := decode(t, inputs.CollectorConfig)
		modified["exporters"].(map[string]any)[config.RemoteWriteExporter].(map[string]any)[key] = "unsafe"
		bad := inputs
		bad.CollectorConfig = encode(t, modified)
		if _, err := Render(config, bad, twoTargets()); err == nil {
			t.Fatalf("accepted incompatible exporter %s", key)
		}
	}
}

func TestInvalidInputsFailWithoutSensitiveDetails(t *testing.T) {
	changes := map[string]func(*Config, *Inputs, *[]Target){
		"missing baseline": func(_ *Config, inputs *Inputs, _ *[]Target) { inputs.SourceConfig = nil },
		"multiple documents": func(_ *Config, inputs *Inputs, _ *[]Target) {
			inputs.SourceConfig = []byte("targets: {}\n---\ntargets: {}")
		},
		"duplicate key": func(_ *Config, inputs *Inputs, _ *[]Target) {
			inputs.SourceConfig = []byte(`{"targets":{},"targets":{}}`)
		},
		"bad map": func(_ *Config, inputs *Inputs, _ *[]Target) { inputs.SourceConfig = []byte(`{"targets":[]}`) },
		"raw collision": func(_ *Config, inputs *Inputs, _ *[]Target) {
			inputs.SourceConfig = []byte(`{"targets":{"asset-a":{}}}`)
		},
		"qualified collision": func(_ *Config, inputs *Inputs, _ *[]Target) {
			inputs.SourceConfig = []byte(`{"qualified":{"asset-a":{}}}`)
		},
		"file traversal":    func(_ *Config, inputs *Inputs, _ *[]Target) { inputs.Files["../escape"] = []byte("x") },
		"reserved filename": func(_ *Config, inputs *Inputs, _ *[]Target) { inputs.Files["config.json"] = []byte("x") },
		"previous files":    func(_ *Config, inputs *Inputs, _ *[]Target) { inputs.Files["assignment-old.json"] = []byte("x") },
		"duplicate target": func(_ *Config, _ *Inputs, targets *[]Target) {
			(*targets)[1].Assignment.Target = (*targets)[0].Assignment.Target
		},
		"duplicate identity": func(_ *Config, _ *Inputs, targets *[]Target) {
			(*targets)[1].Assignment = (*targets)[0].Assignment
			(*targets)[1].Assignment.Target = "new-target"
		},
		"duplicate endpoint": func(_ *Config, _ *Inputs, targets *[]Target) {
			(*targets)[1].Assignment.Endpoint = (*targets)[0].Assignment.Endpoint
		},
		"duplicate physical": func(_ *Config, _ *Inputs, targets *[]Target) {
			(*targets)[1].Assignment.PhysicalID = (*targets)[0].Assignment.PhysicalID
		},
		"password":         func(_ *Config, _ *Inputs, targets *[]Target) { (*targets)[0].Credential.Password = "" },
		"pin":              func(_ *Config, _ *Inputs, targets *[]Target) { (*targets)[0].Credential.SPKISHA256 = "invalid" },
		"source plaintext": func(config *Config, _ *Inputs, _ *[]Target) { config.SourceURL = "http://source.example.invalid:9349" },
		"source path":      func(config *Config, _ *Inputs, _ *[]Target) { config.SourceURL += "/wrong" },
		"remote logs": func(config *Config, _ *Inputs, _ *[]Target) {
			config.RemoteWriteURL = "https://logs.example.invalid/v1/logs"
		},
		"remote interpolation": func(config *Config, _ *Inputs, _ *[]Target) { config.RemoteWriteURL = "https://${env:SECRET}/write" },
		"missing exporter": func(config *Config, _ *Inputs, _ *[]Target) {
			config.RemoteWriteExporter = "prometheusremotewrite/absent"
		},
		"same tls": func(config *Config, _ *Inputs, _ *[]Target) { config.ClientTLSSecret = config.ServerTLSSecret },
		"listener conflict": func(_ *Config, inputs *Inputs, _ *[]Target) {
			inputs.SourceConfig = []byte(`{"qualified_listener":{"listen":"0.0.0.0:9349","client_ca_file":"wrong"}}`)
		},
	}
	for _, group := range []string{"receivers", "processors", "exporters", "service"} {
		changes["malformed "+group] = func(_ *Config, inputs *Inputs, _ *[]Target) {
			base := decode(t, inputs.CollectorConfig)
			base[group] = "invalid"
			inputs.CollectorConfig = encode(t, base)
		}
	}
	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			config, _, _ := fixture()
			inputs, targets := baseline(), twoTargets()
			change(&config, &inputs, &targets)
			result, err := Render(config, inputs, targets)
			if err == nil || err.Error() != "invalid hardware telemetry render input" || !reflect.DeepEqual(result, Resources{}) {
				t.Fatal("invalid input returned output or unsafe error")
			}
		})
	}
}

func TestRenderedOutputCannotBecomeBaseline(t *testing.T) {
	config, _, _ := fixture()
	result, err := Render(config, baseline(), twoTargets())
	if err != nil {
		t.Fatal(err)
	}
	for _, inputs := range []Inputs{
		{SourceConfig: result.Files["config.json"], CollectorConfig: baseline().CollectorConfig},
		{SourceConfig: baseline().SourceConfig, CollectorConfig: result.Files["collector.json"]},
	} {
		if _, err := Render(config, inputs, nil); err == nil {
			t.Fatal("prior generated output accepted as immutable baseline")
		}
	}
}

func TestOwnedComponentCollisions(t *testing.T) {
	config, _, _ := fixture()
	for group, names := range map[string][]string{
		"receivers": {receiverName}, "processors": {filterName, cleanupName}, "exporters": {exporterName}, "pipelines": {pipelineName},
	} {
		for _, name := range names {
			t.Run(name, func(t *testing.T) {
				inputs := baseline()
				base := decode(t, inputs.CollectorConfig)
				if group == "pipelines" {
					base["service"].(map[string]any)[group].(map[string]any)[name] = map[string]any{}
				} else {
					base[group].(map[string]any)[name] = map[string]any{}
				}
				inputs.CollectorConfig = encode(t, base)
				if _, err := Render(config, inputs, twoTargets()); err == nil {
					t.Fatal("owned name collision accepted")
				}
			})
		}
	}
}

func TestExistingQualifiedListenerAndAssignmentPreserved(t *testing.T) {
	config, _, _ := fixture()
	inputs := baseline()
	base := decode(t, inputs.SourceConfig)
	listener := map[string]any{
		"listen": "127.0.0.1:9349", "certificate_file": serverDirectory + "/tls.crt", "key_file": serverDirectory + "/tls.key",
		"client_ca_file": serverDirectory + "/ca.crt", "client_uri_san": config.ClientURISAN,
	}
	qualified := map[string]any{"assignment_file": sourceDirectory + "/fixed.json", "max_sample_age_seconds": 60}
	base["qualified_listener"], base["qualified"] = listener, map[string]any{"raw": qualified}
	inputs.Files["fixed.json"] = []byte(`{"synthetic":"baseline assignment"}`)
	inputs.SourceConfig = encode(t, base)
	for _, targets := range [][]Target{twoTargets(), nil} {
		result, err := Render(config, inputs, targets)
		if err != nil {
			t.Fatal(err)
		}
		source := decode(t, result.Files["config.json"])
		if !bytes.Equal(encode(t, source["qualified_listener"]), encode(t, listener)) || !bytes.Equal(encode(t, source["qualified"].(map[string]any)["raw"]), encode(t, qualified)) || !bytes.Equal(result.Files["fixed.json"], inputs.Files["fixed.json"]) {
			t.Fatal("fixed baseline qualified path changed")
		}
	}
}

func TestSourceBoundsAndEscaping(t *testing.T) {
	config, _, _ := fixture()
	inputs := baseline()
	base := decode(t, inputs.SourceConfig)
	for index := 0; index < 256; index++ {
		base["targets"].(map[string]any)[strings.Repeat("x", index+1)] = map[string]any{}
	}
	inputs.SourceConfig = encode(t, base)
	if _, err := Render(config, inputs, nil); err == nil {
		t.Fatal("exporter target limit not enforced")
	}
	targets := twoTargets()
	targets[0].Credential.Password = strings.Repeat("\x00", maxBytes/2)
	if _, err := Render(config, baseline(), targets); err == nil {
		t.Fatal("credential escaping bypassed output bound")
	}
	targets = twoTargets()
	targets[1].Assignment.SystemUUID = targets[0].Assignment.SystemUUID
	if _, err := Render(config, baseline(), targets); err == nil {
		t.Fatal("duplicate system accepted")
	}
}

func TestAggregateSizeAndYAML(t *testing.T) {
	config, _, _ := fixture()
	inputs := Inputs{SourceConfig: []byte("targets:\n  raw:\n    endpoint: https://raw.example.invalid\n    username: synthetic\n    password: synthetic\n    read_only_qualified: true\n"), CollectorConfig: []byte("{}"), Files: map[string][]byte{}}
	result, err := Render(config, inputs, twoTargets())
	if err != nil {
		t.Fatal(err)
	}
	used := 0
	for _, body := range result.Files {
		used += len(body)
	}
	inputs.Files["padding"] = bytes.Repeat([]byte("x"), maxBytes-used)
	if _, err := Render(config, inputs, twoTargets()); err != nil {
		t.Fatal("exact size rejected", err)
	}
	inputs.Files["padding"] = append(inputs.Files["padding"], 'x')
	if _, err := Render(config, inputs, twoTargets()); err == nil {
		t.Fatal("oversize generation accepted")
	}
}

func TestRequiresNonemptyRawBaseline(t *testing.T) {
	config, _, _ := fixture()
	for _, source := range []string{`{}`, `{"targets":{}}`, `{"targets":null}`} {
		for _, targets := range [][]Target{nil, twoTargets()} {
			inputs := baseline()
			inputs.SourceConfig = []byte(source)
			result, err := Render(config, inputs, targets)
			if err != errInvalid || !reflect.DeepEqual(result, Resources{}) {
				t.Fatal("baseline without raw targets accepted for withdrawal or qualified-only site")
			}
		}
	}
}
