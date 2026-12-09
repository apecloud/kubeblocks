# Review reconciliation and resource changes

Start at the caller. Follow the writes, their consumers, and the events that resume reconciliation.

## Show what a consumer can get wrong before adding a gate

**When to use.** A candidate adds or moves a wait, status update, observation barrier, read path, or early return.

**Check.** Trace the status producer and the consumer's decision. Show a supported sequence where the existing generation, state, or waiting checks allow the wrong result. Inspect the changed caller chain, including what can still be persisted after a return and what wakes a waiting state. For a read freshness concern, show what observes the previous write and why a normal later observation is insufficient.

**Decision.** Send an unsupported sequencing premise back to design. If the sequence is reachable and breaks the contract, verify the smallest change through the consumer and the event that resumes progress.

**Example.** For a proposed Ready publication barrier, trace which consumers already check generation and observed state. Add a wait or wake-up only when a reachable sequence still fails the contract. For a storage update followed by a Ready transition, verify which event resumes an Available wait.

## Check what a rejected request leaves behind

**When to use.** An admission, preparation, or conflict path can reject a request after coming close to a persistent write, a side effect, or replacement of ongoing work.

**Check.** Find the first persistent or external effect. Run the applicable validation across affected targets before that effect when its inputs are already available. Verify rejection and the state or ongoing work the caller is entitled to keep. When a late check needs a prior write, identify that dependency and verify recovery from the resulting partial state.

**Decision.** Correct the ordering when rejection comes too late. Keep the check in the owning path. Verify the preserved resources, queue, or old operation in addition to the returned error.

**Example.** When Restore can validate the request before writing credentials, check that an invalid request leaves the target Secret intact. When a scale request can supersede an active operation, verify that rejection leaves the old operation, Cluster state, and queue intact.

## Follow an interruption across writes and external actions

**When to use.** A change adds state, starts a side effect, introduces a shared framework capability, or needs to recover after a partial write or a change in intent.

**Check.** Identify who writes each piece of state and what survives if the controller stops between steps. Replay at the boundary after the write or action. If intent can change there, replace the desired state before replay and check both the action that already started and the next decision. Ask whether persisted facts and existing resources can support a retry, or whether two histories become indistinguishable and need an additional persisted fact. Name the watch or requeue driving continuation.

**Decision.** Use the existing owner and an observe-after-persist step where it preserves the contract. When a state distinction is genuinely required, show the two histories and their required outcomes, and check any approval boundary before editing.

**Example.** During scale-out, reduce the desired replicas while a data load is in flight. After restart, verify that the controller handles the accepted action by its saved identity and recomputes whether to join the member. A later reconcile can use a persisted `Provisioned` result without carrying an earlier controller plan.

## Check ownership through cleanup and alternate paths

**When to use.** A change affects deletion, owner references, finalizers, or a step implemented through more than one workload path.

**Check.** Identify which controller starts deletion, which controller owns each finalizer or status, and which event resumes work after a partial change. A wake-up can locate work while the write still needs ownership evidence. Where consumers have to release a binding before deletion, confirm the removal was persisted and observed through the affected path. For an Instance-backed path, follow the child's API and the watch that reports its result. Trace where reads and writes execute in a multi-cluster path. Verify loss of an owner as a distinct case when the recovery contract covers it.

**Decision.** Bring a reachable skipped path or lost wake-up to implementation. Return to design if the proposed fix writes another owner's fields or depends on an unsupported lifecycle. Keep independent paths with different triggers or owners separate when the current behavior does not depend on them.

**Example.** For an Instance-backed workload, trace Pod state through Instance status and check which child event triggers the parent. For a bound ConfigMap, keep the object until the owner commits the unbind and consumers release the reference. Test owner disappearance separately if the contract permits it.

## Determine what a missing resource means to this caller

**When to use.** A change handles a missing target or dependency, reports an unavailable result, or moves a watch or retry.

**Check.** Identify which object the reconciler owns, which object qualifies its result, and what can create or delete each one. Determine whether absence means the work is complete, waiting to proceed, or invalid under the supported contract. Follow how the result is reported and which observation resumes work. Check recovery after the dependency appears again when it can change independently.

**Decision.** Remove an early return that conflates the work item with its prerequisite. Require a permanent failure only where the contract establishes one. Keep the owner and legitimate wait or recovery path visible in the test.

**Example.** A missing ComponentParameter at the reconcile entry can finish the work. If an existing ComponentParameter depends on a missing Service, check how reconciliation waits and resumes after the Service appears. For a separate change in a required ComponentDefinition, verify that availability reflects the current dependency.

## Compare effective workload changes before changing revision or rollout behavior

**When to use.** A change alters Pod template assembly, hashing, revision selection, a live-object patch, or the condition that replaces a workload.

**Check.** Compare the owner's published binding or the API-admitted object with what the consumer actually uses. Trace live-object defaults and mutations separately from inputs that change the desired workload. Show one edit with the intended effect and, where relevant, a routine edit or default that should preserve workload identity. Repeat across direct and Instance-backed paths when both are affected.

**Decision.** Fix the input or comparison responsible for the incorrect revision or rollout. Keep an intended replacement tied to the changed user-visible behavior.

**Example.** When comparing live Pods with a new template, check whether a defaulted field changes the actual Pod configuration or only the comparison. An actual image or mounted ConfigMap change may require a new revision. Verify the consumer and expected rollout before changing revision inputs.
