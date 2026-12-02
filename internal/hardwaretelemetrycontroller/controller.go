package hardwaretelemetrycontroller

import (
	"context"
	"errors"
	"sort"
	"time"

	"go.datum.net/fleet/internal/hardwaretelemetrydiscovery"
	"go.datum.net/fleet/internal/hardwaretelemetryrender"
)

func (controller *Controller) Reconcile(ctx context.Context) error {
	controller.mu.Lock()
	defer controller.mu.Unlock()
	states, err := controller.states(ctx)
	if err != nil {
		return err
	}
	if err := controller.checkOrphans(ctx, states); err != nil {
		return err
	}
	inventory, inventoryErr := controller.inventory(ctx)
	failures := []error{inventoryErr}
	for key, retained := range states {
		projectUID, projectKnown := inventory.projects[retained.Device.Project]
		device, eligible := inventory.devices[key]
		configured := false
		for _, scope := range controller.config.Scopes {
			for _, namespace := range scope.Namespaces {
				if scope.Project == retained.Device.Project && namespace == retained.Device.Namespace {
					configured = true
				}
			}
		}
		invalid := !configured || retained.Device.ProjectAuthority != controller.config.Authority || (projectKnown && projectUID != retained.Device.ProjectUID) || (!eligible && (inventory.observed[key] || inventory.complete[retained.Device.Project+"/"+retained.Device.Namespace])) || (eligible && retained.Device != device)
		if invalid && retained.Enabled {
			retained.Enabled = false
			if err := controller.save(ctx, retained); err != nil {
				return err
			}
		}
	}
	allDevices := map[string]hardwaretelemetrydiscovery.Device{}
	for key, retained := range states {
		if retained.Enabled {
			allDevices[key] = retained.Device
		}
	}
	for key, device := range inventory.devices {
		allDevices[key] = device
	}
	credentials, credentialErr := controller.credentials(ctx, allDevices)
	failures = append(failures, credentialErr)
	conflicts := conflicting(allDevices)
	for key := range conflicts {
		if retained := states[key]; retained != nil && retained.Enabled {
			retained.Enabled = false
			if err := controller.save(ctx, retained); err != nil {
				return err
			}
		}
	}
	if credentialErr == nil {
		keys := make([]string, 0, len(allDevices))
		for key := range allDevices {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			device := allDevices[key]
			retained := states[key]
			if retained == nil && inventoryErr != nil {
				continue
			}
			if retained == nil {
				retained = &state{Device: device}
				states[key] = retained
			}
			credential, authorized := credentials[key]
			if !authorized || conflicts[key] {
				if retained.Enabled {
					retained.Enabled = false
					if err := controller.save(ctx, retained); err != nil {
						return err
					}
				}
				continue
			}
			if inventoryErr != nil {
				if retained.Enabled && retained.InputHash != digest([]any{device, credential.value, credential.version}) {
					retained.Enabled = false
					if err := controller.save(ctx, retained); err != nil {
						return err
					}
				}
				continue
			}
			if err := controller.refresh(ctx, retained, device, credential); err != nil {
				failures = append(failures, err)
			}
		}
	}
	targets := []hardwaretelemetryrender.Target{}
	keys := make([]string, 0, len(states))
	for key := range states {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		retained := states[key]
		if !retained.Enabled {
			continue
		}
		credential, authorized := credentials[key]
		if !authorized || retained.InputHash != digest([]any{retained.Device, credential.value, credential.version}) {
			continue
		}
		targets = append(targets, hardwaretelemetryrender.Target{Assignment: retained.Assignment, Credential: hardwaretelemetryrender.Credential{Username: credential.value.Username, Password: credential.value.Password, SPKISHA256: credential.value.SPKISHA256}})
	}
	if len(targets) > controller.config.MaxTargets {
		return errors.New("retained hardware target bound exceeded")
	}
	if len(states) == 0 && inventoryErr != nil {
		return errors.Join(failures...)
	}
	failures = append(failures, controller.publish(ctx, targets, states))
	return errors.Join(failures...)
}

func (controller *Controller) refresh(ctx context.Context, retained *state, device hardwaretelemetrydiscovery.Device, credential selectedCredential) error {
	inputHash := digest([]any{device, credential.value, credential.version})
	if retained.InputHash != inputHash && retained.Enabled {
		retained.Enabled = false
		if err := controller.save(ctx, retained); err != nil {
			return err
		}
	}
	if retained.InputHash == inputHash && retained.Enabled && controller.now().Sub(retained.LastDiscovery) < time.Duration(controller.config.RefreshIntervalSeconds)*time.Second {
		return nil
	}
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
	retained.Enabled = true
	if err := controller.save(ctx, retained); err != nil {
		retained.Enabled = false
		return err
	}
	return nil
}
