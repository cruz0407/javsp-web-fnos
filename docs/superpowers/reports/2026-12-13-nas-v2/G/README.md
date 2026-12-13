# Route G — idle desktop resources and restart safety

Baseline `a39484325a7ad2dd65b9e63481904b411d3de157`. Branch `perf/nasv2-G-idle`.
Scope: `docker-entrypoint.sh`, `javsp_web/browser_manager.py`, `javsp_web/vnc_proxy.py`, this directory.

## What was wrong

`docker-entrypoint.sh:12-13` started `Xvfb` and `x11vnc` with `&` and never looked at them again.

|Failure|Effect|Reproduced|
|---|---|---|
|A backgrounded `Xvfb` exits (stale `/tmp/.X99-lock`, port, crash) and `set -e` cannot see it|The app serves forever with every headed Chromium launch failing (Google cover search, manual verification) until the container is recreated|`tests/test_idle_desktop.py` red run against a3948432, `raw/red-baseline.txt`|
|`x11vnc` starts in the same second as `Xvfb`|On a slow display start `x11vnc` exits with `XOpenDisplay failed` and noVNC never works|static (same launch block)|
|Nothing restarts a dead `x11vnc`|A viewer gets `1011` for the container lifetime|static|
|No stale-lock handling|An in-place restart inherits a lock whose owner is gone; `Xvfb` refuses to start|static + unit test with a dead-pid lock|

## Decision

**Xvfb stays resident; x11vnc starts on demand.** Evidence:

- `tests/test_manual_browser.py` and `javsp_web/tasks.py:3386,3403` show Google cover search runs **headed** whenever `JAVSP_GOOGLE_BROWSER_VNC=1`, which the entrypoint always exports. Chromium therefore needs a live `DISPLAY` at an arbitrary time inside a task, and `tasks.py` is outside this route's files. A lazily started X server would break a default feature.
- Idle cost measured on the running container (`baseline.json`): `Xvfb` 22,069,248 B RSS + `x11vnc` 17,215,488 B RSS, both **0.0 % CPU** over a 60 s window. So the CPU half of the plan's hypothesis is refuted; only the 16.42 MiB of `x11vnc` is reclaimable, and only that process has a consumer inside this route's files (`vnc_proxy.py`).

`x11vnc` is therefore started by the desktop owner when a desktop websocket asks for it, and stopped 600 s after the last established viewer. Benchmarks that would justify stopping `Xvfb` as well do not exist, so it stays.

## Changes

- `docker-entrypoint.sh`: no direct `Xvfb`/`x11vnc`; launches `python -m javsp_web.browser_manager --desktop-supervisor`, waits up to 10 s for the X socket (non-fatal warning), then execs the app supervisor as before.
- `javsp_web/browser_manager.py`: `DesktopSupervisor` — single owner (flock), Xvfb start/adopt/restart, proved-stale lock cleanup (`/tmp/.X99-lock` removed only when its pid is gone; a live owner is adopted), on-demand `x11vnc`, idle stop, per-connection control socket `/tmp/javsp-xdesktop.sock`, SIGTERM shutdown of its children.
- `javsp_web/vnc_proxy.py`: `ensure_desktop()` asks the owner to start `x11vnc` before opening the RFB stream; a missing owner, a remote `JAVSP_GOOGLE_VNC_HOST`, or a start failure falls back to the previous connect-and-close behaviour.

Unchanged: `x11vnc ... -localhost -nopw -rfbport 5900`, the admin/origin checks in `manual_browser_api.py`, `BrowserManager` semantics, `JAVSP_GOOGLE_BROWSER_VNC=1`, and the app-supervisor update flow (the desktop is now owned by an entrypoint child, so a code-only app restart no longer touches the display).

## Measurements

Isolated Linux was unavailable on this workstation (no docker, no WSL), so no candidate process was run. Baseline numbers are **read-only observations of the running container** via `trim-cli monitor proc-info`, 5 samples × 15 s, idle (`raw/idle-samples.txt`).

|Process|RSS|PSS|CPU (60 s window)|CPU since start|
|---|---|---|---|---|
|`Xvfb :99`|22,069,248 B|not measured|0.0 s (0.0 %)|0 s|
|`x11vnc`|17,215,488 B|not measured|0.0 s (0.0 %)|21 s over 4 h 29 min|
|desktop total|39,284,736 B (37.46 MiB)|—|0.0 %|20.5 % of the 191,684,608 B startup sample|

Candidate defaults: `Xvfb` unchanged, `x11vnc` absent while nobody views the desktop → expected idle delta −17,215,488 B. Not observed; run `bench_desktop_idle.py --open-desktop` inside an isolated candidate container to fill `candidate.json`.

## Verification

```
python -m pytest -q tests/test_idle_desktop.py tests/test_manual_browser.py \
  tests/test_manual_browser_api.py tests/test_auth_sessions.py \
  tests/test_entry_tls.py tests/test_flaresolverr_api.py
# 63 passed, 4 skipped
```

Baseline red: `python -m pytest -q tests/test_idle_desktop.py` at a3948432 → 14 failed, 1 passed, 2 skipped (`raw/red-baseline.txt`); the entrypoint test caught the eager `Xvfb :97 ...` launch directly.

|Plan check|Test|
|---|---|
|3 consecutive restarts, no stale lock|`test_three_consecutive_owner_restarts_clear_only_their_own_dead_display_lock`, `test_supervise_restarts_a_dead_xvfb_and_keeps_one_live_display`|
|first concurrent open starts once|`test_concurrent_desktop_requests_start_x11vnc_only_once` (8 threads → 1 child)|
|close then reopen|`test_closing_and_reopening_the_desktop_starts_a_fresh_vnc_server`|
|verification interrupted|`test_cancel_and_wait_timeout_close_browser_without_success`, `test_cancel_waiting_request_ends_worker_and_remote_access` (unchanged, still green)|
|port taken|`test_adopts_a_vnc_server_that_is_already_listening`, `test_failed_x11vnc_start_cleans_its_child_and_leaves_the_display_up`|
|only a proved-stale lock is removed|`test_lock_with_a_live_owner_is_never_deleted_and_no_second_xvfb_starts`|
|failure cleans its own children|`test_failed_x11vnc_start_cleans_its_child_and_leaves_the_display_up`, `test_shutdown_terminates_children_and_removes_the_control_socket`|
|entrypoint hands the desktop to one owner|`test_entrypoint_hands_the_desktop_to_one_owner_and_never_starts_vnc_eagerly`|

The four skipped tests need `AF_UNIX`, which CPython does not expose on Windows; they run on the Linux test job. Their protocol logic is additionally covered on Windows by `test_control_reply_starts_the_desktop_and_reports_start_failure` (socketpair).

## Not tested / risks

- No isolated container run: candidate RSS/PSS, idle CPU, first desktop open latency, and the noVNC page itself are unmeasured. This tree has no frontend entry point for `/api/manual-browser/{id}/desktop`, so the remote desktop is reachable only by a hand-made admin websocket.
- First open of the desktop now pays an `x11vnc` start (bounded by 8 s) instead of finding it warm; a start failure still ends as `1011`, the same as before.
- A foreign VNC server already listening on 5900 is adopted and never stopped.
- `x11vnc` keeps `-localhost`; the control socket is a Unix socket inside the container, so no port is added or exposed.

## Commits

- `2e346d0` test: behaviour lock, baseline red run, `bench_desktop_idle.py`
- `c445811` fix: desktop supervisor, on-demand `x11vnc`, entrypoint wiring

## Rollback

`git revert` this branch's commits, or check out `a39484325a7ad2dd65b9e63481904b411d3de157`; `docker-entrypoint.sh` then owns the eager launch again. Nothing else depends on the new symbols.