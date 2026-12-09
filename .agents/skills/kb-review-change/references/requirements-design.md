# Requirements and design cases

Use the matching case to decide what to ask of the current candidate. Historical outcomes show why the check matters. Establish the current behavior from the issue, supported entry points, and source.

## Specify the caller's decision before shaping the interface

**When to use.** A new CLI, addon capability, or public input makes someone choose, supply, or look up information.

**Check.** Identify the actor who makes each choice and the information available at that step. Walk through a concrete user request, the returned information, and the next action. Where adjacent actors own different steps, show a complete example for each affected actor or entry point. Use a second real example when the first one cannot expose a consequential dimension, such as a required external dependency.

**Feedback.** If the caller must know a generated name, deduce capabilities from examples, or reconstruct private controller state, return to requirements to clarify the desired interaction and to design to move the responsibility to its owner. If two supported experiences remain with different costs or outcomes, present the precise decision to the user.

**Past decisions.** The addon discovery discussion used MySQL for the first interaction and Milvus to expose required `service-ref` inputs. `list` showed where to start, `describe` followed the command, and addon authors declared capabilities explicitly. In #10946, the caller's intent was to grow a Cluster from three to five replicas using a named backup for the new replicas. Generated Instance names, PVC allocation, and data preparation were internal. Those examples call for an actual interaction, with the final interface determined by the current task.

## Compare a shared concept across real entry points

**When to use.** A proposal introduces, renames, defaults, or interprets a public field, or changes which of several sources wins.

**Check.** Discover neighboring entry points from the changed concept. Compare accepted inputs, valid defaults, precedence, and the consumers using the result. Pick a legal input where the interpretations produce different outcomes. Decide from the public contract and user intent whether the difference is deliberate. Follow the repository's [approval rules](../../../../AGENTS.md#api-and-architecture-approvals) for any public behavior change.

For a change to an addon action or a cross-component protocol, trace the actual consumers using representative existing scripts, configurations, or deployed versions when they determine behavior. Establish which integration constraints matter even if the underlying engine permits more choices. State any required migration in the design.

**Feedback.** If the contract is unclear, return to requirements. If the contract is clear and the implementation chooses the wrong source or normalizes at the wrong boundary, revise the design. An unrelated existing inconsistency can be recorded with its own entry point and evidence.

**Past decisions.** #10523 raised `serviceVersion` matching across APIs. #10695 questioned changing a duration contract to accommodate convenient seconds input. #10537/#10739 compared password precedence on ordinary and sharded paths and across releases. In the InstanceSet scale-out design, existing addon scripts constrained where Join and Leave could run even when the engine allowed a client to run elsewhere.

## Preserve the meaning of a value through the request path

**When to use.** A field can express omission, a zero or empty value, a reset, or deletion, or an older input can still provide a value.

**Check.** Identify which states the supported contract distinguishes. Follow those inputs through API decoding and defaulting, conversion or merge, and the final consumer. When editing existing data, try the smallest transitions that distinguish the meanings, such as set to empty, empty to set, and an explicit reset. Check mixed updates if handling one value could discard another. Compare the effective result on each relevant release and entry point.

**Feedback.** Return to requirements if the intended meaning of a state is unsettled. If a layer loses a distinction required by the contract, identify where it is lost and make the acceptance check assert the effective result through the supported entry. Apply API approval when changing the public meaning.

**Past decisions.** #11151 separated empty parameter values, `null`, and deleting a key, and checked mixed values and older releases. #11076 raised whether an explicit network setting, including `false`, could fall back to an older annotation or lose its DNS policy. #11074 needed real API round trips to distinguish a persisted update from legacy Set-only history. Each task defined the behavior for the states it actually supported.

## Check what a simple update changes for an existing caller

**When to use.** A design shares, deduplicates, or relocates resources as values change, or moves the behavior of an existing caller during a refactor.

**Check.** Compare the base and proposed behavior for the affected caller. If resources can switch with ordinary changes, follow a supported create, update, and return to the original values through the actual owner. Inspect any references that change and what consumers do with them. Include the completion and progress the caller observes when a shared execution path moves.

**Feedback.** Return to design if a storage optimization or convenience adds an unrequested behavior change. Keep a claim about restart, migration, or reload tied to the current consumer path.

**Past decisions.** In heterogeneous configuration, content-based deduplication could move a Pod's volume reference from shared to dedicated and back, turning a content update into a restart. The design moved to explicitly chosen scopes. During the Ops refactor, comparing progress and completion with the old path exposed user-visible differences in what appeared to be an internal move. #10959 separately asked whether ordinary workload changes were needed for Stop recovery or belonged to an independent fix.

## Split by independently observable outcomes

**When to use.** A proposal combines an existing defect with new behavior, or several dependent changes form one user journey.

**Check.** Write the observable outcome, supported trigger, and minimum evidence for each part. Identify which earlier result is a real prerequisite. Use the integration path to verify the handoff when each part's individual check would miss a transition between them. Determine compatibility from the release boundary and supported target versions.

**Feedback.** Move an independent defect to its own work item. Keep any entry, retry, or cleanup steps that are necessary to complete the current outcome.

**Past decisions.** #10959 treated the original InstanceSet Stop defect as a separate fix and used its corrected behavior as the comparison for new Instance Stop/resume. In #10725, an integration run of batch remove, deletion, and the next snapshot exposed a gap that isolated action and deletion checks missed. The Restore work in #10777 used ordered, independently verifiable dependencies.
