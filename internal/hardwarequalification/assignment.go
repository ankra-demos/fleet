package hardwarequalification

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"path"
	"strings"
)

var ErrInvalidAssignment = errors.New("invalid hardware assignment")

// Assignment is trusted control-plane configuration, not an ownership lease.
// Revision binds exporter and scraper configuration; it grants no authority.
type Assignment struct {
	Target           string          `json:"target"`
	ProjectAuthority string          `json:"projectAuthority"`
	Project          string          `json:"project"`
	ProjectUID       string          `json:"projectUID"`
	Namespace        string          `json:"namespace"`
	Device           string          `json:"device"`
	DeviceUID        string          `json:"deviceUID"`
	PhysicalID       string          `json:"physicalID"`
	SystemUUID       string          `json:"systemUUID"`
	Endpoint         string          `json:"endpoint"`
	SystemPath       string          `json:"systemPath"`
	ChassisPath      string          `json:"chassisPath"`
	ThermalPath      string          `json:"thermalPath"`
	Sensors          []SensorMapping `json:"sensors"`
}

func (assignment Assignment) Revision() string {
	body, err := json.Marshal(assignment)
	if err != nil {
		return ""
	}
	digest := sha256.Sum256(body)
	return hex.EncodeToString(digest[:])
}

func (assignment Assignment) Validate() error {
	if !targetName.MatchString(assignment.Target) || !deviceName.MatchString(assignment.Project) || !deviceName.MatchString(assignment.Namespace) || !deviceName.MatchString(assignment.Device) || !ValidUUID(assignment.SystemUUID) || assignment.Revision() == "" || len(assignment.Sensors) == 0 || len(assignment.Sensors) > 1024 {
		return ErrInvalidAssignment
	}
	for _, value := range []string{assignment.ProjectAuthority, assignment.ProjectUID, assignment.DeviceUID, assignment.PhysicalID} {
		if !identifier.MatchString(value) {
			return ErrInvalidAssignment
		}
	}
	endpoint, err := url.Parse(assignment.Endpoint)
	if err != nil || !validOrigin(endpoint) {
		return ErrInvalidAssignment
	}
	for _, selected := range []string{assignment.SystemPath, assignment.ChassisPath, assignment.ThermalPath} {
		parsed, err := url.Parse(selected)
		if err != nil || parsed.IsAbs() || parsed.Host != "" || parsed.RawQuery != "" || parsed.Fragment != "" || parsed.RawPath != "" || strings.Contains(selected, "\\") || !strings.HasPrefix(selected, "/redfish/v1/") || path.Clean(selected) != selected {
			return ErrInvalidAssignment
		}
	}
	raw, components := map[string]bool{}, map[Sensor]bool{}
	previous := ""
	for _, sensor := range assignment.Sensors {
		key := sensor.Family + "\x00" + sensor.ID
		identity := Sensor{Family: sensor.Family, Component: sensor.Component}
		if !validFamily(sensor.Family) || sensor.Component > MaxComponent || !boundedText(sensor.ID) || !boundedText(sensor.Name) || len(sensor.Context) > 256 || strings.ContainsAny(sensor.Context, "\x00\r\n") || raw[key] || components[identity] || key <= previous || (sensor.Family == FanFamily && (sensor.Units != "rpm" || sensor.Context != "")) || (sensor.Family == TemperatureFamily && sensor.Units != "celsius") {
			return ErrInvalidAssignment
		}
		raw[key], components[identity], previous = true, true, key
	}
	return nil
}
