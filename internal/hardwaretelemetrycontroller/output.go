package hardwaretelemetrycontroller

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"sort"

	"go.datum.net/fleet/internal/hardwaretelemetryrender"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

const revisionAnnotation = prefix + "telemetry-revision"
const ledgerAnnotation = prefix + "telemetry-ledger-keys"

var ErrLegacyOutputs = errors.New("legacy telemetry resources require explicit operator migration and non-use verification")

func (controller *Controller) outputKey() string {
	return digest(controller.config.Render.ControllerID)[:40]
}

func (controller *Controller) checkOrphans(ctx context.Context, states map[string]*state) error {
	for _, resource := range []schema.GroupVersionResource{secrets, configMaps} {
		objects, err := list(ctx, controller.clients.Local.Resource(resource).Namespace(controller.config.Render.Namespace), managedLabel+"=true,"+controllerLabel+"="+controller.config.Render.ControllerID, controller.config.MaxTargets*8+2)
		if err != nil {
			return err
		}
		for _, object := range objects {
			role := object.GetLabels()[roleLabel]
			if resource == configMaps && role == "state" {
				continue
			}
			if resource != secrets || (role != "desired-source" && role != "desired-collector") {
				return ErrLegacyOutputs
			}
			if (role == "desired-source" && object.GetName() != controller.config.DesiredSourceSecret) || (role == "desired-collector" && object.GetName() != controller.config.DesiredCollectorSecret) {
				return ErrLegacyOutputs
			}
			if !controller.owned(&object, controller.outputKey()) || object.GetDeletionTimestamp() != nil {
				return ErrOwnership
			}
			var keys []string
			if json.Unmarshal([]byte(object.GetAnnotations()[ledgerAnnotation]), &keys) != nil {
				return ErrLedgerMissing
			}
			for _, key := range keys {
				if states[key] == nil {
					return ErrLedgerMissing
				}
			}
		}
	}
	return nil
}

func (controller *Controller) baseline(ctx context.Context) (hardwaretelemetryrender.Inputs, error) {
	object, files, err := controller.secret(ctx, controller.config.BaselineSecret)
	if err != nil {
		return hardwaretelemetryrender.Inputs{}, safeError("immutable baseline read")
	}
	if object.GetLabels()[managedLabel] == "true" {
		return hardwaretelemetryrender.Inputs{}, ErrOwnership
	}
	source, collector := files["config.json"], files["collector.json"]
	delete(files, "config.json")
	delete(files, "collector.json")
	if len(source) == 0 || len(collector) == 0 {
		return hardwaretelemetryrender.Inputs{}, safeError("baseline configuration")
	}
	return hardwaretelemetryrender.Inputs{SourceConfig: source, CollectorConfig: collector, Files: files}, nil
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
		data, _, _ := unstructured.NestedStringMap(object.Object, "data")
		if object.GetDeletionTimestamp() != nil || data["tls.crt"] == "" || data["tls.key"] == "" || data["ca.crt"] == "" {
			return nil, errTLSIneligible
		}
		versions = append(versions, name+":"+string(object.GetUID())+":"+object.GetResourceVersion()+":"+digest(data))
	}
	return versions, nil
}

func (controller *Controller) publish(ctx context.Context, targets []hardwaretelemetryrender.Target, states map[string]*state) error {
	versions, tlsErr := controller.tlsVersions(ctx)
	if tlsErr != nil {
		targets = nil
	}
	inputs, err := controller.baseline(ctx)
	if err != nil {
		return err
	}
	config := controller.config.Render
	config.GenerationName = controller.config.DesiredSourceSecret
	resources, err := hardwaretelemetryrender.Render(config, inputs, targets)
	if err != nil {
		return safeError("shared configuration rendering")
	}
	keys := make([]string, 0, len(states))
	for key, retained := range states {
		if retained.object != nil {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	manifest, _ := json.Marshal(keys)
	revision := digest([]any{resources.Files, versions, keys})
	collector := map[string][]byte{"collector.json": resources.Files["collector.json"]}
	delete(resources.Files, "collector.json")
	sourceErr := controller.writeOutput(ctx, controller.config.DesiredSourceSecret, "desired-source", resources.Files, revision, string(manifest))
	collectorErr := controller.writeOutput(ctx, controller.config.DesiredCollectorSecret, "desired-collector", collector, revision, string(manifest))
	return errors.Join(tlsErr, sourceErr, collectorErr)
}

func (controller *Controller) writeOutput(ctx context.Context, name, role string, files map[string][]byte, revision, manifest string) error {
	client := controller.clients.Local.Resource(secrets).Namespace(controller.config.Render.Namespace)
	prior, err := client.Get(ctx, name, metav1.GetOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return safeError("desired Secret read")
	}
	if err == nil {
		immutable, _, _ := unstructured.NestedBool(prior.Object, "immutable")
		if !controller.owned(prior, controller.outputKey()) || prior.GetLabels()[roleLabel] != role || prior.GetDeletionTimestamp() != nil || immutable || prior.GetLabels()[credentialLabel] != "" {
			return ErrOwnership
		}
	}
	data := map[string]any{}
	for key, value := range files {
		data[key] = base64.StdEncoding.EncodeToString(value)
	}
	object := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "Secret", "type": "Opaque", "data": data}}
	object.SetName(name)
	object.SetNamespace(controller.config.Render.Namespace)
	object.SetLabels(controller.labels(controller.outputKey(), role))
	object.SetAnnotations(map[string]string{revisionAnnotation: revision, ledgerAnnotation: manifest})
	if apierrors.IsNotFound(err) {
		_, err = client.Create(ctx, object, metav1.CreateOptions{})
	} else {
		if digest(prior.Object["data"]) == digest(data) && prior.GetAnnotations()[revisionAnnotation] == revision && prior.GetAnnotations()[ledgerAnnotation] == manifest {
			return nil
		}
		object.SetResourceVersion(prior.GetResourceVersion())
		object.SetUID(prior.GetUID())
		_, err = client.Update(ctx, object, metav1.UpdateOptions{})
	}
	if err != nil {
		return safeError("desired Secret write")
	}
	return nil
}
