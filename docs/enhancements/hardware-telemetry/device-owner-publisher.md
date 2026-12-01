# Independent inventory-owner hardware publisher

Status: implemented with synthetic API and Prometheus tests; **not deployed or
runtime-qualified**. This release uses existing customer query authorization by
Project name, with the deferred [historical visibility limitation](device-owner-integration.md#historical-visibility-and-queryexport-isolation). Metal consumer publication, the raw collector service/image, and
the Fleet manager are unchanged.

The independent `cmd/fleet-device-hardware-publisher` binary uses the existing
[projection contract](device-owner-integration.md). Its only HTTP endpoint is
`GET /metrics`, default port **9090**, with Prometheus text and explicit original
stored sample timestamps. It emits exactly the two documented families and seven
labels. It adds no Go/process or diagnostic metric families. It observes inventory
regardless of custody and allocation, and performs no writes or hardware access.

## Deployment interface

Flags are `--config=/etc/fleet-publisher/config.json` (required) and
`--listen-address=:9090` (default). Unknown flags, positional arguments, missing
config and malformed listen addresses fail startup. JSON rejects unknown fields
and trailing documents. The configuration is bounded to 1 MiB, read at startup,
then reread before and after each publication; any byte change fails closed until
restart. Mount it read-only under operator-only write access, separately from the
reader certificate/kubeconfig. A fresh process creates a new observation session;
there is no persisted sample queue or backfill.

This is a synthetic example, not a qualification of any real hardware:

```json
{
  "miloKubeconfig": "/var/run/fleet-reader/kubeconfig",
  "project": "example-owner",
  "projectUID": "synthetic-project-uid",
  "projectAuthority": "api.staging.example.invalid",
  "namespace": "inventory",
  "prometheusURL": "http://operator-prometheus.monitoring.svc:9090",
  "job": "qualified-hardware",
  "cluster": "central-staging",
  "timeoutSeconds": 15,
  "maxSampleAgeSeconds": 300,
  "maxResponseBytes": 2097152,
  "devices": [
    {
      "name": "example-device",
      "uid": "synthetic-device-uid",
      "physicalID": "synthetic-asset",
      "targetID": "synthetic-collector-target",
      "instance": "synthetic-raw-instance",
      "revision": "qualification-v1",
      "evidenceRef": "operator-reviewed-qualification-record-v1",
      "qualifiedAt": "2026-11-01T00:00:00Z",
      "sensors": [
        {"family": "idrac_sensors_fan_speed", "component": 0,
         "id": "fan-1", "name": "Fan", "units": "rpm", "context": ""},
        {"family": "idrac_sensors_temperature", "component": 0,
         "id": "temp-1", "name": "Inlet", "units": "celsius", "context": ""}
      ]
    }
  ]
}
```

All shown fields are required except a sensor's empty `context`. Limits are
1–32 Devices; 1–8192 sensors per Device; component 0–4095 per family;
`timeoutSeconds` 1–30; `maxSampleAgeSeconds` 1–600; `maxResponseBytes`
1024–8388608 per source response. Device, physical, and target mappings must be
unique. Distinct Devices may share a collector `instance`; their exact source
selectors remain distinct by Device UID. Each family/MemberId and
family/component pair must be unique.
Names/UIDs/revisions satisfy the projection's bounded identity rules. Sensor
strings are bounded to 256 bytes. Fan units must be `rpm`, temperature units
`celsius`. Component numbers are explicit stable assignments, never scrape
indices, hashes, truncated names, or identities reused after sensor replacement.

The Prometheus URL must be HTTP or HTTPS without userinfo, query or fragment.
It is a **base URL**, not the query endpoint: for VictoriaMetrics use
`http://vmselect.monitoring.svc:8481/select/0/prometheus`, never
`http://vmselect.monitoring.svc:8481/select/0/prometheus/api/v1/query`.
The publisher appends `/api/v1/query` beneath the optional base path prefix.
Configuration containing an `/api/v1` path segment is rejected, not normalized.
Only that configured origin and query path are used. No redirects, arbitrary PromQL, target URLs, or incoming request
parameters are accepted. HTTP has a total timeout and a response byte limit;
HTTPS uses normal certificate verification. HTTP requires a protected cluster
network. The complete scrape shares the configured timeout across all Devices
and API calls, so timeout sizing must cover the configured batch.

The Milo kubeconfig must address a root HTTPS endpoint with certificate
verification enabled and a client certificate or bearer token. Executable auth
plugins, basic auth, and impersonation are rejected. The same authenticated
client configuration is scoped to
`/apis/resourcemanager.miloapis.com/v1alpha1/projects/<project>/control-plane`
for Device reads. Static REST mappings avoid discovery permissions. This
configuration is trusted operator material. `projectAuthority` must equal the
verified root URL host (lowercase hostname with an optional port), and an explicit
TLS server-name override must equal that hostname. Arbitrary independent authority
aliases are rejected. The API server certificate and kubeconfig CA establish
that endpoint binding; a label cannot authenticate an authority.
No credentials belong in this JSON or Git.

## Two independent evidence requirements

**Authenticated inventory:** uncached typed GETs resolve the current named Milo
Project and namespaced Fleet Devices. Exact name, namespace, UID,
resourceVersion, and deletion state are checked. The configured Project UID is
an additional deployment admission pin, never a replacement for reading Milo.
A reused Project route or Device name fails closed. No custody, allocation,
Secrets, list, or watch rights are needed. Every source read is followed by fresh
Project and Device reads; any changed resourceVersion rejects the batch. Changes
between scrapes conservatively start a new session, even when unrelated to
ownership. API errors discard the session and all output.

**Qualified physical mapping:** the protected mapping asserts that the exact
`job`, `cluster`, `instance`, and `device_uid` source belongs to that current
Device incarnation and an approved collector deployment. Sensor matching uses
exact family, MemberId (`id`), name, units, and context. Additional raw labels,
including incoming Project/visibility/component labels, never supply authority
or appear in output. The mapping needs a retained operator-reviewed evidence
record referenced by `evidenceRef`, a revision, and a qualification time. The
publisher validates structure and live inventory binding; it cannot validate
an audit reference's contents or turn a freely authored UID relabel into proof.

Before constructing real configuration, the operator must retain the existing
qualification evidence for: physical asset to authenticated Device incarnation;
approved collector endpoint/deployment and protected scrape relabel ownership;
exact job/cluster/instance/Device UID mapping; firmware/unit/missingness behavior;
raw sensor tuples and permanent component assignments; and original timestamp
and diagnostics preservation. BMC serial or SystemUUID may corroborate the
physical match but **is not an authenticator**. Missing evidence means the mapping
is not qualified and publication must remain disabled. Updating qualification
requires a config revision and restart; existing component assignments must not
be reused for replacement sensors. This is an explicit operator trust boundary,
not a new inventory API or invented ownership coordinator.

## Source timestamps and failure behavior

A bounded instant API request uses a raw range selector:

```promql
{__name__=~"up|fleet_hardware_collection_success|fleet_hardware_coverage_complete|fleet_hardware_collection_started_timestamp_seconds|idrac_sensors_fan_speed|idrac_sensors_temperature",job="qualified-hardware",cluster="central-staging",device_uid="synthetic-device-uid",instance="synthetic-raw-instance"}[300s]
```

The response must be a matrix of original stored samples, not an instant vector
or `query_range` evaluation grid. The latest `up` must be 1. Collection success
must be 1, coverage must be 0 or 1, and collection-start must be present. Each
latest diagnostic must have the **same exact stored timestamp as latest `up`**.
Thus failed exporter scrapes cannot reuse old success diagnostics. Federation or
recording that retimestamps samples cannot satisfy the qualified source contract.

Coverage 0 is allowed: unavailable temperatures are absent, and valid qualified
fans/temperatures still publish. A sensor is emitted only when its latest stored
sample timestamp equals this successful scrape's timestamp. Old numeric samples
left in matrix lookback after a sensor disappears are omitted, never paired with
new success. Duplicate or unexpected current sensor identities reject the batch.
Missing/nonfinite values are omitted by the projection; actual zero and negative
Celsius survive. There is no interpolation or fabricated observation.

Both the original stored timestamp and collector collection-start value must be
fresh. Collection-start must be strictly after session and mapping establishment;
the projection also requires the sample timestamp strictly after both. Prometheus
normally stamps at scrape request start, slightly before the collector starts;
the absolute difference is bounded by the configured timeout. Millisecond stored
timestamps are preserved through JSON float conversion and text exposition.
Neither timestamp proves when the BMC physically measured its sensor. Firmware
freshness and calibration remain qualification evidence outside this adapter.

The first successful authority observation returns an empty 200 and starts a
random process-local session. Subsequent samples from before that session are
not backfilled. On any collection/authority/config error, the endpoint returns
503 without metrics and invalidates the session. Timestamp-coherence failure
returns the bounded internal reason `source_timestamp_mismatch`; duplicate
diagnostics return `source_identity_conflict`. Errors never include raw labels,
source URLs, or credentials. Concurrent scrapes return 503
rather than queue stale authority reads. No cached result receives a new timestamp
or a fresh TTL. A whole batch is buffered and verified before any metric bytes
are sent. There is no automatic retry or background publication.

The final reads are **not atomic with HTTP output**. Ownership/deletion can change
after the last API read, and an unobserved change-and-return between observations
cannot be detected without an ownership epoch. Current APIs supply no such epoch.
A short scrape timeout bounds this residual observation-to-output race but does
not fence it. Project/Device UIDs and protected mapping prevent name reuse from
relabeling published samples; they do not isolate retained history under the
existing Project-name query/export authorization. No
allocation gating or coordinator is added, and no strict publication fencing or
runtime readiness is claimed.

## Independent central-staging rollout plan

Build a separate image from
[`build/device-hardware-publisher.Dockerfile`](../../../build/device-hardware-publisher.Dockerfile).
Do not replace the diverged deployed manager or the raw collector image/service.
Infra owns an independent Deployment, read-only qualification ConfigMap, reader
certificate mount, ClusterIP Service port 9090, and NetworkPolicy. Use a separate
reader identity with only `get` of the one named Milo Project and `get` of the
configured namespaced Device names in that Project control plane. Broader Device
list/watch, Secrets, custody, allocation, write, and wildcard rights are not used.
The platform may deliver a certificate via a mounted Secret; the reader does not
need Kubernetes Secrets API access.

Allow ingress only from the shared operator Prometheus scraper. Allow egress only
to DNS, the pinned Milo API endpoint, and the operator Prometheus source service.
Scrape `/metrics` with `honor_timestamps: true`; do not attach or override any
of the seven product labels. Disable label collisions and avoid a second writer
for these metric families. Narrow resource-store federation must select exactly
`datum_fleet_device_hardware_fan_speed_rpm` and
`datum_fleet_device_hardware_temperature_celsius`, require
`visibility="inventory_owner"`, preserve timestamps and all seven labels, and
remove scrape transport labels. Raw/diagnostic families must never federate.
Use the existing customer Project-name authorization for query, metadata,
discovery, and export; verify ordinary cross-Project isolation and the narrow
federation allowlist during rollout. Project recreation, IAM migration, and
UID-pinned query rollout are deferred and are not activation prerequisites. The
real raw pipeline must demonstrate timestamp coherence and qualified physical
mapping before live publication. Synthetic tests do not establish those facts.

## Image build and publication

The separate [publisher workflow](../../../.github/workflows/publish-device-hardware-publisher.yml)
uses the same pinned reusable image publisher as the other Fleet images. It builds
`ghcr.io/datum-cloud/fleet-device-hardware-publisher` for `linux/amd64` and
`linux/arm64` on pushes and published releases, or manual dispatch. It does not
update the manager, raw collector, or kustomize bundle. Image publication depends
on a focused race-test and vet job in that workflow, including manual and release
runs. Existing CI also includes the publisher in `go test ./...`, race tests, and
vet.

From a reviewed, committed release checkout, build and publish only this image:

```sh
publisher_revision=$(git rev-parse HEAD)
docker buildx build --platform linux/amd64,linux/arm64 \
  --file build/device-hardware-publisher.Dockerfile \
  --tag "ghcr.io/datum-cloud/fleet-device-hardware-publisher:sha-${publisher_revision}" \
  --metadata-file /tmp/fleet-device-hardware-publisher-build.json --push .
```

This command requires an authenticated registry session and a multi-platform
Buildx builder. The workflow generates the repository's standard version and SHA
tags instead. Tags identify builds but are mutable registry references: resolve
the published manifest digest and configure the independent Deployment image as
`ghcr.io/datum-cloud/fleet-device-hardware-publisher@sha256:<manifest-digest>`.
Record that digest with the source commit and qualification revision. The local
command's Buildx metadata records `containerimage.digest`. No container build,
registry publication, or live rollout is established by the checks below.

The Dockerfile cross-compiles a static Go binary (`CGO_ENABLED=0`) using pinned
Go 1.27.4 and distroless nonroot base digests. The entrypoint is
`/fleet-device-hardware-publisher`; pass `--config=/etc/fleet-publisher/config.json`
and optionally `--listen-address=:9090`. Mount configuration and reader credentials
read-only and deploy the digest matching the cluster architecture (the combined
manifest supports both architectures).

## Local validation

```sh
go test -count=1 -race ./internal/devicehardwarepublisher ./internal/devicehardwaremetrics ./internal/hardwaremetrics ./cmd/fleet-device-hardware-publisher
go build -o /tmp/fleet-device-hardware-publisher ./cmd/fleet-device-hardware-publisher
bash hack/validate-doc-links.sh
git diff --check
```

Tests use synthetic HTTP API/source servers and no credentials or hardware. They
cover exact source queries, partial coverage, valid zero, original timestamps,
missing sensors in later scrapes, failed scrape/collection diagnostics, mismatched
identity, Project recreation, Device replacement/deletion, API failure, changed
revisions/config, no-backfill sessions, bounded responses, redirects, timeouts,
and concurrent scrapes. An authenticated HTTPS fixture constructs the production
publisher from its kubeconfig, checks exact output and credential separation,
and exercises authorization/source failure recovery without session backfill.
They do not establish real qualification, deployment,
query isolation, or hardware measurement freshness.
