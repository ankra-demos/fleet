package hardwaretelemetryrender

import "strings"

func composeCollector(collector map[string]any, config Config, jobs []any) bool {
	if !insert(collector, "receivers", receiverName, map[string]any{"config": map[string]any{"scrape_configs": jobs}}) ||
		!insert(collector, "processors", filterName, map[string]any{"error_mode": "propagate", "metric_conditions": []string{
			`metric.name != "datum_fleet_device_hardware_fan_speed_rpm" and metric.name != "datum_fleet_device_hardware_temperature_celsius"`,
			`metric.name == "datum_fleet_device_hardware_fan_speed_rpm" and datapoint.value_double < 0`,
			`datapoint.value_double != datapoint.value_double`,
			`datapoint.value_double == Double("+Inf") or datapoint.value_double == Double("-Inf")`,
		}}) || !insert(collector, "processors", cleanupName, map[string]any{"error_mode": "propagate", "metric_statements": []string{
		`keep_keys(resource.attributes, [])`, `keep_keys(scope.attributes, [])`, `set(scope.name, "")`, `set(scope.version, "")`,
	}}) {
		return false
	}
	selected := config.RemoteWriteExporter
	if selected != "" {
		exporters, ok := collector["exporters"].(map[string]any)
		if !ok || (selected != "prometheusremotewrite" && !strings.HasPrefix(selected, "prometheusremotewrite/")) {
			return false
		}
		exporter, ok := exporters[selected].(map[string]any)
		if !ok || exporter["endpoint"] != config.RemoteWriteURL || !safeExporter(exporter) {
			return false
		}
	} else {
		selected = exporterName
		if !insert(collector, "exporters", selected, map[string]any{
			"endpoint": config.RemoteWriteURL, "translation_strategy": "UnderscoreEscapingWithoutSuffixes",
			"target_info": map[string]any{"enabled": false}, "disable_scope_info": true,
			"resource_to_telemetry_conversion": map[string]any{"enabled": false}, "send_metadata": false,
			"remote_write_queue": map[string]any{"enabled": false}, "retry_on_failure": map[string]any{"enabled": false}, "timeout": "2s",
		}) {
			return false
		}
	}
	service, ok := section(collector, "service")
	return ok && insert(service, "pipelines", pipelineName, map[string]any{
		"receivers": []string{receiverName}, "processors": []string{filterName, cleanupName}, "exporters": []string{selected},
	})
}

func safeExporter(exporter map[string]any) bool {
	if namespace, exists := exporter["namespace"]; exists && namespace != "" {
		return false
	}
	targetInfo, ok := exporter["target_info"].(map[string]any)
	if !ok || targetInfo["enabled"] != false || exporter["disable_scope_info"] != true || exporter["translation_strategy"] != "UnderscoreEscapingWithoutSuffixes" {
		return false
	}
	if labels, exists := exporter["external_labels"]; exists {
		values, ok := labels.(map[string]any)
		if !ok || len(values) != 0 {
			return false
		}
	}
	conversion, ok := exporter["resource_to_telemetry_conversion"].(map[string]any)
	return ok && conversion["enabled"] == false
}
