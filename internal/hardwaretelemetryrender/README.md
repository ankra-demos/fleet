# Hardware telemetry resource renderer

`Render(Config, hardwarequalification.Assignment, Credential)` is a pure,
deterministic renderer. It performs no Kubernetes, inventory, filesystem, DNS,
clock, or BMC reads. Its return value is desired configuration, not deployment,
ownership, hardware qualification, or readiness evidence. The caller must already
have authorized and qualified the dedicated read-only BMC credential before
requesting a render: the source's `read_only_qualified: true` is that caller's
attestation, not a role check performed here.

The implementation follows the [trusted assignment contract](../../docs/enhancements/hardware-telemetry/trusted-assignment.md)
and the [source runtime schema](../../third_party/idrac_exporter/README.md).
Synthetic tests and an opt-in stock Collector configuration validation cover
this renderer; resource application, live transport, and actual image/runtime
compatibility require separate integration validation.

## Desired resources

The result contains, in order:

1. One immutable `v1/Secret` containing `config.json`, `assignment.json`, and
   `collector.json`. There is no credential-bearing ConfigMap. JSON encoding
   preserves opaque username/password text without template or environment
   interpolation. Empty credentials, username colons (unsupported by the source's
   Basic authentication), invalid UTF-8, and invalid nonempty SPKI hashes fail
   closed. An empty SPKI hash uses the source image's system trust roots.
2. One singleton `apps/v1/Deployment` using `Recreate`. Its source and stock
   Collector containers use caller-supplied SHA-256-digest-pinned images and their
   image entrypoints. The reviewed source image entrypoint is
   `/fleet-hardware-telemetry`; the Collector image must accept `--config` for
   the compiled stock contrib configuration. No operator CR, Service, host
   networking, API token, kubeconfig, signing key, or management credential is
   required by either worker container.
3. One `operator.victoriametrics.com/v1beta1` `VMScrapeConfig` in the configured
   federation namespace. It selects exactly the assignment's Project name/UID,
   authority, Device name/UID, `inventory_owner` visibility, and the two qualified
   fan/temperature families. Relabel rules repeat these exact checks and retain
   only the seven product labels plus `__name__`. Regex literals and PromQL string
   values use their respective escaping rules; no rack/hostname identity is added.

All three objects carry exclusive controller/worker identity labels. The worker
name hashes the length-delimited JSON tuple of authority, Project UID, and Device
UID; it does not depend on mutable display names. `Revision` is a full SHA-256
digest over configuration, assignment, credential, compiled files, and renderer
format version. Bump the renderer format version when changing resource-template
semantics outside those inputs. The Secret name ends with this complete revision;
pod annotations and both configuration projections bind that generation. Do not
log input values alongside this digest or treat a digest as a credential.

## Security and lifecycle boundaries

Both containers run as nonroot UID/GID 65532, drop all capabilities, use runtime
default seccomp, disallow privilege escalation, and have read-only root
filesystems. Pod service-account-token automount is disabled. Configuration and
TLS directory mounts are read-only Secret projections with mode `0440` and pod
`fsGroup: 65532`. The source projection includes **both** `config.json` and
`assignment.json` from the same immutable generation. The Collector projects
only `collector.json`, so it does not receive BMC credentials. Neither projection
uses `subPath`.

Server and client TLS use separate caller-owned Secrets and separate mounts.
Each projects only `ca.crt`, `tls.crt`, and `tls.key`; extra keys, especially CA
signing keys, are never mounted. The caller must supply proper leaf certificates,
CA bundles, server name, and exact client URI SAN. The renderer cannot inspect
those Secrets or verify their contents. Use new Secret names when rotating TLS:
the names participate in the revision, but unseen Secret contents cannot. The
source's immutable-input guard latches unavailable if mounted TLS changes without
a process restart.

Qualified HTTPS/mTLS binds `127.0.0.1:9349`; raw diagnostics bind
`127.0.0.1:9348`. The Collector scrapes loopback HTTPS with verified server TLS
and its client leaf. It calls `CompileAssignmentMTLS` without modifying the
assignment, preserving raw temperature context in the assignment while matching
the upstream emitter's lowercased temperature label. The compiler output is
composed without another interpolation pass. Its dollar restrictions/escaping
must survive Collector environment expansion; credentials are not Collector
configuration and are never passed through that expansion.

Processor, exporter, and service settings are based on the reviewed infra
`apps/fleet-system/hardware-telemetry/otel/staging/runtime/collector.json`:
two-family filtering, negative fan/nonfinite rejection, resource/scope cleanup,
suffix-free remote write, no target/scope metadata, no queue/retry, and a two-second
export timeout. Federation follows the sibling `staging/federation/scrape.yaml`
shape. Remote write accepts explicit HTTP or HTTPS URLs without embedded
credentials, query strings, fragments, interpolation, or unclean paths. HTTP is
for an explicitly trusted internal ingestion destination, not confidential
transport over an untrusted network. Federation takes a host:port, not a URL;
its fixed path is `/select/0/prometheus/federate`.

The aggregate decoded Secret data is bounded to Kubernetes' 1 MiB limit; this
also bounds the source configuration below its 1 MiB limit and the assignment
below its 2 MiB guard limit. Source sample-age input is restricted to 1–600
seconds. Errors omit input values.

The reconciliation owner must terminate predecessors and confirm removal before
activating replacements where required. `Recreate` is not a cross-controller,
cross-process, or partition fencing proof. This package neither touches existing
legacy raw workloads nor shares their in-process BMC concurrency gates. Concurrent
independent raw and qualified processes can each issue BMC reads; the operator
must budget or disable that combined load. Unknown cleanup or termination remains
unknown. Queued/historical samples retain their original labels; replacing these
objects does not retroactively fence telemetry.

## Synthetic validation

From the repository root:

```sh
go test -race ./internal/hardwaretelemetryrender ./internal/hardwareotelconfig ./internal/hardwarequalification
git diff --check
```

With an independently reviewed stock contrib 0.164.0 binary already on disk:

```sh
FLEET_TEST_OTELCOL_BINARY=/path/to/otelcol-contrib go test -run TestStockCollectorConfigurationValidation -v ./internal/hardwaretelemetryrender
```

The opt-in test renders the same synthetic configuration, changes only its three
TLS file references to temporary synthetic certificate/key fixtures, and runs
`validate --config=...`. It does not start collection or make live requests. This
checks actual CLI configuration validity separately from unit-test assertions;
it is not a successful scrape, remote-write, image, or Kubernetes admission test.

Tests cover concurrent determinism, identity separation, configuration and
credential rotation, Kubernetes object structure, exact generation projections,
loopback transport, leaf-only TLS, credential encoding/isolation, stock pipeline
composition, temperature normalization, narrow federation and regex escaping,
unsafe input rejection, and exact aggregate byte bounds. They use synthetic
credentials and do not call live APIs or BMCs.
