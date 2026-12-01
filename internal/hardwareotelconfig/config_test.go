package hardwareotelconfig

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	projection "go.datum.net/fleet/internal/devicehardwaremetrics"
)

var update = flag.Bool("update", false, "update synthetic receiver golden fixture")

func fixture() (time.Time, projection.Policy, projection.Snapshot, Target) {
	now := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	evidence := projection.Evidence{Revision: "revision-1", ObservedAt: now.Add(-time.Second)}
	sensors := []projection.Sensor{{Family: projection.FanFamily, Component: 0}, {Family: projection.TemperatureFamily, Component: 7}}
	binding := projection.Binding{
		Project: projection.Project{Name: "synthetic-owner", UID: "project-uid", AuthorityID: "api.example.invalid", Evidence: evidence},
		Device:  projection.Device{Name: "synthetic-device", UID: "device-uid", OwnershipID: "ownership-1", OwnedSince: now.Add(-time.Hour), Evidence: evidence},
		Mapping: projection.Mapping{DeviceUID: "device-uid", PhysicalID: "physical-1", TargetID: "synthetic-target", ValidSince: now.Add(-time.Hour), Evidence: evidence, Sensors: sensors},
	}
	snapshot := projection.Snapshot{Complete: true, Evidence: evidence, Bindings: []projection.Binding{binding}}
	target := Target{DeviceUID: "device-uid", PhysicalID: "physical-1", TargetID: "synthetic-target", MappingRevision: "revision-1", QualifiedAt: binding.Mapping.ValidSince,
		EvidenceRef: "synthetic-qualification", ExporterURL: "http://127.0.0.1:19348", Sensors: []Sensor{
			{Family: projection.FanFamily, Component: 0, ID: "fan-1", Name: "Fan (A)+", Units: "rpm"},
			{Family: projection.TemperatureFamily, Component: 7, ID: "temp-1", Name: "Inlet", Units: "celsius", Context: "Intake"},
		}}
	return now, projection.Policy{MaxAuthorityAge: time.Minute, MaxSampleAge: time.Minute}, snapshot, target
}

func decodeJob(t *testing.T, content []byte) (map[string]json.RawMessage, []relabelRule) {
	t.Helper()
	var document struct {
		Receivers map[string]struct {
			Config struct {
				Jobs []map[string]json.RawMessage `json:"scrape_configs"`
			} `json:"config"`
		} `json:"receivers"`
	}
	if err := json.Unmarshal(content, &document); err != nil {
		t.Fatal(err)
	}
	if len(document.Receivers) != 1 || len(document.Receivers["prometheus/fleet_hardware_candidate"].Config.Jobs) != 1 {
		t.Fatal("expected exactly one receiver and scrape job")
	}
	job := document.Receivers["prometheus/fleet_hardware_candidate"].Config.Jobs[0]
	var rules []relabelRule
	if err := json.Unmarshal(job["metric_relabel_configs"], &rules); err != nil {
		t.Fatal(err)
	}
	return job, rules
}

func TestCompileGolden(t *testing.T) {
	now, policy, snapshot, target := fixture()
	content, err := Compile(now, policy, snapshot, target)
	if err != nil {
		t.Fatal(err)
	}
	if *update {
		if err := os.WriteFile("testdata/receiver.json", append(content, '\n'), 0600); err != nil {
			t.Fatal(err)
		}
	}
	golden, err := os.ReadFile("testdata/receiver.json")
	if err != nil || !bytes.Equal(bytes.TrimSpace(golden), content) {
		t.Fatalf("receiver fixture mismatch: %v", err)
	}
	job, _ := decodeJob(t, content)
	for key, expected := range map[string]string{"metrics_path": `"/scrape"`, "scrape_interval": `"60s"`, "scrape_timeout": `"55s"`, "honor_labels": "false", "honor_timestamps": "true", "follow_redirects": "false"} {
		if string(job[key]) != expected {
			t.Fatalf("%s = %s", key, job[key])
		}
	}
	var groups []struct{ Targets []string }
	if err := json.Unmarshal(job["static_configs"], &groups); err != nil || len(groups) != 1 || len(groups[0].Targets) != 1 || groups[0].Targets[0] != "127.0.0.1:19348" {
		t.Fatal("unexpected scrape targets", err)
	}
	target.Sensors[0], target.Sensors[1] = target.Sensors[1], target.Sensors[0]
	reordered, err := Compile(now, policy, snapshot, target)
	if err != nil || !bytes.Equal(reordered, content) {
		t.Fatal("sensor ordering changes output", err)
	}
	if bytes.Contains(content, []byte("service")) || bytes.Contains(content, []byte("exporters")) {
		t.Fatal("receiver prototype must not activate export")
	}
}

func applyRules(t *testing.T, rules []relabelRule, labels map[string]string) map[string]string {
	t.Helper()
	for _, rule := range rules {
		pattern := rule.Regex
		if pattern == "" {
			pattern = "(.*)"
		}
		matcher := regexp.MustCompile("^(?:" + pattern + ")$")
		values := make([]string, len(rule.SourceLabels))
		for index, label := range rule.SourceLabels {
			values[index] = labels[label]
		}
		matched := matcher.MatchString(strings.Join(values, rule.Separator))
		switch rule.Action {
		case "labeldrop", "labelkeep":
			for label := range labels {
				if matcher.MatchString(label) == (rule.Action == "labeldrop") {
					delete(labels, label)
				}
			}
		case "replace":
			if matched {
				labels[rule.TargetLabel] = rule.Replacement
			}
		case "keep":
			if !matched {
				return nil
			}
		default:
			t.Fatal("unexpected rule", rule.Action)
		}
	}
	return labels
}

func TestQualifiedLabelsOnly(t *testing.T) {
	now, policy, snapshot, target := fixture()
	content, err := Compile(now, policy, snapshot, target)
	if err != nil {
		t.Fatal(err)
	}
	_, rules := decodeJob(t, content)
	for _, sensor := range target.Sensors {
		if sensor.Family == projection.TemperatureFamily {
			sensor.Context = strings.ToLower(sensor.Context)
		}
		incoming := map[string]string{"__name__": sensor.Family, "id": sensor.ID, "name": sensor.Name, "units": sensor.Units, "context": sensor.Context,
			"component": "4095", "device": "forged", "device_uid": "forged", "project_uid": "forged", "project_authority": "forged",
			projection.ProjectLabel: "forged", "visibility": "forged", "job": "transport", "instance": "private-address", "serial": "private"}
		output := applyRules(t, rules, incoming)
		if len(output) != 8 || output["device"] != "synthetic-device" || output["device_uid"] != "device-uid" || output[projection.ProjectLabel] != "synthetic-owner" ||
			output["project_uid"] != "project-uid" || output["project_authority"] != "api.example.invalid" || output["visibility"] != "inventory_owner" {
			t.Fatalf("unexpected labels: %#v", output)
		}
		expectedFamily, expectedComponent := "datum_fleet_device_hardware_fan_speed_rpm", "0"
		if sensor.Family == projection.TemperatureFamily {
			expectedFamily, expectedComponent = "datum_fleet_device_hardware_temperature_celsius", "7"
		}
		if output["__name__"] != expectedFamily || output["component"] != expectedComponent {
			t.Fatal("incorrect normalization", output)
		}
	}
	for _, mutation := range []map[string]string{
		{"__name__": "idrac_system_health"}, {"id": "fan-2"}, {"name": "Fan A"}, {"units": "rps"}, {"context": "forged"},
		{"__name__": "datum_fleet_device_hardware_fan_speed_rpm"},
	} {
		incoming := map[string]string{"__name__": projection.FanFamily, "id": "fan-1", "name": "Fan (A)+", "units": "rpm", "component": "0"}
		for key, value := range mutation {
			incoming[key] = value
		}
		if applyRules(t, rules, incoming) != nil {
			t.Fatalf("unqualified source accepted: %#v", mutation)
		}
	}
}

func TestInvalidEvidence(t *testing.T) {
	tests := map[string]func(*projection.Snapshot, *Target){
		"incomplete": func(snapshot *projection.Snapshot, _ *Target) { snapshot.Complete = false },
		"expired": func(snapshot *projection.Snapshot, _ *Target) {
			snapshot.Bindings[0].Device.Evidence.ObservedAt = snapshot.Evidence.ObservedAt.Add(-time.Minute)
		},
		"future": func(snapshot *projection.Snapshot, _ *Target) {
			snapshot.Evidence.ObservedAt = snapshot.Evidence.ObservedAt.Add(time.Hour)
		},
		"deleting":               func(snapshot *projection.Snapshot, _ *Target) { snapshot.Bindings[0].Device.Deleting = true },
		"deleting project":       func(snapshot *projection.Snapshot, _ *Target) { snapshot.Bindings[0].Project.Deleting = true },
		"replacement":            func(snapshot *projection.Snapshot, _ *Target) { snapshot.Bindings[0].Device.UID = "replacement" },
		"physical":               func(_ *projection.Snapshot, target *Target) { target.PhysicalID = "another" },
		"target":                 func(_ *projection.Snapshot, target *Target) { target.TargetID = "another" },
		"revision":               func(_ *projection.Snapshot, target *Target) { target.MappingRevision = "another" },
		"qualification time":     func(_ *projection.Snapshot, target *Target) { target.QualifiedAt = target.QualifiedAt.Add(time.Second) },
		"qualification evidence": func(_ *projection.Snapshot, target *Target) { target.EvidenceRef = "" },
		"missing sensor":         func(_ *projection.Snapshot, target *Target) { target.Sensors = target.Sensors[:1] },
		"component mismatch":     func(_ *projection.Snapshot, target *Target) { target.Sensors[0].Component = 99 },
		"component overflow": func(snapshot *projection.Snapshot, target *Target) {
			snapshot.Bindings[0].Mapping.Sensors[0].Component = 4096
			target.Sensors[0].Component = 4096
		},
		"duplicate component":   func(_ *projection.Snapshot, target *Target) { target.Sensors[1] = target.Sensors[0] },
		"tuple injection":       func(_ *projection.Snapshot, target *Target) { target.Sensors[0].Name = "bad;name" },
		"environment injection": func(_ *projection.Snapshot, target *Target) { target.Sensors[0].Name = "${env:SECRET}" },
		"units":                 func(_ *projection.Snapshot, target *Target) { target.Sensors[0].Units = "rps" },
		"url credentials": func(_ *projection.Snapshot, target *Target) {
			target.ExporterURL = "http://user:password@example.invalid"
		},
		"url query":         func(_ *projection.Snapshot, target *Target) { target.ExporterURL += "?target=wrong" },
		"url path":          func(_ *projection.Snapshot, target *Target) { target.ExporterURL += "/scrape" },
		"url interpolation": func(_ *projection.Snapshot, target *Target) { target.ExporterURL = "http://${env:HOST}" },
		"multiple devices": func(snapshot *projection.Snapshot, _ *Target) {
			snapshot.Bindings = append(snapshot.Bindings, snapshot.Bindings[0])
		},
		"empty inventory": func(snapshot *projection.Snapshot, _ *Target) { snapshot.Bindings = nil },
	}
	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			now, policy, snapshot, target := fixture()
			mutate(&snapshot, &target)
			if result, err := Compile(now, policy, snapshot, target); err == nil || result != nil {
				t.Fatal("invalid evidence produced configuration")
			}
		})
	}
}

func TestExporterPorts(t *testing.T) {
	for _, origin := range []string{"http://example.invalid:0", "http://example.invalid:65536", "http://example.invalid:", "http://[::1]:65536"} {
		now, policy, snapshot, target := fixture()
		target.ExporterURL = origin
		if result, err := Compile(now, policy, snapshot, target); err == nil || result != nil {
			t.Errorf("accepted invalid origin %q", origin)
		}
	}
	for _, origin := range []string{"http://example.invalid:1", "https://example.invalid:65535", "http://[::1]:9348", "https://[2001:db8::1]"} {
		now, policy, snapshot, target := fixture()
		target.ExporterURL = origin
		if _, err := Compile(now, policy, snapshot, target); err != nil {
			t.Errorf("rejected valid origin %q: %v", origin, err)
		}
	}
}

func TestConcurrentImmutableCompilation(t *testing.T) {
	now, policy, snapshot, target := fixture()
	expected, err := Compile(now, policy, snapshot, target)
	if err != nil {
		t.Fatal(err)
	}
	var workers sync.WaitGroup
	for range 16 {
		workers.Go(func() {
			actual, err := Compile(now, policy, snapshot, target)
			if err != nil || !bytes.Equal(actual, expected) {
				t.Error("non-deterministic compilation", err)
			}
		})
	}
	workers.Wait()
	if snapshot.Bindings[0].Mapping.Sensors[0].Family != projection.FanFamily || target.Sensors[0].Family != projection.FanFamily {
		t.Fatal("compiler mutated caller inputs")
	}
}
