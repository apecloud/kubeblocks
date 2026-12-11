# Verify behavior on the target revision

Use these checks to establish what the final revision demonstrates. Compare the observed behavior with the contract at the actual entry point.

## Explain the observed progress, wait, or fast completion

**When to use.** A test or finding infers success from progress, treats waiting as failure, requires an intermediate phase to be observable, or relies on a base/head result to call a regression.

**Check.** Find the progress producer, the success or failure predicate, and their respective scope. Check what may legitimately still be pending or skipped between observations. Compare the real entry on the intended base when relevant. A difference needs a violated user-facing contract before it is called a regression.

**Decision.** Keep an asserted phase only if the caller is entitled to observe it. Where the contract allows multiple sequences, assert the required terminal outcome or invariant. If the contract itself is unsettled, return to requirements.

**Example.** A template's progress can reach `1/1` while the operation waits for the Component to be healthy. A deleting Instance can still count toward a lifecycle budget. Assert the terminal result when Restart is allowed to complete before a caller observes Running.

## Verify the path the test claims to cover

**When to use.** A helper test, fixture, transient observation, or environment-limited run is the main evidence for recovery or a user outcome.

**Check.** Reconstruct how the fixture arises from the real entry. Name the routing, persistence, reconciliation, or fallback behavior that would be bypassed by a smaller harness. When relevant, use one example that fails on the old behavior and identifies the earliest violated expectation. Attribute setup failure, test execution failure, compilation, and reproduced behavior separately. Recheck assertions against the final design after changes.

**Decision.** Ask for a reachable case or narrow the claim. Keep required behavior evidence pending when the environment prevented it from running. Retire a fixture or case that exists solely to protect a discarded approach.

**Example.** A Restore test that calls the protection helper covers the helper. To verify the controller route, drive the supported Restore entry and observe the protection taking effect. If envtest fails to start, keep that behavior check pending.

## Verify the actual deployment or target branch

**When to use.** A merged fix still fails in the field, or a fix is being assessed for a release branch.

**Check.** For a live report, establish the operator image or version, relevant CRD and addon version, and where the objects are observed. Ask for the smallest example that distinguishes competing paths. For a backport, establish whether the capability and required dependencies exist on the target base. Verify the target entry there, including variants that the branch really supports. Keep the Git application result separate from behavior evidence.

**Decision.** Reopen diagnosis when the running revision or observed path invalidates the original conclusion. Keep missing deployment facts explicit. Explain an inapplicable backport or test behavior on the actual target revision before claiming it works there.

**Example.** If a deployed workload still lacks a PVC label after a fix, confirm the running operator revision and the workload path. For a backport, verify which paths the target release supports before applying the same test or patch.

## Verify an upgrade from existing state

**When to use.** A supported upgrade changes interpretation of stored configuration, objects, or still-running workloads, or the proposed release changes which existing installations can enable a feature.

**Check.** Start from the stored state or running workload produced by the relevant released version. Trace migration and the first reconcile by the upgraded owner. Where a later restart or unrelated update can trigger the change, include that trigger. Confirm which values, bindings, and user-observable behavior must survive. For an install or enable gate, exercise the gate the caller actually uses at affected stable and prerelease version boundaries.

**Decision.** Return to compatibility design if a supported state is lost or a gate admits an unsupported version. Keep a necessary migration scoped to its supported versions, and record any deferred migration and the acceptance claim it leaves open.

**Example.** Start with a running config-manager sidecar or an override stored only in `configFileParams` on the supported earlier release. Check the first reconcile and a later routine update after upgrading. When an addon release declares a version gate, exercise the Addon controller on both sides of that boundary.
