---
name: kb-review-change
description: Independently review a KubeBlocks requirement analysis, design, implementation, or verification result. Challenge the current artifact and re-review it after corrections.
---

# Review a KubeBlocks change

Review a requirement, design, diff, or verification result. Start with the original request, [AGENTS.md](../../../AGENTS.md), the current stage, the target revision, and the exact artifact.

Keep the reviewed checkout read-only and the artifact fixed during the round. If a check writes files, ask the implementer for its raw output or run it in a separate authorized validation checkout of the same artifact.

## Check the current stage

Apply all relevant questions when a bounded change combines stages.

| Stage | Question to challenge | Common problem |
| --- | --- | --- |
| Requirement analysis | What does the user expect at the real entry point, and what evidence separates the symptom from its cause? | The report's proposed fix becomes a requirement, or the analysis uses a different release than the reported one. |
| Design | Would this design satisfy the confirmed outcome through the owning path with the least extra machinery? What supported case would defeat it? | A new abstraction compensates for an invented scenario, the change crosses an ownership boundary, or two independent problems get one design. |
| Implementation | Can every changed behavior be traced from caller to result, including the writes and waits affected by this diff? | The happy path works but an earlier gate skips it, or a local fix bypasses an owner or leaves an old path behind. |
| Verification | Which acceptance cases did the final artifact actually demonstrate? What smallest check could falsify the result? | A passing helper test bypasses the broken caller, a fixture cannot arise, or a check from an old revision is used to close the task. |

Return feedback to the stage that owns the decision. A test can reveal a wrong expectation or design assumption worth revisiting upstream.

In every implementation review and re-review, assess functional correctness and design quality separately. Even when tests pass, read the final diff against the base without relying on the history of fixes. What supported behavior would break if a new state, fallback, or coordination step were removed? Check whether a simpler fix at the source preserves that behavior, including recovery. Flag remnants of discarded designs and distinguish them from required migration paths. Explain the concrete cost or risk of excess complexity. Treat a preference for a simpler alternative alone as non-blocking.

## Select a review guide

Start with the reported path and use the guide for the affected behavior. The stage questions cover changes outside these cases.

| If the artifact changes or claims | Use |
| --- | --- |
| Caller inputs, API behavior, or change boundaries | [Review user-facing behavior and design scope](references/requirements-design.md) |
| Reconcile ordering, persisted state, side effects, or resource ownership | [Review reconciliation and resource changes](references/implementation.md) |
| Observable outcomes, test coverage, a deployed fix, or a supported upgrade | [Verify behavior on the target revision](references/verification.md) |
| Pushes, PR updates, issue links, or required CI runs | [Verify GitHub updates and CI checks](references/delivery.md) |

## Report a review decision

1. **Reconstruct the contract.** Trace the user-visible outcome from the real caller to the owner, persistence or side effect, and result. Compare the base when deciding whether a defect comes from this change. Identify requirements, deliberate choices, and assumptions that need proof.
2. **Try to disprove the candidate.** Pick a small number of plausible journeys the proposal or tests could have missed. Start with the reported path. Look at affected variants, retry or observation lag, mixed state, and target versions when the actual code makes them relevant. Seek the smallest useful example. Check the entry point and assertions before accepting what a passing result claims.
3. **Return feedback to the implementer.** For a finding, name the reachable trigger, expected and actual behavior, whether it belongs to the current scope, and the smallest useful check or correction. Link the evidence. For an unverified question, say what observation would settle it. If there is no actionable finding, record which paths and evidence you checked and any limits.
4. **Re-review the recorded change.** Given the previous finding, new artifact, and validation output, verify the correction or withdrawal from the evidence. Check for side effects along the changed path. Identify unresolved points and report the exact artifact you assessed.

End each round by saying whether the stage can advance, the artifact needs revision, or a specific observation is still needed to decide. Send unresolved choices that change the agreed product outcome and required approvals to the implementer for escalation to the user. For a stand-alone review, deliver the findings. In the development loop, send them back to the implementer.
