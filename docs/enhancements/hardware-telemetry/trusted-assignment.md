# Trusted hardware telemetry assignments

The qualified exporter trusts the control plane's target selection, owner labels,
and sensor map. Ownership freshness and removal belong to the control plane.
The exporter does not poll inventory or expire configuration. This replaces the
per-scrape inventory and expiring-bundle design in the historical
[source-boundary proposal](otel-source-boundary.md) and
[enrichment prototype](otel-enrichment.md).

The implemented [Assignment schema and runtime configuration](../../../third_party/idrac_exporter/README.md#opt-in-inventory-owner-source-boundary)
contain static identity, physical source paths, and sensor tuples. Structural
`Validate()` needs no time or authority observations. `Revision()` hashes that
configuration for agreement between source and scraper. It is not a lease,
permission grant, ownership epoch, or health signal.

[`CompileAssignmentMTLS`](../../../internal/hardwareotelconfig/mtls.go) accepts
only an Assignment, exporter HTTPS origin, and scraper mTLS file references.
It shares deterministic relabel generation with the earlier raw prototype,
preserves observation timestamps, strips non-product labels, and selects the
single qualified endpoint with the assignment revision. It does not create fake
authority snapshots. The previous qualified bundle compiler is removed; the
historical raw compiler and standalone publisher library remain separate.

Temperature context remains the exact raw Redfish `PhysicalContext` in the
assignment and source validation. The pinned upstream `NewSensorsTemperature`
emitter lowercases only that label (for example, `CPU` becomes `cpu` and
`SystemBoard` becomes `systemboard`). The compiler matches that emitted lowercase
representation without changing the assignment or its revision, relaxing raw
tuple validation, or changing fan matching. Names, IDs, and units remain exact.

The exporter retains [mTLS caller authentication](qualified-https.md), verified
BMC TLS, exact physical and sensor identity checks, bounded GET-only collection,
missingness/nonfinite handling, cancellation, and the shared nonblocking target
gate. Samples are validated directly against the assignment and sample-age limit.
Observation time remains the source response decoding time. No inventory response
or invented ownership time is involved.

Source, assignment, and TLS inputs remain immutable until restart. Their guard
detects local configuration changes and latches qualified serving unavailable.
This prevents mixed configuration; it does not establish ownership freshness.
Raw operator collection stays independent. There is no management API credential,
active-generation marker, bypass flag, or second qualified endpoint.

The control plane must register and remove targets and keep exporter/scraper
configuration consistent through ownership or hardware changes. The proposed
[BMC telemetry architecture](architecture.md) integrates that automation with the
existing shared exporter and Collector through optional reconciliation in the
Fleet manager. Fleet supplies desired configuration; its deployment owner applies
it and restarts the shared workloads. Fleet does not patch Deployments or create
per-Device workers or federation rules. A stale assignment
continues to label fresh readings with its configured owner until the control
plane replaces or removes it. That is the explicit trust boundary, not a source
lease failure. Already queued samples retain their original labels and timestamps;
neither this implementation nor configuration replacement fences historical data.

Synthetic tests and the pinned exporter helper verify the implementation,
including race detection. They do not establish live BMC qualification, deployed
controller behavior, or customer query authorization. The older standalone
[publisher](device-owner-publisher.md) keeps its inventory-reader contracts and
tests; it is not a dependency of the trusted assignment exporter.
