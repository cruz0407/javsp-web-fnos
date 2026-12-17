#!/usr/bin/env python3
"""Verify the Go preview image's FFmpeg/VAAPI parity with the production image.

Run *inside* the built Dockerfile.go runtime image:

    docker run --rm --entrypoint python3 <preview-tag> \
        /app/scripts/verify_preview_vaapi.py \
        --expected-codename trixie

    # Hardware host / NAS: fail instead of skipping when /dev/dri is absent.
    docker run --rm --device /dev/dri/renderD128 --entrypoint python3 <preview-tag> \
        /app/scripts/verify_preview_vaapi.py --expected-codename trixie \
        --require-hardware

Checks, in order:

1. Base image and FFmpeg parity: Debian codename, ffmpeg major >= 6 (the
   "because of requested hwaccel method" verbose marker used by both
   javsp_web.ffmpeg_hwaccel.verify and Go artwork.FFmpeg.Verify was added in
   FFmpeg 6.0; Debian bookworm's 5.1.x lacks it), `-hwaccels` lists vaapi,
   ffmpeg links libva, the iHD VAAPI driver is installed, and the Go binary's
   cgo libraries resolve in the runtime image.
2. Real VAAPI probe: when a readable/writable /dev/dri/renderD* exists, play
   the init probe and a real `-hwaccel vaapi` decode of a generated H.264 clip,
   asserting the verbose stderr contains the hwaccel selection marker and no
   silent software fallback. Then compare Go `POST /api/ffmpeg/verify` with
   Python `ffmpeg_hwaccel.verify("vaapi")` and require both to report
   `ok=true` / backend `vaapi`.
3. Without a render node (GitHub-hosted CI runners have no GPU) the script
   records the real ffmpeg init failure, asserts Go and Python agree on the
   unavailable-device result, and then exercises the success path with a
   clearly-labelled stub ffmpeg + temporary regular render-node file so the
   endpoint/Python success semantics (`ok=true`, backend `vaapi`, identical
   message/fields) stay covered deterministically. `--require-hardware` turns
   the absent-device case into a failure instead.

Every line is machine-readable (`#VAAPI ...`); exit status 0 only when every
gating check passes.
"""

from __future__ import annotations

import argparse
import contextlib
import glob
import json
import os
import re
import socket
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.parse
import urllib.request
from pathlib import Path
from typing import Any

APP_ROOT = Path(__file__).resolve().parent.parent
if str(APP_ROOT) not in sys.path:
    sys.path.insert(0, str(APP_ROOT))

REAL_FFMPEG = "/usr/bin/ffmpeg"
GO_BINARY = "/app/javsp-go"
RENDER_GLOB = "/dev/dri/renderD*"
KEYS = ("ok", "mode", "backend", "device", "error", "message", "switched_to")
HWACCEL_MARKER = "because of requested hwaccel method vaapi"

# The verbose marker this project's verify() relies on first appeared in FFmpeg
# 6.0 (fftools/ffmpeg_demux.c: "Selecting decoder '%s' because of requested
# hwaccel method %s"). bookworm ships 5.1.9, trixie ships 7.1.x.
MIN_FFMPEG_MAJOR = 6

_results: list[tuple[str, bool, str]] = []
_records: dict[str, object] = {}


def record(name: str, ok: bool, detail: str = "", *, gate: bool = True) -> bool:
    _results.append((name, ok, detail))
    status = "ok" if ok else ("fail" if gate else "info")
    print(f"#VAAPI check {name} {status} {detail}".rstrip(), flush=True)
    return ok


def note(key: str, value: str) -> None:
    _records[key] = value
    print(f"#VAAPI {key} {value}".rstrip(), flush=True)


def run(cmd: list[str], *, timeout: float = 60, env: dict | None = None) -> subprocess.CompletedProcess:
    return subprocess.run(cmd, capture_output=True, timeout=timeout, env=env)


def text(data: bytes | str) -> str:
    return data.decode("utf-8", "replace") if isinstance(data, bytes) else data


def os_release() -> dict[str, str]:
    values: dict[str, str] = {}
    try:
        for line in Path("/etc/os-release").read_text().splitlines():
            if "=" not in line:
                continue
            key, value = line.split("=", 1)
            values[key] = value.strip().strip('"')
    except OSError:
        pass
    return values


def package_versions() -> dict[str, str]:
    packages = ["ffmpeg", "libva2", "intel-media-va-driver", "libwebp7", "libc6", "python3"]
    versions: dict[str, str] = {}
    for package in packages:
        proc = run(["dpkg-query", "-W", "-f=${Version}", package], timeout=10)
        versions[package] = text(proc.stdout).strip() if proc.returncode == 0 else ""
    return versions


def ffmpeg_version(binary: str) -> tuple[str, tuple[int, int] | None]:
    proc = run([binary, "-nostdin", "-hide_banner", "-version"], timeout=20)
    if proc.returncode != 0:
        return "", None
    first = text(proc.stdout).strip().splitlines()[0] if text(proc.stdout).strip() else ""
    match = re.search(r"ffmpeg version (\d+)\.(\d+)", first)
    version = first.split(" Copyright")[0].replace("ffmpeg version ", "", 1).strip()
    parsed = None
    if match:
        try:
            parsed = (int(match.group(1)), int(match.group(2)))
        except ValueError:
            parsed = None
    return version, parsed


def usable_jpeg(path: Path) -> bool:
    if not path.is_file() or path.stat().st_size <= 0:
        return False
    try:
        from PIL import Image
        with Image.open(path) as image:
            image.verify()
        return True
    except Exception:
        return False


def render_node() -> str:
    for node in sorted(glob.glob(RENDER_GLOB)):
        try:
            if os.access(node, os.R_OK | os.W_OK):
                return node
        except OSError:
            continue
    return ""


def check_base_image(expected_codename: str) -> tuple[str, str]:
    """Checks 1: distro/ffmpeg/libva/libwebp alignment and marker capability."""
    release = os_release()
    codename = release.get("VERSION_CODENAME", "") or release.get("VERSION_ID", "")
    note("os_release", f"{release.get('ID', 'unknown')} {release.get('VERSION_ID', '?')} ({codename or 'unknown'})")
    if expected_codename:
        record("base_codename", codename == expected_codename,
               f"got={codename or 'unknown'} expected={expected_codename}")
    else:
        record("base_codename", bool(codename), f"got={codename or 'unknown'} expected=unset")

    versions = package_versions()
    for package, version in versions.items():
        note(f"pkg_{package.replace('-', '_')}", version or "missing")
    record("intel_media_va_driver", bool(versions.get("intel-media-va-driver")),
           versions.get("intel-media-va-driver") or "missing")
    record("libva2", bool(versions.get("libva2")), versions.get("libva2") or "missing")
    if versions.get("libwebp7"):
        note("libwebp7", str(versions["libwebp7"]))

    version, parsed = ffmpeg_version(REAL_FFMPEG)
    note("ffmpeg_version", version or "missing")
    record("ffmpeg_version_marker_capable",
           parsed is not None and parsed[0] >= MIN_FFMPEG_MAJOR,
           f"version={version or 'missing'} major>={MIN_FFMPEG_MAJOR} (marker introduced in ffmpeg 6.0)")

    proc = run([REAL_FFMPEG, "-nostdin", "-hide_banner", "-hwaccels"], timeout=20)
    hwaccels = [line.strip().lower() for line in text(proc.stdout).splitlines()]
    listed = [name for name in ("vaapi", "qsv", "cuda", "d3d11va") if name in hwaccels]
    note("ffmpeg_hwaccels", ",".join(listed) or "none")
    record("ffmpeg_lists_vaapi", proc.returncode == 0 and "vaapi" in hwaccels,
           f"rc={proc.returncode} vaapi={'vaapi' in hwaccels}")

    libva_lines = [line.strip() for line in text(run(["ldd", REAL_FFMPEG], timeout=20).stdout).splitlines()
                   if "libva.so" in line]
    note("ffmpeg_libva", "|".join(libva_lines) or "missing")
    record("ffmpeg_links_libva", bool(libva_lines), f"{len(libva_lines)} libva entries")

    ihd = Path("/usr/lib/x86_64-linux-gnu/dri/iHD_drv_video.so")
    record("ihd_driver_present", ihd.is_file(), str(ihd) + (f" ({ihd.stat().st_size} bytes)" if ihd.is_file() else ""))

    if Path(GO_BINARY).is_file():
        ldd = text(run(["ldd", GO_BINARY], timeout=20).stdout)
        unresolved = [line.strip() for line in ldd.splitlines() if "not found" in line]
        note("go_binary_ldd", f"{len(ldd.splitlines())} libs, unresolved={len(unresolved)}")
        record("go_binary_libs_resolved", not unresolved, "; ".join(unresolved) or "all resolved")
    else:
        record("go_binary_libs_resolved", False, f"{GO_BINARY} missing")
    return codename, version


def direct_probe(binary: str, node: str, workdir: Path) -> tuple[bool, dict]:
    """Plays the real init + decode probe and returns (ok, details)."""
    details: dict[str, object] = {}
    clip = workdir / "verify.mp4"
    frame = workdir / "frame.jpg"

    init = run([binary, "-nostdin", "-hide_banner", "-loglevel", "verbose",
                "-init_hw_device", f"vaapi=javsp_probe:{node}",
                "-f", "lavfi", "-i", "nullsrc=s=64x64:d=0.04",
                "-frames:v", "1", "-f", "null", "-"], timeout=30)
    init_log = text(init.stderr)
    init_evidence = [line.strip() for line in init_log.splitlines()
                     if any(token in line for token in ("libva", "VA-API", "Using device", "vaapi"))]
    details["init_rc"] = init.returncode
    details["init_evidence"] = init_evidence[:6]
    init_ok = init.returncode == 0 and bool(init_evidence)

    encode = run([binary, "-nostdin", "-hide_banner", "-loglevel", "error", "-f", "lavfi",
                  "-i", "testsrc2=size=640x360:rate=10:duration=1", "-c:v", "libx264",
                  "-preset", "ultrafast", "-pix_fmt", "yuv420p", "-y", str(clip)], timeout=30)
    details["encode_rc"] = encode.returncode
    if encode.returncode != 0 or not clip.is_file() or clip.stat().st_size <= 0:
        details["encode_error"] = text(encode.stderr).strip().splitlines()[-1:] or ["unknown"]
        return False, details

    decode = run([binary, "-nostdin", "-hide_banner", "-loglevel", "verbose",
                  "-hwaccel", "vaapi", "-hwaccel_device", node,
                  "-ss", "0.5", "-i", str(clip), "-frames:v", "1", "-an", "-sn",
                  "-vf", "scale=320:180", "-q:v", "3", "-y", str(frame)], timeout=30)
    decode_log = text(decode.stderr)
    marker_lines = [line.strip() for line in decode_log.splitlines() if HWACCEL_MARKER in line]
    vaapi_lines = [line.strip() for line in decode_log.splitlines()
                   if any(token in line for token in ("libva", "VA-API", "Using device"))]
    details["decode_rc"] = decode.returncode
    details["decode_marker"] = marker_lines[:2]
    details["decode_vaapi"] = vaapi_lines[:4]
    details["decode_frame_usable"] = usable_jpeg(frame)
    details["silent_fallback"] = not marker_lines
    ok = (init_ok and decode.returncode == 0 and details["decode_frame_usable"] and bool(marker_lines))
    return ok, details


def free_port() -> int:
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        return sock.getsockname()[1]


def http_json(url: str, method: str = "GET", payload: dict | None = None,
              cookie: str = "", timeout: float = 15) -> tuple[int, dict, Any]:
    parsed = urllib.parse.urlsplit(url)
    if parsed.scheme != "http" or parsed.hostname not in {"127.0.0.1", "localhost", "::1"}:
        raise ValueError(f"only loopback http URLs are allowed: {url}")
    data = json.dumps(payload).encode("utf-8") if payload is not None else None
    request = urllib.request.Request(url, data=data, method=method)  # noqa: S310  # nosemgrep
    if data is not None:
        request.add_header("Content-Type", "application/json")
    if cookie:
        request.add_header("Cookie", cookie)
    try:
        with urllib.request.urlopen(request, timeout=timeout) as response:  # noqa: S310  # nosemgrep
            raw = response.read()
            return response.status, json.loads(raw.decode("utf-8") or "{}"), response.headers
    except urllib.error.HTTPError as exc:
        raw = exc.read()
        try:
            body = json.loads(raw.decode("utf-8") or "{}")
        except ValueError:
            body = {"detail": text(raw)}
        return exc.code, body, exc.headers


def go_verify(mode: str, *, env_patch: dict[str, str] | None = None) -> dict:
    """Starts a throwaway Go server with a clean data dir and POSTs verify."""
    with tempfile.TemporaryDirectory(prefix="javsp-go-verify-") as folder:
        port = free_port()
        env = os.environ.copy()
        env.update({
            "JAVSP_WEB_HOST": "127.0.0.1",
            "JAVSP_WEB_PORT": str(port),
            "JAVSP_WEB_DATA_DIR": folder,
            "JAVSP_VENDOR_DIR": "/app/vendor/JavSP",
            "JAVSP_PYTHON": "/usr/local/bin/python3",
            "JAVSP_WEB_DOCKER": "1",
            "JAVSP_WEB_TIMEZONE": "Asia/Shanghai",
            "TZ": "Asia/Shanghai",
            "PYTHONPATH": "/app",
            "JAVSP_FFMPEG_HWACCEL": "auto",
        })
        if env_patch:
            env.update(env_patch)
        command = [GO_BINARY, "--data-dir", folder, "--web-dir", "/app/javsp_web/web",
                   "--vendor-dir", "/app/vendor/JavSP", "--novnc-dir", "/usr/share/novnc",
                   "--python", "/usr/local/bin/python3", "--deployment", "docker",
                   "--no-scheduler", "--no-task-workers"]
        proc = subprocess.Popen(command, env=env, stdout=subprocess.PIPE,
                                stderr=subprocess.STDOUT, text=True)
        base = f"http://127.0.0.1:{port}"
        try:
            deadline = time.monotonic() + 45
            ready = False
            while time.monotonic() < deadline:
                if proc.poll() is not None:
                    break
                with contextlib.suppress(OSError, ValueError):
                    status, body, _ = http_json(base + "/health", timeout=2)
                    if status == 200 and body.get("status") == "ok":
                        ready = True
                        break
                time.sleep(0.25)
            if not ready:
                output = proc.stdout.read() if proc.poll() is not None and proc.stdout else ""
                raise RuntimeError(f"javsp-go did not become ready on {base}: {output[-2000:]}")
            status, body, headers = http_json(base + "/api/auth/login", "POST",
                                              {"username": "admin", "password": "admin"})
            if status != 200 or body.get("role") != "admin":
                raise RuntimeError(f"admin login failed: status={status} body={body}")
            cookies = []
            for raw in headers.get_all("Set-Cookie") or []:
                pair = raw.split(";", 1)[0]
                if pair.startswith("javsp_web_session"):
                    cookies.append(pair)
            if not cookies:
                raise RuntimeError("admin login returned no session cookie")
            status, body, _ = http_json(base + "/api/ffmpeg/verify", "POST",
                                        {"mode": mode}, cookie="; ".join(cookies))
            if status != 200:
                raise RuntimeError(f"POST /api/ffmpeg/verify failed: status={status} body={body}")
            return body
        finally:
            if proc.poll() is None:
                proc.terminate()
                try:
                    proc.wait(timeout=5)
                except subprocess.TimeoutExpired:
                    proc.kill()
                    proc.wait(timeout=5)
            if proc.stdout:
                proc.stdout.close()


def python_verify(mode: str, *, env_patch: dict[str, str] | None = None) -> dict:
    import javsp_web.ffmpeg_hwaccel as hw
    saved: dict[str, str] = {}
    if env_patch:
        for key, value in env_patch.items():
            saved[key] = os.environ.get(key, "")
            os.environ[key] = value
    try:
        hw.reset()
        return hw.verify(mode)
    finally:
        hw.reset()
        for key, value in saved.items():
            if value:
                os.environ[key] = value
            else:
                os.environ.pop(key, None)


def compare_results(go_result: dict, py_result: dict) -> list[str]:
    diffs = []
    go_keys, py_keys = set(go_result), set(py_result)
    if go_keys != py_keys:
        diffs.append(f"keys go={sorted(go_keys)} py={sorted(py_keys)}")
    for key in KEYS:
        if go_result.get(key) != py_result.get(key):
            diffs.append(f"{key}: go={go_result.get(key)!r} py={py_result.get(key)!r}")
    return diffs


def compare_and_record(label: str, go_result: dict, py_result: dict, *,
                       expect_ok: bool, expect_backend: str, expect_device: str = "") -> bool:
    ok = True
    for name, result in ((f"go_endpoint_{label}", go_result), (f"python_verify_{label}", py_result)):
        good = bool(result.get("ok")) == expect_ok and result.get("mode") == "vaapi"
        if expect_backend:
            good = good and result.get("backend") == expect_backend
        if expect_device:
            good = good and result.get("device") == expect_device
        if expect_ok:
            good = good and not result.get("error") and str(result.get("message", "")).startswith("硬件解码验证通过")
        ok = record(name, good, json.dumps({k: result.get(k) for k in KEYS}, ensure_ascii=False)) and ok
    diffs = compare_results(go_result, py_result)
    ok = record(f"semantic_parity_{label}", not diffs, "; ".join(diffs) or "fields identical (ignoring elapsed_ms)") and ok
    return ok


STUB_FFMPEG = r'''#!/usr/local/bin/python3
"""Test double: behaves like ffmpeg 7.1.x on a working VAAPI device."""
import subprocess
import sys

REAL = "/usr/bin/ffmpeg"
args = sys.argv[1:]

if "-hwaccels" in args:
    sys.stdout.write("Hardware acceleration methods:\nvaapi\nqsv\ncuda\nd3d11va\n")
    raise SystemExit(0)
if "-version" in args:
    sys.stdout.write("ffmpeg version 7.1.6-0+deb13u1 Copyright (c) 2000-2025 the FFmpeg developers\n")
    raise SystemExit(0)
if "-init_hw_device" in args:
    sys.stderr.write("[AVHWDeviceContext @ 0x0] libva: VA-API version 1.22.0\n")
    sys.stderr.write("[AVHWDeviceContext @ 0x0] Trying to use DRM render node for device 0.\n")
    sys.stderr.write("[AVHWDeviceContext @ 0x0] Using device 8086:3e92 (Intel UHD Graphics 630)\n")
    raise SystemExit(0)
if "-hwaccel" in args:
    real_args = []
    index = 0
    while index < len(args):
        arg = args[index]
        if arg in ("-hwaccel", "-hwaccel_device"):
            index += 2
            continue
        if arg == "-loglevel" and index + 1 < len(args) and args[index + 1] == "verbose":
            real_args.extend(["-loglevel", "error"])
            index += 2
            continue
        real_args.append(arg)
        index += 1
    rc = subprocess.call([REAL, *real_args])
    sys.stderr.write("[h264 @ 0x0] Selecting decoder 'h264' because of requested hwaccel method vaapi\n")
    sys.stderr.write("[AVHWDeviceContext @ 0x0] libva: VA-API version 1.22.0\n")
    raise SystemExit(rc)
raise SystemExit(subprocess.call([REAL, *args]))
'''


def simulate_success() -> bool:
    """Exercises the success path without a GPU (clearly labelled stub)."""
    created_node: Path | None = None
    created_dir = False
    with tempfile.TemporaryDirectory(prefix="javsp-vaapi-stub-") as folder:
        stub_dir = Path(folder) / "bin"
        stub_dir.mkdir()
        stub = stub_dir / "ffmpeg"
        stub.write_text(STUB_FFMPEG, encoding="utf-8")
        stub.chmod(0o755)

        workdir = Path(folder) / "work"
        workdir.mkdir()

        dri = Path("/dev/dri")
        existing = sorted(glob.glob(RENDER_GLOB))
        if existing:
            # Should not happen in the unavailable branch; pick a fresh name.
            node = next(Path(f"/dev/dri/renderD{index}") for index in range(210, 240)
                        if not Path(f"/dev/dri/renderD{index}").exists())
        else:
            node = Path("/dev/dri/renderD128")
        if not dri.exists():
            created_dir = True
            dri.mkdir(parents=True, exist_ok=True)
        if not node.exists():
            node.write_bytes(b"")
            node.chmod(0o666)
            created_node = node
        try:
            direct_ok, details = direct_probe(str(stub), str(node), workdir)
            note("simulated_probe_details", json.dumps(details, ensure_ascii=False))
            direct_ok = record("simulated_direct_probe", direct_ok,
                               f"marker={'yes' if details.get('decode_marker') else 'no'} "
                               f"frame_usable={details.get('decode_frame_usable')}") and direct_ok

            env_patch = {"PATH": f"{stub_dir}:{os.environ.get('PATH', '')}"}
            go_result = go_verify("vaapi", env_patch=env_patch)
            py_result = python_verify("vaapi", env_patch=env_patch)
            parity_ok = compare_and_record("simulated_success", go_result, py_result,
                                           expect_ok=True, expect_backend="vaapi",
                                           expect_device=str(node))
            return direct_ok and parity_ok
        finally:
            if created_node is not None:
                with contextlib.suppress(OSError):
                    created_node.unlink()
            if created_dir:
                with contextlib.suppress(OSError):
                    dri.rmdir()


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--expected-codename", default="",
                        help="expected /etc/os-release VERSION_CODENAME (production base)")
    parser.add_argument("--require-hardware", action="store_true",
                        help="fail when no readable/writable /dev/dri/renderD* exists")
    parser.add_argument("--json-report", default="",
                        help="optional path to write the collected records as JSON")
    args = parser.parse_args()

    check_base_image(args.expected_codename)
    node = render_node()
    note("render_node", node or "absent")

    if node:
        with tempfile.TemporaryDirectory(prefix="javsp-vaapi-real-") as folder:
            direct_ok, details = direct_probe(REAL_FFMPEG, node, Path(folder))
            note("direct_probe_details", json.dumps(details, ensure_ascii=False))
            record("real_direct_probe", direct_ok,
                   f"node={node} init_rc={details.get('init_rc')} decode_rc={details.get('decode_rc')} "
                   f"marker={'yes' if details.get('decode_marker') else 'no'} "
                   f"frame_usable={details.get('decode_frame_usable')} "
                   f"silent_fallback={details.get('silent_fallback')}")
        go_result = go_verify("vaapi")
        py_result = python_verify("vaapi")
        compare_and_record("hardware", go_result, py_result, expect_ok=True,
                           expect_backend="vaapi", expect_device=node)
        hardware_mode = "hardware"
    else:
        record("real_direct_probe", True, "skipped: no /dev/dri/renderD* on this host", gate=False)
        if args.require_hardware:
            record("real_hardware_required", False,
                   "no readable/writable /dev/dri/renderD* (pass --device /dev/dri/renderD128)")
            hardware_mode = "required-missing"
        else:
            record("real_hardware_required", True, "not enforced; running unavailable-device parity", gate=False)
            go_result = go_verify("vaapi")
            py_result = python_verify("vaapi")
            compare_and_record("unavailable", go_result, py_result, expect_ok=False,
                               expect_backend="none")
            simulate_success()
            hardware_mode = "unavailable-simulated"

    failed = [name for name, ok, _ in _results if not ok]
    note("hardware_mode", hardware_mode)
    note("result", "ok" if not failed else f"fail ({', '.join(failed)})")
    if args.json_report:
        Path(args.json_report).write_text(
            json.dumps({"failed": failed, "records": _records,
                        "checks": [{"name": name, "ok": ok, "detail": detail}
                                   for name, ok, detail in _results]},
                       ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    return 1 if failed else 0


if __name__ == "__main__":
    raise SystemExit(main())
