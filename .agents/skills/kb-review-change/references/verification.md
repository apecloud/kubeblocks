# Verification cases

Select the case that can distinguish a real defect, intended behavior, an unreliable check, or an unmet acceptance criterion. Review the exact revision reported in the evidence.

## Explain the observed progress, wait, or fast completion

**When to use.** A test or finding infers success from progress, treats waiting as failure, requires an intermediate phase to be observable, or relies on a base/head result to call a regression.

**Check.** Find the progress producer, the success or failure predicate, and their respective scope. Check what may legitimately still be pending or skipped between observations. Compare the real entry on the intended base when relevant. A difference needs a violated user-facing contract before it is called a regression.

**Feedback.** Keep an asserted phase only if the caller is entitled to observe it. Where the contract allows multiple sequences, assert the required terminal outcome or invariant. If the contract itself is unsettled, return to requirements.

**Past decisions.** In #10908 selected-template progress could show `1/1` while the Component health check legitimately kept the operation waiting. That finding was withdrawn. In #10959 an Instance still deleting counted toward the lifecycle budget. In #11033 Restart could reach success before a test observed Running. Each conclusion came from its operation's own contract.

## Verify the path the test claims to cover

**When to use.** A helper test, fixture, transient observation, or environment-limited run is the main evidence for recovery or a user outcome.

**Check.** Reconstruct how the fixture arises from the real entry. Name the routing, persistence, reconciliation, or fallback behavior that would be bypassed by a smaller harness. When relevant, use one example that fails on the old behavior and identifies the earliest violated expectation. Attribute setup failure, test execution failure, compilation, and reproduced behavior separately. Recheck assertions against the final design after changes.

**Feedback.** Ask for a reachable case or narrow the claim. Keep required behavior evidence pending when the environment prevented it from running. Retire a fixture or case that exists solely to protect a discarded approach.

**Past decisions.** Restore #10777 had a protection test that bypassed its claimed entry and a stale case that still exercised an earlier approach after a rename. Envtest problems in #10787, #10726, and #10742 prevented some behavior runs. A successful compile or alternative internal test did not automatically settle the requested path.

## Verify the actual deployment or target branch

**When to use.** A merged fix still fails in the field, or a fix is being assessed for a release branch.

**Check.** For a live report, establish the operator image or version, relevant CRD and addon version, and where the objects are observed. Ask for the smallest example that distinguishes competing paths. For a backport, establish whether the capability and required dependencies exist on the target base. Verify the target entry there, including variants that the branch really supports. Keep the Git application result separate from behavior evidence.

**Feedback.** Reopen diagnosis when the running revision or observed path invalidates the original conclusion. Keep missing deployment facts explicit. Explain an inapplicable backport or test behavior on the actual target revision before claiming it works there.

**Past decisions.** PVC labels #10588 and the Instance revision issue #10513 returned to deployed facts when symptoms remained. In #10484, checking the actual 1.1 branch revealed an Instance path absent from the initial assessment. In #10922, differing release mechanisms changed what an equivalent fix needed.

## Verify an upgrade from existing state

**When to use.** A supported upgrade changes interpretation of stored configuration, objects, or still-running workloads, or the proposed release changes which existing installations can enable a feature.

**Check.** Start from the stored state or running workload produced by the relevant released version. Trace migration and the first reconcile by the upgraded owner. Where a later restart or unrelated update can trigger the change, include that trigger. Confirm which values, bindings, and user-observable behavior must survive. For an install or enable gate, exercise the gate the caller actually uses at affected stable and prerelease version boundaries.

**Feedback.** Return to compatibility design if a supported state is lost or a gate admits an unsupported version. Keep a necessary migration scoped to its supported versions, and record any deferred migration and the acceptance claim it leaves open.

**Past decisions.** #10469 distinguished old CRD metadata from live objects that still require conversion. #10350 traced requests from a new agent to an already-running old config-manager sidecar. The Parameters upgrade investigation #11164 identified overrides saved only in `configFileParams` that a first ordinary reconcile could clear. Addon installation reviews found that a valid chart render alone did not exercise the Addon controller's version gate. An already correct gate did not require a source edit.
