package hardwarequalification

import (
	"encoding/json"
	"strings"
	"testing"
)

func staticAssignment() Assignment {
	return Assignment{Target: "asset-a", ProjectAuthority: "api.example.invalid", Project: "owner", ProjectUID: "project-1", Namespace: "inventory", Device: "server-1", DeviceUID: "device-1", PhysicalID: "physical-1", SystemUUID: "11111111-2222-3333-4444-555555555555", Endpoint: "https://bmc.example.invalid", SystemPath: "/redfish/v1/Systems/Self", ChassisPath: "/redfish/v1/Chassis/Self", ThermalPath: "/redfish/v1/Chassis/Self/Thermal", Sensors: []SensorMapping{{Family: FanFamily, Component: 0, ID: "fan-1", Name: "Fan", Units: "rpm"}, {Family: TemperatureFamily, Component: 1, ID: "temp-1", Name: "Inlet", Units: "celsius"}}}
}

func TestAssignmentHasNoLease(t *testing.T) {
	a := staticAssignment()
	if err := a.Validate(); err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(a)
	for _, field := range []string{"qualifiedAt", "expiresAt", "projectRevision", "deviceRevision", "evidenceRef"} {
		if strings.Contains(string(body), field) {
			t.Fatal("lease or authority evidence in assignment", field)
		}
	}
	revision := a.Revision()
	var decoded Assignment
	if json.Unmarshal(body, &decoded) != nil || decoded.Validate() != nil || decoded.Revision() != revision {
		t.Fatal("unstable configuration revision")
	}
	a.Project = "another-owner"
	if a.Validate() != nil || a.Revision() == revision {
		t.Fatal("owner assignment not bound to configuration digest")
	}
}

func TestAssignmentRejectsInvalidStructure(t *testing.T) {
	for name, mutate := range map[string]func(*Assignment){
		"target":        func(a *Assignment) { a.Target = "../target" },
		"project":       func(a *Assignment) { a.Project = "" },
		"uuid":          func(a *Assignment) { a.SystemUUID = "00000000-0000-0000-0000-000000000000" },
		"endpoint":      func(a *Assignment) { a.Endpoint = "http://bmc.example.invalid" },
		"path":          func(a *Assignment) { a.ThermalPath = "/redfish/v1/../secret" },
		"units":         func(a *Assignment) { a.Sensors[0].Units = "percent" },
		"duplicate":     func(a *Assignment) { a.Sensors = append(a.Sensors, a.Sensors[0]) },
		"component":     func(a *Assignment) { a.Sensors[0].Component = MaxComponent + 1 },
		"empty sensors": func(a *Assignment) { a.Sensors = nil },
	} {
		t.Run(name, func(t *testing.T) {
			a := staticAssignment()
			mutate(&a)
			if a.Validate() == nil {
				t.Fatal("invalid assignment accepted")
			}
		})
	}
}
