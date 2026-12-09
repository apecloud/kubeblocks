# Implementation cases

Use the matching check on current code. Start with the actual caller and follow the resources, writes, consumers, and subsequent reconcile entries.

## Show what a consumer can get wrong before adding a gate

**When to use.** A candidate adds or moves a wait, status update, observation barrier, read path, or early return.

**Check.** Trace the status producer and the consumer's decision. Show a supported sequence where the existing generation, state, or waiting checks allow the wrong result. Inspect the changed caller chain, including what can still be persisted after a return and what wakes a waiting state. For a read freshness concern, show what observes the previous write and why a normal later observation is insufficient.

**Feedback.** Send an unsupported sequencing premise back to design. If the sequence is reachable and breaks the contract, verify the smallest change through the consumer and the event that resumes progress.

**Past decisions.** The Ready publication barrier in #11027 had a test for write order. Existing generation and observation checks still protected the consumer in the cases traced, so the barrier and its test were withdrawn. A separate Available wait had a reachable storage update and Ready transition, and warranted a wake-up fix. #10425 showed a rollout-specific ordering dependency across rolling, promotion, and scale-down.

## Check what a rejected request leaves behind

**When to use.** An admission, preparation, or conflict path can reject a request after coming close to a persistent write, a side effect, or replacement of ongoing work.

**Check.** Find the first persistent or external effect. Run the applicable validation across affected targets before that effect when its inputs are already available. Verify rejection and the state or ongoing work the caller is entitled to keep. When a late check needs a prior write, identify that dependency and verify recovery from the resulting partial state.

**Feedback.** Correct the ordering when rejection comes too late. Keep the check in the owning path. Verify the preserved resources, queue, or old operation in addition to the returned error.

**Past decisions.** #10827 checked that restore validation could run before restoring credentials and verified that a rejected request preserved the target Secret. The release controller's asynchronous path needed its own dependency analysis. #10878 checked that an invalid new scale request neither aborted valid older operations nor changed the Cluster and queue.

## Follow an interruption across writes and external actions

**When to use.** A change adds state, starts a side effect, introduces a shared framework capability, or needs to recover after a partial write or a change in intent.

**Check.** Identify who writes each piece of state and what survives if the controller stops between steps. Replay at the boundary after the write or action. If intent can change there, replace the desired state before replay and check both the action that already started and the next decision. Ask whether persisted facts and existing resources can support a retry, or whether two histories become indistinguishable and need an additional persisted fact. Name the watch or requeue driving continuation.

**Feedback.** Use the existing owner and an observe-after-persist step where it preserves the contract. When a state distinction is genuinely required, show the two histories and their required outcomes, and check any approval boundary before editing.

**Past decisions.** In the InstanceSet scale-out design, reducing the requested replicas while data loads can change the next decision. An already accepted action can be queried or resolved using its recorded identity. In #11107 the Join path moved from reading the original tree root to persisting `Provisioned=true` and proceeding on a later observation, and a separate Leave result was needed when a reachable ABA sequence could confuse existing state. #10725 allowed restarting a reentrant action while keeping the controller progress needed by that workflow. In #10777, persisting Restore registration and identity before starting work closed a different interruption window.

## Check ownership through cleanup and alternate paths

**When to use.** A change affects deletion, owner references, finalizers, or a step implemented through more than one workload path.

**Check.** Identify which controller starts deletion, which controller owns each finalizer or status, and which event resumes work after a partial change. A wake-up can locate work while the write still needs ownership evidence. Where consumers have to release a binding before deletion, confirm the removal was persisted and observed through the affected path. For an Instance-backed path, follow the child's API and the watch that reports its result. Trace where reads and writes execute in a multi-cluster path. Verify loss of an owner as a distinct case when the recovery contract covers it.

**Feedback.** Bring a reachable skipped path or lost wake-up to implementation. Return to design if the proposed fix writes another owner's fields or depends on an unsupported lifecycle. Keep independent paths with different triggers or owners separate when the current behavior does not depend on them.

**Past decisions.** In #10777 a Retain test with a detached owner chain established that one allowed path could finish. Loss of the original Component mid-operation takes a distinct route. In #10970, tracing retirement and cleanup led to removing protections that had conflated OfflineInstances with Stop and PVC retention. #11027 rejected a direct Pod watch on the Instance-backed path. #11133 traced the shared and specialized ConfigMap writers. In #11174 a write conflict left the old binding in place, so cleanup waited for committed unbinding and downstream release.

## Determine what a missing resource means to this caller

**When to use.** A change handles a missing target or dependency, reports an unavailable result, or moves a watch or retry.

**Check.** Identify which object the reconciler owns, which object qualifies its result, and what can create or delete each one. Determine whether absence means the work is complete, waiting to proceed, or invalid under the supported contract. Follow how the result is reported and which observation resumes work. Check recovery after the dependency appears again when it can change independently.

**Feedback.** Remove an early return that conflates the work item with its prerequisite. Require a permanent failure only where the contract establishes one. Keep the owner and legitimate wait or recovery path visible in the test.

**Past decisions.** #11049 distinguished a missing ComponentParameter at the reconcile entry from a missing Service needed by an existing ComponentParameter. The entry could exit when the target itself was gone. #10390 checked the set of eligible ComponentDefinitions and that availability can change and recover when dependencies change.

## Compare effective workload changes before changing revision or rollout behavior

**When to use.** A change alters Pod template assembly, hashing, revision selection, a live-object patch, or the condition that replaces a workload.

**Check.** Compare the owner's published binding or the API-admitted object with what the consumer actually uses. Trace live-object defaults and mutations separately from inputs that change the desired workload. Show one edit with the intended effect and, where relevant, a routine edit or default that should preserve workload identity. Repeat across direct and Instance-backed paths when both are affected.

**Feedback.** Fix the input or comparison responsible for the incorrect revision or rollout. Keep an intended replacement tied to the changed user-visible behavior.

**Past decisions.** The Instance revision investigation #10513 checked whether each inclusion affected the actual Pod and remained stable across reconciles. The tools image in-place update investigation distinguished live-only defaults from a real image change. The heterogeneous configuration cases traced changes in mounted ConfigMap identity before deciding whether an update was restart-free.
