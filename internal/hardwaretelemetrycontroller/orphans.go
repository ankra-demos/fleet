package hardwaretelemetrycontroller

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

var ErrLedgerMissing = errors.New("owned telemetry resources lack durable state; restore ledger and clear quarantine explicitly")

func (controller *Controller) checkOrphans(ctx context.Context, states map[string]*state) error {
	quarantines, err := list(ctx, controller.clients.Local.Resource(configMaps).Namespace(controller.config.Render.Namespace), managedLabel+"=true,"+roleLabel+"=quarantine", controller.config.MaxTargets*4)
	if err != nil {
		return err
	}
	blocked := map[string][]reference{}
	persisted := map[string]bool{}
	for _, object := range quarantines {
		if object.GetLabels()[controllerLabel] != controller.config.Render.ControllerID {
			continue
		}
		key := object.GetLabels()[stateLabel]
		if !regexp.MustCompile(`^[a-f0-9]{40}$`).MatchString(key) || !controller.owned(&object, key) {
			return ErrOwnership
		}
		body, _, _ := unstructured.NestedString(object.Object, "data", "resources.json")
		var resources []reference
		if json.Unmarshal([]byte(body), &resources) != nil {
			return safeError("quarantine read")
		}
		blocked[key], persisted[key] = resources, true
	}
	for _, resource := range []schema.GroupVersionResource{secrets, configMaps, deployments, federations, pods} {
		namespace := controller.config.Render.Namespace
		if resource == federations {
			namespace = controller.config.Render.FederationNamespace
		}
		objects, err := list(ctx, controller.clients.Local.Resource(resource).Namespace(namespace), managedLabel+"=true,"+roleLabel+"=worker", controller.config.MaxTargets*8)
		if err != nil {
			return err
		}
		for _, object := range objects {
			if object.GetLabels()[controllerLabel] != controller.config.Render.ControllerID {
				continue
			}
			key := object.GetLabels()[stateLabel]
			if !regexp.MustCompile(`^[a-f0-9]{40}$`).MatchString(key) {
				return ErrOwnership
			}
			if states[key] != nil {
				continue
			}
			if _, exists := blocked[key]; !exists {
				blocked[key] = nil
			}
			if resource == pods {
				continue
			}
			ref := reference{Resource: resource, Namespace: namespace, Name: object.GetName()}
			found := false
			for _, prior := range blocked[key] {
				if prior == ref {
					found = true
				}
			}
			if !found {
				blocked[key] = append(blocked[key], ref)
				persisted[key] = false
			}
		}
	}
	var failures []error
	for key, resources := range blocked {
		if !persisted[key] {
			body, _ := json.Marshal(resources)
			object := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "data": map[string]any{"resources.json": string(body)}}}
			object.SetName("telemetry-quarantine-" + key)
			object.SetNamespace(controller.config.Render.Namespace)
			object.SetLabels(controller.labels(key, "quarantine"))
			client := controller.clients.Local.Resource(configMaps).Namespace(object.GetNamespace())
			var current *unstructured.Unstructured
			for index := range quarantines {
				if quarantines[index].GetName() == object.GetName() {
					current = &quarantines[index]
				}
			}
			if current == nil {
				_, err = client.Create(ctx, object, metav1.CreateOptions{})
			} else {
				if !controller.owned(current, key) {
					return ErrOwnership
				}
				object.SetResourceVersion(current.GetResourceVersion())
				object.SetUID(current.GetUID())
				_, err = client.Update(ctx, object, metav1.UpdateOptions{})
			}
			if err != nil {
				failures = append(failures, safeError("quarantine persist"))
				continue
			}
		}
		if states[key] != nil {
			continue
		}
		for _, phase := range []schema.GroupVersionResource{federations, deployments} {
			var phaseErrors []error
			for _, resource := range resources {
				if resource.Resource == phase {
					phaseErrors = append(phaseErrors, controller.remove(ctx, resource, key))
				}
			}
			if err := errors.Join(phaseErrors...); err != nil {
				failures = append(failures, err)
				break
			}
		}
	}
	if len(blocked) != 0 {
		failures = append(failures, ErrLedgerMissing)
	}
	return errors.Join(failures...)
}
