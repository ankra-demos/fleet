package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/google/uuid"
	"go.datum.net/fleet/internal/hardwaretelemetrycontroller"
	"go.datum.net/fleet/internal/hardwaretelemetrydiscovery"
	"go.datum.net/fleet/internal/projectdiscovery"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/client-go/tools/leaderelection"
	"k8s.io/client-go/tools/leaderelection/resourcelock"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		slog.Error("hardware telemetry controller stopped", "reason", err.Error())
		os.Exit(1)
	}
}

func run(arguments []string) error {
	flags := flag.NewFlagSet("fleet-hardware-telemetry-controller", flag.ContinueOnError)
	configuration := flags.String("config", "", "Controller JSON configuration file")
	active := flags.Bool("active", false, "Explicitly enable shared-site reconciliation; inactive by default")
	localPath := flags.String("kubeconfig", "", "Shared-site cluster kubeconfig; empty uses in-cluster credentials")
	rootPath := flags.String("root-kubeconfig", "", "Explicit root Project-reader kubeconfig")
	projectPath := flags.String("project-kubeconfig", "", "Project-reader kubeconfig template; defaults to root-kubeconfig")
	if err := flags.Parse(arguments); errors.Is(err, flag.ErrHelp) {
		return nil
	} else if err != nil {
		return errors.New("invalid command arguments")
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected positional arguments")
	}
	if *configuration == "" || *rootPath == "" {
		return errors.New("--config and --root-kubeconfig are required")
	}
	file, err := os.Open(*configuration)
	if err != nil {
		return errors.New("cannot open controller configuration")
	}
	defer file.Close()
	decoder := json.NewDecoder(io.LimitReader(file, 1<<20))
	decoder.DisallowUnknownFields()
	var config hardwaretelemetrycontroller.Config
	if err := decoder.Decode(&config); err != nil {
		return errors.New("invalid controller JSON configuration")
	}
	if decoder.Decode(new(any)) != io.EOF {
		return errors.New("unexpected trailing controller configuration")
	}
	if err := config.Validate(); err != nil {
		return err
	}
	if !*active {
		return errors.New("controller inactive; explicit --active is required")
	}
	localConfig, err := clientcmd.BuildConfigFromFlags("", *localPath)
	if err != nil {
		return errors.New("cannot load shared-site cluster credentials")
	}
	rootConfig, err := clientcmd.BuildConfigFromFlags("", *rootPath)
	if err != nil {
		return errors.New("cannot load root Project-reader credentials")
	}
	if *projectPath == "" {
		*projectPath = *rootPath
	}
	projectConfig, err := clientcmd.BuildConfigFromFlags("", *projectPath)
	if err != nil {
		return errors.New("cannot load Project-reader credentials")
	}
	localConfig.Timeout, rootConfig.Timeout, projectConfig.Timeout = 20*time.Second, 20*time.Second, 20*time.Second
	localClient, err := dynamic.NewForConfig(localConfig)
	if err != nil {
		return errors.New("cannot construct shared-site API client")
	}
	rootClient, err := dynamic.NewForConfig(rootConfig)
	if err != nil {
		return errors.New("cannot construct Project API client")
	}
	leaseClient, err := kubernetes.NewForConfig(localConfig)
	if err != nil {
		return errors.New("cannot construct leader-election client")
	}
	projectClients := map[string]dynamic.Interface{}
	for _, scope := range config.Scopes {
		routed, err := projectdiscovery.ProjectRESTConfig(projectConfig, scope.Project)
		if err != nil {
			return errors.New("cannot route authorized Project")
		}
		client, err := dynamic.NewForConfig(routed)
		if err != nil {
			return errors.New("cannot construct routed Project client")
		}
		projectClients[scope.Project] = client
	}
	controller, err := hardwaretelemetrycontroller.New(config, hardwaretelemetrycontroller.Clients{Root: rootClient, Local: localClient, Project: func(project string) (dynamic.Interface, error) {
		client, ok := projectClients[project]
		if !ok {
			return nil, errors.New("Project is not authorized by configuration")
		}
		return client, nil
	}}, hardwaretelemetrydiscovery.Discover)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	identity := config.Render.ControllerID + "-" + uuid.NewString()
	leaderDone := make(chan struct{})
	started := make(chan struct{})
	elector, err := leaderelection.NewLeaderElector(leaderelection.LeaderElectionConfig{
		Lock:          &resourcelock.LeaseLock{LeaseMeta: metav1.ObjectMeta{Name: "fleet-hardware-telemetry-controller", Namespace: config.Render.Namespace}, Client: leaseClient.CoordinationV1(), LockConfig: resourcelock.ResourceLockConfig{Identity: identity}},
		LeaseDuration: 30 * time.Second, RenewDeadline: 20 * time.Second, RetryPeriod: 5 * time.Second,
		ReleaseOnCancel: false,
		Callbacks: leaderelection.LeaderCallbacks{
			OnStartedLeading: func(leaderCtx context.Context) {
				close(started)
				defer close(leaderDone)
				ticker := time.NewTicker(time.Duration(config.PollIntervalSeconds) * time.Second)
				defer ticker.Stop()
				for {
					if leaderCtx.Err() != nil {
						return
					}
					if err := controller.Reconcile(leaderCtx); err != nil && leaderCtx.Err() == nil {
						slog.Warn("reconciliation incomplete; readiness unknown", "reason", err.Error())
					}
					select {
					case <-leaderCtx.Done():
						return
					case <-ticker.C:
					}
				}
			},
			OnStoppedLeading: func() {},
		},
	})
	if err != nil {
		return fmt.Errorf("invalid leader election configuration")
	}
	elector.Run(ctx)
	select {
	case <-started:
		<-leaderDone
	default:
	}
	if ctx.Err() == nil {
		return errors.New("leader election lost; terminating")
	}
	return nil
}
