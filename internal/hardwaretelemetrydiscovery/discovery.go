package hardwaretelemetrydiscovery

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"time"

	"go.datum.net/fleet/internal/hardwareotelconfig"
	qualification "go.datum.net/fleet/internal/hardwarequalification"
)

type Device struct {
	Target, ProjectAuthority, Project, ProjectUID, Namespace, Name, UID, SystemUUID, Endpoint string
}

type Credential struct {
	Username, Password, SPKISHA256 string
}

type Ledger struct {
	Next    map[string]uint32
	Entries map[string]uint32
}

var ErrDiscovery = errors.New("hardware sensor discovery unavailable")

type reference struct {
	ID string `json:"@odata.id"`
}

type system struct {
	UUID  string
	Links struct{ Chassis []reference }
}

type thermal struct {
	FansNext          string `json:"Fans@odata.nextLink"`
	TemperaturesNext  string `json:"Temperatures@odata.nextLink"`
	FansCount         *int   `json:"Fans@odata.count"`
	TemperaturesCount *int   `json:"Temperatures@odata.count"`
	Fans              []struct {
		MemberId, Name, FanName, Units, ReadingUnits string
		Reading, CurrentReading                      *float64
		Status                                       struct{ State, Health string }
	}
	Temperatures []struct {
		MemberId, Name, PhysicalContext string
		ReadingCelsius                  *float64
		Status                          struct{ State, Health string }
	}
}

func Discover(ctx context.Context, device Device, credential Credential, ledger Ledger) (qualification.Assignment, Ledger, error) {
	assignment, next, err := discover(ctx, device, credential, ledger)
	if err != nil {
		return qualification.Assignment{}, ledger, ErrDiscovery
	}
	return assignment, next, nil
}

func discover(ctx context.Context, device Device, credential Credential, ledger Ledger) (qualification.Assignment, Ledger, error) {
	assignment := qualification.Assignment{
		Target: device.Target, ProjectAuthority: device.ProjectAuthority, Project: device.Project,
		ProjectUID: device.ProjectUID, Namespace: device.Namespace, Device: device.Name,
		DeviceUID: device.UID, PhysicalID: device.SystemUUID, SystemUUID: device.SystemUUID, Endpoint: device.Endpoint,
		SystemPath: "/redfish/v1/Systems/check", ChassisPath: "/redfish/v1/Chassis/check", ThermalPath: "/redfish/v1/Chassis/check/Thermal",
		Sensors: []qualification.SensorMapping{{Family: qualification.FanFamily, ID: "check", Name: "check", Units: "rpm"}},
	}
	if assignment.Validate() != nil {
		return qualification.Assignment{}, ledger, ErrDiscovery
	}
	next, err := cloneLedger(ledger)
	if err != nil {
		return qualification.Assignment{}, ledger, err
	}
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	reader, err := newReader(ctx, device.Endpoint, credential)
	if err != nil {
		return qualification.Assignment{}, ledger, err
	}
	defer reader.client.CloseIdleConnections()
	var root struct{ Systems, Chassis reference }
	rootURL, err := reader.get(reader.base, "/redfish/v1/", &root)
	if err != nil {
		return qualification.Assignment{}, ledger, err
	}
	systems, err := reader.members(rootURL, root.Systems.ID)
	if err != nil || len(systems) != 1 {
		return qualification.Assignment{}, ledger, ErrDiscovery
	}
	var selected system
	systemURL, err := reader.get(reader.base, systems[0], &selected)
	if err != nil || !uuidMatches(selected.UUID, device.SystemUUID) || len(selected.Links.Chassis) != 1 {
		return qualification.Assignment{}, ledger, ErrDiscovery
	}
	chassisURL, err := reader.resolve(systemURL, selected.Links.Chassis[0].ID)
	if err != nil {
		return qualification.Assignment{}, ledger, err
	}
	chassis, err := reader.members(rootURL, root.Chassis.ID)
	if err != nil {
		return qualification.Assignment{}, ledger, err
	}
	found := false
	for _, member := range chassis {
		found = found || member == chassisURL.String()
	}
	if !found {
		return qualification.Assignment{}, ledger, ErrDiscovery
	}
	var enclosure struct {
		Thermal reference
		Links   struct{ ComputerSystems []reference }
	}
	if _, err = reader.get(reader.base, chassisURL.String(), &enclosure); err != nil || len(enclosure.Links.ComputerSystems) != 1 {
		return qualification.Assignment{}, ledger, ErrDiscovery
	}
	reciprocal, err := reader.resolve(chassisURL, enclosure.Links.ComputerSystems[0].ID)
	if err != nil || reciprocal.String() != systemURL.String() {
		return qualification.Assignment{}, ledger, ErrDiscovery
	}
	var sensors thermal
	thermalURL, err := reader.get(chassisURL, enclosure.Thermal.ID, &sensors)
	if err != nil || sensors.FansNext != "" || sensors.TemperaturesNext != "" || len(sensors.Fans)+len(sensors.Temperatures) > 1024 ||
		(sensors.FansCount != nil && *sensors.FansCount != len(sensors.Fans)) || (sensors.TemperaturesCount != nil && *sensors.TemperaturesCount != len(sensors.Temperatures)) {
		return qualification.Assignment{}, ledger, ErrDiscovery
	}
	assignment.SystemPath, assignment.ChassisPath, assignment.ThermalPath = systemURL.Path, chassisURL.Path, thermalURL.Path
	assignment.Sensors = nil
	for _, fan := range sensors.Fans {
		name, units := fan.Name, fan.ReadingUnits
		if fan.FanName != "" {
			name = fan.FanName
		}
		if units == "" {
			units = fan.Units
		}
		if units == "RPM" {
			units = "rpm"
		}
		assignment.Sensors = append(assignment.Sensors, qualification.SensorMapping{Family: qualification.FanFamily, ID: fan.MemberId, Name: name, Units: units})
	}
	for _, temperature := range sensors.Temperatures {
		assignment.Sensors = append(assignment.Sensors, qualification.SensorMapping{Family: qualification.TemperatureFamily, ID: temperature.MemberId, Name: temperature.Name, Units: "celsius", Context: temperature.PhysicalContext})
	}
	sort.Slice(assignment.Sensors, func(left, right int) bool {
		return assignment.Sensors[left].Family+"\x00"+assignment.Sensors[left].ID < assignment.Sensors[right].Family+"\x00"+assignment.Sensors[right].ID
	})
	for index := range assignment.Sensors {
		sensor := &assignment.Sensors[index]
		key := sensorKey(*sensor)
		component, exists := next.Entries[key]
		if !exists {
			component = next.Next[sensor.Family]
			if component > qualification.MaxComponent {
				return qualification.Assignment{}, ledger, ErrDiscovery
			}
			next.Entries[key] = component
			next.Next[sensor.Family] = component + 1
		}
		sensor.Component = component
	}
	if assignment.Validate() != nil {
		return qualification.Assignment{}, ledger, ErrDiscovery
	}
	if _, err := hardwareotelconfig.CompileAssignmentMTLS(assignment, "https://exporter.example.invalid", hardwareotelconfig.MTLS{
		CAFile: "/synthetic/ca.pem", CertFile: "/synthetic/cert.pem", KeyFile: "/synthetic/key.pem", ServerName: "exporter.example.invalid",
	}); err != nil {
		return qualification.Assignment{}, ledger, ErrDiscovery
	}
	var after system
	if _, err := reader.get(reader.base, systemURL.String(), &after); err != nil || !uuidMatches(after.UUID, device.SystemUUID) || ctx.Err() != nil {
		return qualification.Assignment{}, ledger, ErrDiscovery
	}
	return assignment, next, nil
}

func uuidMatches(observed, expected string) bool {
	return qualification.ValidUUID(expected) && strings.ToLower(observed) == expected
}

func sensorKey(sensor qualification.SensorMapping) string {
	encoded, _ := json.Marshal([5]string{sensor.Family, sensor.ID, sensor.Name, sensor.Units, sensor.Context})
	return string(encoded)
}

func cloneLedger(ledger Ledger) (Ledger, error) {
	next := Ledger{Next: map[string]uint32{}, Entries: map[string]uint32{}}
	counts := map[string]uint32{}
	reserved := map[qualification.Sensor]bool{}
	for family, value := range ledger.Next {
		if (family != qualification.FanFamily && family != qualification.TemperatureFamily) || value > qualification.MaxComponent+1 {
			return Ledger{}, ErrDiscovery
		}
		next.Next[family] = value
	}
	for key, component := range ledger.Entries {
		var tuple []string
		if json.Unmarshal([]byte(key), &tuple) != nil || len(tuple) != 5 {
			return Ledger{}, ErrDiscovery
		}
		sensor := qualification.SensorMapping{Family: tuple[0], ID: tuple[1], Name: tuple[2], Units: tuple[3], Context: tuple[4], Component: component}
		identity := qualification.Sensor{Family: sensor.Family, Component: component}
		if sensorKey(sensor) != key || !validTuple(sensor) || component > qualification.MaxComponent || component >= next.Next[sensor.Family] || reserved[identity] {
			return Ledger{}, ErrDiscovery
		}
		reserved[identity] = true
		counts[sensor.Family]++
		next.Entries[key] = component
	}
	for family, value := range next.Next {
		if counts[family] != value {
			return Ledger{}, ErrDiscovery
		}
	}
	return next, nil
}

func validTuple(sensor qualification.SensorMapping) bool {
	if sensor.Family != qualification.FanFamily && sensor.Family != qualification.TemperatureFamily {
		return false
	}
	if (sensor.Family == qualification.FanFamily && (sensor.Units != "rpm" || sensor.Context != "")) || (sensor.Family == qualification.TemperatureFamily && sensor.Units != "celsius") {
		return false
	}
	for index, value := range []string{sensor.ID, sensor.Name, sensor.Context} {
		if len(value) > 256 || (index != 2 && value == "") {
			return false
		}
		for _, character := range value {
			if character < 32 || character > 126 || character == ';' || character == '$' {
				return false
			}
		}
	}
	return true
}
