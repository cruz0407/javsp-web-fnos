# Offline update rehearsal Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Exercise the approved #295 interaction and recovery rules locally without touching an installation.

**Architecture:** A classic browser script runs a deterministic mock transaction in memory. A static page displays its events; Node exercises the same controller.

**Tech Stack:** Plain JS, HTML, Node built-in test runner.

## Global Constraints

No server, Docker, external requests, hooks, secrets, service changes or deployment. Use only synthetic data. Inline execution in the assigned worktree.

### Task 1: Rehearsal and evidence

- [ ] Add `tests/inapp_update.test.cjs`. Run `node --test tests/inapp_update.test.cjs` and confirm missing controller. Assert the recovery fence and ordered outcomes, e.g. `assert.equal(recovery('released'), 'manual')`.
- [ ] Create `examples/inapp-update/rehearsal.js` with `recovery(stage)` and `createRunner(emit, pause)` returning an async single-flight function. Forward failed probes to rollback only for known reversible journal stages; `if (busy) return false`.
- [ ] Create `examples/inapp-update/index.html` with scenario selector, locked run button, status and history. Bind `run(select.value)`; render only local messages via `textContent`.
- [ ] Run Node tests and `python -m pytest -q tests/test_fnos_upgrade.py tests/test_fnos_doctor.py tests/test_fnos_cutover.py`. Record actual results and limitations in `docs/reports/295-inapp-update.md`. Review staged changes with `git diff --cached --check` and commit locally with `git commit -m 'Add offline one-click update rehearsal and fault tests (#295)'`.
