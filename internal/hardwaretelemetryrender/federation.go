package hardwaretelemetryrender

import (
	"regexp"
	"strconv"
	"strings"

	"go.datum.net/fleet/internal/hardwarequalification"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func federationConfig(config Config, assignment hardwarequalification.Assignment) *unstructured.Unstructured {
	labels := []struct{ name, value string }{
		{"resourcemanager_datumapis_com_project_name", assignment.Project},
		{"project_uid", assignment.ProjectUID}, {"project_authority", assignment.ProjectAuthority},
		{"visibility", "inventory_owner"}, {"device", assignment.Device}, {"device_uid", assignment.DeviceUID},
	}
	selection := []string{`__name__=~"datum_fleet_device_hardware_(temperature_celsius|fan_speed_rpm)"`}
	for _, label := range labels {
		selection = append(selection, label.name+"="+strconv.Quote(label.value))
	}
	keep := func(names []any, values ...string) map[string]any {
		patterns := make([]string, len(values))
		for index, value := range values {
			patterns[index] = regexp.QuoteMeta(value)
		}
		return map[string]any{"action": "keep", "sourceLabels": names, "regex": strings.Join(patterns, ";")}
	}
	rules := []any{
		map[string]any{"action": "keep", "sourceLabels": []any{"__name__"}, "regex": "datum_fleet_device_hardware_temperature_celsius|datum_fleet_device_hardware_fan_speed_rpm"},
		keep([]any{"resourcemanager_datumapis_com_project_name", "project_uid", "project_authority", "visibility"}, assignment.Project, assignment.ProjectUID, assignment.ProjectAuthority, "inventory_owner"),
		keep([]any{"device", "device_uid"}, assignment.Device, assignment.DeviceUID),
		map[string]any{"action": "keep", "sourceLabels": []any{"component"}, "regex": "[0-9]+"},
	}
	for _, label := range labels {
		rules = append(rules, map[string]any{"action": "replace", "targetLabel": label.name, "replacement": strings.ReplaceAll(label.value, "$", "$$")})
	}
	rules = append(rules, map[string]any{"action": "labelkeep", "regex": "__name__|resourcemanager_datumapis_com_project_name|project_uid|project_authority|device|device_uid|component|visibility"})
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "operator.victoriametrics.com/v1beta1", "kind": "VMScrapeConfig",
		"spec": map[string]any{
			"honorLabels": false, "honorTimestamps": true, "scrapeInterval": "30s", "scrapeTimeout": "25s",
			"path": "/select/0/prometheus/federate", "params": map[string]any{"match[]": []any{"{" + strings.Join(selection, ",") + "}"}},
			"staticConfigs": []any{map[string]any{"targets": []any{config.FederationTarget}}}, "metricRelabelConfigs": rules,
		},
	}}
}
