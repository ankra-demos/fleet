package hardwaretelemetrydiscovery

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"go.datum.net/fleet/internal/hardwareotelconfig"
	qualification "go.datum.net/fleet/internal/hardwarequalification"
)

const systemPath = "/redfish/v1/Systems/Self"
const thermalPath = "/redfish/v1/Chassis/Self/Thermal"
const testUUID = "00000000-0000-4000-8000-000000000001"

type fixture struct {
	server     *httptest.Server
	device     Device
	credential Credential
	responses  map[string]string
	requests   atomic.Int32
	systemGets atomic.Int32
	changeUUID bool
	redirect   bool
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	fixture := &fixture{responses: map[string]string{
		"/redfish/v1/":             `{"Systems":{"@odata.id":"/redfish/v1/Systems"},"Chassis":{"@odata.id":"/redfish/v1/Chassis"}}`,
		"/redfish/v1/Systems":      `{"Members":[{"@odata.id":"/redfish/v1/Systems/Self"}],"Members@odata.count":1}`,
		"/redfish/v1/Chassis":      `{"Members":[{"@odata.id":"/redfish/v1/Chassis/Self"}]}`,
		systemPath:                 `{"UUID":"` + testUUID + `","Links":{"Chassis":[{"@odata.id":"/redfish/v1/Chassis/Self"}]}}`,
		"/redfish/v1/Chassis/Self": `{"Thermal":{"@odata.id":"/redfish/v1/Chassis/Self/Thermal"},"Links":{"ComputerSystems":[{"@odata.id":"/redfish/v1/Systems/Self"}]}}`,
		thermalPath:                `{"Fans":[{"MemberId":"17","Name":"Fan","ReadingUnits":"RPM","Reading":1000}],"Temperatures":[{"MemberId":"t1","Name":"CPU","PhysicalContext":"CPU","ReadingCelsius":null,"Status":{"State":"Absent"}}]}`,
	}}
	fixture.server = httptest.NewUnstartedServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		fixture.requests.Add(1)
		username, password, ok := request.BasicAuth()
		if request.Method != http.MethodGet || !ok || username != "synthetic-user" || password != "synthetic-password" {
			t.Error("unexpected method or synthetic authentication")
			writer.WriteHeader(http.StatusForbidden)
			return
		}
		if fixture.redirect {
			http.Redirect(writer, request, fixture.server.URL+"/redfish/v1/redirected", http.StatusFound)
			return
		}
		if request.URL.Path == systemPath && fixture.systemGets.Add(1) > 1 && fixture.changeUUID {
			io.WriteString(writer, `{"UUID":"00000000-0000-4000-8000-000000000002"}`)
			return
		}
		body, found := fixture.responses[request.URL.Path]
		if !found {
			writer.WriteHeader(http.StatusNotFound)
			return
		}
		io.WriteString(writer, body)
	}))
	fixture.server.Config.ErrorLog = log.New(io.Discard, "", 0)
	fixture.server.StartTLS()
	t.Cleanup(fixture.server.Close)
	digest := sha256.Sum256(fixture.server.Certificate().RawSubjectPublicKeyInfo)
	fixture.credential = Credential{Username: "synthetic-user", Password: "synthetic-password", SPKISHA256: hex.EncodeToString(digest[:])}
	fixture.device = Device{Target: "server-a", ProjectAuthority: "authority.example.invalid", Project: "owner", ProjectUID: "project-1", Namespace: "inventory", Name: "server-1", UID: "device-1", SystemUUID: testUUID, Endpoint: fixture.server.URL}
	return fixture
}

func (fixture *fixture) discover(t *testing.T, ledger Ledger) (qualification.Assignment, Ledger) {
	t.Helper()
	assignment, next, err := Discover(context.Background(), fixture.device, fixture.credential, ledger)
	if err != nil {
		t.Fatal(err)
	}
	if assignment.Validate() != nil {
		t.Fatal("invalid assignment")
	}
	if _, err := hardwareotelconfig.CompileAssignmentMTLS(assignment, "https://exporter.example.invalid", hardwareotelconfig.MTLS{CAFile: "/ca", CertFile: "/cert", KeyFile: "/key", ServerName: "exporter.example.invalid"}); err != nil {
		t.Fatal(err)
	}
	return assignment, next
}

func TestDiscoveryAndDurableIdentity(t *testing.T) {
	fixture := newFixture(t)
	first, ledger := fixture.discover(t, Ledger{})
	if first.SystemPath != systemPath || first.ThermalPath != thermalPath || first.PhysicalID != testUUID || len(first.Sensors) != 2 || first.Sensors[0].Component != 0 || first.Sensors[1].Context != "CPU" {
		t.Fatal("unexpected discovery")
	}
	fixture.responses[thermalPath] = `{"Fans":[{"MemberId":"17","FanName":"Fan","Name":"ignored","Units":"RPM","Reading":null,"Status":{"State":"Absent"}}],"Temperatures":[{"MemberId":"t1","Name":"CPU","PhysicalContext":"CPU"}]}`
	missing, unchanged := fixture.discover(t, ledger)
	if !reflect.DeepEqual(first, missing) || !reflect.DeepEqual(ledger, unchanged) {
		t.Fatal("missingness or fallback changed identity")
	}
	fixture.responses[thermalPath] = `{"Fans":[{"MemberId":"18","Name":"Other","ReadingUnits":"RPM"},{"MemberId":"17","Name":"Fan","ReadingUnits":"RPM"}]}`
	added, ledger := fixture.discover(t, ledger)
	fixture.responses[thermalPath] = `{"Fans":[{"MemberId":"17","Name":"Fan","ReadingUnits":"RPM"},{"MemberId":"18","Name":"Other","ReadingUnits":"RPM"}]}`
	reordered, again := fixture.discover(t, ledger)
	if !reflect.DeepEqual(added, reordered) || !reflect.DeepEqual(ledger, again) {
		t.Fatal("ordering changed identity")
	}
	fixture.responses[thermalPath] = `{"Fans":[{"MemberId":"17","Name":"Replacement","ReadingUnits":"RPM"}]}`
	replaced, next := fixture.discover(t, ledger)
	if replaced.Sensors[0].Component != 2 || len(next.Entries) != 4 || ledger.Next[qualification.FanFamily] != 2 {
		t.Fatal("replacement reused ID or mutated input")
	}
	fixture.responses[thermalPath] = `{"Fans":[{"MemberId":"17","Name":"Fan","ReadingUnits":"RPM"}]}`
	reappeared, next := fixture.discover(t, next)
	if reappeared.Sensors[0].Component != 0 || next.Next[qualification.FanFamily] != 3 {
		t.Fatal("disappearance discarded reservation")
	}
}

func TestRejectUnsupportedShapes(t *testing.T) {
	for name, change := range map[string]func(*fixture){
		"uuid":         func(fixture *fixture) { fixture.device.SystemUUID = "00000000-0000-4000-8000-000000000002" },
		"uuid-bracket": func(fixture *fixture) { fixture.changeUUID = true },
		"noncanonical-expected-uuid": func(fixture *fixture) {
			fixture.device.SystemUUID = strings.ToUpper("aaaaaaaa-0000-4000-8000-000000000001")
		},
		"no-reciprocal-link": func(fixture *fixture) {
			fixture.responses["/redfish/v1/Chassis/Self"] = `{"Thermal":{"@odata.id":"` + thermalPath + `"}}`
		},
		"multiple-systems": func(fixture *fixture) {
			fixture.responses["/redfish/v1/Systems"] = `{"Members":[{"@odata.id":"` + systemPath + `"},{"@odata.id":"/redfish/v1/Systems/Other"}]}`
		},
		"collection-count": func(fixture *fixture) {
			fixture.responses["/redfish/v1/Systems"] = `{"Members":[],"Members@odata.count":1}`
		},
		"empty":              func(fixture *fixture) { fixture.responses[thermalPath] = `{}` },
		"null-resource":      func(fixture *fixture) { fixture.responses[thermalPath] = `null` },
		"null-sensor":        func(fixture *fixture) { fixture.responses[thermalPath] = `{"Fans":[null]}` },
		"thermal-count":      func(fixture *fixture) { fixture.responses[thermalPath] = `{"Fans@odata.count":1}` },
		"thermal-pagination": func(fixture *fixture) { fixture.responses[thermalPath] = `{"Fans@odata.nextLink":"/redfish/v1/next"}` },
		"missing-id": func(fixture *fixture) {
			fixture.responses[thermalPath] = `{"Fans":[{"Name":"Fan","ReadingUnits":"RPM"}]}`
		},
		"duplicate-id": func(fixture *fixture) {
			fixture.responses[thermalPath] = `{"Fans":[{"MemberId":"1","Name":"Fan","ReadingUnits":"RPM"},{"MemberId":"1","Name":"Other","ReadingUnits":"RPM"}]}`
		},
		"unsupported-units": func(fixture *fixture) {
			fixture.responses[thermalPath] = `{"Fans":[{"MemberId":"1","Name":"Fan","ReadingUnits":"Percent"}]}`
		},
		"unsafe-compiler-label": func(fixture *fixture) {
			fixture.responses[thermalPath] = `{"Fans":[{"MemberId":"1","Name":"Fan;$","ReadingUnits":"RPM"}]}`
		},
		"wrong-reading-type": func(fixture *fixture) {
			fixture.responses[thermalPath] = `{"Fans":[{"MemberId":"1","Name":"Fan","ReadingUnits":"RPM","Reading":"not a reading"}]}`
		},
		"redirect": func(fixture *fixture) { fixture.redirect = true },
		"body-limit": func(fixture *fixture) {
			fixture.responses[thermalPath] = `{"padding":"` + strings.Repeat("x", maxBody) + `"}`
		},
	} {
		t.Run(name, func(t *testing.T) {
			fixture := newFixture(t)
			_, ledger := fixture.discover(t, Ledger{})
			before, _ := json.Marshal(ledger)
			fixture.systemGets.Store(0)
			change(fixture)
			assignment, returned, err := Discover(context.Background(), fixture.device, fixture.credential, ledger)
			after, _ := json.Marshal(ledger)
			if err != ErrDiscovery || assignment.Target != "" || string(before) != string(after) || !reflect.DeepEqual(returned, ledger) {
				t.Fatal("failure changed state or leaked an assignment")
			}
		})
	}
}

func TestLedgerValidationAndExhaustion(t *testing.T) {
	fixture := newFixture(t)
	sensor := qualification.SensorMapping{Family: qualification.FanFamily, ID: "old", Name: "Old", Units: "rpm"}
	key := sensorKey(sensor)
	for name, ledger := range map[string]Ledger{
		"malformed":        {Entries: map[string]uint32{"invalid": 0}},
		"missing-next":     {Entries: map[string]uint32{key: 0}},
		"hole":             {Next: map[string]uint32{qualification.FanFamily: 2}, Entries: map[string]uint32{key: 1}},
		"out-of-range":     {Next: map[string]uint32{qualification.FanFamily: qualification.MaxComponent + 2}},
		"unknown-family":   {Next: map[string]uint32{"unknown": 0}},
		"noncanonical-key": {Next: map[string]uint32{qualification.FanFamily: 1}, Entries: map[string]uint32{" " + key: 0}},
		"collision":        {Next: map[string]uint32{qualification.FanFamily: 2}, Entries: map[string]uint32{key: 0, strings.Replace(key, "Old", "Other", 1): 0}},
	} {
		t.Run(name, func(t *testing.T) {
			before := fixture.requests.Load()
			if _, _, err := Discover(context.Background(), fixture.device, fixture.credential, ledger); err != ErrDiscovery || fixture.requests.Load() != before {
				t.Fatal("invalid ledger was accepted or contacted source")
			}
		})
	}
	ledger := Ledger{Next: map[string]uint32{qualification.FanFamily: qualification.MaxComponent + 1}, Entries: map[string]uint32{}}
	for component := uint32(0); component <= qualification.MaxComponent; component++ {
		sensor.ID = fmt.Sprint(component)
		ledger.Entries[sensorKey(sensor)] = component
	}
	if _, _, err := Discover(context.Background(), fixture.device, fixture.credential, ledger); err != ErrDiscovery {
		t.Fatal("exhausted ledger was accepted")
	}
	fixture.responses[thermalPath] = `{"Fans":[{"MemberId":"0","Name":"Old","ReadingUnits":"RPM"}]}`
	assignment, _ := fixture.discover(t, ledger)
	if assignment.Sensors[0].Component != 0 {
		t.Fatal("exhaustion prevented existing identity")
	}
}

func TestPinBeforeAuthorizationAndCertificateValidity(t *testing.T) {
	fixture := newFixture(t)
	for _, pin := range []string{"", "bad", strings.Repeat("00", 32)} {
		credential := fixture.credential
		credential.SPKISHA256 = pin
		if _, _, err := Discover(context.Background(), fixture.device, credential, Ledger{}); err != ErrDiscovery || fixture.requests.Load() != 0 {
			t.Fatal("credentials reached unpinned source")
		}
	}
	fixture.discover(t, Ledger{})
	for _, future := range []bool{false, true} {
		certificate := *fixture.server.Certificate()
		certificate.NotBefore, certificate.NotAfter = time.Now().Add(-2*time.Hour), time.Now().Add(-time.Hour)
		if future {
			certificate.NotBefore, certificate.NotAfter = time.Now().Add(time.Hour), time.Now().Add(2*time.Hour)
		}
		key := fixture.server.TLS.Certificates[0].PrivateKey
		der, err := x509.CreateCertificate(rand.Reader, &certificate, &certificate, certificate.PublicKey, key)
		if err != nil {
			t.Fatal(err)
		}
		var requests atomic.Int32
		server := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { requests.Add(1) }))
		server.Config.ErrorLog = log.New(io.Discard, "", 0)
		server.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
		server.StartTLS()
		device := fixture.device
		device.Endpoint = server.URL
		_, _, err = Discover(context.Background(), device, fixture.credential, Ledger{})
		server.Close()
		if err != ErrDiscovery || requests.Load() != 0 {
			t.Fatal("credentials reached certificate outside validity period")
		}
	}
}

func TestURLAndRequestBounds(t *testing.T) {
	fixture := newFixture(t)
	reader, err := newReader(context.Background(), fixture.device.Endpoint, fixture.credential)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.client.CloseIdleConnections()
	for _, link := range []string{"https://foreign.invalid/redfish/v1/", "//foreign.invalid/redfish/v1/", "/redfish/v1/../v1/Systems", "/redfish/v1/./Systems", "/redfish/v1/%2e%2e/v1/Systems", "/redfish/v1/Systems?", "/redfish/v1/Systems?page=2", "/redfish/v1/Systems#", "/redfish/v1//Systems", "/redfish/v1/\\Systems", "/outside"} {
		if _, err := reader.resolve(reader.base, link); err != ErrDiscovery {
			t.Fatalf("accepted unsafe reference %q", link)
		}
	}
	for index := 0; index < maxRequests; index++ {
		var root map[string]any
		if _, err := reader.get(reader.base, "/redfish/v1/", &root); err != nil {
			t.Fatal(err)
		}
	}
	var root map[string]any
	if _, err := reader.get(reader.base, "/redfish/v1/", &root); err != ErrDiscovery || fixture.requests.Load() != maxRequests {
		t.Fatal("request budget not enforced")
	}
}

func TestCancellation(t *testing.T) {
	fixture := newFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := Discover(ctx, fixture.device, fixture.credential, Ledger{}); err != ErrDiscovery || fixture.requests.Load() != 0 {
		t.Fatal("canceled discovery contacted source")
	}
	started := make(chan struct{})
	fixture.server.Config.Handler = http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		close(started)
		<-request.Context().Done()
	})
	ctx, cancel = context.WithCancel(context.Background())
	finished := make(chan error, 1)
	go func() {
		_, _, err := Discover(ctx, fixture.device, fixture.credential, Ledger{})
		finished <- err
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		cancel()
		t.Fatal("request did not start")
	}
	cancel()
	select {
	case err := <-finished:
		if err != ErrDiscovery {
			t.Fatal("cancellation accepted")
		}
	case <-time.After(time.Second):
		t.Fatal("cancellation did not interrupt request")
	}
}

func TestCollectionPagination(t *testing.T) {
	fixture := newFixture(t)
	fixture.responses["/redfish/v1/Chassis"] = `{"Members":[],"Members@odata.count":1,"Members@odata.nextLink":"/redfish/v1/Chassis/page2"}`
	fixture.responses["/redfish/v1/Chassis/page2"] = `{"Members":[{"@odata.id":"/redfish/v1/Chassis/Self"}],"Members@odata.count":1}`
	fixture.discover(t, Ledger{})
	for name, body := range map[string]string{
		"cycle":            `{"Members":[],"Members@odata.nextLink":"/redfish/v1/Chassis"}`,
		"duplicate-member": `{"Members":[{"@odata.id":"/redfish/v1/Chassis/Self"},{"@odata.id":"/redfish/v1/Chassis/Self"}]}`,
		"changed-count":    `{"Members":[{"@odata.id":"/redfish/v1/Chassis/Self"}],"Members@odata.count":2}`,
		"missing-members":  `{}`,
		"query-next":       `{"Members":[],"Members@odata.nextLink":"/redfish/v1/Chassis?page=3"}`,
		"foreign-member":   `{"Members":[{"@odata.id":"https://foreign.invalid/redfish/v1/Chassis/Self"}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			fixture.responses["/redfish/v1/Chassis/page2"] = body
			if _, _, err := Discover(context.Background(), fixture.device, fixture.credential, Ledger{}); err != ErrDiscovery {
				t.Fatal("malformed collection was accepted")
			}
		})
	}
	fixture.responses["/redfish/v1/Chassis"] = `{"Members":[],"Members@odata.nextLink":"/redfish/v1/Chassis/page1"}`
	for index := 1; index <= 16; index++ {
		fixture.responses[fmt.Sprintf("/redfish/v1/Chassis/page%d", index)] = fmt.Sprintf(`{"Members":[],"Members@odata.nextLink":"/redfish/v1/Chassis/page%d"}`, index+1)
	}
	if _, _, err := Discover(context.Background(), fixture.device, fixture.credential, Ledger{}); err != ErrDiscovery {
		t.Fatal("page limit not enforced")
	}
}

func TestExactBodyLimitAndRedirectNotFollowed(t *testing.T) {
	fixture := newFixture(t)
	reader, err := newReader(context.Background(), fixture.device.Endpoint, fixture.credential)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.client.CloseIdleConnections()
	fixture.responses["/redfish/v1/"] = `{}` + strings.Repeat(" ", maxBody-2)
	var resource map[string]any
	if _, err := reader.get(reader.base, "/redfish/v1/", &resource); err != nil {
		t.Fatal("exact body limit rejected")
	}
	fixture.responses["/redfish/v1/"] += " "
	if _, err := reader.get(reader.base, "/redfish/v1/", &resource); err != ErrDiscovery {
		t.Fatal("body limit plus one accepted")
	}
	fixture.redirect = true
	before := fixture.requests.Load()
	if _, _, err := Discover(context.Background(), fixture.device, fixture.credential, Ledger{}); err != ErrDiscovery || fixture.requests.Load() != before+1 {
		t.Fatal("redirect was followed")
	}
}

func TestInvalidTargetsAndTLSMinimum(t *testing.T) {
	fixture := newFixture(t)
	for _, endpoint := range []string{"http://example.invalid", fixture.server.URL + "?", fixture.server.URL + "/path", "https://user:password@example.invalid", "https://example.invalid:0"} {
		device := fixture.device
		device.Endpoint = endpoint
		if _, _, err := Discover(context.Background(), device, fixture.credential, Ledger{}); err != ErrDiscovery || fixture.requests.Load() != 0 {
			t.Fatal("invalid origin was accepted")
		}
	}
	var requests atomic.Int32
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { requests.Add(1) }))
	server.Config.ErrorLog = log.New(io.Discard, "", 0)
	server.TLS = &tls.Config{MinVersion: tls.VersionTLS10, MaxVersion: tls.VersionTLS11, Certificates: fixture.server.TLS.Certificates}
	server.StartTLS()
	defer server.Close()
	device := fixture.device
	device.Endpoint = server.URL
	if _, _, err := Discover(context.Background(), device, fixture.credential, Ledger{}); err != ErrDiscovery || requests.Load() != 0 {
		t.Fatal("credentials reached obsolete TLS server")
	}
}
