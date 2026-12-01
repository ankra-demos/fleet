# Device-driven hardware telemetry

> Superseded deployment model: the [BMC telemetry architecture](architecture.md)
> proposes integrating dynamic targets into the existing shared exporter and
> OpenTelemetry Collector. This document records the per-device worker
> implementation in PR #293; it is not the approved rollout architecture. Keep its
> installation inactive while the integration is revised.

## Scope and implementation status

This work replaces manual per-Device assignment, receiver, and federation editing
with a dedicated control-plane reconciler. The executable, discovery, rendering,
and synthetic registration/removal integration are implemented. See the
[installation and command guide](../../../config/hardware-telemetry-controller/README.md).
It is not a claim that the controller is deployed, that every
registered Device is reachable, or that automatic reassignment has been verified
against live customer queries.

The controller is separate from the Metal manager: inventory-owner telemetry must
not depend on a Metal allocation or an active Metal ServiceConsumer. Inventory
Projects and namespaces are installation-level authorized scope. Within that scope,
Devices are discovered automatically rather than enumerated in controller config.
Adding another Project to that scope remains an installation configuration change;
this is not automatic discovery of every Project in the platform.

## Inputs and writer ownership

The registrar remains the writer of Device identity and placement. The existing
BMC discovery controller remains the writer of discovery status. Telemetry reads
Device identity, lifecycle, and BMC endpoint; it does not write Device spec or
status, provision accounts, reset a BMC, or change host power.

Site-local, explicitly designated telemetry credential Secrets select the Devices
this installation may contact. They bind exact Project and Device UIDs as well as
names, and carry dedicated read-only credentials and an independently approved
BMC public-key pin. Registration alone does not establish credentials or trust.
Discovery/admin credential Secrets are not implicitly eligible.

Flux owns the controller installation, static network policy, and certificate
issuance. The telemetry controller owns only its separately named generated
workers, immutable configuration Secrets, sensor mapping state, and federation
resources. It must not overwrite the existing fixed-device Flux resources or
Secrets produced by ESO. Switching an existing Device to dynamic management
requires withdrawing its old qualified source and federation first, so that the
same Device is not published twice.

## Sensor discovery and identity

The control plane performs bounded, authenticated, GET-only Redfish discovery
after validating the BMC key pin. It identifies the Device by system UUID and
checks system/chassis associations before constructing the sensor assignment.
Absent sensors and sensors without numerical readings remain part of the identity
map; their absence does not become a zero-valued metric.

The sensor ledger is a durable component-ID mapping, not an ownership ledger or
lease. It prevents response ordering and process restarts from assigning an old
metric identity to another sensor. Component allocation is persisted before
starting a worker. Removal does not free an ID for reuse within that Device's
lifetime. A different Device UID has a separate mapping. The ledger cannot prove
that a physical replacement with identical BMC-reported identity fields occurred;
that information remains the responsibility of inventory and hardware identity.

An Assignment and its Collector receiver are generated from the same snapshot.
They use the existing [trusted assignment contract](trusted-assignment.md), without
expiry, management API credentials, per-scrape inventory queries, or generation
markers. Sample-age checks remain checks on observations, not assignment leases.

## Worker lifecycle

Each eligible Device has a separate worker Deployment containing the qualified
exporter and stock Collector. They communicate over loopback mTLS. The source's
raw listener is loopback-only and has no Service. Existing operator raw workloads
are not changed by this controller.

Separate workers isolate configuration changes: changing one Device does not
restart every Device's source. Replacement withdraws the worker's federation,
stops its old Deployment, and waits for old Pods to disappear before installing
the new immutable configuration and worker. The transition includes credential
and certificate version changes, not only the Assignment revision.

Deletion, retirement, loss of the designated credential, or a confirmed identity
change causes withdrawal. A failed inventory list is not an empty inventory and
must not delete all workers. An uncertain termination is not successful cleanup.
Periodic reconciliation repairs incomplete operations after controller restart.
Leader election and ownership checks prevent concurrent installations from
silently taking over each other's resources.

This is eventual control-plane reconciliation, not an atomic transaction with
Device ownership changes. A stronger zero-old-owner-delivery guarantee would
require the ownership writer to coordinate withdrawal acknowledgement. Previously
queued or stored samples retain their original attribution; removing a worker
does not erase history. This implementation does not reintroduce data-plane
ownership checks to disguise that distinction.

## Transport, labels, and presentation

The worker preserves BMC TLS/UUID checks, scraper mTLS, source timestamps,
temperature-context normalization, finite values, and missingness. Federation
selects the exact Device and Project identities and the two existing sensor
families. The seven business labels remain unchanged.

Human-readable hostname, Project name, and rack selection should use the separate
[resource metadata feed](resource-metadata.md). Sensor discovery does not invent
placement or rename inventory identities. The existing fixed-device dashboard
aliases are presentation configuration, not a source of controller assignments.

## Rollout boundaries

The example installation must remain inactive until its authorized Project scope,
dedicated credential bindings, image digests, certificates, and network routes are
configured. Static policies must allow controller-to-BMC discovery and worker
remote write without changing ownership of shared telemetry components.

The existing raw exporter and a separate qualified worker do not share an
in-process request gate. Discovery is also a separate client. Installation must
account for their combined BMC request/session budget; per-worker serialization
does not provide a distributed per-BMC limit. Do not claim that leaving raw
configuration untouched proves unchanged hardware load.

Synthetic lifecycle and transport tests precede adversarial review. Live rollout
must then verify automatic registration and removal, credential/certificate
rotation, correct labels and freshness for both metric families, and customer
Project routing. A successfully rendered Deployment alone proves none of these.
