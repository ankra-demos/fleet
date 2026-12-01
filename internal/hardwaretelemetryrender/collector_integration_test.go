package hardwaretelemetryrender

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestStockCollectorConfigurationValidation(t *testing.T) {
	binary := os.Getenv("FLEET_TEST_OTELCOL_BINARY")
	if binary == "" {
		t.Skip("set FLEET_TEST_OTELCOL_BINARY to a locally reviewed stock contrib 0.164.0 binary")
	}
	version, err := exec.Command(binary, "--version").CombinedOutput()
	if err != nil || !strings.Contains(string(version), "0.164.0") {
		t.Fatalf("expected stock contrib 0.164.0: %v, %s", err, version)
	}
	settings, _, _ := fixture()
	resources, err := Render(settings, baseline(), twoTargets())
	if err != nil {
		t.Fatal(err)
	}
	config := decode(t, resources.Files["collector.json"])
	directory := t.TempDir()
	publicKey, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "synthetic-validation-only"},
		NotBefore: time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC), NotAfter: time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	certificate, err := x509.CreateCertificate(rand.Reader, template, template, publicKey, privateKey)
	if err != nil {
		t.Fatal(err)
	}
	key, err := x509.MarshalPKCS8PrivateKey(privateKey)
	if err != nil {
		t.Fatal(err)
	}
	for filename, body := range map[string][]byte{
		"ca.crt":  pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certificate}),
		"tls.crt": pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certificate}),
		"tls.key": pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key}),
	} {
		if err := os.WriteFile(filepath.Join(directory, filename), body, 0600); err != nil {
			t.Fatal(err)
		}
	}
	receiver := config["receivers"].(map[string]any)[receiverName].(map[string]any)
	for _, value := range receiver["config"].(map[string]any)["scrape_configs"].([]any) {
		job := value.(map[string]any)
		tls := job["tls_config"].(map[string]any)
		for field, filename := range map[string]string{"ca_file": "ca.crt", "cert_file": "tls.crt", "key_file": "tls.key"} {
			tls[field] = filepath.Join(directory, filename)
		}
	}
	body, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	filename := filepath.Join(directory, "collector.json")
	if err := os.WriteFile(filename, body, 0600); err != nil {
		t.Fatal(err)
	}
	output, err := exec.Command(binary, "validate", "--config="+filename).CombinedOutput()
	if err != nil {
		t.Fatalf("rendered stock Collector validation failed: %v\n%s", err, output)
	}
	t.Logf("%s: rendered configuration validated; only TLS fixture paths changed", strings.TrimSpace(string(version)))
	baselineCollector := decode(t, baseline().CollectorConfig)
	exporter := config["exporters"].(map[string]any)[exporterName].(map[string]any)
	exporter["auth"] = map[string]any{"authenticator": "basicauth/platform"}
	exporter["tls"] = map[string]any{"ca_file": filepath.Join(directory, "ca.crt")}
	baselineCollector["exporters"].(map[string]any)["prometheusremotewrite/platform"] = exporter
	baselineCollector["extensions"].(map[string]any)["basicauth/platform"] = map[string]any{"client_auth": map[string]any{"username": "synthetic", "password": "synthetic"}}
	baselineCollector["service"].(map[string]any)["extensions"] = []string{"health_check", "basicauth/platform"}
	inputs := baseline()
	inputs.CollectorConfig = encode(t, baselineCollector)
	settings.RemoteWriteExporter = "prometheusremotewrite/platform"
	resources, err = Render(settings, inputs, twoTargets())
	if err != nil {
		t.Fatal(err)
	}
	reused := decode(t, resources.Files["collector.json"])
	reused["receivers"].(map[string]any)[receiverName] = receiver
	if err := os.WriteFile(filename, encode(t, reused), 0600); err != nil {
		t.Fatal(err)
	}
	if output, err := exec.Command(binary, "validate", "--config="+filename).CombinedOutput(); err != nil {
		t.Fatalf("existing PRW auth/TLS configuration rejected: %v\n%s", err, output)
	}
	t.Log("existing PRW auth/TLS and authenticator extension configuration validated")
}
