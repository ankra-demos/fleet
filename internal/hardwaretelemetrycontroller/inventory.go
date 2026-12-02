package hardwaretelemetrycontroller

import (
	"context"
	"encoding/base64"
	"errors"
	"net/url"
	"strings"

	"go.datum.net/fleet/internal/hardwarequalification"
	"go.datum.net/fleet/internal/hardwaretelemetrydiscovery"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/dynamic"
)

type snapshot struct {
	devices  map[string]hardwaretelemetrydiscovery.Device
	observed map[string]bool
	complete map[string]bool
	projects map[string]string
}

func list(ctx context.Context, resource dynamic.ResourceInterface, selector string, limit int) ([]unstructured.Unstructured, error) {
	var objects []unstructured.Unstructured
	options := metav1.ListOptions{LabelSelector: selector, Limit: 200}
	for {
		page, err := resource.List(ctx, options)
		if err != nil {
			return nil, safeError("API list")
		}
		objects = append(objects, page.Items...)
		if len(objects) > limit {
			return nil, errors.New("hardware telemetry inventory bound exceeded")
		}
		if page.GetContinue() == "" {
			return objects, nil
		}
		if page.GetContinue() == options.Continue {
			return nil, safeError("API pagination")
		}
		options.Continue = page.GetContinue()
	}
}

func (controller *Controller) inventory(ctx context.Context) (snapshot, error) {
	result := snapshot{devices: map[string]hardwaretelemetrydiscovery.Device{}, observed: map[string]bool{}, complete: map[string]bool{}, projects: map[string]string{}}
	var failures []error
	for _, scope := range controller.config.Scopes {
		project, err := controller.clients.Root.Resource(ProjectResource).Get(ctx, scope.Project, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			result.projects[scope.Project] = ""
			continue
		}
		if err != nil || project.GetUID() == "" {
			failures = append(failures, safeError("Project read"))
			continue
		}
		if project.GetDeletionTimestamp() != nil {
			result.projects[scope.Project] = ""
			continue
		}
		result.projects[scope.Project] = string(project.GetUID())
		client, err := controller.clients.Project(scope.Project)
		if err != nil {
			failures = append(failures, safeError("Project route"))
			continue
		}
		for _, namespace := range scope.Namespaces {
			objects, err := list(ctx, client.Resource(DeviceResource).Namespace(namespace), "", controller.config.MaxTargets)
			if err != nil {
				failures = append(failures, err)
				continue
			}
			result.complete[scope.Project+"/"+namespace] = true
			for _, object := range objects {
				device := hardwaretelemetrydiscovery.Device{ProjectAuthority: controller.config.Authority, Project: scope.Project, ProjectUID: string(project.GetUID()), Namespace: namespace, Name: object.GetName(), UID: string(object.GetUID())}
				device.Target = "device-" + stateKey(device)
				key := stateKey(device)
				result.observed[key] = true
				lifecycle, _, lifecycleErr := unstructured.NestedString(object.Object, "spec", "lifecycle")
				if lifecycle == "" && lifecycleErr == nil {
					lifecycle = "Active"
				}
				device.SystemUUID, _, _ = unstructured.NestedString(object.Object, "spec", "identity", "systemUUID")
				device.Endpoint, _, _ = unstructured.NestedString(object.Object, "spec", "bmc", "endpoint")
				if object.GetDeletionTimestamp() != nil || lifecycle != "Active" || device.UID == "" || !hardwarequalification.ValidUUID(device.SystemUUID) || !validEndpoint(device.Endpoint) {
					continue
				}
				if prior, exists := result.devices[key]; exists && prior != device {
					delete(result.devices, key)
					failures = append(failures, errors.New("duplicate Device identity"))
					continue
				}
				result.devices[key] = device
			}
		}
	}
	if len(result.devices) > controller.config.MaxTargets {
		failures = append(failures, errors.New("hardware telemetry target bound exceeded"))
	}
	return result, errors.Join(failures...)
}

func validEndpoint(endpoint string) bool {
	parsed, err := url.Parse(endpoint)
	return err == nil && parsed.Scheme == "https" && parsed.Host != "" && parsed.User == nil && parsed.Path == "" && parsed.RawQuery == "" && parsed.Fragment == "" && parsed.RawPath == "" && !parsed.ForceQuery && parsed.Host == strings.ToLower(parsed.Host)
}

type selectedCredential struct {
	value   hardwaretelemetrydiscovery.Credential
	version string
}

func (controller *Controller) credentials(ctx context.Context, devices map[string]hardwaretelemetrydiscovery.Device) (map[string]selectedCredential, error) {
	objects, err := list(ctx, controller.clients.Local.Resource(secrets).Namespace(controller.config.Render.Namespace), credentialLabel+"=true", controller.config.MaxTargets*4)
	if err != nil {
		return nil, err
	}
	selected := map[string]selectedCredential{}
	counts := map[string]int{}
	for _, object := range objects {
		annotations := object.GetAnnotations()
		for key, device := range devices {
			if annotations[prefix+"project"] != device.Project || annotations[prefix+"project-uid"] != device.ProjectUID || annotations[prefix+"device-namespace"] != device.Namespace || annotations[prefix+"device-name"] != device.Name || annotations[prefix+"device-uid"] != device.UID {
				continue
			}
			counts[key]++
			if object.GetDeletionTimestamp() != nil {
				continue
			}
			data, _, _ := unstructured.NestedStringMap(object.Object, "data")
			decode := func(name string) string {
				body, err := base64.StdEncoding.DecodeString(data[name])
				if err != nil {
					return ""
				}
				return string(body)
			}
			value := hardwaretelemetrydiscovery.Credential{Username: decode("username"), Password: decode("password"), SPKISHA256: decode("tlsPublicKeySHA256")}
			if decode("endpoint") != device.Endpoint || value.Username == "" || value.Password == "" || value.SPKISHA256 == "" {
				continue
			}
			selected[key] = selectedCredential{value: value, version: string(object.GetUID()) + ":" + object.GetResourceVersion()}
		}
	}
	for key, count := range counts {
		if count != 1 {
			delete(selected, key)
		}
	}
	return selected, nil
}

func conflicting(devices map[string]hardwaretelemetrydiscovery.Device) map[string]bool {
	invalid := map[string]bool{}
	seen := map[string]string{}
	for key, device := range devices {
		for _, value := range []string{"endpoint:" + device.Endpoint, "uuid:" + device.SystemUUID} {
			if prior, found := seen[value]; found && prior != key {
				invalid[key], invalid[prior] = true, true
			} else {
				seen[value] = key
			}
		}
	}
	return invalid
}
