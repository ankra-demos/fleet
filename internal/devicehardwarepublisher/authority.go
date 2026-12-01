package devicehardwarepublisher

import (
	"context"
	"net/url"
	"time"

	projection "go.datum.net/fleet/internal/devicehardwaremetrics"
	qualification "go.datum.net/fleet/internal/hardwarequalification"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
)

type authority struct {
	reader *qualification.AuthorityReader
}

func newAuthority(c Config) (authority, error) {
	cfg, err := clientcmd.BuildConfigFromFlags("", c.MiloKubeconfig)
	if err != nil {
		return authority{}, err
	}
	return authorityFromConfig(c, cfg)
}

func authorityFromConfig(c Config, cfg *rest.Config) (authority, error) {
	endpoint, err := url.Parse(cfg.Host)
	if err != nil || cfg.Insecure || (cfg.ServerName != "" && cfg.ServerName != endpoint.Hostname()) || cfg.ExecProvider != nil || cfg.AuthProvider != nil || cfg.Username != "" || cfg.Password != "" || cfg.Impersonate.UserName != "" || cfg.Impersonate.UID != "" || len(cfg.Impersonate.Groups) != 0 || len(cfg.Impersonate.Extra) != 0 || cfg.Proxy != nil || cfg.Transport != nil || cfg.WrapTransport != nil || cfg.Dial != nil {
		return authority{}, ErrInvalid
	}
	copy := rest.CopyConfig(cfg)
	if err := rest.LoadTLSFiles(copy); err != nil {
		return authority{}, err
	}
	reader, err := qualification.NewAuthorityReader(qualification.TransportConfig{
		Endpoint: copy.Host, Authority: c.ProjectAuthority, CA: copy.CAData, Certificate: copy.CertData, Key: copy.KeyData, BearerToken: copy.BearerToken, BearerTokenFile: copy.BearerTokenFile,
		Timeout: time.Duration(c.TimeoutSeconds) * time.Second, MaxResponseBytes: c.MaxResponseBytes,
	})
	return authority{reader: reader}, err
}

func (a authority) read(ctx context.Context, c Config) ([]projection.Binding, error) {
	projectObject, err := a.reader.Project(ctx, c.Project, c.ProjectUID)
	if err != nil {
		return nil, err
	}
	project := projection.Project{AuthorityID: c.ProjectAuthority, Name: projectObject.Metadata.Name, UID: projectObject.Metadata.UID, Evidence: projection.Evidence{Revision: projectObject.Metadata.ResourceVersion, ObservedAt: projectObject.ObservedAt}}
	bindings := make([]projection.Binding, 0, len(c.Devices))
	for _, mapping := range c.Devices {
		device, err := a.reader.Device(ctx, c.Project, c.Namespace, mapping.Name, mapping.UID)
		if err != nil {
			return nil, err
		}
		binding := projection.Binding{Project: project, Device: projection.Device{Name: device.Metadata.Name, UID: device.Metadata.UID, Evidence: projection.Evidence{Revision: device.Metadata.ResourceVersion, ObservedAt: device.ObservedAt}}, Mapping: projection.Mapping{DeviceUID: mapping.UID, PhysicalID: mapping.PhysicalID, TargetID: mapping.TargetID, ValidSince: mapping.QualifiedAt, Evidence: projection.Evidence{Revision: mapping.Revision, ObservedAt: time.Now()}}}
		for _, sensor := range mapping.Sensors {
			binding.Mapping.Sensors = append(binding.Mapping.Sensors, projection.Sensor{Family: sensor.Family, Component: sensor.Component})
		}
		bindings = append(bindings, binding)
	}
	return bindings, nil
}
