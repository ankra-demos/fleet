# Shared hardware telemetry controller

This is an inactive, synthetic deployment example. The controller Deployment has
zero replicas, placeholder images and no embedded credentials. The CLI additionally
requires `--active`; the example supplies that flag so deliberate scaling is the
activation step. No live workload, endpoint or delivery readiness is implied.
See the [architecture](../../docs/enhancements/hardware-telemetry/architecture.md).

## Operator inputs and ownership

Supply an immutable Secret named by `baselineSecret` containing `config.json`
(raw exporter configuration), `collector.json` (raw Collector configuration), and
every referenced file. The baseline must be raw-only, not previously generated
output or the earlier attributed fixed-device proof. Migrate that proof separately.
Secret data never belongs in this repository. Baseline replacements use a new name.
Fleet preserves raw configuration and unrelated pipelines while adding attributed
targets and the dedicated metrics pipeline. Optional `Render.RemoteWriteExporter`
selects an existing baseline Remote Write exporter, preserving its authentication
and TLS options and requiring its endpoint to equal `Render.RemoteWriteURL`.

The operator creates and owns the existing `sourceDeployment` and
`collectorDeployment` (each has exact `name` and `volume` fields). These are separate
Deployments in `Render.Namespace`, with positive replicas, nonempty selectors,
`spec.strategy.type: Recreate`, and no paused or deleting state. A controlling
ownerReference is rejected: an OpenTelemetry Operator-generated Deployment is
not directly eligible. An opt-in annotation and Flux ignore cannot prevent the
Operator overwriting fields. Reviewed infrastructure must transfer shared workload
ownership first, or a future integration must target its authoritative owner CR.
This package performs neither migration. Both existing Deployments must opt in:

```yaml
metadata:
  annotations:
    fleet.datumapis.com/telemetry-controller: hardware-primary
```

The designated volume is a nonoptional Secret volume with no `items` projection.
At least one regular container mounts the whole volume read-only at `/run/telemetry`;
every mount of that volume must use that path and omit `subPath` and `subPathExpr`.
Source reads `/run/telemetry/config.json`, Collector `/run/telemetry/collector.json`.
Operator-owned leaf TLS volumes remain at `/run/telemetry-server` and
`/run/telemetry-client`; supply the configured server/client Secrets with `tls.crt`,
`tls.key`, and `ca.crt`. The operator owns command arguments, TLS mounts, Services,
networking, images, scheduling, availability and all other workload fields.
The full generation includes source credentials and Collector configuration in
the same protected Secret; both workloads can read all its keys, including BMC
credentials. This intentionally assumes shared trusted site custody, not per-key
or per-workload credential isolation. Input leaf TLS mounts are separate but this
controller does not establish RBAC/key isolation between the workloads.

Flux must ignore exactly the handed-off designated volume's `secret.secretName`
and `spec.template.metadata.annotations[fleet.datumapis.com/telemetry-generation]`.
This package does not configure Flux ignores: verify them in the actual owning
Kustomization before activation. ESO may supply input credentials/baseline but
must never write Fleet-generated immutable Secrets. No annotation means no patch.
RBAC permits get/patch only on the two named Deployments: change `resourceNames`
together with configuration. There is no Deployment create/delete, ReplicaSet,
federation, Service, or downstream telemetry policy permission.

## Restart and recovery protocol

Each reconciliation preflights both workloads before any workload patch. A durable
site ConfigMap stores desired/raw immutable generation references, workload UIDs,
all previously used ledger keys, current transition phase and last applied revision.
Desired transition intent is persisted before generation creation and rollout.
Generated Secrets contain complete configuration and files, not incremental patches.
The only workload writes are UID/resourceVersion-guarded JSON patches of the two
handed-off fields. Operator annotations and all other spec fields remain untouched.

1. Restart the Collector onto a raw-only generation; wait for full convergence.
2. Restart the source onto the desired generation; wait for full convergence.
3. Restart the Collector onto that same desired generation; only then mark applied.

`Recreate` and full mounts avoid stale assignment files and old/new attributed
scrapers sharing changing identities. Restarts temporarily interrupt raw telemetry;
there is no hot-reload claim. A newer desired generation restarts this protocol at
the raw-only stage. Phase retries reuse immutable content and recorded intent.
Applied means both named workloads have matching revisions and replica counts,
observed Deployment generations, and Ready running Pods, with no old nonterminal
selector-matching Pods. API failures, unavailable Pods and lost responses are
unknown/pending, not applied. The controller never force-deletes Pods, scales
workloads, or claims physical fencing across an unreachable node.

Successful empty inventory removes all Fleet targets but retains raw configuration.
Partial inventory preserves unknown targets from protected caches, withholds new
or replacement discovery, and still processes confirmed removals, identity changes
and credential revocations. Ledger ConfigMaps contain identity/mapping state and
credential Secret references, never credential plaintext. Credential caches are
owned immutable Secrets. No automatic deletion of generations, caches, retired
ledgers or quarantine is implemented; operators must account for storage growth.
Missing retained state creates durable quarantine and prevents rediscovery/ID reuse.
Restore the original ledger/site state and investigate before explicitly removing
quarantine. Old per-device worker state requires explicit operator migration;
this controller never removes or adopts old workloads automatically.

## Credentials and inventory

Inventory reads use an explicit root Project-reader kubeconfig and Project-routed
Device-reader clients. Local credentials are dedicated Secrets labeled
`fleet.datumapis.com/telemetry-credential: "true"`, annotated with exact
`fleet.datumapis.com/project`, `project-uid`, `device-namespace`, `device-name`, and
`device-uid` identities. Their data has `endpoint`, `username`, `password`, and
`tlsPublicKeySHA256`. Only one matching live credential is eligible. Discovery is
read-only, time-bounded and TLS verified; no BMC credential appears in logging.

## Validation

```sh
go test -race ./internal/hardwaretelemetrycontroller ./internal/hardwaretelemetryintegration ./cmd/fleet-hardware-telemetry-controller
go vet ./internal/hardwaretelemetrycontroller ./cmd/fleet-hardware-telemetry-controller
go build ./cmd/fleet-hardware-telemetry-controller
```

Fake API tests simulate Deployment/Pod convergence; the controller itself never
sets workload status. These tests are not a live Kubernetes rollout qualification.
