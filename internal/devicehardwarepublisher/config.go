// Package devicehardwarepublisher adapts authenticated inventory and an
// operator-qualified collector mapping to the inventory-owner projection.
package devicehardwarepublisher

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	projection "go.datum.net/fleet/internal/devicehardwaremetrics"
)

const MaxConfigBytes = 1 << 20

var token = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._:-]{0,252}$`)
var name = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]{0,251}[a-z0-9])?$`)
var ErrInvalid = errors.New("invalid publisher configuration or evidence")

// Config is trusted operator configuration, not tenant input. EvidenceRef is
// an audit reference, not a signature: protection and qualification are external.
type Config struct {
	MiloKubeconfig      string          `json:"miloKubeconfig"`
	Project             string          `json:"project"`
	ProjectUID          string          `json:"projectUID"`
	ProjectAuthority    string          `json:"projectAuthority"`
	Namespace           string          `json:"namespace"`
	PrometheusURL       string          `json:"prometheusURL"`
	Job                 string          `json:"job"`
	Cluster             string          `json:"cluster"`
	TimeoutSeconds      int             `json:"timeoutSeconds"`
	MaxSampleAgeSeconds int             `json:"maxSampleAgeSeconds"`
	MaxResponseBytes    int64           `json:"maxResponseBytes"`
	Devices             []DeviceMapping `json:"devices"`
}
type DeviceMapping struct {
	Name        string          `json:"name"`
	UID         string          `json:"uid"`
	PhysicalID  string          `json:"physicalID"`
	TargetID    string          `json:"targetID"`
	Instance    string          `json:"instance"`
	Revision    string          `json:"revision"`
	EvidenceRef string          `json:"evidenceRef"`
	QualifiedAt time.Time       `json:"qualifiedAt"`
	Sensors     []SensorMapping `json:"sensors"`
}
type SensorMapping struct {
	Family    string `json:"family"`
	Component uint32 `json:"component"`
	ID        string `json:"id"`
	Name      string `json:"name"`
	Units     string `json:"units"`
	Context   string `json:"context"`
}

func ReadConfig(path string) (Config, []byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return Config{}, nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, MaxConfigBytes+1))
	if err != nil || len(b) > MaxConfigBytes {
		return Config{}, nil, ErrInvalid
	}
	c, err := ParseConfig(b)
	return c, b, err
}
func ParseConfig(b []byte) (Config, error) {
	var c Config
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if d.Decode(&c) != nil || d.Decode(new(any)) != io.EOF {
		return c, ErrInvalid
	}
	// Component zero is valid, but it must be an explicit stable assignment.
	var presence struct {
		Devices []struct {
			Sensors []struct {
				Component *uint32 `json:"component"`
			} `json:"sensors"`
		} `json:"devices"`
	}
	if json.Unmarshal(b, &presence) != nil {
		return c, ErrInvalid
	}
	for _, device := range presence.Devices {
		for _, sensor := range device.Sensors {
			if sensor.Component == nil {
				return c, ErrInvalid
			}
		}
	}
	return c, c.Validate()
}
func (c Config) Validate() error {
	if c.MiloKubeconfig == "" || !name.MatchString(c.Project) || !name.MatchString(c.Namespace) || !token.MatchString(c.ProjectUID) || !token.MatchString(c.ProjectAuthority) || !bounded(c.Job) || !bounded(c.Cluster) || c.TimeoutSeconds < 1 || c.TimeoutSeconds > 30 || c.MaxSampleAgeSeconds < 1 || c.MaxSampleAgeSeconds > 600 || c.MaxResponseBytes < 1024 || c.MaxResponseBytes > 8<<20 || len(c.Devices) == 0 || len(c.Devices) > 32 {
		return ErrInvalid
	}
	u, e := url.Parse(c.PrometheusURL)
	if e != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" {
		return ErrInvalid
	}
	// Require a service base URL, never a complete Prometheus API endpoint.
	// Reject rather than guessing which path segments the operator intended.
	if strings.Contains(strings.TrimRight(u.Path, "/")+"/", "/api/v1/") {
		return errors.New("prometheusURL must be a base URL without /api/v1")
	}
	seen := map[string]bool{}
	for _, v := range c.Devices {
		if !name.MatchString(v.Name) || !token.MatchString(v.UID) || !token.MatchString(v.PhysicalID) || !token.MatchString(v.TargetID) || !token.MatchString(v.Revision) || !bounded(v.Instance) || !bounded(v.EvidenceRef) || v.QualifiedAt.IsZero() || v.QualifiedAt.After(time.Now()) || len(v.Sensors) == 0 || len(v.Sensors) > 8192 {
			return ErrInvalid
		}
		for _, key := range []string{"name:" + v.Name, "uid:" + v.UID, "physical:" + v.PhysicalID, "target:" + v.TargetID} {
			if seen[key] {
				return ErrInvalid
			}
			seen[key] = true
		}
		raw := map[string]bool{}
		components := map[projection.Sensor]bool{}
		for _, s := range v.Sensors {
			if !bounded(s.ID) || !bounded(s.Name) || len(s.Context) > 256 || s.Component > projection.MaxComponent {
				return ErrInvalid
			}
			if !(s.Family == projection.FanFamily && s.Units == "rpm" && s.Context == "" || s.Family == projection.TemperatureFamily && s.Units == "celsius") {
				return ErrInvalid
			}
			key := s.Family + "\x00" + s.ID
			component := projection.Sensor{Family: s.Family, Component: s.Component}
			if raw[key] || components[component] {
				return ErrInvalid
			}
			raw[key] = true
			components[component] = true
		}
	}
	return nil
}
func bounded(s string) bool { return len(s) > 0 && len(s) <= 256 }
