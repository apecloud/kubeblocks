# AGENTS.md

## Workspace and scope

- Make all edits in a separate Git worktree on an independent branch. Use `bugfix/` for fixes, `feature/` for features, and `support/` for other changes. Read-only research and review can use the current checkout.
- Identify the target base, supported entry path, and expected user-visible behavior before changing code. For an incident, verify the relevant deployed versions and configuration when they affect the diagnosis. For a regression, show what works on the base and what fails on the proposed revision. For an existing defect, identify the violated contract and reachable trigger.
- Give each PR one independently verifiable problem. Include the entry, retry, and cleanup changes it needs. Account for every changed production line against that problem. Keep independent findings in separate tracking items with evidence. Include a related fix only when it blocks the agreed outcome or the current change introduces it.
- Reuse existing owners, interfaces, and lifecycle steps. Get the smallest complete path working before optimizing. Add state, resources, transactions, or abstractions when a demonstrated requirement calls for them.
- Evaluate compatibility separately against released versions, enabled features, and supported upgrade paths or an explicit migration. Verify affected branches against their own base. Drop compatibility for abandoned intermediate designs in the same unmerged PR.

## Development workflow

| Task | Skill |
| --- | --- |
| Define the requirement, design, and acceptance criteria | [kb-plan-change](.agents/skills/kb-plan-change/SKILL.md) |
| Implement and verify an authorized change | [kb-deliver-change](.agents/skills/kb-deliver-change/SKILL.md) |
| Independently review a requirement, design, diff, or verification result | [kb-review-change](.agents/skills/kb-review-change/SKILL.md) |

- For an end-to-end change, the implementer owns the worktree and initiates review at the relevant stages. Use a separate reviewer context when available. A focused fix can combine early stages in one review.
- Resolve in-scope feedback using evidence and submit the revised artifact for re-review. If evidence invalidates an earlier decision, revisit that decision and retain evidence that still applies.
- Ask the user for unresolved product decisions and required approvals. Continue independent work while a decision is pending.
- Close when the final artifact meets its acceptance criteria, required checks pass, and current review has no unresolved in-scope findings. Record the review mode and any incomplete verification at handoff.

## API and architecture approvals

- Obtain explicit user approval before editing anything API-related. Present the exact scope and proposed design or diff, including the before-and-after behavior and any supported migration. The gate covers definitions, fields, types, defaults, validation, status semantics, serialization, public annotations, compatibility behavior, API comments, API documentation, generated CRDs, and generated clients. It applies to comment-only and punctuation edits, reuse of existing fields, bug fixes, and synchronization of generated artifacts.
- Obtain explicit user approval before changing a shared reconciliation framework such as the transformer framework or `kubebuilderx`, adding a transformer or reconciler, or introducing an annotation or label, including an internal key. Identify its owner and lifecycle and explain why existing mechanisms cannot satisfy the requirement. Public contracts also require API approval.
- Apply approval to the agreed scope. General authorization to investigate, fix, refactor, or open a PR does not satisfy either gate. If a design iteration changes the approved scope, present the revised part before editing it. Continue independent work while approval is pending.

## Contracts and ownership

- Use the owning subsystem's public API. Keep private names, encodings, condition messages, and planning logic inside their owner. Check how adjacent APIs and public entry points express the same concept. Share the contract where the intent is shared and explain any deliberate differences. If a required capability is missing, propose the smallest owner API that expresses the user's intent.
- Keep dependencies one-way. Parameters and DataProtection may depend on Apps and Workloads. Ops may depend on Parameters, DataProtection, Apps, and Workloads. Reverse dependencies are prohibited, including through shared packages. Depend on owner APIs and keep controller implementations private.
- Keep workload reconciliation in the order `Cluster -> Component -> InstanceSet`. Cluster uses the Component API for workload intent and status. Component uses the InstanceSet API. Cluster cannot read, watch, or modify InstanceSets, Instances, Pods, or PVCs. Component cannot read, watch, or modify Instances, Pods, or PVCs. The direct workload path lets InstanceSet manage Pods and PVCs. On the Instance-backed path, InstanceSet uses the Instance API and leaves Pod and PVC access to Instance reconciliation.
- Keep multi-cluster placement, request routing, and remote workload decisions at the InstanceSet layer.
- Define who owns each resource, field, and transition. Distinguish desired state, observed state, progress, and terminal results. Treat `ObservedGeneration` as an observation marker. Check completion and consistency against the domain contract. Preserve other writers' updates and re-evaluate after a write conflict when the decision depends on current state.

## Reconciliation and tests

- Reconcile current intent against observed resources. Resume from persisted state and existing resources after partial writes, retries, or restarts. Keep side effects, deletion, and finalizer cleanup idempotent. Give every nonterminal wait a relevant watch or requeue.
- Recompute pending controller decisions from current desired and observed state on each reconcile. Use persisted identity, execution, and outcome records to recover work already started. Check those records against current intent and object identity before taking another action.
- Allow cross-object observation lag. Trace ordering and dependencies before changing caching behavior. A cache bypass requires evidence of a read freshness requirement. An uncached read still observes each object separately.
- Trace the full execution chain when changing errors, requeues, DAG execution, finalizers, or status. Verify what callers commit, what may already have persisted, and what resumes the work.
- Test through the supported entry path and assert observable outcomes from reachable states. Use helper tests for their own contracts. Derive regression expectations from the supported workflow and verify against the base when that comparison matters. Keep speculative findings out of change scope and test fixtures.
- Map the requested outcomes and relevant behavior that must be preserved to evidence on the final revision. Select representative reachable cases through the affected entry points. Cover a workload path, version, configuration, or recovery boundary separately when it changes the expected outcome or exercises a distinct implementation affected by the change. Reuse existing tests where they provide that evidence. Use numeric coverage targets only when the task sets one.
- Follow existing test conventions. Retire tests of superseded designs and preserve valid regression assertions.
- Inspect the full final diff against the intended base. Clean up obsolete code, tests, API artifacts, comments, and PR text from earlier iterations. Run verification on the revision under review after substantive edits, integration, or base changes.
- Preserve the PR's current draft or ready state unless the user authorizes changing it.

## Commands and permissions

Use the wrappers from this repository's [scripts directory](scripts/) or the host's configured trusted wrapper location. Set the execution tool's working directory to the target worktree.

| Operation | Wrapper | Arguments |
| --- | --- | --- |
| Go tests | [codex-go-test.sh](scripts/codex-go-test.sh) | `[--log /tmp/task-tests.log] [go test args...]` |
| Full lint | [codex-go-lint.sh](scripts/codex-go-lint.sh) or [codex-make.sh](scripts/codex-make.sh) | `[--log /tmp/task-lint.log]` for the lint wrapper, or `[--log /tmp/task-lint.log] lint` for the make wrapper |
| Supported make targets | [codex-make.sh](scripts/codex-make.sh) | `[--log /tmp/task-make.log] <target>...` |
| Push an authorized branch | [codex-safe-git.sh](scripts/codex-safe-git.sh) | `push [branch]` |
| Cherry-pick and state transitions | [codex-safe-git.sh](scripts/codex-safe-git.sh) | `cherry-pick <commit>...` or `cherry-pick --continue\|--skip\|--abort\|--quit` |

- Invoke the resolved absolute wrapper path directly. Put `--log` before arguments or targets and use a task-specific path under `/tmp`. The wrapper captures output and preserves the exit status. Avoid shell nesting, pipes, or redirections around these commands.
- The Go wrapper uses a stable, per-user Go cache by default and respects `GOCACHE`. Set `KUBEBUILDER_ASSETS` to the installed envtest binaries when the suite needs them and they are outside envtest's default location. Run the full `make lint` target through a wrapper. Check the make wrapper's `--help` for supported targets.
- Use the Git wrapper for all pushes and cherry-picks. The wrapper allows branch prefixes `bugfix`, `feature`, and `support` and rejects `main` and `release` prefixes. Ask the user if a protected push or a cherry-pick option rejected by the wrapper is required. [codex-safe-push.sh](scripts/codex-safe-push.sh) is a push alias.
- Try supported commands under the normal sandbox. When execution needs escalation, request the narrowest applicable approval for the actual command. [codex-permissions.sh](scripts/codex-permissions.sh) can print a reviewable proposal for common actions. Treat execution permission, approval of a design, and authorization to update remote branches or PRs as separate decisions.
