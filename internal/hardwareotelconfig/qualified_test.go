package hardwareotelconfig

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"

	projection "go.datum.net/fleet/internal/devicehardwaremetrics"
	qualification "go.datum.net/fleet/internal/hardwarequalification"
)

func qualifiedFixture() (time.Time, projection.Policy, projection.Snapshot, Target, qualification.Bundle) {
	now, policy, snapshot, target := fixture()
	binding := snapshot.Bindings[0]
	bundle := qualification.Bundle{
		Target: target.TargetID, ProjectAuthority: binding.Project.AuthorityID, Project: binding.Project.Name,
		ProjectUID: binding.Project.UID, ProjectRevision: binding.Project.Evidence.Revision,
		Namespace: "default", Device: binding.Device.Name, DeviceUID: binding.Device.UID, DeviceRevision: binding.Device.Evidence.Revision,
		PhysicalID: target.PhysicalID, SystemUUID: "11111111-2222-3333-4444-555555555555", Endpoint: "https://bmc.example.invalid",
		SystemPath: "/redfish/v1/Systems/Self", ChassisPath: "/redfish/v1/Chassis/Self", ThermalPath: "/redfish/v1/Chassis/Self/Thermal",
		QualifiedAt: target.QualifiedAt, ExpiresAt: now.Add(time.Hour), EvidenceRef: target.EvidenceRef,
	}
	for _, sensor := range target.Sensors {
		bundle.Sensors = append(bundle.Sensors, qualification.SensorMapping{Family: sensor.Family, Component: sensor.Component, ID: sensor.ID, Name: sensor.Name, Units: sensor.Units, Context: sensor.Context})
	}
	target.Namespace = bundle.Namespace
	target.MappingRevision = bundle.Revision()
	snapshot.Bindings[0].Mapping.Evidence.Revision = target.MappingRevision
	return now, policy, snapshot, target, bundle
}

func TestCompileQualified(t *testing.T) {
	now, policy, snapshot, target, bundle := qualifiedFixture()
	content, err := CompileQualified(now, policy, snapshot, target, bundle)
	if err != nil {
		t.Fatal(err)
	}
	job, _ := decodeJob(t, content)
	if string(job["metrics_path"]) != `"/scrape/qualified"` {
		t.Fatal("wrong qualified endpoint")
	}
	var params map[string][]string
	if err := json.Unmarshal(job["params"], &params); err != nil || len(params) != 2 || len(params["revision"]) != 1 || params["revision"][0] != bundle.Revision() || len(params["target"]) != 1 || params["target"][0] != bundle.Target {
		t.Fatal("wrong revision binding", err)
	}
	for _, private := range []string{bundle.Endpoint, bundle.SystemUUID, bundle.PhysicalID, bundle.EvidenceRef, bundle.SystemPath} {
		if bytes.Contains(content, []byte(private)) {
			t.Fatalf("private source field leaked: %q", private)
		}
	}
	target.Sensors[0], target.Sensors[1] = target.Sensors[1], target.Sensors[0]
	reordered, err := CompileQualified(now, policy, snapshot, target, bundle)
	if err != nil || !bytes.Equal(content, reordered) {
		t.Fatal("target sensor order changed output", err)
	}
}

func TestCompileQualifiedRejectsMismatches(t *testing.T) {
	mutations := map[string]func(*projection.Snapshot, *Target, *qualification.Bundle){
		"namespace": func(_ *projection.Snapshot, target *Target, _ *qualification.Bundle) { target.Namespace = "other" },
		"revision":  func(_ *projection.Snapshot, target *Target, _ *qualification.Bundle) { target.MappingRevision = "old" },
		"evidence":  func(_ *projection.Snapshot, target *Target, _ *qualification.Bundle) { target.EvidenceRef = "other" },
		"tuple": func(_ *projection.Snapshot, target *Target, _ *qualification.Bundle) {
			target.Sensors[0].Name = "other"
		},
		"project revision": func(snapshot *projection.Snapshot, _ *Target, _ *qualification.Bundle) {
			snapshot.Bindings[0].Project.Evidence.Revision = "new"
		},
		"device revision": func(snapshot *projection.Snapshot, _ *Target, _ *qualification.Bundle) {
			snapshot.Bindings[0].Device.Evidence.Revision = "new"
		},
		"project name": func(snapshot *projection.Snapshot, _ *Target, _ *qualification.Bundle) {
			snapshot.Bindings[0].Project.Name = "other"
		},
		"device name": func(snapshot *projection.Snapshot, _ *Target, _ *qualification.Bundle) {
			snapshot.Bindings[0].Device.Name = "other"
		},
		"source endpoint": func(_ *projection.Snapshot, _ *Target, bundle *qualification.Bundle) {
			bundle.Endpoint = "https://other.example.invalid"
		},
		"expiry": func(snapshot *projection.Snapshot, _ *Target, bundle *qualification.Bundle) {
			bundle.ExpiresAt = snapshot.Evidence.ObservedAt
		},
		"empty snapshot": func(snapshot *projection.Snapshot, _ *Target, _ *qualification.Bundle) { snapshot.Bindings = nil },
	}
	for name, mutate := range mutations {
		t.Run(name, func(t *testing.T) {
			now, policy, snapshot, target, bundle := qualifiedFixture()
			mutate(&snapshot, &target, &bundle)
			if output, err := CompileQualified(now, policy, snapshot, target, bundle); err == nil || output != nil {
				t.Fatal("mismatched qualification accepted")
			}
		})
	}
}
