package hardwareotelconfig

import (
	"encoding/json"
	"net"
	"net/url"
	"path"
	"regexp"
	"strings"

	qualification "go.datum.net/fleet/internal/hardwarequalification"
)

type MTLS struct {
	CAFile     string `json:"ca_file"`
	CertFile   string `json:"cert_file"`
	KeyFile    string `json:"key_file"`
	ServerName string `json:"server_name"`
}

// CompileAssignmentMTLS compiles trusted static control-plane configuration.
// No inventory observation, current time, expiry, or ownership lease is required.
func CompileAssignmentMTLS(assignment qualification.Assignment, exporterURL string, transport MTLS) ([]byte, error) {
	if assignment.Validate() != nil {
		return nil, ErrInvalid
	}
	sensors := make([]Sensor, 0, len(assignment.Sensors))
	for _, sensor := range assignment.Sensors {
		if !safeSource(sensor.ID, false) || !safeSource(sensor.Name, false) || !safeSource(sensor.Context, true) {
			return nil, ErrInvalid
		}
		sensors = append(sensors, Sensor{Family: sensor.Family, Component: sensor.Component, ID: sensor.ID, Name: sensor.Name, Units: sensor.Units, Context: sensor.Context})
	}
	content, err := render(exporterURL, assignment.Target, assignment.Revision(), assignment.Project, assignment.ProjectUID, assignment.ProjectAuthority, assignment.Device, assignment.DeviceUID, sensors)
	if err != nil {
		return nil, err
	}
	return withMTLS(content, exporterURL, transport)
}

func withMTLS(content []byte, exporterURL string, transport MTLS) ([]byte, error) {
	endpoint, err := url.Parse(exporterURL)
	if err != nil || endpoint.Scheme != "https" {
		return nil, ErrInvalid
	}
	files := map[string]bool{}
	for _, filename := range []string{transport.CAFile, transport.CertFile, transport.KeyFile} {
		if !path.IsAbs(filename) || path.Clean(filename) != filename || filename == "/" ||
			strings.ContainsAny(filename, "$\\\r\n\t") || !safeSource(filename, false) || files[filename] {
			return nil, ErrInvalid
		}
		files[filename] = true
	}
	if !validServerName(transport.ServerName) {
		return nil, ErrInvalid
	}
	var document struct {
		Receivers map[string]struct {
			Config struct {
				ScrapeConfigs []map[string]any `json:"scrape_configs"`
			} `json:"config"`
		} `json:"receivers"`
	}
	if json.Unmarshal(content, &document) != nil {
		return nil, ErrInvalid
	}
	job := document.Receivers["prometheus/fleet_hardware_candidate"].Config.ScrapeConfigs[0]
	job["tls_config"] = map[string]any{
		"ca_file": transport.CAFile, "cert_file": transport.CertFile, "key_file": transport.KeyFile,
		"server_name": transport.ServerName, "min_version": "TLS12", "insecure_skip_verify": false,
	}
	return json.Marshal(document)
}

func validServerName(name string) bool {
	if net.ParseIP(name) != nil {
		return true
	}
	if len(name) == 0 || len(name) > 253 {
		return false
	}
	labelPattern := regexp.MustCompile(`^[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?$`)
	for _, label := range strings.Split(name, ".") {
		if !labelPattern.MatchString(label) {
			return false
		}
	}
	return true
}
