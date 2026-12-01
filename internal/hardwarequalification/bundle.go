package hardwarequalification

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type SensorMapping struct {
	Family    string `json:"family"`
	Component uint32 `json:"component"`
	ID        string `json:"id"`
	Name      string `json:"name"`
	Units     string `json:"units"`
	Context   string `json:"context"`
}

type Bundle struct {
	Target           string          `json:"target"`
	ProjectAuthority string          `json:"projectAuthority"`
	Project          string          `json:"project"`
	ProjectUID       string          `json:"projectUID"`
	ProjectRevision  string          `json:"projectRevision"`
	Namespace        string          `json:"namespace"`
	Device           string          `json:"device"`
	DeviceUID        string          `json:"deviceUID"`
	DeviceRevision   string          `json:"deviceRevision"`
	PhysicalID       string          `json:"physicalID"`
	SystemUUID       string          `json:"systemUUID"`
	Endpoint         string          `json:"endpoint"`
	SystemPath       string          `json:"systemPath"`
	ChassisPath      string          `json:"chassisPath"`
	ThermalPath      string          `json:"thermalPath"`
	QualifiedAt      time.Time       `json:"qualifiedAt"`
	ExpiresAt        time.Time       `json:"expiresAt"`
	EvidenceRef      string          `json:"evidenceRef"`
	Sensors          []SensorMapping `json:"sensors"`
}

var canonicalUUID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
var targetName = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,128}$`)

func ValidUUID(value string) bool {
	return canonicalUUID.MatchString(value) && value != "00000000-0000-0000-0000-000000000000"
}

func (bundle Bundle) Revision() string {
	body, err := json.Marshal(bundle)
	if err != nil {
		return ""
	}
	digest := sha256.Sum256(body)
	return hex.EncodeToString(digest[:])
}

func (bundle Bundle) Validate(now time.Time) error {
	if now.IsZero() || !targetName.MatchString(bundle.Target) || !deviceName.MatchString(bundle.Project) || !deviceName.MatchString(bundle.Namespace) || !deviceName.MatchString(bundle.Device) || !ValidUUID(bundle.SystemUUID) || bundle.QualifiedAt.IsZero() || bundle.QualifiedAt.After(now) || !bundle.ExpiresAt.After(now) || !bundle.ExpiresAt.After(bundle.QualifiedAt) || bundle.Revision() == "" || !boundedText(bundle.EvidenceRef) || len(bundle.Sensors) == 0 || len(bundle.Sensors) > 1024 {
		return ErrAuthorityUnavailable
	}
	for _, value := range []string{bundle.ProjectAuthority, bundle.ProjectUID, bundle.ProjectRevision, bundle.DeviceUID, bundle.DeviceRevision, bundle.PhysicalID} {
		if !identifier.MatchString(value) {
			return ErrAuthorityUnavailable
		}
	}
	endpoint, err := url.Parse(bundle.Endpoint)
	if err != nil || !validOrigin(endpoint) {
		return ErrAuthorityUnavailable
	}
	for _, selected := range []string{bundle.SystemPath, bundle.ChassisPath, bundle.ThermalPath} {
		parsed, err := url.Parse(selected)
		if err != nil || parsed.IsAbs() || parsed.Host != "" || parsed.RawQuery != "" || parsed.Fragment != "" || parsed.RawPath != "" || strings.Contains(selected, "\\") || !strings.HasPrefix(selected, "/redfish/v1/") || path.Clean(selected) != selected {
			return ErrAuthorityUnavailable
		}
	}
	raw, components := map[string]bool{}, map[Sensor]bool{}
	previous := ""
	for _, sensor := range bundle.Sensors {
		key := sensor.Family + "\x00" + sensor.ID
		identity := Sensor{Family: sensor.Family, Component: sensor.Component}
		if !validFamily(sensor.Family) || sensor.Component > MaxComponent || !boundedText(sensor.ID) || !boundedText(sensor.Name) || len(sensor.Context) > 256 || strings.ContainsAny(sensor.Context, "\x00\r\n") || raw[key] || components[identity] || key <= previous || (sensor.Family == FanFamily && (sensor.Units != "rpm" || sensor.Context != "")) || (sensor.Family == TemperatureFamily && sensor.Units != "celsius") {
			return ErrAuthorityUnavailable
		}
		raw[key], components[identity], previous = true, true, key
	}
	return nil
}

func validOrigin(endpoint *url.URL) bool {
	if endpoint.Scheme != "https" || endpoint.Hostname() == "" || endpoint.User != nil || endpoint.RawQuery != "" || endpoint.ForceQuery || endpoint.Fragment != "" || endpoint.Opaque != "" || endpoint.RawPath != "" || (endpoint.Path != "" && endpoint.Path != "/") || strings.HasSuffix(endpoint.Host, ":") {
		return false
	}
	if port := endpoint.Port(); port != "" {
		value, err := strconv.Atoi(port)
		if err != nil || value < 1 || value > 65535 {
			return false
		}
	}
	return true
}

func boundedText(value string) bool {
	return len(value) > 0 && len(value) <= 256 && !strings.ContainsAny(value, "\x00\r\n")
}
