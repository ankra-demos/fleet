---
status: provisional
stage: alpha
---

# Device BMC telemetry architecture

[Documentation overview](../../README.md) · [Architecture guide](../../architecture/README.md)

- [Summary](#summary)
- [Motivation](#motivation)
- [Proposal](#proposal)
  - [User stories](#user-stories)
  - [Architectural overview](#architectural-overview)
- [Design details](#design-details)
  - [Responsibilities and ownership](#responsibilities-and-ownership)
  - [Platform Telemetry Service integration](#platform-telemetry-service-integration)
  - [Attribution and delivery are separate](#attribution-and-delivery-are-separate)
  - [Device and configuration lifecycle](#device-and-configuration-lifecycle)
  - [Stable sensor identity, not an ownership ledger](#stable-sensor-identity-not-an-ownership-ledger)
  - [Metrics and presentation](#metrics-and-presentation)
  - [Implementation decisions](#implementation-decisions)
  - [Acceptance tests](#acceptance-tests)
- [Production readiness review questionnaire](#production-readiness-review-questionnaire)
- [Implementation history](#implementation-history)
- [Drawbacks](#drawbacks)
- [Alternatives](#alternatives)
- [Infrastructure needed](#infrastructure-needed)

## Summary

Fleet supplies device-aware configuration to the existing hardware exporter and
OpenTelemetry Collector pipeline. It does not create a new exporter/Collector
Deployment for every Device or implement another metrics transport service.
The Collector performs metric attribution using Fleet-supplied identity mappings;
Fleet does not add a separate attribution service or per-Device delivery layer.
The Collector exports attributed metrics to the Platform Telemetry Service's
supported metrics ingestion endpoint. Platform Telemetry owns downstream storage,
Project-scoped access, retention, and customer exports. Fleet is a telemetry
producer, not a telemetry distribution service.

This is the agreed architectural direction as of December 1, 2026. The fixed-device
staging integration has demonstrated fan and temperature delivery. PR #293 now
implements shared configuration composition and reconciliation, replacing its
earlier per-device worker prototype. Synthetic tests exercise registration,
removal, and coordinated application; they do not establish a deployed dynamic
pipeline or customer-query delivery. The [controller contract](dynamic-controller.md)
describes the implementation and remaining rollout boundaries.

This proposal covers telemetry for the inventory-owning Project, independent of
Metal allocation. It does not activate the separate allocation-scoped consumer
service described in the [original enhancement](README.md).

## Motivation

The single-device proof requires manual target and scrape configuration. Extending
it to registered Fleet Devices should automate those inputs without duplicating
the platform's metrics delivery and authorization mechanisms. Device lifecycle
belongs to Fleet; telemetry storage and consumption belong to Platform Telemetry.

### Goals

- Collect supported BMC metrics for eligible Devices within authorized inventory scope.
- Use the existing shared exporter and Collector, with Collector-applied attribution.
- Deliver metrics through Platform Telemetry's supported ingestion contract.
- Preserve stable sensor identities, timestamps, missingness, and verified TLS.
- Reconcile registration, updates, and removal without per-Device federation edits.

### Non-goals

New metrics storage, customer query APIs, an export-policy controller, per-Device
workloads, BMC account provisioning, host power operations, and allocation-scoped
consumer activation are outside this enhancement. It does not add OTLP metrics
support to Telemetry's logs gateway or introduce data-plane ownership leases.

## Proposal

Fleet reconciles inventory and protected site inputs into exporter targets and
Collector scrape configuration. The Collector sends attributed hardware metrics
to Platform Telemetry using Prometheus Remote Write for the initial integration.
Endpoint selection and access must be agreed with the telemetry deployment owner;
this document does not establish a new public ingestion API.

### User stories

- An operator registers a supported Device with approved credentials and trust;
  its Project receives hardware metrics without hand-editing scrape jobs.
- A Project user queries and exports hardware metrics through existing Platform
  Telemetry interfaces, alongside other Project metrics.
- An operator retires a Device; Fleet removes its collection configuration without
  deleting historical metrics or disrupting unrelated configuration ownership.
- An operator uses hostname, Project name, and rack selectors without learning
  opaque inventory IDs.

### Architectural overview

![Fleet configures the existing shared exporter and OpenTelemetry Collector; BMC samples flow through shared ingestion and Project queries](diagrams/shared-pipeline.svg)

The arrows in the data plane show sample flow. The exporter initiates bounded
read-only BMC requests; the Collector initiates scrapes of the exporter. Neither
customers nor Grafana need access to the BMC network or BMC credentials.

The unit of deployment is the existing site pipeline, with multiple configured
targets. Capacity or network boundaries may eventually justify additional shared
instances; a Device registration does not by itself create a workload.

## Design details

### Responsibilities and ownership

| Component | Responsibility |
| --- | --- |
| Fleet inventory | Device identity, lifecycle, BMC endpoint, and owning Project; remains the authority for registration and removal. |
| Credential and trust owner | Provide dedicated read-only BMC credentials and verified TLS trust through protected references, outside Git. Registration alone does not create either. |
| Fleet telemetry reconciler | Observe authorized inventory, discover supported sensors, maintain stable component IDs, and produce matching exporter targets and Collector attribution configuration. |
| Existing hardware exporter | Read Redfish, validate physical/sensor identity, and expose timestamped qualified observations. It does not decide Project ownership. |
| Existing OpenTelemetry Collector | Schedule scrapes, apply Project/Device/component attribution from Fleet-generated configuration, normalize metrics, and forward them using the existing transport. |
| Platform Telemetry Service | Own metrics ingestion, storage, any internal federation, Project-scoped queries, retention, and customer exports through ExportPolicy. Consume already attributed metrics rather than determine Device ownership. |
| Flux / deployment owner | Install and operate the shared workloads, certificates, network policy, and configuration-delivery mechanism. |

Each generated configuration surface must have one writer. The reconciler must
not compete with Flux over Collector configuration or write ESO-managed Secrets.
The rollout must explicitly hand the dynamic portions of configuration to their
designated writer while retaining static workload ownership with the deployment
owner. Fleet supplies authoritative identity mappings to the Collector; it does
not take over downstream delivery or query authorization.

### Platform Telemetry Service integration

Repository research on December 1, 2026 used `milo-os/telemetry` commit
`bae2a1901a5dec61e8a01eb4cf28fd7c962b4a30`. These are checked-in capabilities,
not confirmation of the running staging deployment:

| Capability | Current repository contract | Fleet implication |
| --- | --- | --- |
| Metrics storage | Metrics use VictoriaMetrics, separate from the NATS/ClickHouse logs pipeline. | Send to the platform metrics ingestion path, not the logs pipeline. |
| Collector export | Shared node-collector configuration declares a Prometheus Remote Write exporter to a platform vmagent endpoint. | Reuse this protocol pattern; verify the correct site endpoint and access rather than copy a cluster-local address. |
| OTLP gateway | The checked-in gateway has an OTLP/gRPC receiver but only a logs pipeline. | Do not assume that endpoint accepts metrics. OTLP metrics gateway support would be a separate Telemetry change. |
| Project queries | The query layer constrains VictoriaMetrics requests using the Project-name label and backend-enforced extra_label. | Preserve the expected label; UID and authority are additional identity labels, not substitutes for query authorization. |
| Customer exports | ExportPolicy selects a Project's metrics from VictoriaMetrics and exports them using Prometheus Remote Write. | Fleet must not create a second customer export mechanism. |

Sources: [Telemetry architecture][telemetry-architecture],
[shared Collector configuration][telemetry-collector],
[OTLP gateway configuration][telemetry-gateway],
[query isolation][telemetry-query], and [ExportPolicy][telemetry-export].

The initial boundary is Collector → Prometheus Remote Write → Platform Telemetry.
Telemetry may use vmagent, VictoriaMetrics, or federation internally; those are
service implementation details, not Fleet-owned per-Device resources. Confirm
that ingestion reaches the store used for Project queries and ExportPolicy.
Writing to an arbitrary site-local store does not establish that delivery.

Infra inspection at commit `d4f2945d8293c3984b9af4dbc0239e4aed17922a`
identified a concrete integration gap: central remote write enters
`vmcluster-metrics`, while the checked-in QueryAPI and ExportPolicy configuration
read `vmsingle-datum-resource-metrics`. The fixed-device proof bridges these stores
through federation. Removing that bridge without an agreed platform-owned shared
replacement or supported direct ingress would make accepted writes invisible to
Project queries. Do not remove the proof bridge merely because remote write
succeeds. This is repository evidence, not a live observation. Sources:
[query backend](https://github.com/datum-cloud/infra/blob/d4f2945d8293c3984b9af4dbc0239e4aed17922a/apps/o11y-system/queryapi/base/app-sync.yaml),
[resource-metrics destination](https://github.com/datum-cloud/infra/blob/d4f2945d8293c3984b9af4dbc0239e4aed17922a/apps/datum-cloud-telemetry-system/base/vmagent.yaml),
and [proof bridge](https://github.com/datum-cloud/infra/blob/d4f2945d8293c3984b9af4dbc0239e4aed17922a/apps/fleet-system/hardware-telemetry/otel/staging/federation/scrape.yaml).

The required Project-routing label is
`resourcemanager_datumapis_com_project_name`. The generated Collector configuration
must preserve it and the remaining business labels across remote-write exporter
translation. Reusing an existing PRW exporter preserves its sender authentication,
TLS settings, and extension references; it does not borrow the BMC credential or
scraper certificate as an ingestion identity.

Before rollout, the telemetry owner must supply the supported ingestion endpoint,
network route, sender authentication/TLS requirements, and accepted label contract.
Validate label preservation and Project-scoped queries end to end. No endpoint,
credential, live configuration, or delivery guarantee is inferred from the
repository's example manifests.

### Attribution and delivery are separate

Fleet determines which Device a target represents and which Project owns it.
The Collector applies that mapping through generated scrape/relabel configuration:
Project name, Project UID and authority, Device name and UID, sensor component,
and inventory-owner visibility. Attribution is part of the collection pipeline,
not a second service. Neither BMC-provided labels nor dashboard display names
decide ownership.

The resulting samples use the existing shared telemetry delivery path. A Project
label identifies the intended attribution; it does not authorize a query. The
telemetry platform remains responsible for authenticated Project-scoped access.

The fixed-device staging proof currently uses a federation rule selecting the
exact Device and Project. That is a delivery mechanism for the proof, not a
requirement for an additional attribution step or a permanent federation rule
per Device. The target architecture does not have Fleet create those rules on
registration. Replace this proof-specific arrangement with Platform Telemetry's
supported metrics ingestion path. Any federation still required behind that
boundary belongs to the telemetry platform. Preserve Project isolation; the
delivery integration remains to be validated against the actual deployment.

### Device and configuration lifecycle

![Registration and changes compose exporter and Collector configuration; retirement removes targets and scrape jobs through the same coordinated apply path](diagrams/shared-target-lifecycle.svg)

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
   Apply the owning Project and Device identity in the Collector configuration;
   do not generate a separate per-Device federation rule.
4. **Apply.** Deliver protected configuration and coordinate its application to
   exporter and Collector. Preserve revision agreement so mismatched
   source/scraper configuration cannot be interpreted as valid observations.
5. **Update or remove.** Reconcile identity, ownership, credential, trust, and
   sensor changes. Retirement or deletion removes the exporter target and its
   Collector scrape job. Do not enable both the old fixed-device configuration and its dynamic
   replacement. Reconciliation retries incomplete application after restart.

The current exporter reads immutable inputs at startup and requires a restart
when they change; this proposal does not assume hot reload. Initially, coordinated
shared-pipeline updates may briefly interrupt collection for other targets.
Preserve existing raw target configuration and account for that interruption.
Hot reload can follow if operational evidence warrants it, rather than motivating
an immediate per-device workload manager.

### Stable sensor identity, not an ownership ledger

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

### Metrics and presentation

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

### Implementation decisions

The implementation composes an immutable operator baseline and current Assignments
into one protected site generation. It patches only the generation Secret volume
reference and rollout annotation on two explicitly handed-off existing Recreate
Deployments. It does not create, delete, or scale workloads. Application withdraws
generated Collector jobs first, restarts the exporter with the desired generation,
then applies the matching Collector generation. Durable transition state supports
retry after interruption; workload readiness and old-Pod absence gate progression.
See the [installation contract](../../../config/hardware-telemetry-controller/README.md).

An Operator-generated Collector Deployment is not directly eligible for this
handoff: annotation alone does not prevent the Operator from restoring its own
configuration. A reviewed infra migration must transfer the relevant ownership or
provide an authoritative-owner integration before dynamic activation. Do not
silently patch a child resource behind its controller. Similarly, Flux must stop
writing the exact handed-off fields, while retaining its other installation duties.

The initial contract requires a nonempty raw baseline so the exporter remains
valid after all dynamic targets are removed. The full protected generation is
mounted by both workloads; this is shared configuration custody, not isolation of
BMC credential bytes from the Collector. Separate configuration projections would
require a different explicit mount/application contract.

A separate reviewed infra change must supply the actual site/route bindings,
protected baseline and credentials, supported ingress and access, and workload
handoff. Validate the shared delivery path described above before retiring the
proof's fixed-device federation rule, without gaps or duplicate delivery.
Inventory scope initially may be explicit Projects/namespaces; automatic Device
discovery within that scope is not discovery of all Projects in the platform.

### Acceptance tests

Acceptance requires live staging evidence that registering another supported,
credentialed Device adds both metric families without hand-editing scrape jobs;
retiring/removing it stops new collection and active delivery; updates and process
restarts converge without duplicate targets or changed component IDs; and Collector
attribution, Project-scoped delivery/access, and readable dashboard selectors work
for multiple Devices without per-Device federation edits. Check raw
target preservation, shared-update interruption, and combined discovery/scrape
load on the BMCs. Synthetic tests and a rendered configuration alone do not prove
these outcomes.

Also verify that hardware samples ingested by Platform Telemetry are queryable
through its Project API and eligible for an owning Project's ExportPolicy.
Other-Project negatives require owner-positive samples and appropriately scoped
test identities. Confirm that no per-Device delivery resources are needed and
that the old fixed-device federation configuration is not duplicating delivery.

## Production readiness review questionnaire

### Feature enablement and rollback

**How is it enabled?** Through a separately reviewed staging configuration after
inventory scope, BMC credentials/trust, and the platform ingestion contract are
verified. Existing inactive prototype packaging is not activation approval.

**How is it disabled?** Withdraw dynamically managed targets/jobs through their
designated configuration owner while preserving unrelated raw collection. An
explicitly restored fixed-device path must not overlap dynamic delivery. Stored
and queued samples are not purged by rollback.

### Rollout, upgrade and rollback planning

**What can fail?** Shared restarts can interrupt other targets; partial config
application can cause revision mismatch; an incorrect destination can accept
writes without making metrics available to Project queries. Migration must check
positive delivery before treating the old proof path as safely replaced.

**What has been verified?** The fixed-device staging proof and component-level
synthetic tests do not establish dynamic shared-pipeline rollout, upgrade, or
rollback. Those acceptance checks remain outstanding.

### Monitoring requirements

**What indicates success?** Target reconciliation converges, scrapes succeed,
Collector exports succeed, and fresh samples appear in the owning Project.
Exporter process health or accepted writes alone are insufficient.

**What indicates failure?** Pending prerequisites, repeated discovery failures,
scrape/export failures, missing or stale expected readings, duplicate delivery,
or incorrect attribution. Missing sensor readings must not be synthesized.
No production SLO is established; 120 seconds is the current sample-age bound.

### Dependencies and security

**Which dependencies are required?** Authorized Fleet inventory access, reachable
BMCs, protected read-only credentials and trust, the shared exporter/Collector,
and a verified Platform Telemetry ingestion and query path.

**Who enforces access?** Fleet controls collection inputs and supplies authoritative
attribution. Platform Telemetry enforces query/export access. Sender-supplied
Project labels do not themselves grant permission. No new public ingestion
authorization model is defined here.

## Implementation history

- The fixed-device staging proof demonstrated fan and temperature delivery using
  explicit assignment, Collector configuration, and proof-specific federation.
- PR #293 added discovery and a per-Device worker prototype; that deployment
  approach is superseded, not a prerequisite for this shared-pipeline design.
- December 1, 2026: adopted shared exporter/Collector configuration, Collector
  attribution, and the Platform Telemetry producer boundary after inspecting the
  pinned Telemetry sources above. No dynamic rollout is claimed.

## Drawbacks

Shared configuration updates can interrupt multiple targets. Credential/site
binding still needs an explicit owner, and the platform ingestion contract must
be verified across sites. These trade-offs are preferable to immediately adding
a per-Device workload lifecycle and a second metrics distribution system.

## Alternatives

- **Per-Device exporter/Collector workers:** isolate updates but introduce workload
  and replacement orchestration; superseded for this integration.
- **Fleet-managed per-Device federation:** matches the proof, but unnecessarily
  couples inventory lifecycle to downstream telemetry distribution.
- **Send metrics to the existing OTLP logs gateway:** not supported by its current
  checked-in pipelines. Consider only after a separate Telemetry metrics-ingestion
  enhancement, not as an assumed Fleet dependency.
- **Keep static configuration:** useful for the proof, but does not automate
  registration, updates, or removal.

## Infrastructure needed

Reuse the site exporter and Collector, protected credential delivery, v2 scraper
PKI, and existing management-network reachability. Add authorized inventory
reconciliation and an exclusively owned configuration-delivery interface.
Platform Telemetry supplies the supported metrics endpoint and its access/network
requirements. This proposal adds no new metrics database, per-Device Deployment,
customer query service, or customer export operator.

[telemetry-architecture]: https://github.com/milo-os/telemetry/blob/bae2a1901a5dec61e8a01eb4cf28fd7c962b4a30/docs/architecture/README.md
[telemetry-collector]: https://github.com/milo-os/telemetry/blob/bae2a1901a5dec61e8a01eb4cf28fd7c962b4a30/config/node-collector/collector.yaml
[telemetry-gateway]: https://github.com/milo-os/telemetry/blob/bae2a1901a5dec61e8a01eb4cf28fd7c962b4a30/config/collectors/gateway-collector.yaml
[telemetry-query]: https://github.com/milo-os/telemetry/blob/bae2a1901a5dec61e8a01eb4cf28fd7c962b4a30/docs/architecture/query-layer.md
[telemetry-export]: https://github.com/milo-os/telemetry/blob/bae2a1901a5dec61e8a01eb4cf28fd7c962b4a30/docs/architecture/export-policies.md
