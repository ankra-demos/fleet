// Package hardwareotelconfig compiles trusted qualification evidence into a
// candidate Collector receiver fragment, not an authorized publishing pipeline.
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
	qualification "go.datum.net/fleet/internal/hardwarequalification"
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
	return compile(now, policy, snapshot, target, "")
}

func CompileQualified(now time.Time, policy projection.Policy, snapshot projection.Snapshot, target Target, bundle qualification.Bundle) ([]byte, error) {
	if err := bundle.Validate(now); err != nil || len(snapshot.Bindings) != 1 {
		return nil, ErrInvalid
	}
	binding := snapshot.Bindings[0]
	revision := bundle.Revision()
	if target.Namespace != bundle.Namespace || target.TargetID != bundle.Target || target.MappingRevision != revision ||
		target.PhysicalID != bundle.PhysicalID || target.EvidenceRef != bundle.EvidenceRef ||
		!target.QualifiedAt.Equal(bundle.QualifiedAt) || binding.Project.Name != bundle.Project ||
		binding.Project.AuthorityID != bundle.ProjectAuthority || binding.Project.UID != bundle.ProjectUID ||
		binding.Project.Evidence.Revision != bundle.ProjectRevision || binding.Device.Name != bundle.Device ||
		binding.Device.UID != bundle.DeviceUID || binding.Device.Evidence.Revision != bundle.DeviceRevision ||
		len(target.Sensors) != len(bundle.Sensors) {
		return nil, ErrInvalid
	}
	qualified := make(map[Sensor]bool, len(bundle.Sensors))
	for _, sensor := range bundle.Sensors {
		qualified[Sensor{Family: sensor.Family, Component: sensor.Component, ID: sensor.ID, Name: sensor.Name, Units: sensor.Units, Context: sensor.Context}] = true
	}
	for _, sensor := range target.Sensors {
		if !qualified[sensor] {
			return nil, ErrInvalid
		}
		delete(qualified, sensor)
	}
	return compile(now, policy, snapshot, target, revision)
}

func compile(now time.Time, policy projection.Policy, snapshot projection.Snapshot, target Target, revision string) ([]byte, error) {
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
	endpoint, err := url.Parse(target.ExporterURL)
	if err != nil || (endpoint.Scheme != "http" && endpoint.Scheme != "https") || endpoint.Host == "" ||
		endpoint.Hostname() == "" || endpoint.User != nil || endpoint.RawQuery != "" || endpoint.ForceQuery ||
		endpoint.Fragment != "" || endpoint.Opaque != "" || endpoint.RawPath != "" || endpoint.Path != "" ||
		strings.ContainsAny(target.ExporterURL, "$;\r\n\t") {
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
	sort.Slice(sensors, func(first, second int) bool {
		if sensors[first].Family != sensors[second].Family {
			return sensors[first].Family < sensors[second].Family
		}
		return sensors[first].Component < sensors[second].Component
	})
	rules := []relabelRule{{Action: "labeldrop", Regex: "component"}}
	for _, sensor := range sensors {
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
		projection.ProjectLabel: binding.Project.Name, "project_uid": binding.Project.UID,
		"project_authority": binding.Project.AuthorityID, "device": binding.Device.Name,
		"device_uid": binding.Device.UID, "visibility": projection.Visibility,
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
		"metrics_path": "/scrape", "params": map[string][]string{"target": {target.TargetID}},
		"scrape_interval": "60s", "scrape_timeout": "55s", "honor_labels": false, "honor_timestamps": true,
		"follow_redirects": false, "static_configs": []any{map[string]any{"targets": []string{endpoint.Host}}},
		"metric_relabel_configs": rules,
	}
	if revision != "" {
		job["metrics_path"] = "/scrape/qualified"
		job["params"] = map[string][]string{"target": {target.TargetID}, "revision": {revision}}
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
