package devicehardwarepublisher

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	inventory "go.datum.net/fleet/internal/api/inventory/v1alpha1"
	projection "go.datum.net/fleet/internal/devicehardwaremetrics"
	milo "go.miloapis.com/milo/pkg/apis/resourcemanager/v1alpha1"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

type authority struct{ projects, devices client.Reader }

func newAuthority(c Config) (authority, error) {
	cfg, e := clientcmd.BuildConfigFromFlags("", c.MiloKubeconfig)
	if e != nil {
		return authority{}, e
	}
	u, e := url.Parse(cfg.Host)
	if e != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.Trim(u.Path, "/") != "" || cfg.Insecure || c.ProjectAuthority != strings.ToLower(u.Host) || u.Host != strings.ToLower(u.Host) || (cfg.ServerName != "" && cfg.ServerName != u.Hostname()) {
		return authority{}, errors.New("Milo kubeconfig must use a verified HTTPS root endpoint whose host equals projectAuthority")
	}
	hasCertificate := (len(cfg.CertData) > 0 || cfg.CertFile != "") && (len(cfg.KeyData) > 0 || cfg.KeyFile != "")
	if !hasCertificate && cfg.BearerToken == "" && cfg.BearerTokenFile == "" {
		return authority{}, errors.New("Milo reader requires a client certificate or bearer token")
	}
	if cfg.ExecProvider != nil || cfg.AuthProvider != nil || cfg.Username != "" || cfg.Password != "" || cfg.Impersonate.UserName != "" || cfg.Impersonate.UID != "" || len(cfg.Impersonate.Groups) != 0 || len(cfg.Impersonate.Extra) != 0 {
		return authority{}, errors.New("Milo reader does not support executable authentication, basic auth, or impersonation")
	}
	cfg.Timeout = time.Duration(c.TimeoutSeconds) * time.Second
	return authorityFromConfig(c, cfg)
}

// Both clients are uncached and use static mappings: no discovery/list rights.
func authorityFromConfig(c Config, cfg *rest.Config) (authority, error) {
	scheme := runtime.NewScheme()
	if e := milo.AddToScheme(scheme); e != nil {
		return authority{}, e
	}
	if e := inventory.AddToScheme(scheme); e != nil {
		return authority{}, e
	}
	pg := schema.GroupVersion{Group: "resourcemanager.miloapis.com", Version: "v1alpha1"}
	mapper := meta.NewDefaultRESTMapper([]schema.GroupVersion{pg, inventory.GroupVersion})
	mapper.Add(pg.WithKind("Project"), meta.RESTScopeRoot)
	mapper.Add(inventory.GroupVersion.WithKind("Device"), meta.RESTScopeNamespace)
	httpClient, e := rest.HTTPClientFor(cfg)
	if e != nil {
		return authority{}, e
	}
	boundedClient := *httpClient
	boundedClient.CheckRedirect = func(*http.Request, []*http.Request) error { return errors.New("inventory redirects are forbidden") }
	root, e := client.New(cfg, client.Options{Scheme: scheme, Mapper: mapper, HTTPClient: &boundedClient})
	if e != nil {
		return authority{}, e
	}
	scoped := rest.CopyConfig(cfg)
	scoped.Host = strings.TrimRight(cfg.Host, "/") + "/apis/resourcemanager.miloapis.com/v1alpha1/projects/" + c.Project + "/control-plane"
	devices, e := client.New(scoped, client.Options{Scheme: scheme, Mapper: mapper, HTTPClient: &boundedClient})
	return authority{root, devices}, e
}
func (a authority) read(ctx context.Context, c Config) ([]projection.Binding, error) {
	p := &milo.Project{}
	if e := a.projects.Get(ctx, client.ObjectKey{Name: c.Project}, p); e != nil {
		return nil, e
	}
	observed := time.Now()
	if p.Name != c.Project || string(p.UID) != c.ProjectUID || p.ResourceVersion == "" || !p.DeletionTimestamp.IsZero() {
		return nil, ErrInvalid
	}
	project := projection.Project{AuthorityID: c.ProjectAuthority, Name: p.Name, UID: string(p.UID), Evidence: projection.Evidence{Revision: p.ResourceVersion, ObservedAt: observed}}
	bindings := make([]projection.Binding, 0, len(c.Devices))
	for _, m := range c.Devices {
		d := &inventory.Device{}
		if e := a.devices.Get(ctx, client.ObjectKey{Namespace: c.Namespace, Name: m.Name}, d); e != nil {
			return nil, e
		}
		if d.Name != m.Name || d.Namespace != c.Namespace || string(d.UID) != m.UID || d.ResourceVersion == "" || !d.DeletionTimestamp.IsZero() {
			return nil, ErrInvalid
		}
		b := projection.Binding{Project: project, Device: projection.Device{Name: d.Name, UID: string(d.UID), Evidence: projection.Evidence{Revision: d.ResourceVersion, ObservedAt: time.Now()}}, Mapping: projection.Mapping{DeviceUID: m.UID, PhysicalID: m.PhysicalID, TargetID: m.TargetID, ValidSince: m.QualifiedAt, Evidence: projection.Evidence{Revision: m.Revision, ObservedAt: time.Now()}}}
		for _, s := range m.Sensors {
			b.Mapping.Sensors = append(b.Mapping.Sensors, projection.Sensor{Family: s.Family, Component: s.Component})
		}
		bindings = append(bindings, b)
	}
	return bindings, nil
}
