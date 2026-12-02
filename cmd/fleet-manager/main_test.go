package main

import (
	"errors"
	"flag"
	"io"
	"testing"
)

func parse(t *testing.T, args ...string) error {
	t.Helper()
	flags := flag.NewFlagSet("fleet-manager", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	f := bindFlags(flags)
	if err := flags.Parse(args); err != nil {
		return err
	}
	return f.validate()
}

var required = []string{"--config=/etc/fleet/manager/config.yaml", "--private-namespace=fleet-system-private", "--leader-election-namespace=fleet-system"}

func TestHardwareTelemetryFlagIsExplicitOptIn(t *testing.T) {
	flags := flag.NewFlagSet("fleet-manager", flag.ContinueOnError)
	options := bindFlags(flags)
	if options.hardwareTelemetryConfigPath != "" {
		t.Fatal("telemetry enabled by default")
	}
	if err := flags.Parse([]string{"--hardware-telemetry-config=/etc/fleet/telemetry.json"}); err != nil {
		t.Fatal(err)
	}
	if options.hardwareTelemetryConfigPath != "/etc/fleet/telemetry.json" {
		t.Fatal("telemetry configuration flag ignored")
	}
}

func TestDefaultConfigurationHasNoSyntheticIntegration(t *testing.T) {
	if err := parse(t, required...); err != nil {
		t.Fatal(err)
	}
	for _, missing := range required {
		var args []string
		for _, arg := range required {
			if arg != missing {
				args = append(args, arg)
			}
		}
		if err := parse(t, args...); !errors.Is(err, errFlags) {
			t.Fatalf("without %s: err = %v", missing, err)
		}
	}
}

func TestRemovedSingleProjectFlagsAreRejected(t *testing.T) {
	for _, removed := range []string{"--project-name=consumer", "--authority-id=milo", "--project-kubeconfig=/k", "--enable-requested-hardware-projector=false"} {
		if err := parse(t, append(required, removed)...); err == nil {
			t.Fatalf("%s was accepted", removed)
		}
	}
}

func TestSyntheticFlagsRequireAndScopeStaging(t *testing.T) {
	if err := parse(t, append(required, "--synthetic-consumer-project-name=consumer")...); !errors.Is(err, errFlags) {
		t.Fatalf("synthetic flag without --synthetic-staging: %v", err)
	}
	if err := parse(t, append(required, "--synthetic-staging", "--synthetic-provider-token-file=/t")...); !errors.Is(err, errFlags) {
		t.Fatalf("staging without a consumer project: %v", err)
	}
	staging := append(required, "--synthetic-staging", "--synthetic-provider-token-file=/t", "--synthetic-consumer-project-name=consumer")
	if err := parse(t, staging...); err != nil {
		t.Fatal(err)
	}
	if err := parse(t, append(staging, "--synthetic-provider-project-name=provider-project")...); !errors.Is(err, errFlags) {
		t.Fatalf("provider project without publication names: %v", err)
	}
	if err := parse(t, append(staging, "--synthetic-provider-project-name=consumer", "--synthetic-published-class-name=c", "--synthetic-published-profile-name=p")...); !errors.Is(err, errFlags) {
		t.Fatalf("provider equal to consumer: %v", err)
	}
	if err := parse(t, append(staging, "--synthetic-provider-project-name=provider-project", "--synthetic-published-class-name=c", "--synthetic-published-profile-name=p")...); err != nil {
		t.Fatal(err)
	}
}
