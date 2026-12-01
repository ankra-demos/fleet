package hardwareotelconfig

import (
	"bytes"
	"encoding/json"
	qualification "go.datum.net/fleet/internal/hardwarequalification"
	"strings"
	"testing"
)

func TestCompileAssignmentTemperatureContext(t *testing.T) {
	for _, context := range []string{"CPU", "SystemBoard", "Intake", "cpu", "", " CPU ", "CPU.(Socket)+"} {
		t.Run(context, func(t *testing.T) {
			assignment := assignmentFixture()
			assignment.Sensors[1].Context = context
			revision := assignment.Revision()
			transport := MTLS{CAFile: "/run/ca.pem", CertFile: "/run/client.pem", KeyFile: "/run/client.key", ServerName: "exporter.example.invalid"}
			content, err := CompileAssignmentMTLS(assignment, "https://exporter.example.invalid:9448", transport)
			if err != nil {
				t.Fatal(err)
			}
			_, rules := decodeJob(t, content)
			if assignment.Sensors[1].Context != context || assignment.Revision() != revision {
				t.Fatal("compiler changed raw assignment or revision")
			}
			incoming := func() map[string]string {
				return map[string]string{"__name__": qualification.TemperatureFamily, "id": "temp-1", "name": "Inlet", "units": "celsius", "context": strings.ToLower(context), "component": "4095"}
			}
			output := applyRules(t, rules, incoming())
			if len(output) != 8 || output["__name__"] != "datum_fleet_device_hardware_temperature_celsius" || output["component"] != "3" || output["device_uid"] != assignment.DeviceUID {
				t.Fatalf("temperature lost or incorrectly normalized: %#v", output)
			}
			for key, value := range map[string]string{"context": "other", "id": "TEMP-1", "name": "inlet", "units": "Celsius", "__name__": qualification.FanFamily} {
				changed := incoming()
				changed[key] = value
				if applyRules(t, rules, changed) != nil {
					t.Fatalf("changed %s accepted", key)
				}
			}
			if context != strings.ToLower(context) {
				changed := incoming()
				changed["context"] = context
				if applyRules(t, rules, changed) != nil {
					t.Fatal("non-emitted mixed-case label accepted")
				}
			}
			fan := map[string]string{"__name__": qualification.FanFamily, "id": "fan-1", "name": "Fan", "units": "rpm"}
			if output := applyRules(t, rules, fan); output["__name__"] != "datum_fleet_device_hardware_fan_speed_rpm" || output["component"] != "2" {
				t.Fatal("fan behavior changed", output)
			}
		})
	}
}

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
