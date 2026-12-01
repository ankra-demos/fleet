package hardwaretelemetrycontroller

import (
	"context"
	"errors"
	"sort"
	"time"

	"go.datum.net/fleet/internal/hardwaretelemetrydiscovery"
	"go.datum.net/fleet/internal/hardwaretelemetryrender"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func (controller *Controller) Reconcile(ctx context.Context) error {
	controller.mu.Lock()
	defer controller.mu.Unlock()
	states, err := controller.states(ctx)
	if err != nil {
		return err
	}
	inventory, inventoryErr := controller.inventory(ctx)
	var failures []error
	for key, retained := range states {
		projectUID, projectKnown := inventory.projects[retained.Device.Project]
		device, eligible := inventory.devices[key]
		configured := false
		for _, scope := range controller.config.Scopes {
			if scope.Project == retained.Device.Project {
				for _, namespace := range scope.Namespaces {
					if namespace == retained.Device.Namespace {
						configured = true
					}
				}
			}
		}
		invalid := !configured || retained.Device.ProjectAuthority != controller.config.Authority || (projectKnown && projectUID != retained.Device.ProjectUID) || (!eligible && (inventory.observed[key] || inventory.complete[retained.Device.Project+"/"+retained.Device.Namespace]))
		if invalid || (eligible && retained.Device != device) {
			failures = append(failures, controller.withdraw(ctx, retained))
		}
	}
	if err := errors.Join(append(failures, inventoryErr)...); err != nil {
		return err
	}
	if err := controller.checkOrphans(ctx, states); err != nil {
		return err
	}
	credentials, err := controller.credentials(ctx, inventory.devices)
	if err != nil {
		return err
	}
	conflicts := conflicting(inventory.devices)
	for key := range inventory.devices {
		_, authorized := credentials[key]
		if !authorized || conflicts[key] {
			if retained := states[key]; retained != nil {
				failures = append(failures, controller.withdraw(ctx, retained))
			}
			delete(inventory.devices, key)
			continue
		}
	}
	if err := errors.Join(failures...); err != nil {
		return err
	}
	versions, err := controller.tlsVersions(ctx)
	if err != nil {
		if errors.Is(err, errTLSIneligible) {
			for key := range inventory.devices {
				if retained := states[key]; retained != nil {
					failures = append(failures, controller.withdraw(ctx, retained))
				}
			}
		}
		return errors.Join(append(failures, err)...)
	}
	keys := make([]string, 0, len(inventory.devices))
	for key := range inventory.devices {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		device := inventory.devices[key]
		retained := states[key]
		if retained == nil {
			retained = &state{Device: device}
		}
		if err := controller.reconcileDevice(ctx, retained, device, credentials[key], versions); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

func (controller *Controller) tlsVersions(ctx context.Context) ([]string, error) {
	var versions []string
	for _, name := range []string{controller.config.Render.ServerTLSSecret, controller.config.Render.ClientTLSSecret} {
		object, err := controller.clients.Local.Resource(secrets).Namespace(controller.config.Render.Namespace).Get(ctx, name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return nil, errTLSIneligible
		}
		if err != nil {
			return nil, safeError("TLS Secret read")
		}
		if object.GetDeletionTimestamp() != nil {
			return nil, errTLSIneligible
		}
		data, _, _ := unstructured.NestedStringMap(object.Object, "data")
		if data["tls.crt"] == "" || data["tls.key"] == "" || data["ca.crt"] == "" {
			return nil, errTLSIneligible
		}
		versions = append(versions, name+":"+string(object.GetUID())+":"+object.GetResourceVersion()+":"+digest(data))
	}
	return versions, nil
}

func (controller *Controller) reconcileDevice(ctx context.Context, retained *state, device hardwaretelemetrydiscovery.Device, credential selectedCredential, tlsVersions []string) error {
	inputHash := digest([]any{device, credential.value, credential.version, controller.config.Render, tlsVersions})
	if retained.InputHash != inputHash {
		if err := controller.withdraw(ctx, retained); err != nil {
			return err
		}
	}
	if retained.InputHash != inputHash || retained.LastDiscovery.IsZero() || controller.now().Sub(retained.LastDiscovery) >= time.Duration(controller.config.RefreshIntervalSeconds)*time.Second {
		discoveryCtx, cancel := context.WithTimeout(ctx, time.Duration(controller.config.DiscoveryTimeoutSeconds)*time.Second)
		assignment, ledger, err := controller.discover(discoveryCtx, device, credential.value, retained.Ledger)
		cancel()
		if err != nil {
			return safeError("sensor discovery")
		}
		if assignment.Validate() != nil || assignment.Target != device.Target || assignment.ProjectAuthority != device.ProjectAuthority || assignment.Project != device.Project || assignment.ProjectUID != device.ProjectUID || assignment.Namespace != device.Namespace || assignment.Device != device.Name || assignment.DeviceUID != device.UID || assignment.SystemUUID != device.SystemUUID || assignment.Endpoint != device.Endpoint {
			return safeError("discovered assignment validation")
		}
		retained.Device, retained.Assignment, retained.Ledger = device, assignment, ledger
		retained.LastDiscovery, retained.InputHash = controller.now(), inputHash
		if err := controller.save(ctx, retained); err != nil {
			return err
		}
	}
	rendered, err := hardwaretelemetryrender.Render(controller.config.Render, retained.Assignment, hardwaretelemetryrender.Credential{Username: credential.value.Username, Password: credential.value.Password, SPKISHA256: credential.value.SPKISHA256})
	if err != nil {
		return safeError("worker rendering")
	}
	for _, object := range rendered.Objects {
		for _, field := range []string{"creationTimestamp", "deletionTimestamp", "resourceVersion", "uid", "generation", "managedFields", "selfLink"} {
			unstructured.RemoveNestedField(object.Object, "metadata", field)
			unstructured.RemoveNestedField(object.Object, "spec", "template", "metadata", field)
		}
	}
	generation := digest([]any{inputHash, rendered.Objects})
	if retained.ActiveDigest != generation {
		if err := controller.withdraw(ctx, retained); err != nil {
			return err
		}
	}
	key := stateKey(device)
	var references []reference
	seen := map[reference]bool{}
	for _, object := range rendered.Objects {
		ref, err := objectReference(object)
		if err != nil || !controller.allowed(ref) || seen[ref] {
			return ErrOwnership
		}
		seen[ref] = true
		references = append(references, ref)
		labels := object.GetLabels()
		if labels == nil {
			labels = map[string]string{}
		}
		for name, value := range controller.labels(key, "worker") {
			labels[name] = value
		}
		object.SetLabels(labels)
		if ref.Resource == deployments {
			podLabels, _, _ := unstructured.NestedStringMap(object.Object, "spec", "template", "metadata", "labels")
			if podLabels == nil {
				podLabels = map[string]string{}
			}
			for name, value := range controller.labels(key, "worker") {
				podLabels[name] = value
			}
			if err := unstructured.SetNestedStringMap(object.Object, podLabels, "spec", "template", "metadata", "labels"); err != nil {
				return err
			}
			annotations, _, _ := unstructured.NestedStringMap(object.Object, "spec", "template", "metadata", "annotations")
			if annotations == nil {
				annotations = map[string]string{}
			}
			annotations[prefix+"telemetry-generation"] = generation
			if err := unstructured.SetNestedStringMap(object.Object, annotations, "spec", "template", "metadata", "annotations"); err != nil {
				return err
			}
		}
	}
	drift, err := controller.preflight(ctx, rendered.Objects, key)
	if err != nil {
		return err
	}
	if drift && retained.ActiveDigest != "" {
		if err := controller.withdraw(ctx, retained); err != nil {
			return err
		}
	}
	if retained.ActiveDigest != generation {
		retained.Resources = references
		if err := controller.save(ctx, retained); err != nil {
			return err
		}
	}
	for _, federation := range []bool{false, true} {
		for _, object := range rendered.Objects {
			if (object.GetKind() == "VMScrapeConfig") != federation {
				continue
			}
			if err := controller.put(ctx, object, key); err != nil {
				return err
			}
		}
	}
	if retained.ActiveDigest == generation {
		return nil
	}
	retained.ActiveDigest = generation
	return controller.save(ctx, retained)
}
