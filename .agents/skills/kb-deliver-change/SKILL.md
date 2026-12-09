---
name: kb-deliver-change
description: Drive an authorized KubeBlocks change through implementation, independent feedback, correction, and re-review until the requested behavior is verified.
---

# Deliver a KubeBlocks change

Read [AGENTS.md](../../../AGENTS.md). Own the work through the requested handoff. Use [kb-plan-change](../kb-plan-change/SKILL.md) to get a candidate design with the user-visible outcome, base, acceptance cases, and approval boundaries.

## Run the development stages

Move from the requirement to a design, implementation, and verification. Use the outcome of each stage as input to the next. Review consequential requirements and design assumptions before relying on them. A small fix with an established contract can bring its analysis, design, and first diff to the same review. Use the stage-specific questions in [kb-review-change](../kb-review-change/SKILL.md).

When implementation or verification contradicts an earlier assumption, return to the stage that made that decision. Update the affected design, acceptance cases, and evidence. Continue from the last valid decisions for the rest. Resolve factual questions from the issue, source, or an authorized check where possible. Follow the repository's [approval rules](../../../AGENTS.md#api-and-architecture-approvals).

When the diff affects reconcile transitions, early guards, or cleanup, use the matching [Implementation case](../kb-review-change/references/implementation.md) to trace the actual path. When an acceptance claim depends on observed progress, a test fixture, a deployed revision, or a release branch, use the matching [Verification case](../kb-review-change/references/verification.md) to decide what evidence would settle it. Give the independent reviewer the current artifact and raw evidence so they can select their own checks.

## Run a feedback round within a stage

1. **Send a candidate for review.** Start a read-only agent in a separate context with [kb-review-change](../kb-review-change/SKILL.md). Supply the stage, user request, intended base, artifact reference, constraints or approved decisions, and raw checks if available. Identify the exact diff for an uncommitted change. Leave proposed findings and the implementer's verdict out of the first brief. Keep the reviewed artifact stable while the reviewer reads it. When separate review is unavailable, make a distinct pass from the same brief and report it as self-review.
2. **Test the feedback and correct the artifact.** Use the table below to decide the next action. At implementation and verification, build the smallest complete path in the owning layer and exercise the supported entry when behavior depends on routing, persistence, or recovery. Attach each check to the acceptance case and revision it establishes. Run the repository wrappers. A passing initial check still goes to review.
3. **Return for re-review.** Send the revised artifact, the finding, and the evidence. Ask the reviewer to verify the disposition and inspect what the correction affects. Start another round when an in-scope finding remains or a required observation can still be gathered. Advance or close once the evidence supports the current stage.

Keep one short record in the task or PR with the artifact under review, each actionable finding, its disposition, and the evidence. The implementing agent owns the next action.

| Feedback | Next action |
| --- | --- |
| A reachable in-scope defect or missing acceptance case | Reproduce it or trace it through the supported entry. Fix the cause or add the missing evidence. Rerun the affected checks. |
| A finding depends on an incorrect or uncertain premise | Check the contract, caller, base, or fixture. Show evidence for withdrawing it. Resolve consequential disagreements with a discriminating check or a focused product decision. |
| A required check fails to start or gives unreliable results | Locate where execution stopped. Repair the prerequisite or retry when conditions justify it. Keep independent checks moving. |
| A different design or approval boundary is needed | Return the affected decision to [kb-plan-change](../kb-plan-change/SKILL.md). Obtain required approval before editing the gated part. Continue work that is already authorized. |
| A defect is independent of this task | Record its trigger, contract, and evidence as follow-up. |

Earlier review applies to the reviewed artifact. Renew the affected review after a substantive change to the diff, contract, or base. If another attempt gives the same result, gather evidence that can distinguish remaining explanations before changing code again.

## Close with evidence

Close when the latest artifact meets the agreed acceptance criteria, all required checks pass, and its review leaves no unresolved in-scope finding. For a blocked check or a requested earlier handoff, report the precise remaining case, what was verified, and why the loop stopped. Report which review was independent and which checks were self-review or source-based.

Review the final scope, code, and tests against the intended base. Trace each production change to the scoped outcome, including needed entry, retry, and cleanup behavior. Verify requested backports on their own bases. For authorized remote delivery, read back the requested result; for CI, monitor the required check on the intended revision through the requested completion condition. Use the [Delivery cases](../kb-review-change/references/delivery.md) when a remote result or check is in dispute. If the original symptom persists after delivery, check the deployed revision and reopen the diagnosis. Cleanup on request applies to resources owned by the task.
