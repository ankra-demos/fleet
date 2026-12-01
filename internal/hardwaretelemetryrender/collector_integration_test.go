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
	_, secret, _ := renderFixture(t)
	config := document(t, secret.Data["collector.json"])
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
	receiver := config["receivers"].(map[string]any)["prometheus/fleet_hardware_candidate"].(map[string]any)
	job := receiver["config"].(map[string]any)["scrape_configs"].([]any)[0].(map[string]any)
	tls := job["tls_config"].(map[string]any)
	for field, filename := range map[string]string{"ca_file": "ca.crt", "cert_file": "tls.crt", "key_file": "tls.key"} {
		tls[field] = filepath.Join(directory, filename)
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
}
