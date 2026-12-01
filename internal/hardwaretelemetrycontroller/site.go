package hardwaretelemetrycontroller

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"go.datum.net/fleet/internal/hardwaretelemetryrender"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
)

const generationAnnotation = prefix + "telemetry-generation"

type generation struct {
	Name     string `json:"name"`
	Revision string `json:"revision"`
}

type siteState struct {
	Desired      generation `json:"desired"`
	Raw          generation `json:"raw"`
	Stage        string     `json:"stage"`
	Applied      string     `json:"applied"`
	SourceUID    string     `json:"sourceUID"`
	CollectorUID string     `json:"collectorUID"`
	LedgerKeys   []string   `json:"ledgerKeys"`
	object       *unstructured.Unstructured
}

func (controller *Controller) siteKey() string {
	return digest(controller.config.Render.ControllerID)[:40]
}

func (controller *Controller) site(ctx context.Context) (*siteState, error) {
	object, err := controller.clients.Local.Resource(configMaps).Namespace(controller.config.Render.Namespace).Get(ctx, "telemetry-site-"+controller.siteKey(), metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return &siteState{}, nil
	}
	if err != nil {
		return nil, safeError("site state read")
	}
	if !controller.owned(object, controller.siteKey()) || object.GetDeletionTimestamp() != nil || object.GetLabels()[roleLabel] != "site" {
		return nil, ErrOwnership
	}
	body, _, _ := unstructured.NestedString(object.Object, "data", "state.json")
	var state siteState
	if json.Unmarshal([]byte(body), &state) != nil {
		return nil, safeError("site state decode")
	}
	switch state.Stage {
	case "collector-raw", "source", "collector-final", "applied":
	default:
		return nil, safeError("site phase validation")
	}
	state.object = object
	return &state, nil
}

func (controller *Controller) saveSite(ctx context.Context, state *siteState) error {
	object, err := controller.saveRecord(ctx, "telemetry-site-"+controller.siteKey(), controller.siteKey(), "site", state, state.object)
	if err == nil {
		state.object = object
	}
	return err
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

func (controller *Controller) compile(inputs hardwaretelemetryrender.Inputs, targets []hardwaretelemetryrender.Target, tlsVersions []string) (generation, map[string][]byte, error) {
	config := controller.config.Render
	config.GenerationName = "telemetry-generation"
	resources, err := hardwaretelemetryrender.Render(config, inputs, targets)
	if err != nil {
		return generation{}, nil, safeError("shared configuration rendering")
	}
	revision := digest([]any{resources.Files, tlsVersions})
	return generation{Name: "telemetry-generation-" + digest([]string{controller.siteKey(), revision})[:40], Revision: revision}, resources.Files, nil
}

func (controller *Controller) reconcileSite(ctx context.Context, targets []hardwaretelemetryrender.Target) error {
	versions, tlsErr := controller.tlsVersions(ctx)
	if tlsErr != nil && !errors.Is(tlsErr, errTLSIneligible) {
		return tlsErr
	}
	if tlsErr != nil {
		targets = nil
	}
	err := controller.advanceSite(ctx, targets, versions)
	return errors.Join(tlsErr, err)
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

func (controller *Controller) advanceSite(ctx context.Context, targets []hardwaretelemetryrender.Target, versions []string) error {
	source, err := controller.workload(ctx, controller.config.SourceDeployment)
	if err != nil {
		return err
	}
	collector, err := controller.workload(ctx, controller.config.CollectorDeployment)
	if err != nil {
		return err
	}
	inputs, err := controller.baseline(ctx)
	if err != nil {
		return err
	}
	raw, rawFiles, err := controller.compile(inputs, nil, versions)
	if err != nil {
		return err
	}
	desired, desiredFiles, err := controller.compile(inputs, targets, versions)
	if err != nil {
		return err
	}
	state, err := controller.site(ctx)
	if err != nil {
		return err
	}
	if state.object != nil && (state.SourceUID != string(source.GetUID()) || state.CollectorUID != string(collector.GetUID())) {
		return ErrOwnership
	}
	if state.Desired != desired || state.Raw != raw {
		state.Desired, state.Raw, state.Stage = desired, raw, "collector-raw"
		state.SourceUID, state.CollectorUID = string(source.GetUID()), string(collector.GetUID())
		keys := map[string]bool{}
		for _, key := range state.LedgerKeys {
			keys[key] = true
		}
		for _, target := range targets {
			keys[strings.TrimPrefix(target.Assignment.Target, "device-")] = true
		}
		state.LedgerKeys = nil
		for key := range keys {
			state.LedgerKeys = append(state.LedgerKeys, key)
		}
		sort.Strings(state.LedgerKeys)
		if err := controller.saveSite(ctx, state); err != nil {
			return err
		}
	}
	if err := controller.ensureSecret(ctx, raw.Name, controller.siteKey(), "generation", rawFiles); err != nil {
		return err
	}
	if err := controller.ensureSecret(ctx, desired.Name, controller.siteKey(), "generation", desiredFiles); err != nil {
		return err
	}
	if state.Stage == "applied" {
		if matchesGeneration(source, controller.config.SourceDeployment, desired) && matchesGeneration(collector, controller.config.CollectorDeployment, desired) {
			return errors.Join(controller.converged(ctx, source, controller.config.SourceDeployment, desired), controller.converged(ctx, collector, controller.config.CollectorDeployment, desired))
		}
		state.Stage = "collector-raw"
		if err := controller.saveSite(ctx, state); err != nil {
			return err
		}
	}
	var workload Workload
	var current *unstructured.Unstructured
	var next generation
	var following string
	switch state.Stage {
	case "collector-raw":
		workload, current, next, following = controller.config.CollectorDeployment, collector, raw, "source"
	case "source":
		if err := controller.converged(ctx, collector, controller.config.CollectorDeployment, raw); err != nil {
			return controller.resetSite(ctx, state)
		}
		workload, current, next, following = controller.config.SourceDeployment, source, desired, "collector-final"
	case "collector-final":
		if err := controller.converged(ctx, source, controller.config.SourceDeployment, desired); err != nil {
			return controller.resetSite(ctx, state)
		}
		workload, current, next, following = controller.config.CollectorDeployment, collector, desired, "applied"
	default:
		return safeError("site phase")
	}
	if !matchesGeneration(current, workload, next) {
		if err := controller.patchGeneration(ctx, current, workload, next); err != nil {
			return err
		}
		return ErrPending
	}
	if err := controller.converged(ctx, current, workload, next); err != nil {
		return err
	}
	state.Stage = following
	if following == "applied" {
		state.Applied = desired.Revision
	}
	if err := controller.saveSite(ctx, state); err != nil {
		return err
	}
	if following != "applied" {
		return ErrPending
	}
	return nil
}

func (controller *Controller) resetSite(ctx context.Context, state *siteState) error {
	state.Stage = "collector-raw"
	return errors.Join(ErrPending, controller.saveSite(ctx, state))
}

func (controller *Controller) workload(ctx context.Context, workload Workload) (*unstructured.Unstructured, error) {
	object, err := controller.clients.Local.Resource(deployments).Namespace(controller.config.Render.Namespace).Get(ctx, workload.Name, metav1.GetOptions{})
	if err != nil {
		return nil, safeError("existing Deployment read")
	}
	if object.GetUID() == "" || object.GetResourceVersion() == "" || object.GetDeletionTimestamp() != nil || object.GetAnnotations()[controllerLabel] != controller.config.Render.ControllerID {
		return nil, ErrOwnership
	}
	for _, owner := range object.GetOwnerReferences() {
		if owner.Controller != nil && *owner.Controller {
			return nil, ErrOwnership
		}
	}
	strategy, _, _ := unstructured.NestedString(object.Object, "spec", "strategy", "type")
	paused, _, _ := unstructured.NestedBool(object.Object, "spec", "paused")
	replicas, found, _ := unstructured.NestedInt64(object.Object, "spec", "replicas")
	if strategy != "Recreate" || paused || (found && replicas < 1) {
		return nil, errors.New("handed-off Deployment requires active Recreate rollout")
	}
	selectorMap, _, _ := unstructured.NestedMap(object.Object, "spec", "selector")
	selectorBody, _ := json.Marshal(selectorMap)
	var selector metav1.LabelSelector
	if json.Unmarshal(selectorBody, &selector) != nil {
		return nil, ErrOwnership
	}
	labels, err := metav1.LabelSelectorAsSelector(&selector)
	if err != nil || labels.Empty() {
		return nil, ErrOwnership
	}
	volumes, _, _ := unstructured.NestedSlice(object.Object, "spec", "template", "spec", "volumes")
	count := 0
	for _, value := range volumes {
		volume, ok := value.(map[string]any)
		if !ok || volume["name"] != workload.Volume {
			continue
		}
		count++
		secret, ok := volume["secret"].(map[string]any)
		if !ok || len(volume) != 2 || secret["secretName"] == nil || secret["secretName"] == "" {
			return nil, ErrOwnership
		}
		if _, ok := secret["items"]; ok {
			return nil, ErrOwnership
		}
		if optional, _ := secret["optional"].(bool); optional {
			return nil, ErrOwnership
		}
	}
	if count != 1 {
		return nil, ErrOwnership
	}
	mounted := false
	for _, field := range []string{"containers", "initContainers"} {
		containers, _, _ := unstructured.NestedSlice(object.Object, "spec", "template", "spec", field)
		for _, value := range containers {
			container, ok := value.(map[string]any)
			if !ok {
				return nil, ErrOwnership
			}
			mounts, _, _ := unstructured.NestedSlice(container, "volumeMounts")
			for _, value := range mounts {
				mount, ok := value.(map[string]any)
				if !ok || mount["name"] != workload.Volume {
					continue
				}
				if mount["mountPath"] != "/run/telemetry" || mount["readOnly"] != true || mount["subPath"] != nil || mount["subPathExpr"] != nil {
					return nil, ErrOwnership
				}
				if field == "containers" {
					mounted = true
				}
			}
		}
	}
	if !mounted {
		return nil, ErrOwnership
	}
	return object, nil
}

func matchesGeneration(object *unstructured.Unstructured, workload Workload, generation generation) bool {
	revision, _, _ := unstructured.NestedString(object.Object, "spec", "template", "metadata", "annotations", generationAnnotation)
	if revision != generation.Revision {
		return false
	}
	volumes, _, _ := unstructured.NestedSlice(object.Object, "spec", "template", "spec", "volumes")
	for _, value := range volumes {
		volume, ok := value.(map[string]any)
		if !ok || volume["name"] != workload.Volume {
			continue
		}
		name, _, _ := unstructured.NestedString(volume, "secret", "secretName")
		return name == generation.Name
	}
	return false
}

func (controller *Controller) patchGeneration(ctx context.Context, object *unstructured.Unstructured, workload Workload, generation generation) error {
	operations := []map[string]any{{"op": "test", "path": "/metadata/uid", "value": string(object.GetUID())}, {"op": "test", "path": "/metadata/resourceVersion", "value": object.GetResourceVersion()}}
	volumes, _, _ := unstructured.NestedSlice(object.Object, "spec", "template", "spec", "volumes")
	for index, value := range volumes {
		volume, ok := value.(map[string]any)
		if ok && volume["name"] == workload.Volume {
			operations = append(operations, map[string]any{"op": "replace", "path": fmt.Sprintf("/spec/template/spec/volumes/%d/secret/secretName", index), "value": generation.Name})
		}
	}
	annotations, found, _ := unstructured.NestedStringMap(object.Object, "spec", "template", "metadata", "annotations")
	if !found || annotations == nil {
		operations = append(operations, map[string]any{"op": "add", "path": "/spec/template/metadata/annotations", "value": map[string]string{generationAnnotation: generation.Revision}})
	} else {
		operations = append(operations, map[string]any{"op": "add", "path": "/spec/template/metadata/annotations/" + strings.ReplaceAll(generationAnnotation, "/", "~1"), "value": generation.Revision})
	}
	body, _ := json.Marshal(operations)
	if _, err := controller.clients.Local.Resource(deployments).Namespace(controller.config.Render.Namespace).Patch(ctx, workload.Name, types.JSONPatchType, body, metav1.PatchOptions{}); err != nil {
		return safeError("generation handoff patch")
	}
	return nil
}

func (controller *Controller) converged(ctx context.Context, object *unstructured.Unstructured, workload Workload, generation generation) error {
	if !matchesGeneration(object, workload, generation) {
		return ErrPending
	}
	observed, _, _ := unstructured.NestedInt64(object.Object, "status", "observedGeneration")
	if object.GetGeneration() < 1 || observed < object.GetGeneration() {
		return ErrPending
	}
	replicas, found, _ := unstructured.NestedInt64(object.Object, "spec", "replicas")
	if !found {
		replicas = 1
	}
	for _, field := range []string{"replicas", "updatedReplicas", "readyReplicas", "availableReplicas"} {
		actual, _, _ := unstructured.NestedInt64(object.Object, "status", field)
		if actual != replicas {
			return ErrPending
		}
	}
	selectorMap, _, _ := unstructured.NestedMap(object.Object, "spec", "selector")
	body, _ := json.Marshal(selectorMap)
	var selector metav1.LabelSelector
	if json.Unmarshal(body, &selector) != nil {
		return ErrOwnership
	}
	labels, err := metav1.LabelSelectorAsSelector(&selector)
	if err != nil || labels.Empty() {
		return ErrOwnership
	}
	objects, err := list(ctx, controller.clients.Local.Resource(pods).Namespace(controller.config.Render.Namespace), labels.String(), controller.config.MaxTargets*100)
	if err != nil {
		return err
	}
	active := int64(0)
	for _, pod := range objects {
		phase, _, _ := unstructured.NestedString(pod.Object, "status", "phase")
		if phase == "Succeeded" || phase == "Failed" {
			continue
		}
		if pod.GetDeletionTimestamp() != nil || pod.GetAnnotations()[generationAnnotation] != generation.Revision {
			return ErrPending
		}
		ready := false
		conditions, _, _ := unstructured.NestedSlice(pod.Object, "status", "conditions")
		for _, value := range conditions {
			condition, ok := value.(map[string]any)
			if ok && condition["type"] == "Ready" && condition["status"] == "True" {
				ready = true
			}
		}
		if !ready || phase != "Running" {
			return ErrPending
		}
		active++
	}
	if active != replicas {
		return ErrPending
	}
	return nil
}
