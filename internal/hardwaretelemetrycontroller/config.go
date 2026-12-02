package hardwaretelemetrycontroller

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"go.datum.net/fleet/internal/hardwarequalification"
	"go.datum.net/fleet/internal/hardwaretelemetrydiscovery"
	"go.datum.net/fleet/internal/hardwaretelemetryrender"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/dynamic"
)

const (
	prefix          = "fleet.datumapis.com/"
	managedLabel    = prefix + "telemetry-managed"
	controllerLabel = prefix + "telemetry-controller"
	stateLabel      = prefix + "telemetry-state"
	roleLabel       = prefix + "telemetry-role"
	credentialLabel = prefix + "telemetry-credential"
)

var (
	DeviceResource   = schema.GroupVersionResource{Group: "fleet.datumapis.com", Version: "v1alpha1", Resource: "devices"}
	ProjectResource  = schema.GroupVersionResource{Group: "resourcemanager.miloapis.com", Version: "v1alpha1", Resource: "projects"}
	configMaps       = schema.GroupVersionResource{Version: "v1", Resource: "configmaps"}
	secrets          = schema.GroupVersionResource{Version: "v1", Resource: "secrets"}
	ErrOwnership     = errors.New("telemetry resource ownership conflict")
	errTLSIneligible = errors.New("TLS credential missing, deleting, or incomplete")
)

type Scope struct {
	Project    string   `json:"project"`
	Namespaces []string `json:"namespaces"`
}

type Config struct {
	BaselineSecret           string                         `json:"baselineSecret"`
	DesiredSourceSecret      string                         `json:"desiredSourceSecret"`
	DesiredCollectorSecret   string                         `json:"desiredCollectorSecret"`
	Authority                string                         `json:"authority"`
	Scopes                   []Scope                        `json:"scopes"`
	Render                   hardwaretelemetryrender.Config `json:"render"`
	ReconcileIntervalSeconds int                            `json:"reconcileIntervalSeconds"`
	RefreshIntervalSeconds   int                            `json:"refreshIntervalSeconds"`
	DiscoveryTimeoutSeconds  int                            `json:"discoveryTimeoutSeconds"`
	MaxTargets               int                            `json:"maxTargets"`
}

func (config Config) Validate() error {
	if config.Authority == "" || len(config.Authority) > 253 || len(config.Scopes) == 0 || config.MaxTargets < 1 || config.MaxTargets > 255 || config.ReconcileIntervalSeconds < 1 || config.ReconcileIntervalSeconds > 3600 || config.RefreshIntervalSeconds < 1 || config.RefreshIntervalSeconds > 86400 || config.DiscoveryTimeoutSeconds < 1 || config.DiscoveryTimeoutSeconds > 120 {
		return errors.New("authority, bounded scopes/targets, and positive reconcile/refresh/discovery limits required")
	}
	if len(validation.IsDNS1123Label(config.Render.Namespace)) != 0 {
		return errors.New("explicit namespace required")
	}
	names := map[string]bool{}
	for _, value := range []string{config.BaselineSecret, config.DesiredSourceSecret, config.DesiredCollectorSecret, config.Render.ServerTLSSecret, config.Render.ClientTLSSecret} {
		if len(validation.IsDNS1123Subdomain(value)) != 0 || names[value] {
			return errors.New("distinct valid baseline, output, and TLS Secret names required")
		}
		names[value] = true
	}
	if config.Render.ControllerID == "" || len(validation.IsValidLabelValue(config.Render.ControllerID)) != 0 {
		return errors.New("valid controller ID required")
	}
	seen := map[string]bool{}
	projects := map[string]bool{}
	for _, scope := range config.Scopes {
		if len(validation.IsDNS1123Subdomain(scope.Project)) != 0 || len(scope.Namespaces) == 0 || projects[scope.Project] {
			return errors.New("explicit authorized project/namespace scopes required")
		}
		projects[scope.Project] = true
		for _, namespace := range scope.Namespaces {
			key := scope.Project + "/" + namespace
			if len(validation.IsDNS1123Label(namespace)) != 0 || seen[key] {
				return errors.New("invalid or duplicate project/namespace scope")
			}
			seen[key] = true
		}
	}
	return nil
}

type Clients struct {
	Root    dynamic.Interface
	Local   dynamic.Interface
	Project func(string) (dynamic.Interface, error)
}

type DiscoverFunc func(context.Context, hardwaretelemetrydiscovery.Device, hardwaretelemetrydiscovery.Credential, hardwaretelemetrydiscovery.Ledger) (hardwarequalification.Assignment, hardwaretelemetrydiscovery.Ledger, error)

type Controller struct {
	mu       sync.Mutex
	config   Config
	clients  Clients
	discover DiscoverFunc
	now      func() time.Time
}

func New(config Config, clients Clients, discover DiscoverFunc) (*Controller, error) {
	if err := config.Validate(); err != nil {
		return nil, err
	}
	if clients.Root == nil || clients.Local == nil || clients.Project == nil || discover == nil {
		return nil, errors.New("all clients and discovery required")
	}
	return &Controller{config: config, clients: clients, discover: discover, now: time.Now}, nil
}

func digest(value any) string {
	body, _ := json.Marshal(value)
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

func stateKey(device hardwaretelemetrydiscovery.Device) string {
	return digest([]string{device.ProjectAuthority, device.ProjectUID, device.UID})[:40]
}

func (controller *Controller) labels(key, role string) map[string]string {
	return map[string]string{managedLabel: "true", controllerLabel: controller.config.Render.ControllerID, stateLabel: key, roleLabel: role}
}

func safeError(operation string) error {
	return fmt.Errorf("hardware telemetry %s failed; retry required", operation)
}
