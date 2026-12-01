# Device-driven shared telemetry configuration

The [architecture enhancement](architecture.md) defines the target design: Fleet
is a producer of telemetry configuration, not a workload-per-Device or metrics
distribution service. Shared configuration composition and application replace the
original PR #293 worker implementation. Deployment remains inactive until review
and a separate staging rollout are complete; synthetic integration is not live
delivery verification.

## Inventory and discovery

The reconciler observes authorized root Project identities and routed Device lists
within explicitly configured Projects and namespaces. Registration is dynamic
within that scope; adding another Project is still an installation change. This
selection is independent of Metal allocation and ServiceConsumer engagement.

The registrar owns Device identity, lifecycle, and BMC endpoint. Dedicated protected
credential inputs bind the exact Project and Device incarnations to read-only BMC
credentials and approved TLS trust. Registration does not create an account or
establish trust. The reconciler does not write Device spec/status, reset BMCs, or
change host power.

Bounded GET-only discovery verifies physical identity and discovers supported
legacy Thermal sensors. A durable per-Device mapping retains component IDs,
including disappeared entries. Persist it before generating active configuration;
missing state is not permission to start over with recycled IDs. See the
[discovery contract](../../../internal/hardwaretelemetrydiscovery/README.md) for
hardware limits and identity scope.

## Shared configuration, not shared ownership

The operator provides a protected immutable baseline containing existing raw
source configuration, unrelated Collector configuration, and referenced files.
Compose each desired generation from that baseline plus the current eligible
Assignments, not by incrementally editing the previous generated output. This
keeps removal deterministic and preserves unrelated configuration.

Each Assignment uses the existing compiler to produce a Collector job. The
Collector performs all Project, Device, and component attribution, then exports
to an explicitly configured Platform Telemetry metrics ingress using Prometheus
Remote Write. Preserve the designated transport's authentication and TLS options.
Do not infer metrics support from an OTLP receiver on a logs-only gateway.
The reconciler does not create VMScrapeConfig or customer export resources.

Flux retains ownership of workload installation, images, scheduling, replicas,
network policy, and PKI. An explicit operator handoff grants the reconciler only
the named existing workloads' generation volume references and rollout annotation.
Flux must not reconcile those same fields, and ESO must not write the generated
Secrets. An opt-in flag alone does not configure that external writer handoff.
No existing workload is adopted implicitly; no per-Device workload is created.

## Coordinated application

The exporter currently requires restart for protected-input changes. The selected
initial application contract uses existing Recreate Deployments and full Secret
volume mounts, with guarded updates of only the handed-off fields:

1. Persist the desired immutable generation and transition state before patching.
2. Apply baseline-only configuration to the Collector and observe convergence,
   withdrawing generated scrape jobs before changing their source mappings.
3. Apply the desired generation to the exporter and observe convergence.
4. Apply matching desired configuration to the Collector and observe convergence.

The controller resumes incomplete transitions after restart rather than claiming
an uncertain patch or termination succeeded. Both named workloads must satisfy
the handoff contract before any patch. Shared restarts can interrupt raw collection;
preserving raw configuration is not a guarantee of uninterrupted service.

Confirmed removal and identity changes must not be hidden by a failure to read
another inventory scope. Conversely, a failed list is unknown, not empty. The
shared application path must handle both without activating stale replacements.
Credential and TLS rotations also require reconciliation. Assignments do not
expire, and the data plane does not poll inventory or require generation markers.

## Verification and rollout boundaries

The [installation guide](../../../config/hardware-telemetry-controller/README.md)
and package tests must describe the actual application contract as implementation
converges. Synthetic lifecycle tests are not proof of live API rollout, BMC load,
ingestion, or query routing. API-observed Pod absence is not node-partition fencing;
queued and historical samples retain their original identity and timestamps.

A separate reviewed infra rollout must establish the immutable baseline, exact
workload handoff, inventory scope, protected inputs, supported ingress and sender
authentication/TLS/network path, and storage-to-Project-query linkage. Retire the
fixed-device proof's duplicate collection and federation only as part of that
migration. Any required internal federation belongs to Platform Telemetry.
