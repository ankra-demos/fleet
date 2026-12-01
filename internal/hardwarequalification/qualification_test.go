package hardwarequalification

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func testBundle(now time.Time) Bundle {
	return Bundle{Target: "asset-a", ProjectAuthority: "api.example.invalid", Project: "owner", ProjectUID: "project-1", ProjectRevision: "1", Namespace: "inventory", Device: "server-1", DeviceUID: "device-1", DeviceRevision: "2", PhysicalID: "asset-a", SystemUUID: "00000000-0000-4000-8000-000000000001", Endpoint: "https://bmc.example.invalid", SystemPath: "/redfish/v1/Systems/Self", ChassisPath: "/redfish/v1/Chassis/Self", ThermalPath: "/redfish/v1/Chassis/Self/Thermal", QualifiedAt: now.Add(-time.Hour), ExpiresAt: now.Add(time.Hour), EvidenceRef: "reviewed-1", Sensors: []SensorMapping{{Family: FanFamily, Component: 0, ID: "fan-1", Name: "Fan", Units: "rpm"}, {Family: TemperatureFamily, Component: 1, ID: "temp-1", Name: "Inlet", Units: "celsius"}}}
}

func TestBundleRevisionAndValidation(t *testing.T) {
	now := time.Now().UTC()
	bundle := testBundle(now)
	if err := bundle.Validate(now); err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(bundle)
	var roundtrip Bundle
	if json.Unmarshal(body, &roundtrip) != nil || bundle.Revision() != roundtrip.Revision() || len(bundle.Revision()) != 64 {
		t.Fatal("unstable revision")
	}
	for name, mutate := range map[string]func(*Bundle){
		"owner":     func(value *Bundle) { value.ProjectUID = "new-owner" },
		"namespace": func(value *Bundle) { value.Namespace = "other" },
		"sensor":    func(value *Bundle) { value.Sensors[0].Name = "new-name" },
		"physical":  func(value *Bundle) { value.SystemUUID = "00000000-0000-4000-8000-000000000002" },
		"expiry":    func(value *Bundle) { value.ExpiresAt = value.ExpiresAt.Add(time.Second) },
	} {
		t.Run(name, func(t *testing.T) {
			changed := testBundle(now)
			mutate(&changed)
			if changed.Revision() == bundle.Revision() {
				t.Fatal("unbound field")
			}
		})
	}
	for name, mutate := range map[string]func(*Bundle){
		"zero port":   func(value *Bundle) { value.Endpoint = "https://example.invalid:0" },
		"large port":  func(value *Bundle) { value.Endpoint = "https://example.invalid:65536" },
		"empty port":  func(value *Bundle) { value.Endpoint = "https://example.invalid:" },
		"query":       func(value *Bundle) { value.Endpoint += "?" },
		"zero uuid":   func(value *Bundle) { value.SystemUUID = "00000000-0000-0000-0000-000000000000" },
		"expiry":      func(value *Bundle) { value.ExpiresAt = now },
		"future":      func(value *Bundle) { value.QualifiedAt = now.Add(time.Second) },
		"duplicate":   func(value *Bundle) { value.Sensors = append(value.Sensors, value.Sensors[0]) },
		"component":   func(value *Bundle) { value.Sensors[0].Component = 4096 },
		"unsorted":    func(value *Bundle) { value.Sensors[0], value.Sensors[1] = value.Sensors[1], value.Sensors[0] },
		"credentials": func(value *Bundle) { value.Endpoint = "https://reader:secret@example.invalid" },
	} {
		t.Run(name, func(t *testing.T) {
			changed := testBundle(now)
			mutate(&changed)
			if changed.Validate(now) == nil {
				t.Fatal("accepted invalid bundle")
			}
		})
	}
}

func TestSharedValidationSemantics(t *testing.T) {
	now := time.Now()
	value := 0.0
	evidence := Evidence{Revision: "1", ObservedAt: now}
	binding := Binding{Project: Project{AuthorityID: "api", Name: "owner", UID: "project", Evidence: evidence}, Device: Device{Name: "server", UID: "device", OwnershipID: "epoch", OwnedSince: now.Add(-time.Hour), Evidence: evidence}, Mapping: Mapping{DeviceUID: "device", PhysicalID: "asset", TargetID: "target", ValidSince: now.Add(-time.Hour), Evidence: evidence, Sensors: []Sensor{{Family: FanFamily, Component: 0}}}}
	snapshot := Snapshot{Complete: true, Evidence: evidence, Bindings: []Binding{binding}}
	policy := Policy{MaxAuthorityAge: time.Minute, MaxSampleAge: time.Minute}
	reading := Reading{DeviceUID: "device", OwnershipID: "epoch", MappingRevision: "1", ProjectUID: "project", ProjectAuthority: "api", Sensor: binding.Mapping.Sensors[0], Value: &value, ObservedAt: now.Add(-time.Second)}
	accepted, err := ValidateReadings(now, policy, snapshot, []Reading{reading})
	if err != nil || len(accepted) != 1 || *accepted[0].Reading.Value != 0 {
		t.Fatal("valid zero rejected", err)
	}
	for _, invalid := range []float64{-1, math.NaN(), math.Inf(1)} {
		reading.Value = &invalid
		if accepted, err := ValidateReadings(now, policy, snapshot, []Reading{reading}); err != nil || len(accepted) != 0 {
			t.Fatal("invalid value accepted")
		}
	}
	if _, err := ValidateReadings(now, policy, snapshot, []Reading{reading, reading}); err != ErrDuplicateReading {
		t.Fatal("invalid duplicate not rejected")
	}
	reading.Value = &value
	for _, stamp := range []time.Time{binding.Device.OwnedSince, binding.Mapping.ValidSince, now.Add(time.Second), now.Add(-time.Minute)} {
		reading.ObservedAt = stamp
		if accepted, err := ValidateReadings(now, policy, snapshot, []Reading{reading}); err != nil || len(accepted) != 0 {
			t.Fatal("invalid time accepted")
		}
	}
	snapshot.Bindings = append(snapshot.Bindings, binding)
	if _, err := ValidateReadings(now, policy, snapshot, nil); err != ErrAuthorityUnavailable {
		t.Fatal("ambiguous authority accepted")
	}
}

func TestGuardInvalidation(t *testing.T) {
	for _, change := range []string{"bytes", "permissions", "remove", "replace", "fifo"} {
		t.Run(change, func(t *testing.T) {
			filename := filepath.Join(t.TempDir(), "generation")
			original := []byte("generation-one")
			if err := os.WriteFile(filename, original, 0600); err != nil {
				t.Fatal(err)
			}
			guard, err := NewGuard([]string{filename})
			if err != nil {
				t.Fatal(err)
			}
			switch change {
			case "bytes":
				err = os.WriteFile(filename, []byte("other"), 0600)
			case "permissions":
				err = os.Chmod(filename, 0644)
			case "remove":
				err = os.Remove(filename)
			case "replace":
				err = os.Remove(filename)
				if err == nil {
					err = os.WriteFile(filename, original, 0600)
				}
			case "fifo":
				err = os.Remove(filename)
				if err == nil {
					err = syscall.Mkfifo(filename, 0600)
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			if guard.Check() == nil {
				t.Fatal("change accepted")
			}
			if change == "fifo" {
				if err = os.Remove(filename); err != nil {
					t.Fatal(err)
				}
			}
			if err = os.WriteFile(filename, original, 0600); err != nil {
				t.Fatal(err)
			}
			if err = os.Chmod(filename, 0600); err != nil {
				t.Fatal(err)
			}
			if guard.Check() == nil {
				t.Fatal("restoration cleared latch")
			}
		})
	}
}

func TestAuthorityExactReadsAndFailures(t *testing.T) {
	for _, scenario := range []string{"valid", "wrong uid", "deleting", "empty revision", "namespace", "trailing", "oversized", "unauthorized", "redirect", "timeout", "wrong authority", "wrong roots", "no credential"} {
		t.Run(scenario, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				calls.Add(1)
				if request.Method != "GET" || request.Header.Get("Authorization") != "Bearer synthetic-token" {
					t.Error("wrong method or credentials")
				}
				metadata := Metadata{Name: "owner", UID: "project", ResourceVersion: "1"}
				switch request.URL.Path {
				case "/apis/resourcemanager.miloapis.com/v1alpha1/projects/owner":
				case "/apis/resourcemanager.miloapis.com/v1alpha1/projects/owner/control-plane/apis/fleet.datumapis.com/v1alpha1/namespaces/inventory/devices/server":
					metadata = Metadata{Name: "server", Namespace: "inventory", UID: "device", ResourceVersion: "2"}
				default:
					t.Error("unexpected path", request.URL.Path)
					writer.WriteHeader(404)
					return
				}
				switch scenario {
				case "wrong uid":
					metadata.UID = "other"
				case "deleting":
					stamp := time.Now()
					metadata.DeletionTimestamp = &stamp
				case "empty revision":
					metadata.ResourceVersion = ""
				case "namespace":
					metadata.Namespace = "wrong"
				case "oversized":
					fmt.Fprint(writer, strings.Repeat(" ", 2049))
					return
				case "unauthorized":
					writer.WriteHeader(401)
					return
				case "redirect":
					http.Redirect(writer, request, "/redirected", 302)
					return
				case "timeout":
					<-request.Context().Done()
					return
				}
				json.NewEncoder(writer).Encode(map[string]any{"metadata": metadata, "unrelated": "accepted"})
				if scenario == "trailing" {
					fmt.Fprint(writer, "{}")
				}
			}))
			defer server.Close()
			ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
			config := TransportConfig{Endpoint: server.URL, Authority: strings.TrimPrefix(server.URL, "https://"), BearerToken: "synthetic-token", CA: ca, Timeout: time.Second, MaxResponseBytes: 2048}
			switch scenario {
			case "wrong authority":
				config.Authority = "other"
			case "wrong roots":
				config.CA = nil
			case "no credential":
				config.BearerToken = ""
			}
			reader, err := NewAuthorityReader(config)
			if scenario == "wrong authority" || scenario == "no credential" {
				if err == nil {
					t.Fatal("invalid transport accepted")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			defer reader.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
			defer cancel()
			project, err := reader.Project(ctx, "owner", "project")
			if scenario != "valid" {
				if err == nil {
					t.Fatal("invalid read accepted")
				}
				if scenario == "redirect" && calls.Load() != 1 {
					t.Fatal("followed redirect")
				}
				return
			}
			if err != nil || project.ObservedAt.IsZero() {
				t.Fatal(err)
			}
			device, err := reader.Device(ctx, "owner", "inventory", "server", "device")
			if err != nil || !device.ObservedAt.After(project.ObservedAt) || calls.Load() != 2 {
				t.Fatal("device read failed", err)
			}
			if _, err = reader.Device(ctx, "owner", "../other", "server", "device"); err == nil || calls.Load() != 2 {
				t.Fatal("invalid exact read reached API")
			}
		})
	}
}

func TestAuthorityClientCertificate(t *testing.T) {
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if len(request.TLS.PeerCertificates) != 1 || request.Header.Get("Authorization") != "" {
			t.Error("unexpected authentication")
		}
		fmt.Fprint(writer, `{"metadata":{"name":"owner","uid":"project","resourceVersion":"1"}}`)
	}))
	server.TLS = &tls.Config{ClientAuth: tls.RequireAnyClientCert, MinVersion: tls.VersionTLS12}
	server.StartTLS()
	defer server.Close()
	certificate := server.TLS.Certificates[0]
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certificate.Certificate[0]})
	keyDER, err := x509.MarshalPKCS8PrivateKey(certificate.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	reader, err := NewAuthorityReader(TransportConfig{Endpoint: server.URL, Authority: strings.TrimPrefix(server.URL, "https://"), CA: ca, Certificate: ca, Key: pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), Timeout: time.Second, MaxResponseBytes: 2048})
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if _, err = reader.Project(context.Background(), "owner", "project"); err != nil {
		t.Fatal(err)
	}
}

func TestAuthorityTokenFileRotation(t *testing.T) {
	filename := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(filename, []byte("first"), 0600); err != nil {
		t.Fatal(err)
	}
	var observed []string
	server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		observed = append(observed, request.Header.Get("Authorization"))
		fmt.Fprint(writer, `{"metadata":{"name":"owner","uid":"project","resourceVersion":"1"}}`)
	}))
	defer server.Close()
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	reader, err := NewAuthorityReader(TransportConfig{Endpoint: server.URL, Authority: strings.TrimPrefix(server.URL, "https://"), CA: ca, BearerTokenFile: filename, Timeout: time.Second, MaxResponseBytes: 2048})
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if _, err = reader.Project(context.Background(), "owner", "project"); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filename, []byte("second"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = reader.Project(context.Background(), "owner", "project"); err != nil {
		t.Fatal(err)
	}
	if err = os.Remove(filename); err != nil {
		t.Fatal(err)
	}
	if _, err = reader.Project(context.Background(), "owner", "project"); err == nil {
		t.Fatal("removed token accepted")
	}
	if len(observed) != 2 || observed[0] != "Bearer first" || observed[1] != "Bearer second" {
		t.Fatal("stale credentials used", observed)
	}
}
