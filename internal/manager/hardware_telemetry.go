package manager

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"time"

	"go.datum.net/fleet/internal/hardwaretelemetrycontroller"
	"go.datum.net/fleet/internal/hardwaretelemetrydiscovery"
	"go.datum.net/fleet/internal/projectdiscovery"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	ctrlmanager "sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sigs.k8s.io/controller-runtime/pkg/source"
)

func LoadHardwareTelemetryConfig(path, authority string) (*hardwaretelemetrycontroller.Config, error) {
	if path == "" {
		return nil, nil
	}
	body, err := os.ReadFile(path)
	if err != nil {
		return nil, errors.New("hardware telemetry configuration read failed")
	}
	var config hardwaretelemetrycontroller.Config
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&config) != nil || decoder.Decode(new(any)) != io.EOF {
		return nil, errors.New("invalid hardware telemetry JSON configuration")
	}
	if config.Authority != authority {
		return nil, errors.New("hardware telemetry authority must match Fleet manager authority")
	}
	if err := config.Validate(); err != nil {
		return nil, err
	}
	return &config, nil
}

func SetupHardwareTelemetry(manager ctrlmanager.Manager, rootConfig, projectConfig *rest.Config, config *hardwaretelemetrycontroller.Config) error {
	if config == nil {
		return nil
	}
	if err := config.Validate(); err != nil {
		return err
	}
	root, err := dynamic.NewForConfig(rootConfig)
	if err != nil {
		return err
	}
	local, err := dynamic.NewForConfig(manager.GetConfig())
	if err != nil {
		return err
	}
	projects := map[string]dynamic.Interface{}
	for _, scope := range config.Scopes {
		routed, err := projectdiscovery.ProjectRESTConfig(projectConfig, scope.Project)
		if err != nil {
			return err
		}
		projects[scope.Project], err = dynamic.NewForConfig(routed)
		if err != nil {
			return err
		}
	}
	controller, err := hardwaretelemetrycontroller.New(*config, hardwaretelemetrycontroller.Clients{Root: root, Local: local, Project: func(project string) (dynamic.Interface, error) {
		client, found := projects[project]
		if !found {
			return nil, errors.New("hardware telemetry project outside configured scope")
		}
		return client, nil
	}}, hardwaretelemetrydiscovery.Discover)
	if err != nil {
		return err
	}
	initial := make(chan event.GenericEvent, 1)
	initial <- event.GenericEvent{Object: &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: config.Render.Namespace, Name: config.DesiredSourceSecret}}}
	return ctrl.NewControllerManagedBy(manager).
		Named("hardware-telemetry").
		WatchesRawSource(source.Channel(initial, &handler.EnqueueRequestForObject{})).
		Complete(hardwareTelemetryReconciler{controller: controller, interval: time.Duration(config.ReconcileIntervalSeconds) * time.Second})
}

type hardwareTelemetryReconciler struct {
	controller interface{ Reconcile(context.Context) error }
	interval   time.Duration
}

func (reconciler hardwareTelemetryReconciler) Reconcile(ctx context.Context, _ reconcile.Request) (reconcile.Result, error) {
	if err := reconciler.controller.Reconcile(ctx); err != nil {
		return reconcile.Result{}, err
	}
	return reconcile.Result{RequeueAfter: reconciler.interval}, nil
}
