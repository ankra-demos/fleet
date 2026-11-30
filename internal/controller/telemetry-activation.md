# Allocation telemetry activation

`AssetRecord.ActivatedAt` is an optional private, coordinator-owned timestamp for
the current binding. Its absence means activation is unproven, including for
records written before this field existed. It is not populated by allocation,
generic installation success, public Ready status, or record import. No
production activation writer is implemented. Operator hardware collection does
not depend on this field; tenant attribution must remain disabled without it.

The eventual writer must retain the first verified handoff time once per exact
asset, binding, epoch, claim, and consumer project. A reinstall, retry, or Ready
drop must not reset it. Existing updates preserve the timestamp. Release retains
it as historical evidence, not current attribution authority: readers must also
require a committed allocation, matching bound custody, and no public Releasing
condition. Reallocation constructs a new record without an activation time.

## Missing authority gates

- Retain the admitted initial-installation reference and exact incarnation, or
  an explicit allocate-only contract, in private allocation authority. The
  current `AssetRecord` retains neither the initial-installation selection nor
  the admitted power intent; a generic first install is not sufficient.
- Correlate completed initial installation with that retained selection and
  verified installation evidence. The existing executor terminal result only
  correlates operation ID/kind and the synthetic `installed` result; it proves
  neither maintenance-agent exit nor customer handoff.
- Obtain binding-scoped evidence from the networking owner for the transition
  from isolated provisioning connectivity to customer connectivity. Existing
  network observation/revision retention alone is not this transition proof.
- Obtain provider evidence for the admitted power/boot handoff, including the
  requested Off state for blank allocations. Allocate-only requires verified
  preparation, customer network handoff, and power state, not allocation commit.
- Add a coordinator transition that validates these retained inputs and fresh
  evidence, serializes against release and binding replacement, and persists a
  write-once timestamp through optimistic concurrency. Neither a caller-supplied
  boolean nor public status can authorize this transition.

These are production integration requirements, not simulated readiness. See the
[telemetry proposal](../../docs/enhancements/hardware-telemetry/README.md#tenant-attribution)
and [machine lifecycle](../../docs/enhancements/machine-lifecycle/README.md).

Regression validation: `go test -race ./internal/controller`.
