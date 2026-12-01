# Dynamic hardware telemetry controller

This is an inactive deployment example (`replicas: 0`), not a production rollout.
The executable reconciles explicitly configured Projects/namespaces. It does not
discover all Projects, create inventory, allocate capacity, provision hardware,
write BMC settings, or create BMC accounts.

## Build and test

From the repository root:

```sh
go build -o /tmp/fleet-hardware-telemetry-controller ./cmd/fleet-hardware-telemetry-controller
go test ./internal/hardwaretelemetrycontroller ./cmd/fleet-hardware-telemetry-controller
/tmp/fleet-hardware-telemetry-controller --help
```

To run after preparing approved local configuration and credentials:

```sh
/tmp/fleet-hardware-telemetry-controller \
  --config=/secure/controller.json \
  --kubeconfig=/secure/worker-cluster.kubeconfig \
  --root-kubeconfig=/secure/project-reader.kubeconfig
```

Omit `--kubeconfig` for the worker cluster's in-cluster ServiceAccount. An optional
`--project-kubeconfig` supplies a separate Project reader template; otherwise the
root reader is copied through the existing `ProjectRESTConfig` helper. API calls
have a 20-second request timeout. Discovery is independently bounded by
`discoveryTimeoutSeconds`. Polling is serial and starts another cycle only after
the previous cycle finishes; polling period is not a removal-latency guarantee.

## Required prerequisites and permissions

- Choose a stable authority identity for the root endpoint. A controller instance
  has one authority and an explicit allowlist of Project names and namespaces.
- The root reader needs `get` on each named
  `resourcemanager.miloapis.com/v1alpha1` Project. The routed reader needs `list`
  on `fleet.datumapis.com/v1alpha1` Devices in each configured namespace, plus
  whatever Milo routing authorization the deployment requires. No Project-wide
  discovery, inventory write, or administrative credential is required.
- The Device API must already exist. This controller uses unstructured reads and
  does not install or depend on a typed inventory API. Its adapter reads
  `spec.lifecycle` (string; unset defaults to Active),
  `spec.identity.systemUUID`, and `spec.bmc.endpoint`. Only nondeleting Active
  Devices with a canonical UUID, a UID, and an HTTPS origin are eligible.
- Supply `hardware-telemetry-project-reader` outside Git with a `kubeconfig` key;
  the example deliberately does not fabricate one. Never label that Secret as a
  telemetry credential.
- Install the VMScrapeConfig CRD and configure the existing federation consumer
  to select these controller-owned resources in `FederationNamespace`. No legacy
  Flux HelmRelease, ESO ExternalSecret, Service, or exporter Operator resource is
  mutated. Existing legacy collection is not automatically migrated or disabled.
- Supply distinct source-server and collector-client TLS Secrets in the worker
  namespace. Each has `tls.crt`, `tls.key`, and `ca.crt`. Certificates must satisfy
  the configured server DNS name and collector URI SAN. TLS issuance/renewal stays
  with its existing owner; the controller only reads the Secrets.
- Replace image placeholders with verified immutable source and Collector image
  digests. Configure the private remote-write and federation endpoints. The
  example's namespace and backend hostnames are illustrative, not provisioned.
- Use one dedicated namespace and the fixed
  `fleet-hardware-telemetry-controller` Lease for this controller domain. The
  example precreates that Lease; RBAC permits only `get/update` on that exact
  Lease. All replicas and controller IDs in that namespace compete for it.
  Separate installations/namespaces are **not** a global distributed lock.

The example grants local namespaced Secret reads and owned workload writes.
Kubernetes RBAC cannot enforce the credential label or ownership labels; the
controller enforces these checks. Anyone able to edit its configuration, state,
or labeled credentials is trusted. Isolate the namespace, restrict Secret/state
writers, and apply deployment-specific egress policy. If federation uses another
namespace, move the VMScrapeConfig Role rule into a narrowly scoped Role/Binding
there instead of granting cluster-wide permissions.

## Credential contract

Create a separate, read-only BMC telemetry account through its existing owner.
Its local Secret must have label `fleet.datumapis.com/telemetry-credential: "true"`
and all five exact annotations:

| Annotation (prefix `fleet.datumapis.com/`) | Value |
| --- | --- |
| `project` | Configured Project name |
| `project-uid` | Current root Project UID |
| `device-namespace` | Device namespace |
| `device-name` | Device name |
| `device-uid` | Current Device UID |

Secret data keys are `username`, `password`, `tlsPublicKeySHA256`, and `endpoint`.
The endpoint must exactly equal `Device.spec.bmc.endpoint`, and the pin must be
the verified SHA-256 SPKI hex digest. No discovery/admin Secret is reused or
implicitly selected. Multiple matching labeled Secrets reject the Device even
if their data agrees. Missing, deleting, wrongly bound, or incomplete credentials
withdraw the worker and federation. Endpoint or physical UUID collisions across
the configured inventory reject every conflicting target.

## Durable state and lifecycle

Owned `telemetry-state-<identity hash>` ConfigMaps retain the Device identity,
sensor-ID ledger, discovered assignment, last successful discovery time, input
digest, and exact managed resource references. The key includes authority,
Project UID, and Device UID. The ledger is monotonically assigned sensor identity,
not a lease, authority epoch, or expiry. It is persisted **before workload
effects** and retained after removal so reactivation cannot silently reuse
sensor component numbers. Back up these ConfigMaps; automatic state pruning is
not implemented. The state-list bound is four times `maxTargets` and exceeding
it fails closed until the operator raises the bound or safely archives state.

Missing state with existing owned resources creates a durable quarantine before
withdrawing federation and the Deployment. It never rediscovers with an empty
ledger. Immutable Secrets remain for diagnosis. Reconciliation stays blocked
until an operator restores the original ledger/state and explicitly removes the
quarantine; do not delete quarantine as an automatic repair. A Project-UID change
is a new ledger identity, not an automatic transfer of component IDs between
Projects. Old state remains retained, but cross-Project ledger migration is not
implemented.

Every cycle reads Project identity and routed inventory. Successful ineligible
observations withdraw before any discovery. A failed list is unknown, never an
empty inventory. API errors stop new work but do not invent deletion. Previously
observed removals in other successful scopes are still processed. Discovery runs
on initial activation, changed inputs, or elapsed `refreshIntervalSeconds`, not
every poll; its last success survives restart. A transient refresh failure keeps
the unchanged prior assignment and reports reconciliation incomplete. No
assignment expiry, data-plane inventory credential, or active-generation marker
is introduced.

Replacement hashes complete rendered resources plus Device, credential values
and UID/resourceVersion, renderer configuration, and TLS Secret
UID/resourceVersion/data hashes. Old federation is deleted and observed absent,
then the old Deployment is deleted and observed absent, then its labeled Pods
must be absent before replacement. Failed deletion, stuck finalizers, Pod list
errors, and partial writes block activation. Drift repair uses the same stop-
before-start sequence rather than in-place updates. Retained references allow
restart recovery even after only part of a generation was created. Foreign or
unlabeled objects are never adopted, overwritten, or deleted.

Keep controller ID and worker/federation namespaces stable. A different controller
ID cannot take over existing state. To change namespaces or controller ID, drain
with the old configuration first and use an explicit operator-reviewed migration;
this implementation does not perform an ownership handoff.

## Limits

This is a polling controller with synthetic API lifecycle tests, not live BMC or
production Kubernetes qualification. API absence is the implemented termination
observation; it does not prove a process stopped on a partitioned node or after a
force deletion. Lease election is single-writer coordination, not external
fencing of paused processes. Losing leadership cancels requests and exits, and
does not voluntarily release the Lease before cancellation. Do not force-delete
worker Pods to bypass uncertain termination. A deployment must establish its own
node-failure fencing before claiming a stronger physical guarantee.

Deleting a VMScrapeConfig does not acknowledge that every federation consumer has
reloaded. Queued or already stored samples retain their original labels and
timestamps. There is no historical-data erasure or tenant query-authorization
implementation here. Rendered workload existence is not a hardware-readiness
claim; this controller does not publish a Device status condition.
