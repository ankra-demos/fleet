package hardwareotelconfig

import (
	"encoding/json"
	"testing"
)

func TestCompileQualifiedMTLS(t *testing.T) {
	now, policy, snapshot, target, bundle := qualifiedFixture()
	target.ExporterURL = "https://exporter.example.invalid:9448"
	transport := MTLS{CAFile: "/run/scraper/ca.pem", CertFile: "/run/scraper/client.crt", KeyFile: "/run/scraper/client.key", ServerName: "exporter.example.invalid"}
	content, err := CompileQualifiedMTLS(now, policy, snapshot, target, bundle, transport)
	if err != nil {
		t.Fatal(err)
	}
	job, _ := decodeJob(t, content)
	var actual map[string]any
	if json.Unmarshal(job["tls_config"], &actual) != nil || len(actual) != 6 || actual["ca_file"] != transport.CAFile || actual["cert_file"] != transport.CertFile || actual["key_file"] != transport.KeyFile || actual["server_name"] != transport.ServerName || actual["min_version"] != "TLS12" || actual["insecure_skip_verify"] != false {
		t.Fatal("TLS settings changed")
	}
	if string(job["scheme"]) != `"https"` || string(job["metrics_path"]) != `"/scrape/qualified"` || string(job["follow_redirects"]) != "false" {
		t.Fatal("qualified transport changed")
	}
	for name, mutate := range map[string]func(*Target, *MTLS){
		"plaintext":       func(target *Target, _ *MTLS) { target.ExporterURL = "http://exporter.example.invalid:9448" },
		"missing CA":      func(_ *Target, config *MTLS) { config.CAFile = "" },
		"relative":        func(_ *Target, config *MTLS) { config.CertFile = "client.crt" },
		"environment":     func(_ *Target, config *MTLS) { config.KeyFile = "/run/${env:KEY}" },
		"traversal":       func(_ *Target, config *MTLS) { config.CAFile = "/run/../ca.pem" },
		"same file":       func(_ *Target, config *MTLS) { config.KeyFile = config.CertFile },
		"name expression": func(_ *Target, config *MTLS) { config.ServerName = "${env:HOST}" },
		"empty name":      func(_ *Target, config *MTLS) { config.ServerName = "" },
		"wildcard":        func(_ *Target, config *MTLS) { config.ServerName = "*.example.invalid" },
	} {
		t.Run(name, func(t *testing.T) {
			candidate, config := target, transport
			mutate(&candidate, &config)
			if output, err := CompileQualifiedMTLS(now, policy, snapshot, candidate, bundle, config); err == nil || output != nil {
				t.Fatal("invalid TLS configuration accepted")
			}
		})
	}
}
