# Source boundary for Collector-based hardware telemetry

> **Superseded qualified-path design:** The current exporter uses
> [trusted static assignments](trusted-assignment.md). It has no inventory reads,
> bundle expiry, or active-generation marker. The authority/lease requirements
> and old qualified compiler APIs below are historical, not current rollout
> requirements. Standalone publisher contracts remain separate.


Status: **design rationale with a synthetically tested implementation**. The
[exporter contract](../../../third_party/idrac_exporter/README.md#opt-in-inventory-owner-source-boundary)
documents the implemented qualified endpoint, shared reader, UUID checks,
timestamps, and protected-input invalidation. Deployment choices below remain
rollout obligations, not verified live behavior. Initial live scope is srv3
only. This design work uses repository sources, not live credentials or BMCs.

## Decision and boundaries

Keep the existing Redfish collector as the only hardware data source. Add bounded
qualification there, before exposing customer-eligible readings; let a stock
OpenTelemetry Collector perform scraping, component mapping, naming, label
allowlisting, and export. Do not introduce another publisher, Prometheus query
loop, re-exposition service, custom Collector processor, or controller framework.

This is not a zero-custom-code solution. A static scrape/enrichment configuration
cannot authenticate current inventory, compare a BMC's physical identity, or
revoke the source's publication permission. Small source changes are necessary
to preserve those guarantees. If even these changes are unacceptable, keep
collection operator-only rather than describe static labels as qualification.

The [architecture](../../architecture/design.md) and its
[pinned proposal provenance](../../proposals/fleet-management/MIGRATION.md)
separate physical asset, allocation, installation, and managed node authority.
This work follows the [inventory-owner contract](device-owner-integration.md),
not the Metal consumer activation/release contract. Allocation and custody do not
select the inventory-owning Project. Sensors never enter Kubernetes status.
[Resource metadata](resource-metadata.md) remains an independent feed.

## What actually exists

- The [exporter overlay](../../../third_party/idrac_exporter/README.md) is built
  inside upstream `github.com/mrlhansen/idrac_exporter`, at commit
  `db4e371ea81fcb05b745b45944561025429c6b4b`. Both the
  [helper](../../../hack/build-hardware-telemetry.sh) and
  [Dockerfile](../../../build/hardware-telemetry.Dockerfile) materialize
  `.go.txt` files there and build with `-mod=readonly`. They do not compile Fleet's
  module or import Fleet's `internal` packages.
- `FleetCollector` reuses upstream descriptors/models/emission functions, performs
  bounded GET-only live Redfish reads, verifies CA trust or SPKI pin before Basic
  authentication, rejects redirects/off-origin links, and blocks further
  authentication after a 401/403 until restart. It checks selected System and
  Chassis membership, but does not compare the System UUID with inventory.
- Its current `/scrape?target=...` endpoint has no inventory reader. Configuration
  is read at startup. `Collect` uses its own background-context timeout, buffers
  collection before emitting, and returns failure diagnostics rather than cached
  hardware readings. It emits a collection-start gauge, but does **not** attach
  explicit timestamps to each sensor metric. Scraper timestamps are not BMC
  measurement timestamps.
- The [publisher authority adapter](../../../internal/devicehardwarepublisher/authority.go)
  uses uncached, statically mapped client-go/controller-runtime readers: exact
  root Project GET and exact namespaced Device GET under that Project's control
  plane. It pins names/UIDs, rejects deleting objects, and requires resource
  versions. Physical mapping comes from protected configuration; this adapter
  does not currently compare `Device.spec.identity.systemUUID` with a live BMC.
- The [publisher](../../../internal/devicehardwarepublisher/publisher.go) performs
  before/after reads, compares Project/Device UID and resourceVersion, and checks
  exact configuration bytes before/after. Observed configuration changes latch
  invalid until restart. Its random process-local session prevents stored-source
  backfill; it is not an inventory ownership epoch. Its source reader queries
  stored Prometheus samples, which the direct source path will not need.
- The [projection](../../../internal/devicehardwaremetrics/projection.go) is pure
  validation plus output formatting. It rejects invalid authority and duplicate
  identities, filters invalid readings, and preserves timestamps. It does not
  obtain authority. Its stronger input requirements do not create transactional
  guarantees in an adapter that has only independent reads.

The separate [Collector enrichment design](otel-enrichment.md) and
`internal/hardwareotelconfig` prototype do not supply the missing source checks.
Their current raw `/scrape` target must not be enabled for customer export merely
because configuration compilation succeeds.

## Minimal qualified scrape transaction

Add a distinct, proposed `/scrape/qualified` route to the existing binary, not a
new process. It takes an exact configured target and **qualification revision**.
The latter identifies an immutable non-secret bundle containing the expected
Project authority/name/UID, Device namespace/name/UID, physical identity,
approved target/trust reference, sensor tuples and stable component assignments,
qualification time, and evidence reference. Bind the Collector configuration to
that same revision. An old Collector configuration must never fetch a new
owner's qualified response and relabel it with an old owner.

Use an opaque non-reused revision or digest of the canonical non-secret bundle;
do not put secrets or a password-derived digest into URLs. Reject missing,
unknown, extra, duplicate, or mismatched query parameters. Revision matching is
configuration consistency, not caller authentication. Protect the endpoint's
network path independently.

For one target, under one nonblocking gate and one request-derived deadline:

1. Check the active restricted source configuration and qualification bundle
   against the process's accepted generation. Read referenced inputs coherently
   as described below. A previous invalidation, changed/missing file, expired
   qualification, or revision mismatch yields no qualified metrics.
2. Perform authenticated, uncached exact Project and Device GETs. Require the
   configured authority, names, namespace, UIDs, nonempty resourceVersions and
   absence of deletion. Retain these observations and the immutable mapping
   before requesting any hardware reading. API failure, 401/403, malformed or
   oversized response, or missing identity fails closed.
3. Establish a local collection/session start after those observations. Use the
   existing bounded Redfish traversal; check the selected System's UUID against
   both the approved mapping and the inventory Device's `spec.identity.systemUUID`.
   Reject missing, malformed, zero, or mismatched UUIDs. Inventory uses canonical
   lowercase UUIDs; permit only explicitly defined equivalent UUID spelling,
   never serial, hostname, address, substring, or byte-order guessing as fallback.
   Record an explicit expected System UUID separately when `physicalID` is an
   opaque asset ID. Missing inventory UUID prevents this initial qualified path;
   it need not stop operator collection.
4. Collect thermal readings into a bounded immutable batch. Preserve existing
   missing-value semantics: absent is absent, actual zero remains zero, negative
   Celsius is valid, negative RPM/nonfinite values are omitted. Duplicate or
   unexpected sensor identities/changed qualified tuples reject the qualified
   batch; a missing or disabled mapped sensor is simply absent. Partial coverage
   can therefore publish remaining valid sensors. Do not require coverage=1.
5. Re-read the selected System UUID after thermal collection, then re-read Project
   and Device and the accepted configuration/bundle. All final inventory reads
   must follow all sensor observations. Require unchanged UIDs/resourceVersions,
   unchanged physical/mapping qualification, and valid time bounds. Recheck the
   request context and invalidation state before committing the buffered body.
6. Emit only permitted raw sensor families/tuples with explicit timestamps. The
   stock Collector alone assigns the seven product labels, stable component,
   and two final family names. Diagnostics remain operator-only. On failure return
   a bounded 503 without metric bytes, never a successful partial response.

The approved target mapping also binds the selected Chassis/Thermal source to the
System: UUID equality alone cannot prove arbitrary chassis links describe that
machine. Retain that qualification and validate available associations; initially
reject unsupported/ambiguous multi-System arrangements instead of inventing a
universal chassis association algorithm. BMC UUID is corroborating identity, not
an authenticator; verified TLS/pinning and the operator qualification remain
essential. Approved gateway routing can differ from `spec.bmc.endpoint`, so do
not replace the explicit mapping with naive endpoint string equality.

### Timestamps and no backfill

Capture a local observation instant when each successfully fetched sensor-bearing
response has been decoded and validated. All sensors from one Thermal response
may share that instant; it is still explicit per-sample provenance. For future
multiple response collections, preserve each response's own instant. Wrap the
emitted metric using the existing Prometheus client's timestamp facility, rather
than replacing time during exposition. Never use final inventory-read time,
Collector scrape time, enqueue time, or export time as the reading timestamp.

This timestamp means **source observation**, not physical measurement freshness.
Firmware caching/freshness remains a qualification obligation. Millisecond
exposition precision must be accounted for: validate the actual serialized
timestamp strictly after session/mapping start, not just a higher-precision
internal instant that rounds onto the boundary. Drop/retry next scrape on equality;
do not add artificial milliseconds. Enforce future/stale checks and clock health;
use monotonic elapsed deadlines locally, wall-clock timestamps for transport.

Unlike the old publisher, direct collection has no stored lookback to backfill.
It can establish a session and collect strictly later in the same request; an
empty bootstrap scrape is not intrinsically necessary. Session reset on failed
evidence remains useful, but neither session nor random nonce is a durable
ownership epoch. Preserve explicit sample times through the stock receiver and
exporter; the separate runtime proof must demonstrate this for the chosen build.

## Revocation, race limits, and raw independence

Use restart-only accepted configuration initially. Check its bytes/generation
before and after each qualified collection; latch invalid on any observed change,
removal, unreadability, malformed content, or loss of qualification. The same
check must cover referenced mapping/trust/credential inputs, not just a JSON path
whose target contents can change unnoticed. Load validated credential/trust bytes
into an immutable accepted bundle; compare the input generation/content again
before output. Keep secret bytes private and never include them in diagnostics.

Prefer an immutable versioned mounted directory plus an operator-controlled
active-generation marker. Require a complete generation before accepting it at
startup; reject partial replacement. Pre/post file reads cannot detect a change
and restoration entirely between observations. Mutable Kubernetes projected
volumes also propagate asynchronously; `subPath` mounts or old immutable Secrets
do not deliver revocation to an old process. Deployment must remove/quiesce old
qualified instances and their scrape reachability before replacement. Merely
writing a ConfigMap elsewhere does not revoke an existing source.

Source checks bound *new source acceptance*, not delivery. Once accepted, samples
queued by the Collector keep their original Project/Device labels and timestamps.
They do not undergo another inventory check at dequeue/export, do not become
new-owner observations, and must not be relabeled by subsequently loaded config.
Transport retries may arrive after revocation. If immediate suppression of queued
or historical data is required, this design does not provide it. Bound queue
retention operationally; do not call it reauthorization.

The parallel runtime lab reports that process-time age/expiry filters passed
while twelve already accepted OTLP points were delivered after the deadline,
without running those filters again. Treat that as transformation/transport
evidence, not source qualification. This document does not independently verify
that run. Buffering is also a residual concern in the existing vmagent transport,
including the former publisher path; moving to OTel must not quietly promise a
stronger delivery fence. No new queue-fencing infrastructure is proposed.

Independent Project/Device GETs, physical reads, filesystem checks, and HTTP output
are not a transaction. Changes after the last read remain possible. ResourceVersion
changes cause conservative rejection even for unrelated edits, but are not an
ownership epoch or lease. An unobserved transition-and-return or replica/config
propagation gap is not solved by a nonce, timeout, another final GET, or OTel.
Strict fencing would require an authority/transition protocol absent from current
APIs, and is explicitly outside this simplification. Project-name query/export
authorization also still does not isolate historical samples after name reuse.

Keep raw `/scrape` operator collection independent of inventory/qualification
availability: it still uses dedicated read-only BMC credentials, source safety
checks and operator-only network/export policy. Raw and qualified routes may
share traversal code and the per-target BMC concurrency gate, not cached metric
batches or authority results. A raw scrape can cause a concurrent qualified
scrape to fail closed, not vice versa attribution. For rollout, the existing raw
deployment may remain untouched while the same collector image gains a separately
configured qualified instance; that is not an extra publisher service. This
choice costs another BMC scrape and requires account-load review. Qualification
failure must never fall back to raw output in the customer pipeline.

## Reuse and module plan

Do not copy `authority.go` into the overlay and maintain two authentication
implementations. It imports Fleet internal APIs, Milo, client-go, and
controller-runtime; Go's internal-package boundary and the upstream build layout
make a direct import unsuitable. Compare these implementation choices:

| Choice | Maintenance and build consequence |
| --- | --- |
| Exporter-local standard-library exact-GET reader | Few dependencies, but duplicates security/identity policy if the publisher retains a separate implementation. Acceptable only if it becomes the sole maintained reader, not an unnoticed parallel version. |
| Shared dependency-light reader and qualification core | One security/policy implementation, no controller framework. Requires deliberate separation of transport inputs, inventory DTOs, and product formatting. Recommended. |
| Qualified entrypoint in Fleet's module | Can reuse current authority adapter, but Fleet cannot directly import upstream's internal collector. Needs an upstream public facade/module arrangement or relocated collector source and retains the large existing client dependency graph. Not the smallest initial change. |

For the shared option, initially avoid creating/publishing a new module. Propose
one canonical standard-library-only package, for example
`internal/hardwarequalification`, containing minimal inventory DTOs, exact-read
transport, authority/mapping validation, and pre/post comparison. Stage that
package's reviewed sources and tests into upstream's `internal/hardwarequalification`
in both existing overlay builds. The package must have no Fleet imports, generated
Kubernetes APIs, environment credential discovery, or import-path-sensitive tests.
This is build-time reuse of one source, not separately edited copies. Check source
parity and run tests in both module contexts. A separately versioned module can
follow only when an actual external consumer needs it.

Refactor the publisher adapter to invoke that same core while it exists; retain
its kubeconfig parsing only as an input adapter with the existing strict rejection
rules. The exporter should accept explicit mounted reader CA/certificate/key or
bearer-token files, not implement its own partial kubeconfig parser. Translate
validated kubeconfig inputs into the same transport options in the Fleet adapter.
Share TLS minimums/hostname verification, no proxy inheritance, redirect denial,
credential selection, timeouts, response limits, and exact URL construction in
the core. Do not permit executable auth, impersonation, basic-auth API access,
unverified TLS, or credentials in URLs. Do not send BMC Basic credentials to the
inventory reader or API credentials to the BMC. API objects may contain unrelated
fields; validate required fields without rejecting normal Kubernetes metadata.

Extract common authority/freshness/mapping validation from `ProjectReadings` into
that core rather than recoding it in the overlay. Keep projection output naming
and labels in the existing wrapper for compatibility/tests; the new source path
calls only validation, and the stock Collector performs output formatting.
Reuse `FleetCollector.collect` traversal by exposing a private context-aware,
typed observation batch inside the overlay. Keep raw metric emission as a wrapper;
add the qualified wrapper, UUID checks, and explicit timestamp emission there.
No source Prometheus parsing or query code from `source.go` is needed.

The enrichment compiler must select the qualified route and exact bundle revision
before activation; its current raw target shape is intentionally insufficient.
The same owner must render source and Collector configuration, with immutable
revisions preventing mixed rollout from producing mislabeled samples. Old/new
revision mismatch produces absence, not fallback. Removing the obsolete publisher
binary, image/workflow, and documentation is a separate reviewed migration once
replacement behavior is verified, not part of this document.

## Verification and deployment obligations

Before enabling even srv3 customer output, require synthetic tests for:

- Exact authenticated GET paths, TLS roots/hostname/client certificate or token,
  missing credentials, wrong authority/UID, deleting objects, changed revisions,
  unavailable APIs, redirects, oversized/malformed/trailing JSON, and deadlines.
  Port existing publisher authority/security fixtures rather than lose coverage.
- Pre/post inventory or UUID change, inventory UUID absent, unexpected chassis,
  mismatched sensor tuple, duplicate readings, missing sensors, valid zero,
  negative Celsius, nonfinite values, and no partial bytes on late failure.
- Explicit per-sensor timestamps, serialized boundary equality, future/stale
  observations, multiple response times, cancellation, concurrent raw/qualified
  scrapes, and no cached/backfilled values after recovery or restart.
- Configuration, evidence, trust and credential replacement/removal during
  collection; invalidation latch; mixed generation and old Collector revision
  rejection; reader failure leaving operator raw collection available.
- One shared policy implementation in both module builds; stock Collector
  acceptance, exact two families/seven labels, no diagnostics/raw leaks, timestamp
  preservation, and queued samples retaining their original attribution during
  configuration changes. Runtime transformation evidence is separate from source
  qualification and does not replace these source tests.

Mount only a dedicated read-only BMC account and a separate least-privilege API
reader identity. Reader RBAC needs `get` of the named root Project and configured
namespaced Device, not discovery/list/watch, Secrets API, mutations, or custody
rights. The binary reads mounted credentials; it does not provision them. API
egress is an addition to the collector's existing BMC egress; restrict both, DNS,
and scraper ingress. No network policy alone authenticates an arbitrary peer.
Use verified HTTPS or a separately qualified protected scraper path, and keep
raw series out of customer routing. The Collector needs transport credentials,
not BMC/admin credentials. Do not put rendered secrets in Git or generated examples.

## Explicit decisions still required

1. Accept bounded custom source qualification, or retain operator-only telemetry.
2. Approve shared dependency-light source staging/refactor versus moving the
   build boundary; do not silently introduce a second reader or broad dependencies.
3. Approve the revision-bound qualified endpoint/config contract with the
   enrichment owner, timestamp semantics, limits, and initial UUID requirement.
4. Confirm actual srv3 physical/sensor qualification and dedicated account/reader
   availability through separately authorized work. This document establishes none.
5. Choose raw/qualified process placement, source-generation revocation procedure,
   queue-retention policy, and explicit acceptance of observational race limits.

Neither a local transformation proof nor these design choices establishes live
source qualification, production readiness, transactional revocation, customer
query isolation, or rollout approval.
