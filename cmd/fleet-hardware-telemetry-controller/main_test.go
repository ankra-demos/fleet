package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHelpUsesIsolatedFlagSet(t *testing.T) {
	for attempt := 0; attempt < 2; attempt++ {
		if err := run([]string{"--help"}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestConfigurationErrorsBeforeConnecting(t *testing.T) {
	if err := run(nil); err == nil || !strings.Contains(err.Error(), "required") {
		t.Fatalf("missing inputs: %v", err)
	}
	path := filepath.Join(t.TempDir(), "controller.json")
	if err := os.WriteFile(path, []byte(`{"unknownField": "synthetic"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"--config", path, "--root-kubeconfig", "/does-not-exist"}); err == nil || err.Error() != "invalid controller JSON configuration" {
		t.Fatalf("unexpected result: %v", err)
	}
}

func TestInactiveByDefaultBeforeLoadingCredentials(t *testing.T) {
	path := filepath.Join(t.TempDir(), "controller.json")
	config := `{"authority":"example.test","scopes":[{"project":"owner","namespaces":["inventory"]}],"pollIntervalSeconds":1,"refreshIntervalSeconds":60,"discoveryTimeoutSeconds":10,"maxTargets":10,"baselineSecret":"baseline","sourceDeployment":{"name":"source","volume":"generation"},"collectorDeployment":{"name":"collector","volume":"generation"},"render":{"Namespace":"telemetry","ControllerID":"test"}}`
	if err := os.WriteFile(path, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"--config", path, "--root-kubeconfig", "/does-not-exist"}); err == nil || err.Error() != "controller inactive; explicit --active is required" {
		t.Fatalf("default mode connected: %v", err)
	}
}
