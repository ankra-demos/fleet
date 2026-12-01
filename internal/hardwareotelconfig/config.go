// Package hardwareotelconfig compiles hardware assignments into Collector receiver
// configuration. The historical raw evidence prototype remains separate.
package hardwareotelconfig

import (
	"encoding/json"
	"errors"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	projection "go.datum.net/fleet/internal/devicehardwaremetrics"
)

var ErrInvalid = errors.New("invalid hardware enrichment evidence")

type Sensor struct {
	Family    string
	Component uint32
	ID        string
	Name      string
	Units     string
	Context   string
}

type Target struct {
	DeviceUID, PhysicalID, TargetID, MappingRevision string
	Namespace                                        string
	QualifiedAt                                      time.Time
	EvidenceRef, ExporterURL                         string
	Sensors                                          []Sensor
}

type relabelRule struct {
	SourceLabels []string `json:"source_labels,omitempty"`
	Separator    string   `json:"separator,omitempty"`
	Regex        string   `json:"regex,omitempty"`
	TargetLabel  string   `json:"target_label,omitempty"`
	Replacement  string   `json:"replacement,omitempty"`
	Action       string   `json:"action"`
}

// Compile emits JSON (also YAML) containing only receivers. The caller must
// supply immutable, authenticated inventory observations and operator-qualified
// physical mappings. Validation holds only at now; the output has no lease or
// refresh mechanism and must not be connected to customer export as-is.
func Compile(now time.Time, policy projection.Policy, snapshot projection.Snapshot, target Target) ([]byte, error) {
	if _, err := projection.ProjectReadings(now, policy, snapshot, nil); err != nil {
		return nil, err
	}
	if len(snapshot.Bindings) != 1 {
		return nil, ErrInvalid
	}
	binding := snapshot.Bindings[0]
	if target.DeviceUID != binding.Device.UID || target.PhysicalID != binding.Mapping.PhysicalID ||
		target.TargetID != binding.Mapping.TargetID || target.MappingRevision != binding.Mapping.Evidence.Revision ||
		!target.QualifiedAt.Equal(binding.Mapping.ValidSince) || !safeSource(target.EvidenceRef, false) ||
		len(target.Sensors) != len(binding.Mapping.Sensors) {
		return nil, ErrInvalid
	}
	qualified := make(map[projection.Sensor]bool, len(binding.Mapping.Sensors))
	for _, sensor := range binding.Mapping.Sensors {
		qualified[sensor] = true
	}
	sensors := append([]Sensor(nil), target.Sensors...)
	seen := make(map[string]bool)
	for _, sensor := range sensors {
		key := projection.Sensor{Family: sensor.Family, Component: sensor.Component}
		rawKey := sensor.Family + ";" + sensor.ID
		if !qualified[key] || seen[rawKey] || !safeSource(sensor.ID, false) || !safeSource(sensor.Name, false) || !safeSource(sensor.Context, true) ||
			!(sensor.Family == projection.FanFamily && sensor.Units == "rpm" && sensor.Context == "" || sensor.Family == projection.TemperatureFamily && sensor.Units == "celsius") {
			return nil, ErrInvalid
		}
		delete(qualified, key)
		seen[rawKey] = true
	}
	return render(target.ExporterURL, target.TargetID, "", binding.Project.Name, binding.Project.UID, binding.Project.AuthorityID, binding.Device.Name, binding.Device.UID, sensors)
}

// render is shared by the historical evidence compiler and trusted assignments.
// It performs deterministic normalization without constructing authority evidence.
func render(exporterURL, targetID, revision, project, projectUID, authority, device, deviceUID string, sensors []Sensor) ([]byte, error) {
	endpoint, err := url.Parse(exporterURL)
	if err != nil || (endpoint.Scheme != "http" && endpoint.Scheme != "https") || endpoint.Host == "" ||
		endpoint.Hostname() == "" || endpoint.User != nil || endpoint.RawQuery != "" || endpoint.ForceQuery ||
		endpoint.Fragment != "" || endpoint.Opaque != "" || endpoint.RawPath != "" || endpoint.Path != "" ||
		strings.ContainsAny(exporterURL, "$;\r\n\t") {
		return nil, ErrInvalid
	}
	if strings.HasSuffix(endpoint.Host, ":") {
		return nil, ErrInvalid
	}
	if port := endpoint.Port(); port != "" {
		number, err := strconv.Atoi(port)
		if err != nil || number < 1 || number > 65535 {
			return nil, ErrInvalid
		}
	}
	sort.Slice(sensors, func(first, second int) bool {
		if sensors[first].Family != sensors[second].Family {
			return sensors[first].Family < sensors[second].Family
		}
		return sensors[first].Component < sensors[second].Component
	})
	rules := []relabelRule{{Action: "labeldrop", Regex: "component"}}
	for _, sensor := range sensors {
		if sensor.Family == projection.TemperatureFamily {
			sensor.Context = strings.ToLower(sensor.Context)
		}
		parts := []string{sensor.Family, sensor.ID, sensor.Name, sensor.Units, sensor.Context}
		for index := range parts {
			parts[index] = regexp.QuoteMeta(parts[index])
		}
		rules = append(rules, relabelRule{
			Action: "replace", SourceLabels: []string{"__name__", "id", "name", "units", "context"}, Separator: ";",
			Regex: strings.Join(parts, ";"), TargetLabel: "component", Replacement: strconv.FormatUint(uint64(sensor.Component), 10),
		})
	}
	rules = append(rules,
		relabelRule{Action: "keep", SourceLabels: []string{"component"}, Regex: "[0-9]+"},
		relabelRule{Action: "replace", SourceLabels: []string{"__name__"}, Regex: projection.FanFamily, TargetLabel: "__name__", Replacement: "datum_fleet_device_hardware_fan_speed_rpm"},
		relabelRule{Action: "replace", SourceLabels: []string{"__name__"}, Regex: projection.TemperatureFamily, TargetLabel: "__name__", Replacement: "datum_fleet_device_hardware_temperature_celsius"},
	)
	labels := map[string]string{
		projection.ProjectLabel: project, "project_uid": projectUID,
		"project_authority": authority, "device": device,
		"device_uid": deviceUID, "visibility": projection.Visibility,
	}
	keys := make([]string, 0, len(labels))
	for key := range labels {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		rules = append(rules, relabelRule{Action: "replace", TargetLabel: key, Replacement: labels[key]})
	}
	rules = append(rules, relabelRule{Action: "labelkeep", Regex: "__name__|component|" + strings.Join(keys, "|")})
	job := map[string]any{
		"job_name": "fleet-device-hardware", "scheme": endpoint.Scheme,
		"metrics_path": "/scrape", "params": map[string][]string{"target": {targetID}},
		"scrape_interval": "60s", "scrape_timeout": "55s", "honor_labels": false, "honor_timestamps": true,
		"follow_redirects": false, "static_configs": []any{map[string]any{"targets": []string{endpoint.Host}}},
		"metric_relabel_configs": rules,
	}
	if revision != "" {
		job["metrics_path"] = "/scrape/qualified"
		job["params"] = map[string][]string{"target": {targetID}, "revision": {revision}}
	}
	return json.MarshalIndent(map[string]any{"receivers": map[string]any{"prometheus/fleet_hardware_candidate": map[string]any{
		"config": map[string]any{"scrape_configs": []any{job}},
	}}}, "", "  ")
}

func safeSource(value string, empty bool) bool {
	if len(value) > 256 || (!empty && value == "") {
		return false
	}
	for _, character := range value {
		if character < 32 || character > 126 || character == ';' || character == '$' {
			return false
		}
	}
	return true
}
