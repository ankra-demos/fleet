// Package devicehardwaremetrics formats qualified inventory-owner readings.
package devicehardwaremetrics

import (
	"strconv"
	"time"

	qualification "go.datum.net/fleet/internal/hardwarequalification"
)

const ProjectLabel = "resourcemanager_datumapis_com_project_name"
const FanFamily = qualification.FanFamily
const TemperatureFamily = qualification.TemperatureFamily
const MaxComponent = qualification.MaxComponent
const Visibility = "inventory_owner"

var ErrAuthorityUnavailable = qualification.ErrAuthorityUnavailable
var ErrDuplicateReading = qualification.ErrDuplicateReading

type Evidence = qualification.Evidence
type Project = qualification.Project
type Device = qualification.Device
type Sensor = qualification.Sensor
type Mapping = qualification.Mapping
type Binding = qualification.Binding
type Snapshot = qualification.Snapshot
type Policy = qualification.Policy
type Reading = qualification.Reading

type Series struct {
	Name      string
	Labels    map[string]string
	Value     float64
	Timestamp time.Time
}

func ProjectReadings(now time.Time, policy Policy, snapshot Snapshot, readings []Reading) ([]Series, error) {
	qualified, err := qualification.ValidateReadings(now, policy, snapshot, readings)
	if err != nil {
		return nil, err
	}
	var result []Series
	for _, accepted := range qualified {
		binding, reading := accepted.Binding, accepted.Reading
		result = append(result, Series{
			Name: outputFamily(reading.Sensor.Family), Value: *reading.Value, Timestamp: reading.ObservedAt,
			Labels: map[string]string{
				ProjectLabel: binding.Project.Name, "project_uid": binding.Project.UID, "project_authority": binding.Project.AuthorityID,
				"device": binding.Device.Name, "device_uid": binding.Device.UID, "visibility": Visibility,
				"component": strconv.FormatUint(uint64(reading.Sensor.Component), 10),
			},
		})
	}
	return result, nil
}

func outputFamily(family string) string {
	switch family {
	case FanFamily:
		return "datum_fleet_device_hardware_fan_speed_rpm"
	case TemperatureFamily:
		return "datum_fleet_device_hardware_temperature_celsius"
	default:
		return ""
	}
}
