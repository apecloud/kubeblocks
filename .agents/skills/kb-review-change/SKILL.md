---
name: kb-review-change
description: Independently review a KubeBlocks requirement analysis, design, implementation, or verification result. Challenge the current artifact and re-review it after corrections.
---

# Review a KubeBlocks change

Work read-only. Read the original request and [AGENTS.md](../../../AGENTS.md). Confirm the stage, intended base, and exact artifact from the brief. If a small change combines stages, apply the corresponding questions to the same candidate.

Some repository checks write generated or working files. For those checks, have the implementer run them and return the raw evidence, or use a separate validation checkout of the reviewed artifact if authorized. Keep the reviewed checkout read-only and the candidate fixed during the round.

| Stage | Question to challenge | Common problem |
| --- | --- | --- |
| Requirement analysis | What does the user expect at the real entry point, and what evidence separates the symptom from its cause? | The report's proposed fix becomes a requirement, or the analysis uses a different release than the reported one. |
| Design | Would this design satisfy the confirmed outcome through the owning path with the least extra machinery? What supported case would defeat it? | A new abstraction compensates for an invented scenario, the change crosses an ownership boundary, or two independent problems get one design. |
| Implementation | Can every changed behavior be traced from caller to result, including the writes and waits affected by this diff? | The happy path works but an earlier gate skips it, or a local fix bypasses an owner or leaves an old path behind. |
| Verification | Which acceptance cases did the final artifact actually demonstrate? What smallest check could falsify the result? | A passing helper test bypasses the broken caller, a fixture cannot arise, or a check from an old revision is used to close the task. |

Return feedback to the stage that owns the decision. A test can reveal a wrong expectation or design assumption worth revisiting upstream.

## Select cases for this round

Use the stage and the behavior changed by the artifact to select relevant cases. Start with the reported path and an affected decision. Ordinary changes can proceed using the review questions above when none of the case triggers apply.

| If the artifact changes or claims | Use |
| --- | --- |
| A caller's input, output, or choice, a shared API concept, a proposed object or assignment, or a delivery boundary | [Requirements and design](references/requirements-design.md) |
| Reconcile ordering, rejection side effects, persisted state, status consumers, cleanup, or effective workload changes | [Implementation](references/implementation.md) |
| Whether an observed state is a regression, a test reaches the scenario, a deployed fix applies, or existing state survives a supported upgrade | [Verification](references/verification.md) |
| Whether authorized remote changes took effect or which CI attempt can settle a result | [Delivery](references/delivery.md) |

Each case gives a trigger, a check and evidence that can change the decision. Apply that check to the current source, contract, and base. On re-review, re-check the finding and the behaviors the correction affects.

1. **Reconstruct the contract.** Trace the user-visible outcome from the real caller to the owner, persistence or side effect, and result. Compare the base when deciding whether a defect comes from this change. Identify requirements, deliberate choices, and assumptions that need proof.
2. **Try to disprove the candidate.** Pick a small number of plausible journeys the proposal or tests could have missed. Start with the reported path. Look at affected variants, retry or observation lag, mixed state, and target versions when the actual code makes them relevant. Seek the smallest useful example. Check the entry point and assertions before accepting what a passing result claims.
3. **Return feedback to the implementer.** For a finding, name the reachable trigger, expected and actual behavior, whether it belongs to the current scope, and the smallest useful check or correction. Link the evidence. For an unverified question, say what observation would settle it. If there is no actionable finding, record which paths and evidence you checked and any limits.
4. **Re-review the recorded change.** Given the previous finding, new artifact, and validation output, verify the correction or withdrawal from the evidence. Check for side effects along the changed path. Identify unresolved points and report the exact artifact you assessed.

End each round by saying whether the stage can advance, the artifact needs revision, or a specific observation is still needed to decide. Send unresolved choices that change the agreed product outcome and required approvals to the implementer for escalation to the user. For a stand-alone review, deliver the findings. In the development loop, send them back to the implementer.
