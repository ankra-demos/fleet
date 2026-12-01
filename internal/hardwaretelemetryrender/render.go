package hardwaretelemetryrender

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"go.datum.net/fleet/internal/hardwareotelconfig"
	"go.datum.net/fleet/internal/hardwarequalification"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/utils/ptr"
)

type Config struct {
	Namespace, FederationNamespace, ControllerID string
	SourceImage, CollectorImage                  string
	ServerTLSSecret, ClientTLSSecret             string
	ServerName, ClientURISAN                     string
	RemoteWriteURL, FederationTarget             string
	MaxSampleAgeSeconds                          int
}

type Credential struct {
	Username, Password, SPKISHA256 string
}

type Resources struct {
	Name, Revision string
	Objects        []*unstructured.Unstructured
}

const (
	controllerLabel    = "fleet.datumapis.com/telemetry-controller"
	workerLabel        = "fleet.datumapis.com/telemetry-worker"
	revisionKey        = "fleet.datumapis.com/telemetry-revision"
	sourceDirectory    = "/run/telemetry"
	clientDirectory    = "/run/telemetry-client"
	serverDirectory    = "/run/telemetry-server"
	collectorDirectory = "/run/collector"
)

var errInvalid = errors.New("invalid hardware telemetry render input")

func Render(config Config, assignment hardwarequalification.Assignment, credential Credential) (Resources, error) {
	if !validConfig(config) || assignment.Validate() != nil || !validCredential(credential) {
		return Resources{}, errInvalid
	}
	transport := hardwareotelconfig.MTLS{CAFile: clientDirectory + "/ca.crt", CertFile: clientDirectory + "/tls.crt", KeyFile: clientDirectory + "/tls.key", ServerName: config.ServerName}
	receiver, err := hardwareotelconfig.CompileAssignmentMTLS(assignment, "https://127.0.0.1:9349", transport)
	if err != nil {
		return Resources{}, errInvalid
	}
	collector, err := collectorConfig(receiver, config.RemoteWriteURL)
	if err != nil {
		return Resources{}, errInvalid
	}
	source, err := json.Marshal(map[string]any{
		"targets": map[string]any{assignment.Target: map[string]any{
			"endpoint": assignment.Endpoint, "username": credential.Username, "password": credential.Password,
			"spki_sha256": credential.SPKISHA256, "read_only_qualified": true,
			"system_path": assignment.SystemPath, "chassis_path": assignment.ChassisPath,
		}},
		"qualified": map[string]any{assignment.Target: map[string]any{
			"assignment_file": sourceDirectory + "/assignment.json", "max_sample_age_seconds": config.MaxSampleAgeSeconds,
		}},
		"qualified_listener": map[string]any{
			"listen": "127.0.0.1:9349", "certificate_file": serverDirectory + "/tls.crt",
			"key_file": serverDirectory + "/tls.key", "client_ca_file": serverDirectory + "/ca.crt", "client_uri_san": config.ClientURISAN,
		},
	})
	if err != nil {
		return Resources{}, errInvalid
	}
	assigned, err := json.Marshal(assignment)
	if err != nil || len(source)+len(assigned)+len(collector) > corev1.MaxSecretSize {
		return Resources{}, errInvalid
	}
	files := map[string][]byte{"config.json": source, "assignment.json": assigned, "collector.json": collector}
	identity, _ := json.Marshal([]string{assignment.ProjectAuthority, assignment.ProjectUID, assignment.DeviceUID})
	identityHash := sha256.Sum256(identity)
	name := "fleet-hw-" + hex.EncodeToString(identityHash[:16])
	settings, err := json.Marshal(struct {
		Version    string
		Config     Config
		Assignment hardwarequalification.Assignment
		Credential Credential
		Files      map[string][]byte
	}{"v1", config, assignment, credential, files})
	if err != nil {
		return Resources{}, errInvalid
	}
	digest := sha256.Sum256(settings)
	revision := hex.EncodeToString(digest[:])
	secretName := name + "-" + revision
	metadata := func(namespace, objectName string) metav1.ObjectMeta {
		return metav1.ObjectMeta{Name: objectName, Namespace: namespace,
			Labels:      map[string]string{controllerLabel: config.ControllerID, workerLabel: name},
			Annotations: map[string]string{revisionKey: revision}}
	}
	secret := &corev1.Secret{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Secret"},
		ObjectMeta: metadata(config.Namespace, secretName), Immutable: ptr.To(true), Type: corev1.SecretTypeOpaque, Data: files}
	deployment := &appsv1.Deployment{TypeMeta: metav1.TypeMeta{APIVersion: "apps/v1", Kind: "Deployment"},
		ObjectMeta: metadata(config.Namespace, name), Spec: appsv1.DeploymentSpec{
			Replicas: ptr.To(int32(1)), RevisionHistoryLimit: ptr.To(int32(0)),
			Strategy: appsv1.DeploymentStrategy{Type: appsv1.RecreateDeploymentStrategyType},
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{controllerLabel: config.ControllerID, workerLabel: name}},
			Template: corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Labels: metadata(config.Namespace, name).Labels, Annotations: metadata(config.Namespace, name).Annotations}, Spec: corev1.PodSpec{
				AutomountServiceAccountToken: ptr.To(false),
				SecurityContext:              &corev1.PodSecurityContext{RunAsNonRoot: ptr.To(true), RunAsUser: ptr.To(int64(65532)), RunAsGroup: ptr.To(int64(65532)), FSGroup: ptr.To(int64(65532)), SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault}},
				Containers: []corev1.Container{
					container("source", config.SourceImage, []string{"--config=" + sourceDirectory + "/config.json", "--listen=127.0.0.1:9348", "--timeout=45s"}, []corev1.VolumeMount{mount("source-config", sourceDirectory), mount("server-tls", serverDirectory)}),
					container("collector", config.CollectorImage, []string{"--config=" + collectorDirectory + "/collector.json"}, []corev1.VolumeMount{mount("collector-config", collectorDirectory), mount("client-tls", clientDirectory)}),
				},
				Volumes: []corev1.Volume{
					secretVolume("source-config", secretName, "config.json", "assignment.json"),
					secretVolume("collector-config", secretName, "collector.json"),
					secretVolume("server-tls", config.ServerTLSSecret, "ca.crt", "tls.crt", "tls.key"),
					secretVolume("client-tls", config.ClientTLSSecret, "ca.crt", "tls.crt", "tls.key"),
				},
			}},
		}}
	result := Resources{Name: name, Revision: revision}
	for _, object := range []any{secret, deployment} {
		converted, err := runtime.DefaultUnstructuredConverter.ToUnstructured(object)
		if err != nil {
			return Resources{}, errors.New("cannot encode hardware telemetry resources")
		}
		result.Objects = append(result.Objects, &unstructured.Unstructured{Object: converted})
	}
	federation := federationConfig(config, assignment)
	federation.SetName(name)
	federation.SetNamespace(config.FederationNamespace)
	labels := metadata(config.FederationNamespace, name).Labels
	labels["telemetry.miloapis.com/resource-metrics-collector"] = "true"
	federation.SetLabels(labels)
	federation.SetAnnotations(metadata(config.FederationNamespace, name).Annotations)
	result.Objects = append(result.Objects, federation)
	return result, nil
}

func container(name, image string, args []string, mounts []corev1.VolumeMount) corev1.Container {
	return corev1.Container{Name: name, Image: image, Args: args, VolumeMounts: mounts, ImagePullPolicy: corev1.PullIfNotPresent,
		SecurityContext: &corev1.SecurityContext{RunAsNonRoot: ptr.To(true), RunAsUser: ptr.To(int64(65532)), RunAsGroup: ptr.To(int64(65532)), AllowPrivilegeEscalation: ptr.To(false), ReadOnlyRootFilesystem: ptr.To(true), Capabilities: &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}}, SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault}}}
}

func mount(name, directory string) corev1.VolumeMount {
	return corev1.VolumeMount{Name: name, MountPath: directory, ReadOnly: true}
}

func secretVolume(name, secretName string, keys ...string) corev1.Volume {
	items := make([]corev1.KeyToPath, 0, len(keys))
	for _, key := range keys {
		items = append(items, corev1.KeyToPath{Key: key, Path: key})
	}
	return corev1.Volume{Name: name, VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: secretName, DefaultMode: ptr.To(int32(0440)), Optional: ptr.To(false), Items: items}}}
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
	if len(validation.IsDNS1123Label(config.Namespace)) != 0 || len(validation.IsDNS1123Label(config.FederationNamespace)) != 0 || config.ControllerID == "" || len(validation.IsValidLabelValue(config.ControllerID)) != 0 || config.MaxSampleAgeSeconds < 1 || config.MaxSampleAgeSeconds > 600 {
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
	for _, image := range []string{config.SourceImage, config.CollectorImage} {
		if !regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._:/-]*@sha256:[a-f0-9]{64}$`).MatchString(image) {
			return false
		}
	}
	for _, value := range []string{config.RemoteWriteURL, config.ClientURISAN} {
		if strings.ContainsAny(value, "$\\\r\n\t %?#") {
			return false
		}
	}
	remote, err := url.Parse(config.RemoteWriteURL)
	if err != nil || (remote.Scheme != "https" && remote.Scheme != "http") || !safeURL(remote) || remote.Path == "" {
		return false
	}
	identity, err := url.Parse(config.ClientURISAN)
	if err != nil || identity.Scheme == "" || !safeURL(identity) {
		return false
	}
	host, port, err := net.SplitHostPort(config.FederationTarget)
	return err == nil && safeHost(host) && safePort(port) && !strings.ContainsAny(config.FederationTarget, "$\\\r\n\t ")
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
