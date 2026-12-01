package hardwaretelemetryrender

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"path"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"go.datum.net/fleet/internal/hardwareotelconfig"
	"go.datum.net/fleet/internal/hardwarequalification"
	yamlv3 "go.yaml.in/yaml/v3"
	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/yaml"
)

type Config struct {
	Namespace, ControllerID, GenerationName string
	SourceURL                               string
	ServerTLSSecret, ClientTLSSecret        string
	ServerName, ClientURISAN                string
	RemoteWriteURL, RemoteWriteExporter     string
	MaxSampleAgeSeconds                     int
}

type Credential struct {
	Username, Password, SPKISHA256 string
}

type Target struct {
	Assignment hardwarequalification.Assignment
	Credential Credential
}

type Inputs struct {
	SourceConfig, CollectorConfig []byte
	Files                         map[string][]byte
}

type Resources struct {
	Name, Revision string
	Files          map[string][]byte
}

const (
	sourceDirectory = "/run/telemetry"
	clientDirectory = "/run/telemetry-client"
	serverDirectory = "/run/telemetry-server"
	maxBytes        = 1 << 20
	receiverName    = "prometheus/fleet_hardware"
	filterName      = "filter/fleet_hardware"
	cleanupName     = "transform/fleet_hardware"
	exporterName    = "prometheusremotewrite/fleet_hardware"
	pipelineName    = "metrics/fleet_hardware"
)

var errInvalid = errors.New("invalid hardware telemetry render input")

func Render(config Config, inputs Inputs, targets []Target) (Resources, error) {
	if !validConfig(config) || len(targets) > 256 || len(inputs.Files) > 1024 {
		return Resources{}, errInvalid
	}
	total := len(inputs.SourceConfig) + len(inputs.CollectorConfig)
	if total > maxBytes {
		return Resources{}, errInvalid
	}
	files := make(map[string][]byte, len(inputs.Files)+len(targets)+2)
	for name, body := range inputs.Files {
		if !safeFilename(name) || name == "config.json" || name == "collector.json" || strings.HasPrefix(name, "assignment-") {
			return Resources{}, errInvalid
		}
		total += len(body)
		if total > maxBytes {
			return Resources{}, errInvalid
		}
		files[name] = bytes.Clone(body)
	}
	if total > maxBytes {
		return Resources{}, errInvalid
	}
	source, err := document(inputs.SourceConfig)
	if err != nil {
		return Resources{}, errInvalid
	}
	baselineTargets, ok := source["targets"].(map[string]any)
	if !ok || len(baselineTargets) == 0 || len(baselineTargets)+len(targets) > 256 {
		return Resources{}, errInvalid
	}
	collector, err := document(inputs.CollectorConfig)
	if err != nil || !cleanBaseline(source, collector) {
		return Resources{}, errInvalid
	}
	sorted := append([]Target(nil), targets...)
	sort.Slice(sorted, func(left, right int) bool { return sorted[left].Assignment.Target < sorted[right].Assignment.Target })
	jobs := make([]any, 0, len(sorted))
	identities, physicals, endpoints, systems := map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, target := range sorted {
		assignment, credential := target.Assignment, target.Credential
		if assignment.Validate() != nil || !validCredential(credential) {
			return Resources{}, errInvalid
		}
		identity, _ := json.Marshal([]string{assignment.ProjectAuthority, assignment.ProjectUID, assignment.DeviceUID})
		if identities[string(identity)] || physicals[assignment.PhysicalID] || endpoints[assignment.Endpoint] || systems[strings.ToLower(assignment.SystemUUID)] {
			return Resources{}, errInvalid
		}
		identities[string(identity)], physicals[assignment.PhysicalID], endpoints[assignment.Endpoint] = true, true, true
		systems[strings.ToLower(assignment.SystemUUID)] = true
		transport := hardwareotelconfig.MTLS{CAFile: clientDirectory + "/ca.crt", CertFile: clientDirectory + "/tls.crt", KeyFile: clientDirectory + "/tls.key", ServerName: config.ServerName}
		compiled, err := hardwareotelconfig.CompileAssignmentMTLS(assignment, config.SourceURL, transport)
		if err != nil {
			return Resources{}, errInvalid
		}
		var fragment map[string]any
		if json.Unmarshal(compiled, &fragment) != nil {
			return Resources{}, errInvalid
		}
		job := fragment["receivers"].(map[string]any)["prometheus/fleet_hardware_candidate"].(map[string]any)["config"].(map[string]any)["scrape_configs"].([]any)[0].(map[string]any)
		digest := sha256.Sum256([]byte(assignment.Target))
		suffix := hex.EncodeToString(digest[:])
		job["job_name"] = "fleet-hardware-" + suffix
		jobs = append(jobs, job)
		filename := "assignment-" + suffix + ".json"
		if _, exists := files[filename]; exists {
			return Resources{}, errInvalid
		}
		files[filename], err = json.Marshal(assignment)
		if err != nil {
			return Resources{}, errInvalid
		}
		if !insert(source, "targets", assignment.Target, map[string]any{
			"endpoint": assignment.Endpoint, "username": credential.Username, "password": credential.Password,
			"spki_sha256": credential.SPKISHA256, "read_only_qualified": true,
			"system_path": assignment.SystemPath, "chassis_path": assignment.ChassisPath,
		}) || !insert(source, "qualified", assignment.Target, map[string]any{
			"assignment_file": sourceDirectory + "/" + filename, "max_sample_age_seconds": config.MaxSampleAgeSeconds,
		}) {
			return Resources{}, errInvalid
		}
	}
	if len(jobs) > 0 {
		if !composeListener(source, config) || !composeCollector(collector, config, jobs) {
			return Resources{}, errInvalid
		}
	}
	files["config.json"], err = json.Marshal(source)
	if err != nil {
		return Resources{}, errInvalid
	}
	files["collector.json"], err = json.Marshal(collector)
	if err != nil {
		return Resources{}, errInvalid
	}
	total = 0
	for _, body := range files {
		total += len(body)
	}
	if total > maxBytes {
		return Resources{}, errInvalid
	}
	settings, err := json.Marshal(struct {
		Version string
		Config  Config
		Files   map[string][]byte
	}{"shared-v1", config, files})
	if err != nil {
		return Resources{}, errInvalid
	}
	digest := sha256.Sum256(settings)
	return Resources{Name: config.GenerationName, Revision: hex.EncodeToString(digest[:]), Files: files}, nil
}

func document(body []byte) (map[string]any, error) {
	if len(body) == 0 {
		return nil, errInvalid
	}
	stream := yamlv3.NewDecoder(bytes.NewReader(body))
	var node yamlv3.Node
	if stream.Decode(&node) != nil || stream.Decode(&yamlv3.Node{}) != io.EOF {
		return nil, errInvalid
	}
	converted, err := yaml.YAMLToJSONStrict(body)
	if err != nil {
		return nil, errInvalid
	}
	decoder := json.NewDecoder(bytes.NewReader(converted))
	decoder.UseNumber()
	var result map[string]any
	if decoder.Decode(&result) != nil || result == nil {
		return nil, errInvalid
	}
	return result, nil
}

func cleanBaseline(source, collector map[string]any) bool {
	for group, names := range map[string][]string{
		"receivers": {receiverName}, "processors": {filterName, cleanupName},
	} {
		if values, ok := collector[group].(map[string]any); ok {
			for _, name := range names {
				if _, exists := values[name]; exists {
					return false
				}
			}
		}
	}
	if service, ok := collector["service"].(map[string]any); ok {
		if pipelines, ok := service["pipelines"].(map[string]any); ok {
			if _, exists := pipelines[pipelineName]; exists {
				return false
			}
		}
	}
	if qualified, ok := source["qualified"].(map[string]any); ok {
		for _, value := range qualified {
			if target, ok := value.(map[string]any); ok {
				if filename, ok := target["assignment_file"].(string); ok && strings.HasPrefix(filename, sourceDirectory+"/assignment-") {
					return false
				}
			}
		}
	}
	return true
}

func section(document map[string]any, key string) (map[string]any, bool) {
	value, exists := document[key]
	if !exists {
		result := map[string]any{}
		document[key] = result
		return result, true
	}
	result, ok := value.(map[string]any)
	return result, ok
}

func insert(document map[string]any, group, name string, value any) bool {
	values, ok := section(document, group)
	if !ok {
		return false
	}
	if _, exists := values[name]; exists {
		return false
	}
	values[name] = value
	return true
}

func composeListener(source map[string]any, config Config) bool {
	endpoint, _ := url.Parse(config.SourceURL)
	wanted := map[string]any{
		"listen":           net.JoinHostPort("0.0.0.0", endpoint.Port()),
		"certificate_file": serverDirectory + "/tls.crt", "key_file": serverDirectory + "/tls.key",
		"client_ca_file": serverDirectory + "/ca.crt", "client_uri_san": config.ClientURISAN,
	}
	if existing, exists := source["qualified_listener"]; exists {
		listener, ok := existing.(map[string]any)
		if !ok {
			return false
		}
		for key, value := range wanted {
			if key != "listen" && listener[key] != value {
				return false
			}
		}
		listen, ok := listener["listen"].(string)
		host, port, err := net.SplitHostPort(listen)
		return ok && err == nil && port == endpoint.Port() && (host == "" || net.ParseIP(host) != nil)
	}
	source["qualified_listener"] = wanted
	return true
}

func safeFilename(name string) bool {
	return name != "." && name != ".." && len(name) <= 253 && len(validation.IsConfigMapKey(name)) == 0
}

func validCredential(credential Credential) bool {
	if credential.Username == "" || credential.Password == "" || strings.Contains(credential.Username, ":") || !utf8.ValidString(credential.Username) || !utf8.ValidString(credential.Password) {
		return false
	}
	if credential.SPKISHA256 == "" {
		return true
	}
	pin, err := hex.DecodeString(credential.SPKISHA256)
	return err == nil && len(pin) == sha256.Size
}

func validConfig(config Config) bool {
	if len(validation.IsDNS1123Label(config.Namespace)) != 0 || len(validation.IsDNS1123Subdomain(config.GenerationName)) != 0 || config.ControllerID == "" || len(validation.IsValidLabelValue(config.ControllerID)) != 0 || config.MaxSampleAgeSeconds < 1 || config.MaxSampleAgeSeconds > 600 || !safeHost(config.ServerName) {
		return false
	}
	for _, name := range []string{config.ServerTLSSecret, config.ClientTLSSecret} {
		if len(validation.IsDNS1123Subdomain(name)) != 0 {
			return false
		}
	}
	if config.ServerTLSSecret == config.ClientTLSSecret {
		return false
	}
	source, err := url.Parse(config.SourceURL)
	if err != nil || source.Scheme != "https" || !safeURL(source) || source.Path != "" || source.Port() == "" {
		return false
	}
	remote, err := url.Parse(config.RemoteWriteURL)
	if err != nil || (remote.Scheme != "https" && remote.Scheme != "http") || !safeURL(remote) || remote.Path == "" || strings.HasSuffix(remote.Path, "/v1/logs") || strings.HasSuffix(remote.Path, "/v1/metrics") {
		return false
	}
	identity, err := url.Parse(config.ClientURISAN)
	return err == nil && identity.Scheme != "" && safeURL(identity)
}

func safeURL(endpoint *url.URL) bool {
	if endpoint.Opaque != "" || endpoint.User != nil || endpoint.RawQuery != "" || endpoint.ForceQuery || endpoint.Fragment != "" || endpoint.RawFragment != "" || endpoint.RawPath != "" || !safeHost(endpoint.Hostname()) || strings.ContainsAny(endpoint.String(), "$\\\r\n\t %?#") {
		return false
	}
	if strings.HasSuffix(endpoint.Host, ":") || (endpoint.Port() != "" && !safePort(endpoint.Port())) {
		return false
	}
	return endpoint.Path == "" || (strings.HasPrefix(endpoint.Path, "/") && path.Clean(endpoint.Path) == endpoint.Path)
}

func safeHost(host string) bool {
	return net.ParseIP(host) != nil || (host != "" && len(validation.IsDNS1123Subdomain(host)) == 0)
}

func safePort(port string) bool {
	number, err := strconv.Atoi(port)
	return err == nil && number > 0 && number <= 65535 && fmt.Sprint(number) == port
}
