# Review user-facing behavior and design scope

Use these checks to define what callers can do and what a change needs to cover. Establish current behavior from the issue, supported entry points, and source.

## Specify the caller's decision before shaping the interface

**When to use.** A new CLI, addon capability, or public input makes someone choose, supply, or look up information.

**Check.** Identify the actor who makes each choice and the information available at that step. Walk through a concrete user request, the returned information, and the next action. Where adjacent actors own different steps, show a complete example for each affected actor or entry point. Use a second real example when the first one cannot expose a consequential dimension, such as a required external dependency.

**Decision.** If the caller must know a generated name, deduce capabilities from examples, or reconstruct private controller state, return to requirements to clarify the desired interaction and to design to move the responsibility to its owner. If two supported experiences remain with different costs or outcomes, present the precise decision to the user.

**Example.** For addon discovery, check that the caller can find supported capabilities and any required `service-ref` inputs. For a request to grow a Cluster from three to five replicas using a named backup, the caller supplies the desired size and backup. Instance naming and PVC allocation stay with their controller.

## Compare a shared concept across real entry points

**When to use.** A proposal introduces, renames, defaults, or interprets a public field, or changes which of several sources wins.

**Check.** Discover neighboring entry points from the changed concept. Compare accepted inputs, valid defaults, precedence, and the consumers using the result. Pick a legal input where the interpretations produce different outcomes. Decide from the public contract and user intent whether the difference is deliberate. Follow the repository's [approval rules](../../../../AGENTS.md#api-and-architecture-approvals) for any public behavior change.

For a change to an addon action or a cross-component protocol, trace the actual consumers using representative existing scripts, configurations, or deployed versions when they determine behavior. Establish which integration constraints matter even if the underlying engine permits more choices. State any required migration in the design.

**Decision.** If the contract is unclear, return to requirements. If the contract is clear and the implementation chooses the wrong source or normalizes at the wrong boundary, revise the design. An unrelated existing inconsistency can be recorded with its own entry point and evidence.

**Example.** Use the same `serviceVersion` input to compare relevant API entry points. Check duration units and password source precedence where the change touches those contracts. When moving Join or Leave, check which execution location existing addon scripts require.

## Preserve the meaning of a value through the request path

**When to use.** A field can express omission, a zero or empty value, a reset, or deletion, or an older input can still provide a value.

**Check.** Identify which states the supported contract distinguishes. Follow those inputs through API decoding and defaulting, conversion or merge, and the final consumer. When editing existing data, try the smallest transitions that distinguish the meanings, such as set to empty, empty to set, and an explicit reset. Check mixed updates if handling one value could discard another. Compare the effective result on each relevant release and entry point.

**Decision.** Return to requirements if the intended meaning of a state is unsettled. If a layer loses a distinction required by the contract, identify where it is lost and make the acceptance check assert the effective result through the supported entry. Apply API approval when changing the public meaning.

**Example.** Use a batch with an omitted key, an explicitly empty parameter, and a valid replacement. Test `null` or deletion separately when the API distinguishes them. For a network setting, check how an explicit `false` interacts with a legacy annotation and verify the effective DNS policy after the API round trip.

## Check what a simple update changes for an existing caller

**When to use.** A design shares, deduplicates, or relocates resources as values change, or moves the behavior of an existing caller during a refactor.

**Check.** Compare the base and proposed behavior for the affected caller. If resources can switch with ordinary changes, follow a supported create, update, and return to the original values through the actual owner. Inspect any references that change and what consumers do with them. Include the completion and progress the caller observes when a shared execution path moves.

**Decision.** Return to design if a storage optimization or convenience adds an unrequested behavior change. Keep a claim about restart, migration, or reload tied to the current consumer path.

**Example.** If a per-template config update changes the mounted ConfigMap from shared to dedicated, check whether the Pod restarts. Change the value back to exercise the reverse transition. For an Ops refactor, compare progress and completion for the same request on the base and the proposed revision.

## Split by independently observable outcomes

**When to use.** A proposal combines an existing defect with new behavior, or several dependent changes form one user journey.

**Check.** Write the observable outcome, supported trigger, and minimum evidence for each part. Identify which earlier result is a real prerequisite. Use the integration path to verify the handoff when each part's individual check would miss a transition between them. Determine compatibility from the release boundary and supported target versions.

**Decision.** Move an independent defect to its own work item. Keep any entry, retry, or cleanup steps that are necessary to complete the current outcome.

**Example.** An existing defect in the direct workload Stop path can be fixed separately from adding Stop and resume to the Instance-backed path. For dependent changes, verify the handoff as well as each part. A batch removal test can follow the action through deletion and then check the next membership snapshot.
