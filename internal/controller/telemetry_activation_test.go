package controller

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	fleetv1 "go.datum.net/fleet/internal/api/v1alpha1"
)

func TestTelemetryActivationAbsentAcrossConcurrentAllocationRetries(t *testing.T) {
	ctx := context.Background()
	fixture := newFixture(t)
	request := fixture.request("claim")
	if err := fixture.coordinator.EnsureClaimCustody(ctx, request.Claim, request.NamespaceUID, request.Admission); err != nil {
		t.Fatal(err)
	}
	asset, err := fixture.coordinator.Allocate(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	var workers sync.WaitGroup
	for range 8 {
		workers.Add(1)
		go func() {
			defer workers.Done()
			record, err := fixture.coordinator.Allocate(ctx, request)
			if err != nil {
				t.Error(err)
				return
			}
			if record.BindingID != asset.BindingID || record.ActivatedAt != nil {
				t.Errorf("allocation retry inferred activation or replaced binding: %#v", record)
			}
		}()
	}
	workers.Wait()
}

func TestTelemetryActivationInstallationDoesNotInferOrRewriteHandoff(t *testing.T) {
	for _, retained := range []bool{false, true} {
		name := "unactivated"
		if retained {
			name = "retained"
		}
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			fixture := newFixture(t)
			request := fixture.request("claim")
			request.Claim.Spec.InitialInstallationRef = &fleetv1.LocalReference{Name: "install"}
			request.Claim.Status.Conditions = []metav1.Condition{{Type: "Ready", Status: metav1.ConditionTrue}}
			if err := fixture.coordinator.EnsureClaimCustody(ctx, request.Claim, request.NamespaceUID, request.Admission); err != nil {
				t.Fatal(err)
			}
			asset, err := fixture.coordinator.Allocate(ctx, request)
			if err != nil {
				t.Fatal(err)
			}
			var expected *metav1.Time
			if retained {
				expected = &metav1.Time{Time: fixture.now.Add(-time.Hour)}
				seedTelemetryActivation(t, fixture, asset.AssetID, expected)
			}
			installation := &fleetv1.Installation{
				ObjectMeta: metav1.ObjectMeta{Namespace: request.Claim.Namespace, Name: "install", UID: "installation-uid"},
				Spec: fleetv1.InstallationSpec{
					MachineRef:          fleetv1.MachineReference{Name: request.Claim.Name},
					ExpectedPredecessor: fleetv1.InstallationPredecessor{Type: "None"},
					ImageRef:            fleetv1.LocalReference{Name: "registry/image@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
				},
			}
			fixture.executor.unknown = true
			for attempt := range 3 {
				if attempt == 2 {
					installation.Name, installation.UID = "reinstall", "reinstallation-uid"
					installation.Spec.ExpectedPredecessor = fleetv1.InstallationPredecessor{Type: "Installation", Name: "install"}
					request.Claim.Status.Conditions = nil
				}
				_, err := fixture.coordinator.Install(ctx, InstallationRequest{Claim: request.Claim, Installation: installation, NamespaceUID: request.NamespaceUID, Admission: installAdmission()})
				if err != nil {
					t.Fatal(err)
				}
				record, _, err := fixture.coordinator.getAsset(ctx, asset.AssetID)
				if err != nil {
					t.Fatal(err)
				}
				if !record.ActivatedAt.Equal(expected) {
					t.Fatalf("installation/retry changed activation: got %v, want %v", record.ActivatedAt, expected)
				}
			}
		})
	}
}

func TestTelemetryActivationReleaseAndReallocation(t *testing.T) {
	ctx := context.Background()
	fixture := newFixture(t)
	first, second := fixture.request("first"), fixture.request("second")
	for _, request := range []AllocationRequest{first, second} {
		if err := fixture.coordinator.EnsureClaimCustody(ctx, request.Claim, request.NamespaceUID, request.Admission); err != nil {
			t.Fatal(err)
		}
	}
	asset, err := fixture.coordinator.Allocate(ctx, first)
	if err != nil {
		t.Fatal(err)
	}
	expected := &metav1.Time{Time: fixture.now}
	seedTelemetryActivation(t, fixture, asset.AssetID, expected)
	fixture.executor.malform = true
	if _, err := fixture.coordinator.Release(ctx, first.Claim.UID); err == nil {
		t.Fatal("unverified cleanup unexpectedly succeeded")
	}
	releasing, _, err := fixture.coordinator.getAsset(ctx, asset.AssetID)
	if err != nil || releasing.State != AssetReleasing || !releasing.ActivatedAt.Equal(expected) {
		t.Fatalf("release did not withdraw committed state and retain history: %#v, %v", releasing, err)
	}
	fixture.executor.malform = false
	for range 2 {
		if result, err := fixture.coordinator.Release(ctx, first.Claim.UID); err != nil || !result.SafeToRemoveFinalizer {
			t.Fatalf("release retry: %#v, %v", result, err)
		}
	}
	next, err := fixture.coordinator.Allocate(ctx, second)
	if err != nil {
		t.Fatal(err)
	}
	if next.ActivatedAt != nil || next.BindingID == asset.BindingID || next.Epoch != asset.Epoch+1 {
		t.Fatalf("reallocation inherited activation: %#v", next)
	}
	if _, err := fixture.coordinator.Release(ctx, first.Claim.UID); err != nil {
		t.Fatal(err)
	}
	current, _, err := fixture.coordinator.getAsset(ctx, next.AssetID)
	if err != nil || current.ActivatedAt != nil || current.BindingID != next.BindingID || current.State != AssetCommitted {
		t.Fatalf("old release retry changed new allocation: %#v, %v", current, err)
	}
}

func TestTelemetryActivationRejectsInvalidRetainedTime(t *testing.T) {
	ctx := context.Background()
	fixture := newFixture(t)
	request := fixture.request("claim")
	if err := fixture.coordinator.EnsureClaimCustody(ctx, request.Claim, request.NamespaceUID, request.Admission); err != nil {
		t.Fatal(err)
	}
	asset, err := fixture.coordinator.Allocate(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	for _, timestamp := range []metav1.Time{{}, {Time: time.Unix(0, 0)}, {Time: time.Unix(-1, 0)}} {
		asset.ActivatedAt = &timestamp
		if !errors.Is(validateAssetRecord(asset), ErrRecordInvalid) {
			t.Fatalf("invalid activation accepted: %v", timestamp)
		}
	}
	asset.State = AssetPreparing
	asset.ActivatedAt = &metav1.Time{Time: fixture.now}
	if !errors.Is(validateAssetRecord(asset), ErrRecordInvalid) {
		t.Fatal("preparing asset accepted activation")
	}
}

func seedTelemetryActivation(t *testing.T, fixture *fixture, assetID string, timestamp *metav1.Time) {
	t.Helper()
	ctx := context.Background()
	asset, secret, err := fixture.coordinator.getAsset(ctx, assetID)
	if err != nil {
		t.Fatal(err)
	}
	asset.ActivatedAt = timestamp
	if err := encodeRecord(secret, asset, "asset"); err != nil {
		t.Fatal(err)
	}
	if err := fixture.coordinator.client.Update(ctx, secret); err != nil {
		t.Fatal(err)
	}
}
