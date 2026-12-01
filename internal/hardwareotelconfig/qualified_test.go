package hardwareotelconfig

import (
	"bytes"
	"encoding/json"
	qualification "go.datum.net/fleet/internal/hardwarequalification"
	"testing"
)

func assignmentFixture() qualification.Assignment {
	return qualification.Assignment{
		Target: "asset-a", ProjectAuthority: "api.example.invalid", Project: "owner", ProjectUID: "project-1",
		Namespace: "inventory", Device: "server-1", DeviceUID: "device-1", PhysicalID: "physical-1",
		SystemUUID: "11111111-2222-3333-4444-555555555555", Endpoint: "https://bmc.example.invalid",
		SystemPath: "/redfish/v1/Systems/Self", ChassisPath: "/redfish/v1/Chassis/Self", ThermalPath: "/redfish/v1/Chassis/Self/Thermal",
		Sensors: []qualification.SensorMapping{
			{Family: qualification.FanFamily, Component: 2, ID: "fan-1", Name: "Fan", Units: "rpm"},
			{Family: qualification.TemperatureFamily, Component: 3, ID: "temp-1", Name: "Inlet", Units: "celsius"},
		},
	}
}

func TestCompileAssignmentWithoutAuthorityOrClock(t *testing.T) {
	assignment := assignmentFixture()
	transport := MTLS{CAFile: "/run/ca.pem", CertFile: "/run/client.pem", KeyFile: "/run/client.key", ServerName: "exporter.example.invalid"}
	content, err := CompileAssignmentMTLS(assignment, "https://exporter.example.invalid:9448", transport)
	if err != nil {
		t.Fatal(err)
	}
	job, rules := decodeJob(t, content)
	var params map[string][]string
	if json.Unmarshal(job["params"], &params) != nil || len(params) != 2 || len(params["revision"]) != 1 || params["revision"][0] != assignment.Revision() || len(params["target"]) != 1 || params["target"][0] != assignment.Target {
		t.Fatal("wrong assignment binding")
	}
	for _, private := range []string{assignment.Endpoint, assignment.SystemUUID, assignment.PhysicalID, assignment.SystemPath} {
		if bytes.Contains(content, []byte(private)) {
			t.Fatalf("private source field leaked: %q", private)
		}
	}
	for _, label := range []string{"resourcemanager_datumapis_com_project_name", "project_uid", "project_authority", "device", "device_uid", "visibility"} {
		found := false
		for _, rule := range rules {
			if rule.TargetLabel == label {
				found = true
			}
		}
		if !found {
			t.Fatal("missing assigned label", label)
		}
	}
	again, err := CompileAssignmentMTLS(assignment, "https://exporter.example.invalid:9448", transport)
	if err != nil || !bytes.Equal(content, again) {
		t.Fatal("nondeterministic configuration")
	}
	assignment.Project = "new-owner"
	updated, err := CompileAssignmentMTLS(assignment, "https://exporter.example.invalid:9448", transport)
	if err != nil || bytes.Equal(content, updated) {
		t.Fatal("assignment change not bound")
	}
}
