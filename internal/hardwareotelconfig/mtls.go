package hardwareotelconfig

import (
	"encoding/json"
	"net"
	"net/url"
	"path"
	"regexp"
	"strings"
	"time"

	projection "go.datum.net/fleet/internal/devicehardwaremetrics"
	qualification "go.datum.net/fleet/internal/hardwarequalification"
)

type MTLS struct {
	CAFile     string `json:"ca_file"`
	CertFile   string `json:"cert_file"`
	KeyFile    string `json:"key_file"`
	ServerName string `json:"server_name"`
}

func CompileQualifiedMTLS(now time.Time, policy projection.Policy, snapshot projection.Snapshot, target Target, bundle qualification.Bundle, transport MTLS) ([]byte, error) {
	endpoint, err := url.Parse(target.ExporterURL)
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
	content, err := CompileQualified(now, policy, snapshot, target, bundle)
	if err != nil {
		return nil, err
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
