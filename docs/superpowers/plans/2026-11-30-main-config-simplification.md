# AgentKit startup simplification plan

> REQUIRED SUB-SKILL: executing-plans inline; one independent whole-branch review.

**Goal:** Execute the approved simplifications; preserve behavior except the confirmed override vulnerability.
**Architecture:** Local configuration ownership, minimal borrowed ports, shared implementation helpers, private bootstrap execution.
**Tech Stack:** Go1.26.1, published PluginKit v0.2.1.
**Spec:** ../specs/2026-11-30-main-config-simplification-design.md

## Global Constraints
- Keep explicit empty/false, null and unknown fields, error causes/phases and IO behavior.
- No root/cap/kernel public contract changes, global request IO or context values.
- Preserve 3s/20s Stop, cancellation sampling and database-before-lock cleanup.

## Review Focus
- Case aliases and canonical overrides; unknown fields and explicit empty/false.
- Help without IO, home/presets ordering and custom main behavior.
- Borrowed port ownership, missing binding and release after Run.
- Library entry errors/cleanup, owner filtering and credential namespace.
- Default/profile policy differences; cancellation before file IO/default graph creation.

### Task 1: Config precedence

**Files:** runtime/application/launcher/launcher.go, main_config.go, launcher_test.go
**Interfaces:** Reject ambiguous case aliases before CLI overrides. Keep absent/null/unknown-field behavior, explicit empty flags and error phases.
- [ ] Read tests and add observable regressions. Watch the bug test fail; use characterization tests for equivalent refactors.
  Expected: old bug fails, original behavior baseline passes.
- [ ] Apply the smallest local change.
  Expected: targeted tests and formatting/diff checks pass.
- [ ] Commit and record verification.
  Expected: independently reviewable task commit.

### Task 2: Borrowed output ports

**Files:** runtime/application/main.go, main_test.go
**Interfaces:** Retain only Out/Err with one nullable binding; no unused args/input, preserve unbound guard and release after Run.
- [ ] Read tests and add observable regressions. Watch the bug test fail; use characterization tests for equivalent refactors.
  Expected: old bug fails, original behavior baseline passes.
- [ ] Apply the smallest local change.
  Expected: targeted tests and formatting/diff checks pass.
- [ ] Commit and record verification.
  Expected: independently reviewable task commit.

## Final validation
AgentKit: scripts/test.sh unit and integration. AgentDock/PluginKit: full race tests, vet, build. Cross-build Linux and compare original/candidate CLI where applicable. One independent whole-branch review, one Important/Critical fix pass and full revalidation. Create/read back/attach separate PRs; check CI.
