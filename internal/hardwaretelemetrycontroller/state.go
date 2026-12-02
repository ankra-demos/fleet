package hardwaretelemetrycontroller

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"time"

	"go.datum.net/fleet/internal/hardwarequalification"
	"go.datum.net/fleet/internal/hardwaretelemetrydiscovery"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

var ErrLedgerMissing = errors.New("owned telemetry resources lack durable state; restore ledger before publishing desired outputs")

type state struct {
	Device        hardwaretelemetrydiscovery.Device `json:"device"`
	Ledger        hardwaretelemetrydiscovery.Ledger `json:"ledger"`
	Assignment    hardwarequalification.Assignment  `json:"assignment"`
	LastDiscovery time.Time                         `json:"lastDiscovery"`
	InputHash     string                            `json:"inputHash"`
	Enabled       bool                              `json:"enabled"`
	object        *unstructured.Unstructured
}

func (controller *Controller) owned(object *unstructured.Unstructured, key string) bool {
	labels := object.GetLabels()
	return labels[managedLabel] == "true" && labels[controllerLabel] == controller.config.Render.ControllerID && labels[stateLabel] == key && len(object.GetOwnerReferences()) == 0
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
		var legacy struct {
			CredentialSecret string            `json:"credentialSecret"`
			Resources        []json.RawMessage `json:"resources"`
		}
		if json.Unmarshal([]byte(body), &legacy) != nil {
			return nil, safeError("durable state decode")
		}
		if len(legacy.Resources) != 0 || legacy.CredentialSecret != "" {
			return nil, ErrLegacyOutputs
		}
		var retained state
		if json.Unmarshal([]byte(body), &retained) != nil {
			return nil, safeError("durable state decode")
		}
		key := stateKey(retained.Device)
		if object.GetName() != "telemetry-state-"+key || !controller.owned(object, key) || object.GetDeletionTimestamp() != nil {
			return nil, ErrOwnership
		}
		retained.object = object.DeepCopy()
		states[key] = &retained
	}
	return states, nil
}

func (controller *Controller) save(ctx context.Context, retained *state) error {
	key := stateKey(retained.Device)
	object, err := controller.saveRecord(ctx, "telemetry-state-"+key, key, "state", retained, retained.object)
	if err == nil {
		retained.object = object
	}
	return err
}

func (controller *Controller) saveRecord(ctx context.Context, name, key, role string, value any, prior *unstructured.Unstructured) (*unstructured.Unstructured, error) {
	body, err := json.Marshal(value)
	if err != nil || len(body) > 900000 {
		return nil, safeError("durable state encode")
	}
	object := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "data": map[string]any{"state.json": string(body)}}}
	object.SetName(name)
	object.SetNamespace(controller.config.Render.Namespace)
	object.SetLabels(controller.labels(key, role))
	client := controller.clients.Local.Resource(configMaps).Namespace(object.GetNamespace())
	if prior == nil {
		created, err := client.Create(ctx, object, metav1.CreateOptions{})
		if err != nil {
			return nil, safeError("durable state create")
		}
		return created, nil
	}
	if !controller.owned(prior, key) || prior.GetDeletionTimestamp() != nil {
		return nil, ErrOwnership
	}
	object.SetResourceVersion(prior.GetResourceVersion())
	object.SetUID(prior.GetUID())
	updated, err := client.Update(ctx, object, metav1.UpdateOptions{})
	if err != nil {
		return nil, safeError("durable state update")
	}
	return updated, nil
}

func (controller *Controller) secret(ctx context.Context, name string) (*unstructured.Unstructured, map[string][]byte, error) {
	object, err := controller.clients.Local.Resource(secrets).Namespace(controller.config.Render.Namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, nil, err
	}
	if object.GetDeletionTimestamp() != nil {
		return nil, nil, ErrOwnership
	}
	immutable, _, _ := unstructured.NestedBool(object.Object, "immutable")
	if !immutable {
		return nil, nil, errors.New("telemetry configuration Secret must be immutable")
	}
	data, found, err := unstructured.NestedStringMap(object.Object, "data")
	if err != nil || !found {
		return nil, nil, safeError("Secret decode")
	}
	files := map[string][]byte{}
	for name, encoded := range data {
		value, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			return nil, nil, safeError("Secret decode")
		}
		files[name] = value
	}
	return object, files, nil
}
