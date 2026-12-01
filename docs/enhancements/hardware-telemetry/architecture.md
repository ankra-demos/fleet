---
status: proposed
stage: alpha
---

# Device BMC telemetry architecture

## Decision and status

Fleet supplies device-aware configuration to the existing hardware exporter and
OpenTelemetry Collector pipeline. It does not create a new exporter/Collector
Deployment for every Device or implement another metrics transport service.

This is the agreed architectural direction as of December 1, 2026, not a claim
that dynamic configuration is implemented or deployed. The fixed-device staging
integration has demonstrated fan and temperature delivery. The implementation in
Fleet PR #293 uses per-device workers; that deployment model is superseded by this
proposal and must be revised before activation. Its discovery and configuration
compiler work can be reused. The [earlier controller design](dynamic-controller.md)
records that implementation, not the target architecture.

This proposal covers telemetry for the inventory-owning Project, independent of
Metal allocation. It does not activate the separate allocation-scoped consumer
service described in the [original enhancement](README.md).

## Architectural overview

```text
CONTROL PLANE
Fleet Devices + Project identity     Site credential and trust references
                  \                  /
                 Fleet telemetry configuration reconciler
                  | bounded Redfish discovery
                  | durable sensor-to-component mapping
                  v
          Consistent desired configuration for each site
          (exporter targets, Collector jobs, Project routing)
                  |
DATA PLANE        v
BMC -- Redfish/verified TLS --> existing hardware exporter
                                  |
                           qualified HTTPS/mTLS
                                  |
                        existing OpenTelemetry Collector
                                  |
                         shared metrics ingestion
                                  |
                     existing Project federation/query API
                                  |
                         Grafana / customer queries
```

The arrows in the data plane show sample flow. The exporter initiates bounded
read-only BMC requests; the Collector initiates scrapes of the exporter. Neither
customers nor Grafana need access to the BMC network or BMC credentials.

The unit of deployment is the existing site pipeline, with multiple configured
targets. Capacity or network boundaries may eventually justify additional shared
instances; a Device registration does not by itself create a workload.

## Responsibilities and ownership

| Component | Responsibility |
| --- | --- |
| Fleet inventory | Device identity, lifecycle, BMC endpoint, and owning Project; remains the authority for registration and removal. |
| Credential and trust owner | Provide dedicated read-only BMC credentials and verified TLS trust through protected references, outside Git. Registration alone does not create either. |
| Fleet telemetry reconciler | Observe authorized inventory, discover supported sensors, maintain stable component IDs, and produce matching exporter, Collector, and routing configuration. |
| Existing hardware exporter | Read Redfish, validate physical/sensor identity, and expose timestamped qualified observations. It does not decide Project ownership. |
| Existing OpenTelemetry Collector | Schedule scrapes, normalize and label metrics using generated configuration, and forward them using the existing transport. |
| Shared telemetry platform | Own ingestion, storage, federation execution, query/export authorization, and retention. |
| Flux / deployment owner | Install and operate the shared workloads, certificates, network policy, and configuration-delivery mechanism. |

Each generated configuration surface must have one writer. The reconciler must
not compete with Flux over Collector configuration or write ESO-managed Secrets.
The rollout must explicitly hand the dynamic portions of configuration to their
designated writer while retaining static workload ownership with the deployment
owner. Fleet supplies desired routing; it does not take over the federation
service or query authorization.

## Device and configuration lifecycle

1. **Register.** Observe Devices within an explicitly authorized inventory scope.
   Select eligible lifecycle states and resolve the site, BMC route, credentials,
   and trust. Missing prerequisites leave a Device pending with an actionable
   reason, not a fabricated healthy metric. Inventory observation must recover
   through initial lists and relists; a failed list is not an empty inventory.
2. **Discover.** Perform bounded read-only Redfish discovery, verify the system
   UUID and chassis association, and identify supported sensors. Initial support
   is legacy Thermal fan and temperature data on single-system BMCs. Unsupported
   hardware is reported explicitly rather than silently treated as supported.
3. **Configure.** Generate the target Assignment and its Collector scrape/relabel
   configuration from the same inventory and sensor snapshot. Compose all eligible
   targets into the existing site's pipeline without replacing unrelated jobs.
   Generate matching Project routing rather than maintaining a fixed Device list.
4. **Apply.** Deliver protected configuration and coordinate its application to
   exporter, Collector, and routing. Preserve revision agreement so mismatched
   source/scraper configuration cannot be interpreted as valid observations.
5. **Update or remove.** Reconcile identity, ownership, credential, trust, and
   sensor changes. Retirement or deletion removes the target and its active
   routing. Do not enable both the old fixed-device configuration and its dynamic
   replacement. Reconciliation retries incomplete application after restart.

The current exporter reads immutable inputs at startup and requires a restart
when they change; this proposal does not assume hot reload. Initially, coordinated
shared-pipeline updates may briefly interrupt collection for other targets.
Preserve existing raw target configuration and account for that interruption.
Hot reload can follow if operational evidence warrants it, rather than motivating
an immediate per-device workload manager.

## Stable sensor identity, not an ownership ledger

The sensor mapping is a small durable record connecting BMC-reported sensor
identity to the `component` label. It prevents response ordering or a restart
from renaming time series, and prevents reusing a removed component ID for a
different sensor within the mapping's Device lifetime. It is not a lease, an
ownership history, or a second inventory database. Persist mappings before using
new IDs in generated configuration; the current discovery implementation does
not transfer mappings across Project identities.

Assignments follow the [trusted assignment contract](trusted-assignment.md).
The data plane trusts control-plane ownership and target configuration: no
assignment expiry, per-scrape inventory calls, management API credentials, or
active-generation markers. Sample freshness is separate: the current 120-second
limit applies to observations, not ownership. Removal is eventually reconciled;
queued and historical samples keep their original labels and timestamps. This
design does not promise an atomic ownership-transfer fence or historical purge.

## Metrics and presentation

Start with the two implemented fan and temperature metric families. Preserve
source timestamps, finite values, genuine zeroes, and missingness: absent or null
readings do not become zero or healthy readings. Keep the existing seven business
labels and exact Project/Device identity attribution. TLS verification, mTLS
scraper authentication, bounded collection, and request/session budgets remain
part of collection; simplifying orchestration does not remove them.

Use the separate [resource metadata feed](resource-metadata.md) to present readable
hostnames such as `srv3.example`, Project names, and rack selectors in Grafana.
UIDs remain stable identity keys, not the preferred display text. Discover and
verify the available metadata/join keys before replacing the current dashboard's
fixed aliases. Missing display metadata must not prevent sensor collection or
change attribution. Do not add mutable display labels to every sensor series
merely to populate selectors.

## Implementation and acceptance

First revise PR #293 around discovery and site-level configuration reconciliation,
removing per-device Deployment management from the proposed integration. Reuse the
existing Assignment compiler and exporter/Collector transport. A separate reviewed
infra change establishes exclusive configuration ownership and migrates the
fixed-device staging target without duplicate collection/federation.

Before implementation is considered ready, specify the site/route binding source,
protected configuration delivery interface, multi-target composition, and exact
apply/restart/retry sequence for the existing Collector and exporter. These are
integration decisions still to be resolved, not APIs established by this overview.
Inventory scope initially may be explicit Projects/namespaces; automatic Device
discovery within that scope is not discovery of all Projects in the platform.

Acceptance requires live staging evidence that registering another supported,
credentialed Device adds both metric families without hand-editing scrape jobs;
retiring/removing it stops new collection and active delivery; updates and process
restarts converge without duplicate targets or changed component IDs; and Project
routing and readable dashboard selectors work for multiple Devices. Check raw
target preservation, shared-update interruption, and combined discovery/scrape
load on the BMCs. Synthetic tests and a rendered configuration alone do not prove
these outcomes.
