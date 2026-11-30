# AgentKit startup simplification

Approved for implementation by the user, in the order discussed.

## Approaches
Use local simplification and deletion. Do not add a cross-repository framework or merge lifecycle/terminal policies with different semantics.

## Scope and constraints
- Reject ambiguous case aliases before CLI overrides. Keep absent/null/unknown-field behavior, explicit empty flags and error phases.
- Retain only Out/Err with one nullable binding; no unused args/input, preserve unbound guard and release after Run.

Except the confirmed AgentKit case-alias override bug, preserve commands, config, error causes/phases, Result identity, signal ownership, Stop budgets and cleanup ordering. No public kernel/root/cap changes, replace directives, releases, merges, deployments or service operations. Independent branch review and separate PR per repository.
