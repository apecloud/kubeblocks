# Verify GitHub updates and CI checks

Use these checks for authorized GitHub changes and required CI runs. Reviewers gather read-only evidence. The implementer makes authorized changes.

## Read back the authorized remote effect

**When to use.** The task includes a push, a PR update, an issue relationship, or recovery after a partially successful remote operation.

**Check.** Compare the actual remote branch and PR head/base to the revision and branch requested. Read back the metadata or relationship the task changed. A body reference, an explicit association, and a closing reference have distinct effects. Use the one allowed by the task. Where a downstream workflow checks that relationship, inspect the actual field it consumes. If a write reports an error after making some progress, read the remote state before retrying the mutation.

**Decision.** Correct an authorized mismatch and read it back. When the remote branch is updated and the PR view is stale, report those observations separately and follow through to the agreed handoff. Resolve any required closing relationship that conflicts with the requested non-closing association before changing it.

**Example.** If a push reports a local tracking-reference error, check the remote branch before retrying. The branch can contain the expected commit while the PR still shows an older head. When the issue should stay open, verify the requested issue relationship and the issue state.

## Distinguish the required check from comparison runs

**When to use.** A required check is failing, stale, disputed, or green in a different run.

**Check.** Confirm the intended head/base and the current run, attempt, event, and job. Inspect where execution stopped and which package or case actually failed. Compare an equivalent base run or a controlled local run when it can distinguish a branch regression from an existing defect or environment interruption. A comparison may narrow the cause. Use the required attempt's actual status for the delivery decision.

**Decision.** Fix a supported regression in scope. Track a reproduced independent baseline defect separately and report the required check accurately. Retry when the evidence or the user's requested completion condition warrants it. When repeated attempts give the same symptom, use a check that can separate the remaining explanations.

**Example.** A green push run and a timed-out pull request run can share the same commit. Check the required pull request run and its latest attempt. A job and its aggregate check can report one failure. For a suspected race, compare a controlled interleaving with the passing isolated test.
