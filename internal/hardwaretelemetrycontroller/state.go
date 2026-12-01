package hardwaretelemetrycontroller

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"go.datum.net/fleet/internal/hardwarequalification"
	"go.datum.net/fleet/internal/hardwaretelemetrydiscovery"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

type reference struct {
	Resource  schema.GroupVersionResource `json:"resource"`
	Namespace string                      `json:"namespace"`
	Name      string                      `json:"name"`
}

type state struct {
	Device        hardwaretelemetrydiscovery.Device `json:"device"`
	Ledger        hardwaretelemetrydiscovery.Ledger `json:"ledger"`
	Assignment    hardwarequalification.Assignment  `json:"assignment"`
	LastDiscovery time.Time                         `json:"lastDiscovery"`
	InputHash     string                            `json:"inputHash"`
	ActiveDigest  string                            `json:"activeDigest"`
	Resources     []reference                       `json:"resources"`
	object        *unstructured.Unstructured
}

func (controller *Controller) owned(object *unstructured.Unstructured, key string) bool {
	labels := object.GetLabels()
	return labels[managedLabel] == "true" && labels[controllerLabel] == controller.config.Render.ControllerID && labels[stateLabel] == key
}

func (controller *Controller) states(ctx context.Context) (map[string]*state, error) {
	objects, err := list(ctx, controller.clients.Local.Resource(configMaps).Namespace(controller.config.Render.Namespace), managedLabel+"=true,"+roleLabel+"=state", controller.config.MaxTargets*4)
	if err != nil {
		return nil, err
	}
	states := map[string]*state{}
	for index := range objects {
		object := &objects[index]
		if object.GetLabels()[controllerLabel] != controller.config.Render.ControllerID {
			continue
		}
		body, _, _ := unstructured.NestedString(object.Object, "data", "state.json")
		var retained state
		if json.Unmarshal([]byte(body), &retained) != nil {
			return nil, safeError("durable state decode")
		}
		key := stateKey(retained.Device)
		if object.GetName() != "telemetry-state-"+key || !controller.owned(object, key) || object.GetDeletionTimestamp() != nil {
			return nil, ErrOwnership
		}
		for _, resource := range retained.Resources {
			if !controller.allowed(resource) {
				return nil, ErrOwnership
			}
		}
		retained.object = object.DeepCopy()
		states[key] = &retained
	}
	return states, nil
}

func (controller *Controller) save(ctx context.Context, retained *state) error {
	body, err := json.Marshal(retained)
	if err != nil || len(body) > 900000 {
		return safeError("durable state encode")
	}
	key := stateKey(retained.Device)
	object := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "data": map[string]any{"state.json": string(body)}}}
	object.SetName("telemetry-state-" + key)
	object.SetNamespace(controller.config.Render.Namespace)
	object.SetLabels(controller.labels(key, "state"))
	client := controller.clients.Local.Resource(configMaps).Namespace(object.GetNamespace())
	if retained.object == nil {
		created, err := client.Create(ctx, object, metav1.CreateOptions{})
		if err != nil {
			return safeError("durable state create")
		}
		retained.object = created
		return nil
	}
	if !controller.owned(retained.object, key) {
		return ErrOwnership
	}
	object.SetResourceVersion(retained.object.GetResourceVersion())
	object.SetUID(retained.object.GetUID())
	updated, err := client.Update(ctx, object, metav1.UpdateOptions{})
	if err != nil {
		return safeError("durable state update")
	}
	retained.object = updated
	return nil
}

func (controller *Controller) allowed(resource reference) bool {
	if resource.Name == "" {
		return false
	}
	if resource.Resource == federations {
		return resource.Namespace == controller.config.Render.FederationNamespace
	}
	return resource.Namespace == controller.config.Render.Namespace && (resource.Resource == secrets || resource.Resource == configMaps || resource.Resource == deployments)
}

func objectReference(object *unstructured.Unstructured) (reference, error) {
	resource := schema.GroupVersionResource{}
	switch object.GetAPIVersion() + "/" + object.GetKind() {
	case "v1/Secret":
		resource = secrets
	case "v1/ConfigMap":
		resource = configMaps
	case "apps/v1/Deployment":
		resource = deployments
	case "operator.victoriametrics.com/v1beta1/VMScrapeConfig":
		resource = federations
	default:
		return reference{}, errors.New("renderer returned unsupported resource")
	}
	return reference{Resource: resource, Namespace: object.GetNamespace(), Name: object.GetName()}, nil
}

func (controller *Controller) remove(ctx context.Context, resource reference, key string) error {
	if !controller.allowed(resource) {
		return ErrOwnership
	}
	client := controller.clients.Local.Resource(resource.Resource).Namespace(resource.Namespace)
	object, err := client.Get(ctx, resource.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return safeError("resource read before removal")
	}
	if !controller.owned(object, key) || object.GetLabels()[roleLabel] != "worker" {
		return ErrOwnership
	}
	if object.GetDeletionTimestamp() == nil {
		uid, version := object.GetUID(), object.GetResourceVersion()
		policy := metav1.DeletePropagationForeground
		err = client.Delete(ctx, resource.Name, metav1.DeleteOptions{PropagationPolicy: &policy, Preconditions: &metav1.Preconditions{UID: &uid, ResourceVersion: &version}})
		if err != nil && !apierrors.IsNotFound(err) {
			return safeError("resource removal")
		}
	}
	_, err = client.Get(ctx, resource.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return safeError("resource absence verification")
	}
	return ErrPending
}

func (controller *Controller) withdraw(ctx context.Context, retained *state) error {
	key := stateKey(retained.Device)
	var failures []error
	for _, resource := range retained.Resources {
		if resource.Resource == federations {
			failures = append(failures, controller.remove(ctx, resource, key))
		}
	}
	if err := errors.Join(failures...); err != nil {
		return err
	}
	for _, resource := range retained.Resources {
		if resource.Resource == deployments {
			failures = append(failures, controller.remove(ctx, resource, key))
		}
	}
	if err := errors.Join(failures...); err != nil {
		return err
	}
	remaining, err := list(ctx, controller.clients.Local.Resource(pods).Namespace(controller.config.Render.Namespace), stateLabel+"="+key, controller.config.MaxTargets*4)
	if err != nil {
		return err
	}
	if len(remaining) != 0 {
		return ErrPending
	}
	for _, resource := range retained.Resources {
		if resource.Resource != deployments && resource.Resource != federations {
			failures = append(failures, controller.remove(ctx, resource, key))
		}
	}
	if err := errors.Join(failures...); err != nil {
		return err
	}
	if len(retained.Resources) == 0 && retained.ActiveDigest == "" {
		return nil
	}
	retained.Resources, retained.ActiveDigest = nil, ""
	return controller.save(ctx, retained)
}

func (controller *Controller) put(ctx context.Context, desired *unstructured.Unstructured, key string) error {
	resource, err := objectReference(desired)
	if err != nil || !controller.allowed(resource) {
		return ErrOwnership
	}
	client := controller.clients.Local.Resource(resource.Resource).Namespace(resource.Namespace)
	current, err := client.Get(ctx, resource.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		_, err = client.Create(ctx, desired, metav1.CreateOptions{})
		if err != nil {
			return safeError("workload resource creation")
		}
		return nil
	}
	if err != nil {
		return safeError("workload resource read")
	}
	if !controller.owned(current, key) || current.GetLabels()[roleLabel] != "worker" || current.GetDeletionTimestamp() != nil {
		return ErrOwnership
	}
	if containsDesired(current.Object, desired.Object) {
		return nil
	}
	return errors.New("workload changed during reconciliation; replacement required")
}

func (controller *Controller) preflight(ctx context.Context, objects []*unstructured.Unstructured, key string) (bool, error) {
	drift := false
	for _, desired := range objects {
		resource, err := objectReference(desired)
		if err != nil || !controller.allowed(resource) {
			return false, ErrOwnership
		}
		current, err := controller.clients.Local.Resource(resource.Resource).Namespace(resource.Namespace).Get(ctx, resource.Name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			drift = true
			continue
		}
		if err != nil {
			return false, safeError("workload preflight")
		}
		if !controller.owned(current, key) || current.GetLabels()[roleLabel] != "worker" {
			return false, ErrOwnership
		}
		if current.GetDeletionTimestamp() != nil || !containsDesired(current.Object, desired.Object) {
			drift = true
		}
	}
	return drift, nil
}

func containsDesired(current, desired any) bool {
	if desiredMap, ok := desired.(map[string]any); ok {
		currentMap, ok := current.(map[string]any)
		if !ok {
			return false
		}
		for key, value := range desiredMap {
			if !containsDesired(currentMap[key], value) {
				return false
			}
		}
		return true
	}
	if desiredList, ok := desired.([]any); ok {
		currentList, ok := current.([]any)
		if !ok || len(currentList) != len(desiredList) {
			return false
		}
		for index, value := range desiredList {
			if !containsDesired(currentList[index], value) {
				return false
			}
		}
		return true
	}
	return digest(current) == digest(desired)
}
