package hardwaretelemetryrender

import "encoding/json"

func collectorConfig(receiver []byte, remoteWriteURL string) ([]byte, error) {
	var config map[string]any
	if err := json.Unmarshal(receiver, &config); err != nil {
		return nil, err
	}
	config["processors"] = map[string]any{
		"filter/output": map[string]any{"error_mode": "propagate", "metric_conditions": []string{
			`metric.name != "datum_fleet_device_hardware_fan_speed_rpm" and metric.name != "datum_fleet_device_hardware_temperature_celsius"`,
			`metric.name == "datum_fleet_device_hardware_fan_speed_rpm" and datapoint.value_double < 0`,
			`datapoint.value_double != datapoint.value_double`,
			`datapoint.value_double == Double("+Inf") or datapoint.value_double == Double("-Inf")`,
		}},
		"transform/cleanup": map[string]any{"error_mode": "propagate", "metric_statements": []string{
			`keep_keys(resource.attributes, [])`, `keep_keys(scope.attributes, [])`, `set(scope.name, "")`, `set(scope.version, "")`,
		}},
	}
	config["exporters"] = map[string]any{"prometheusremotewrite": map[string]any{
		"endpoint": remoteWriteURL, "translation_strategy": "UnderscoreEscapingWithoutSuffixes",
		"target_info": map[string]any{"enabled": false}, "disable_scope_info": true,
		"resource_to_telemetry_conversion": map[string]any{"enabled": false}, "send_metadata": false,
		"remote_write_queue": map[string]any{"enabled": false}, "retry_on_failure": map[string]any{"enabled": false}, "timeout": "2s",
	}}
	config["service"] = map[string]any{
		"telemetry": map[string]any{"metrics": map[string]any{"level": "none"}},
		"pipelines": map[string]any{"metrics": map[string]any{
			"receivers": []string{"prometheus/fleet_hardware_candidate"}, "processors": []string{"filter/output", "transform/cleanup"}, "exporters": []string{"prometheusremotewrite"},
		}},
	}
	return json.Marshal(config)
}
