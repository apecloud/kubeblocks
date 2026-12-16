---
name: kb-plan-change
description: Plan a KubeBlocks fix, feature, or refactor. Establish the user-visible contract, define acceptance coverage, assess compatibility, and split broad work into independently verifiable PRs.
---

# Plan a KubeBlocks change

Start with the request, target revision, and repository [AGENTS.md](../../../AGENTS.md). Produce a design with the expected user-visible outcome, acceptance cases, and any approval required. For a bounded fix with an established contract, keep the diagnosis and acceptance criteria short.

## Analyze the requirement

1. **Establish the current behavior.** Resolve the issue, target revision, and workflow. For a reported incident, establish which operator, API or CRD, addon, and cluster configuration are relevant. When the available evidence leaves competing explanations, request the smallest useful observations before drawing a conclusion. Use the base's implementation and the actual caller. Trace input, owner, state writers, wait or retry, and observable result. For a defect, show a reproduction or a code-backed sequence from a supported entry. Distinguish confirmed defects, regressions, deliberate changes, and fixture or environment problems.
2. **Explain the outcome in the user's terms.** State what the user supplies, what the system owns, what happens, and when it succeeds, waits, or fails. When useful, give one concrete input and before-and-after result. Look up the same concept in adjacent APIs and callers. Verify that shared meaning, defaults, and precedence agree, and explain any deliberate differences. Keep generated names, resource placement, and planning with their owners.

Record the problem, expected outcome, and open product decisions. Revise the requirement before choosing a fix if feedback changes the meaning of success or the supported workflow.

For changes to user-facing inputs or outputs, use the applicable [Requirements and design case](../kb-review-change/references/requirements-design.md) to choose a concrete caller interaction or a legal input that distinguishes the options. Carry the result and its open assumptions into the candidate.

When moving an existing workflow or changing a shared path, compare the observable result on the base and in the proposal for each materially affected caller. Mark intended differences and behavior to preserve. Use that comparison as input to design review and acceptance.

## Define the design and acceptance criteria

3. **Start with the smallest complete design.** Pick the path that demonstrates the requested outcome through the real entry point. Include recovery required by that path. Where support for a scenario is unsettled, resolve the user-visible behavior before designing its recovery. Add a second design option when it changes cost, behavior, or ownership in a way the user needs to decide. Identify which changes require approval and show the exact proposal before editing them.
4. **Check compatibility as a separate question.** Identify released behaviors, enabled features, and supported upgrades. Check each affected base for feature availability and behavior. When an upgrade changes how stored state or running workloads are interpreted, use the [upgrade case](../kb-review-change/references/verification.md#verify-an-upgrade-from-existing-state). Record the migration or backport decision when relevant. Treat a mechanical cherry-pick result and semantic equivalence as separate evidence.
5. **Set acceptance coverage.** Map each requested outcome and relevant behavior to preserve to a reachable case, an observable result, and the evidence that would show it. Use a brief checklist in the current task. Start with the reported trigger or primary use case. Add cases for distinct affected paths or outcomes, such as direct Pod and Instance paths, a changed default, or retry after a write. Keep a dimension only when you can name the affected caller, state, or contract. Prefer an existing test or a suitable source-backed check when it answers the question. State assumptions that would change the plan.
6. **Define PR boundaries.** For each PR, write one problem, its acceptance cases, affected owner, and base or predecessor. A dependency can justify a stacked PR with an explicit base. Identify any combined behavior that will need verification after integration. Capture independent discoveries with their own trigger and contract.

Use the delivery boundary case in [Requirements and design](../kb-review-change/references/requirements-design.md) when multiple changes share an integration path. If the proposed design changes controller state, waits, or cleanup, use the applicable [Implementation case](../kb-review-change/references/implementation.md) to check the transition and its consumer before choosing a mechanism.

## Hand off the design

For an implementation request, pass the design, target revision, approval status, and acceptance criteria to [kb-deliver-change](../kb-deliver-change/SKILL.md). Revisit a design decision if implementation or verification invalidates it. For an analysis-only request, present the evidence and recommendation at the requested boundary.
