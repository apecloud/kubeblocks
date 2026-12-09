# Delivery cases

Use these cases when the user requests remote delivery or asks about CI. Reviewers use read-only observations. The implementer carries out authorized changes.

## Read back the authorized remote effect

**When to use.** The task includes a push, a PR update, an issue relationship, or recovery after a partially successful remote operation.

**Check.** Compare the actual remote branch and PR head/base to the revision and branch requested. Read back the metadata or relationship the task changed. A body reference, an explicit association, and a closing reference have distinct effects. Use the one allowed by the task. Where a downstream workflow checks that relationship, inspect the actual field it consumes. If a write reports an error after making some progress, read the remote state before retrying the mutation.

**Feedback.** Correct an authorized mismatch and read it back. When the remote branch is updated and the PR view is stale, report those observations separately and follow through to the agreed handoff. Resolve any required closing relationship that conflicts with the requested non-closing association before changing it.

**Past decisions.** #11049 had a description reference while the requested issue association was still missing. The scoped API change #11128 explicitly needed an association that would leave the originating issue open. In #11023 the remote ref and CI already showed the new commit while the PR API still showed the old head.

## Distinguish the required check from comparison runs

**When to use.** A required check is failing, stale, disputed, or green in a different run.

**Check.** Confirm the intended head/base and the current run, attempt, event, and job. Inspect where execution stopped and which package or case actually failed. Compare an equivalent base run or a controlled local run when it can distinguish a branch regression from an existing defect or environment interruption. A comparison may narrow the cause. Use the required attempt's actual status for the delivery decision.

**Feedback.** Fix a supported regression in scope. Track a reproduced independent baseline defect separately and report the required check accurately. Retry when the evidence or the user's requested completion condition warrants it. When repeated attempts give the same symptom, use a check that can separate the remaining explanations.

**Past decisions.** In #11172 a green push run on the same SHA coexisted with failures and timeouts in the PR test. In #10904 a solo test passed, but a controlled interleaving exposed an existing lost-update race. In #10787, a failing job and its aggregate check reported the same underlying failure.
