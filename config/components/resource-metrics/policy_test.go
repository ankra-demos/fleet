package resourcemetrics_test

import (
	"bytes"
	"encoding/json"
	"os"
	"reflect"
	"testing"

	"github.com/google/cel-go/cel"
	"github.com/google/cel-go/ext"
	inventory "go.datum.net/fleet/internal/api/inventory/v1alpha1"
	"go.yaml.in/yaml/v3"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

type policyDocument struct {
	APIVersion string                `yaml:"apiVersion"`
	Kind       string                `yaml:"kind"`
	Metadata   struct{ Name string } `yaml:"metadata"`
	Spec       struct {
		MetricNamePrefix string `yaml:"metricNamePrefix"`
		Generators       []struct {
			Name     string
			Resource struct{ Group, Version, Resource string }
			Families []struct {
				Name, Help, Type string
				Metrics          []struct {
					Value  string
					Labels []struct{ Name, Value string }
				}
			}
		}
	}
}

func TestDeviceMetadataPolicy(t *testing.T) {
	contents, err := os.ReadFile("device-policy.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var document policyDocument
	decoder := yaml.NewDecoder(bytes.NewReader(contents))
	decoder.KnownFields(true)
	if err := decoder.Decode(&document); err != nil {
		t.Fatal(err)
	}
	if document.APIVersion != "resourcemetrics.miloapis.com/v1alpha1" || document.Kind != "ResourceMetricsPolicy" || document.Metadata.Name != "fleet-device-metadata" || document.Spec.MetricNamePrefix != "fleet" || len(document.Spec.Generators) != 1 {
		t.Fatalf("unexpected policy contract: %+v", document)
	}
	generator := document.Spec.Generators[0]
	if generator.Resource.Group != inventory.GroupVersion.Group || generator.Resource.Version != inventory.GroupVersion.Version || generator.Resource.Resource != "devices" || len(generator.Families) != 1 {
		t.Fatalf("unexpected generator: %+v", generator)
	}
	family := generator.Families[0]
	if family.Name != "device_info" || family.Type != "gauge" || family.Help == "" || len(family.Metrics) != 1 {
		t.Fatalf("unexpected family: %+v", family)
	}
	metric := family.Metrics[0]
	if len(metric.Labels) != 4 {
		t.Fatalf("unexpected label count: %d", len(metric.Labels))
	}
	environment, err := cel.NewEnv(cel.Variable("object", cel.DynType), ext.Strings(), ext.Encoders(), ext.Math(), ext.Lists())
	if err != nil {
		t.Fatal(err)
	}
	compile := func(expression string) cel.Program {
		t.Helper()
		parsed, issues := environment.Compile(expression)
		if issues.Err() != nil {
			t.Fatal(issues.Err())
		}
		program, err := environment.Program(parsed)
		if err != nil {
			t.Fatal(err)
		}
		return program
	}
	valueProgram := compile(metric.Value)
	programs := map[string]cel.Program{}
	for _, label := range metric.Labels {
		if _, exists := programs[label.Name]; exists {
			t.Fatalf("duplicate label %s", label.Name)
		}
		programs[label.Name] = compile(label.Value)
	}
	for _, fixture := range []struct {
		name, lifecycle, expected, uid string
		explicitEmpty                  bool
	}{
		{name: "omitted-default", expected: "Active", uid: "device-uid-one"},
		{name: "empty-default", expected: "Active", uid: "device-uid-one", explicitEmpty: true},
		{name: "active", lifecycle: "Active", expected: "Active", uid: "device-uid-one"},
		{name: "decommissioning", lifecycle: "Decommissioning", expected: "Decommissioning", uid: "device-uid-one"},
		{name: "retired", lifecycle: "Retired", expected: "Retired", uid: "device-uid-one"},
		{name: "unrecognized", lifecycle: "FutureState", expected: "Unknown", uid: "device-uid-one"},
		{name: "recreated", lifecycle: "Active", expected: "Active", uid: "device-uid-two"},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			device := inventory.Device{
				ObjectMeta: metav1.ObjectMeta{Name: "synthetic-device", Namespace: "inventory", UID: types.UID(fixture.uid), Labels: map[string]string{"private": "never-export"}, Annotations: map[string]string{"credential": "synthetic-secret"}},
				Spec:       inventory.DeviceSpec{Lifecycle: inventory.DeviceLifecycle(fixture.lifecycle), AssetTag: "private-asset", DisplayName: "private-display"},
			}
			encoded, err := json.Marshal(device)
			if err != nil {
				t.Fatal(err)
			}
			var object map[string]any
			if err := json.Unmarshal(encoded, &object); err != nil {
				t.Fatal(err)
			}
			if fixture.explicitEmpty {
				object["spec"].(map[string]any)["lifecycle"] = ""
			}
			delete(object, "status")
			activation := map[string]any{"object": object}
			value, _, err := valueProgram.Eval(activation)
			if err != nil || value.Value() != float64(1) {
				t.Fatalf("value = %v, error = %v", value, err)
			}
			labels := map[string]any{}
			for name, program := range programs {
				value, _, err := program.Eval(activation)
				if err != nil {
					t.Fatalf("label %s: %v", name, err)
				}
				labels[name] = value.Value()
			}
			want := map[string]any{"device": "synthetic-device", "namespace": "inventory", "device_uid": fixture.uid, "lifecycle": fixture.expected}
			if !reflect.DeepEqual(labels, want) {
				t.Fatalf("labels = %v, want %v", labels, want)
			}
			for _, field := range []string{"name", "namespace", "uid"} {
				metadata := object["metadata"].(map[string]any)
				original := metadata[field]
				delete(metadata, field)
				label := map[string]string{"name": "device", "namespace": "namespace", "uid": "device_uid"}[field]
				if _, _, err := programs[label].Eval(activation); err == nil {
					t.Fatalf("missing %s must fail, not invent identity", field)
				}
				metadata[field] = original
			}
		})
	}
}

func TestProjectReaderIsDeviceReadOnly(t *testing.T) {
	contents, err := os.ReadFile("project-reader/role.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var role struct {
		APIVersion string `yaml:"apiVersion"`
		Kind       string
		Metadata   struct {
			Name   string
			Labels map[string]string
		}
		Rules []struct {
			APIGroups []string `yaml:"apiGroups"`
			Resources []string
			Verbs     []string
		}
	}
	decoder := yaml.NewDecoder(bytes.NewReader(contents))
	decoder.KnownFields(true)
	if err := decoder.Decode(&role); err != nil {
		t.Fatal(err)
	}
	if role.APIVersion != "rbac.authorization.k8s.io/v1" || role.Kind != "ClusterRole" || role.Metadata.Name != "fleet-resource-metrics-device-reader" || !reflect.DeepEqual(role.Metadata.Labels, map[string]string{"resourcemetrics.miloapis.com/aggregate-to-reader": "true"}) || len(role.Rules) != 1 {
		t.Fatalf("unexpected reader contract: %+v", role)
	}
	rule := role.Rules[0]
	if !reflect.DeepEqual(rule.APIGroups, []string{inventory.GroupVersion.Group}) || !reflect.DeepEqual(rule.Resources, []string{"devices"}) || !reflect.DeepEqual(rule.Verbs, []string{"get", "list", "watch"}) {
		t.Fatalf("reader must grant only Device get/list/watch: %+v", rule)
	}
}
