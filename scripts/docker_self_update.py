#!/usr/bin/env python3
"""One-shot JavSP self-upgrade helper.

Runs inside a temporary helper container that has the Docker socket mounted.
It recreates only the JavSP container passed on the command line, preserving
its configuration, mounts, devices, ports, network endpoints, labels, restart
policy and healthcheck. Environment variables are merged from the old container
with the old and new image Config.Env so image defaults follow the new image
(and removed old defaults such as a baked repair kill switch are dropped)
while explicit user overrides stay intact. On any failure after the old
container was renamed/stopped it removes the new container, renames the old one
back and starts it again. It never prunes images, volumes or data.

Python 3 standard library only; Docker Engine API over a Unix socket.
"""
from __future__ import annotations

import argparse
import contextlib
import copy
import http.client
import json
import socket
import sys
import time
import urllib.parse
from datetime import UTC, datetime

SOCKET_DEFAULT = "/var/run/docker.sock"

# Image release identifiers are image metadata, never user configuration: the
# recreated container always takes them from the new image instead of keeping
# the old container's stale values.
RELEASE_ENV_KEYS = frozenset({"JAVSP_WEB_RELEASE_COMMIT", "JAVSP_WEB_RELEASE_LABEL"})
RELEASE_ENV_PREFIX = "JAVSP_WEB_RELEASE_"

CONFIG_COPY_FIELDS = (
    "Domainname",
    "User",
    "Tty",
    "OpenStdin",
    "StdinOnce",
    "Env",
    "Cmd",
    "Entrypoint",
    "Labels",
    "WorkingDir",
    "StopSignal",
    "StopTimeout",
    "Healthcheck",
    "ExposedPorts",
    "Volumes",
    "AttachStdin",
    "AttachStdout",
    "AttachStderr",
)

# HostConfig fields accepted by container create and relevant to a rebuild.
# Inspect-only fields (ResolvedImage, etc.) are never copied.
HOST_CONFIG_COPY_FIELDS = (
    "Binds",
    "Mounts",
    "Devices",
    "PortBindings",
    "RestartPolicy",
    "NetworkMode",
    "Privileged",
    "SecurityOpt",
    "Tmpfs",
    "ShmSize",
    "ExtraHosts",
    "LogConfig",
    "GroupAdd",
    "CapAdd",
    "CapDrop",
    "IpcMode",
    "PidMode",
    "Ulimits",
    "CgroupParent",
    "CgroupnsMode",
    "OomKillDisable",
    "OomScoreAdj",
    "Memory",
    "MemorySwap",
    "MemoryReservation",
    "MemorySwappiness",
    "NanoCpus",
    "CpuShares",
    "CpuPeriod",
    "CpuQuota",
    "CpuRealtimePeriod",
    "CpuRealtimeRuntime",
    "CpusetCpus",
    "CpusetMems",
    "BlkioWeight",
    "BlkioWeightDevice",
    "BlkioDeviceReadBps",
    "BlkioDeviceWriteBps",
    "BlkioDeviceReadIOps",
    "BlkioDeviceWriteIOps",
    "PidsLimit",
    "ReadonlyRootfs",
    "Sysctls",
    "Runtime",
    "Isolation",
    "VolumeDriver",
    "Init",
    "DeviceCgroupRules",
    "DeviceRequests",
    "StorageOpt",
    "MaskedPaths",
    "ReadonlyPaths",
    "Links",
    "DNS",
    "DNSOptions",
    "DNSSearch",
    "PublishAllPorts",
    "AutoRemove",
    "UTSMode",
    "UsernsMode",
)


class DockerError(RuntimeError):
    """Safe, user-facing Docker API or workflow failure."""


def sanitize(text: object, limit: int = 300) -> str:
    value = "".join(" " if ord(ch) < 32 or ord(ch) == 127 else ch for ch in str(text))
    value = " ".join(value.split())
    if len(value) > limit:
        value = value[:limit] + "…"
    return value


def log(message: str, stream=None) -> None:
    out = stream if stream is not None else sys.stdout
    print(f"[javsp-self-update] {sanitize(message)}", file=out, flush=True)


class UnixHTTPConnection(http.client.HTTPConnection):
    def __init__(self, socket_path: str, timeout: float = 30.0) -> None:
        super().__init__("localhost", timeout=timeout)
        self.socket_path = socket_path

    def connect(self) -> None:  # pragma: no cover - exercised on Linux
        af_unix = getattr(socket, "AF_UNIX", None)
        if af_unix is None:
            raise DockerError("当前平台不支持 Unix socket")
        sock = socket.socket(af_unix, socket.SOCK_STREAM)
        sock.settimeout(self.timeout)
        sock.connect(self.socket_path)
        self.sock = sock


class DockerClient:
    def __init__(self, socket_path: str = SOCKET_DEFAULT, timeout: float = 30.0) -> None:
        self.socket_path = socket_path
        self.timeout = timeout

    def request(self, method: str, path: str, body: object | None = None) -> tuple[int, bytes]:
        data = None
        headers = {"Host": "docker", "Accept": "application/json"}
        if body is not None:
            data = json.dumps(body).encode("utf-8")
            headers["Content-Type"] = "application/json"
            headers["Content-Length"] = str(len(data))
        conn = UnixHTTPConnection(self.socket_path, self.timeout)
        try:
            conn.request(method, path, body=data, headers=headers)
            response = conn.getresponse()
            raw = response.read()
            return response.status, raw
        except OSError as exc:
            raise DockerError(f"无法连接 Docker socket：{sanitize(exc)}") from exc
        finally:
            conn.close()

    def inspect_container(self, container_id: str) -> dict:
        quoted = urllib.parse.quote(container_id, safe="")
        status, raw = self.request("GET", f"/containers/{quoted}/json")
        if status == 404:
            raise DockerError("目标容器不存在")
        if status != 200:
            raise DockerError(f"读取容器信息失败：{api_error(status, raw)}")
        try:
            return json.loads(raw.decode("utf-8"))
        except (ValueError, UnicodeDecodeError) as exc:
            raise DockerError("无法解析容器信息") from exc

    def inspect_image(self, image_ref: str) -> dict:
        quoted = urllib.parse.quote(image_ref, safe=":/@")
        status, raw = self.request("GET", f"/images/{quoted}/json")
        if status == 404:
            raise DockerError("目标镜像不存在")
        if status != 200:
            raise DockerError(f"读取镜像信息失败：{api_error(status, raw)}")
        try:
            payload = json.loads(raw.decode("utf-8"))
        except (ValueError, UnicodeDecodeError) as exc:
            raise DockerError("无法解析镜像信息") from exc
        if not isinstance(payload, dict):
            raise DockerError("无法解析镜像信息")
        return payload

    def rename_container(self, container_id: str, new_name: str) -> None:
        quoted = urllib.parse.quote(container_id, safe="")
        query = urllib.parse.urlencode({"name": new_name})
        status, raw = self.request("POST", f"/containers/{quoted}/rename?{query}")
        if status not in (200, 204):
            raise DockerError(f"重命名旧容器失败：{api_error(status, raw)}")

    def stop_container(self, container_id: str, timeout: int = 25) -> None:
        quoted = urllib.parse.quote(container_id, safe="")
        status, raw = self.request("POST", f"/containers/{quoted}/stop?t={int(timeout)}")
        if status not in (204, 304):
            raise DockerError(f"停止旧容器失败：{api_error(status, raw)}")

    def start_container(self, container_id: str) -> None:
        quoted = urllib.parse.quote(container_id, safe="")
        status, raw = self.request("POST", f"/containers/{quoted}/start")
        if status not in (204, 304):
            raise DockerError(f"启动容器失败：{api_error(status, raw)}")

    def remove_container(self, container_id: str, force: bool = False) -> None:
        quoted = urllib.parse.quote(container_id, safe="")
        status, raw = self.request(
            "DELETE", f"/containers/{quoted}?force={'1' if force else '0'}"
        )
        if status not in (204, 404):
            raise DockerError(f"移除容器失败：{api_error(status, raw)}")

    def create_container(self, name: str, payload: dict) -> str:
        query = urllib.parse.urlencode({"name": name})
        status, raw = self.request("POST", f"/containers/create?{query}", payload)
        if status not in (201, 200):
            raise DockerError(f"创建新容器失败：{api_error(status, raw)}")
        try:
            created = json.loads(raw.decode("utf-8"))
        except (ValueError, UnicodeDecodeError) as exc:
            raise DockerError("无法解析 Docker 创建容器响应") from exc
        container_id = created.get("Id")
        if not container_id:
            raise DockerError("Docker 未返回新容器 ID")
        return str(container_id)


def api_error(status: int, raw: bytes) -> str:
    message = ""
    try:
        payload = json.loads(raw.decode("utf-8", "replace"))
        if isinstance(payload, dict):
            message = str(payload.get("message") or payload.get("error") or "")
    except ValueError:
        pass
    suffix = f"：{sanitize(message)}" if message else ""
    return f"HTTP {status}{suffix}"


def _bind_destination(bind: object) -> str:
    if not isinstance(bind, str):
        return ""
    parts = bind.split(":")
    if len(parts) >= 2:
        return parts[1]
    return ""


def _translate_top_level_mount(mount: dict) -> dict | None:
    mount_type = mount.get("Type")
    if mount_type not in ("bind", "volume", "tmpfs"):
        return None
    target = mount.get("Destination")
    if not target:
        return None
    spec: dict = {"Type": mount_type, "Target": target}
    if mount_type == "volume":
        source = mount.get("Name") or mount.get("Source")
        if source:
            spec["Source"] = source
    elif mount_type == "bind":
        source = mount.get("Source")
        if source:
            spec["Source"] = source
    if mount.get("ReadOnly"):
        spec["ReadOnly"] = True
    propagation = mount.get("Propagation")
    if mount_type == "bind" and propagation:
        spec["BindOptions"] = {"Propagation": propagation}
    return spec


def build_host_config(old: dict) -> dict:
    old_host_config = old.get("HostConfig") or {}
    if not isinstance(old_host_config, dict):
        old_host_config = {}
    host_config: dict = {}
    for key in HOST_CONFIG_COPY_FIELDS:
        if key in old_host_config and old_host_config[key] is not None:
            host_config[key] = copy.deepcopy(old_host_config[key])

    # Compose short-syntax volumes appear in HostConfig.Binds; long-syntax
    # mounts may only appear in the top-level resolved Mounts list. Preserve
    # HostConfig.Mounts if present, otherwise translate top-level mounts whose
    # destination is not already covered by Binds (avoids duplicate mounts).
    binds = host_config.get("Binds") or []
    if "Mounts" not in host_config:
        covered = {_bind_destination(bind) for bind in binds}
        translated = []
        for mount in old.get("Mounts") or []:
            if not isinstance(mount, dict):
                continue
            if mount.get("Destination") in covered:
                continue
            spec = _translate_top_level_mount(mount)
            if spec is not None:
                translated.append(spec)
        if translated:
            host_config["Mounts"] = translated
    return host_config


def is_release_env_key(key: str) -> bool:
    return key in RELEASE_ENV_KEYS or key.startswith(RELEASE_ENV_PREFIX)


def parse_env_list(env: object) -> dict[str, str | None]:
    """Parse KEY=VALUE entries, keeping first position and last value."""
    parsed: dict[str, str | None] = {}
    if not isinstance(env, (list, tuple)):
        return parsed
    for entry in env:
        if not isinstance(entry, str) or not entry:
            continue
        key, sep, value = entry.partition("=")
        if not key:
            continue
        parsed[key] = value if sep else None
    return parsed


def serialize_env_list(values: dict[str, str | None]) -> list[str]:
    result: list[str] = []
    for key, value in values.items():
        result.append(key if value is None else f"{key}={value}")
    return result


def merge_container_env(
    old_env: object,
    old_image_env: object | None,
    new_image_env: object | None,
) -> list[str]:
    """Merge old container env with old/new image Config.Env defaults.

    - New image keys take the new image value unless the old container value
      differs from the old image default (an explicit user override).
    - Old image defaults that the new image removed are dropped; explicit user
      overrides of those keys are kept.
    - Release metadata keys always come from the new image.
    - New image keys not present in the old container are appended.
    - When the new image env is unavailable, keep the old env unchanged; when
      only the old image env is unavailable, preserve old container values
      (cannot prove they were defaults) and still update release metadata.
    """
    old_list = list(old_env) if isinstance(old_env, (list, tuple)) else []
    if new_image_env is None:
        return copy.deepcopy(old_list)
    new_image_map = parse_env_list(new_image_env)
    old_map = parse_env_list(old_list)
    old_image_map = None if old_image_env is None else parse_env_list(old_image_env)
    merged: dict[str, str | None] = {}
    for key, value in old_map.items():
        if is_release_env_key(key):
            if key in new_image_map:
                merged[key] = new_image_map[key]
            continue
        if key not in new_image_map:
            if (
                old_image_map is not None
                and key in old_image_map
                and old_image_map[key] == value
            ):
                continue
            merged[key] = value
            continue
        if (
            old_image_map is not None
            and key in old_image_map
            and old_image_map[key] == value
        ):
            merged[key] = new_image_map[key]
        else:
            merged[key] = value
    for key, value in new_image_map.items():
        if key not in merged:
            merged[key] = value
    return serialize_env_list(merged)


def _inspect_image_env(
    client: DockerClient, image_ref: str, label: str, log_fn
) -> list[str] | None:
    if not image_ref:
        log_fn(f"{label} ID 缺失，环境变量合并保守回退")
        return None
    try:
        info = client.inspect_image(image_ref)
    except DockerError as exc:
        log_fn(f"读取{label}环境变量失败，保守回退：{sanitize(exc)}")
        return None
    config = info.get("Config") if isinstance(info, dict) else None
    if not isinstance(config, dict):
        log_fn(f"{label}缺少 Config，环境变量合并保守回退")
        return None
    env = config.get("Env")
    if env is None:
        return []
    if not isinstance(env, list):
        log_fn(f"{label}环境变量格式无法识别，保守回退")
        return None
    return [item for item in env if isinstance(item, str)]


def build_create_payload(
    old: dict,
    new_image: str,
    new_image_ref: str = "",
    *,
    old_image_env: object | None = None,
    new_image_env: object | None = None,
) -> dict:
    old_config = old.get("Config") or {}
    if not isinstance(old_config, dict):
        old_config = {}
    old_id = str(old.get("Id") or "")
    old_hostname = str(old_config.get("Hostname") or "")
    # Prefer the pullable repository reference (for example
    # ghcr.io/cruz0407/javsp-web-fnos:latest) over the raw image ID. Docker
    # create resolves the ref to the locally pulled image, and the new
    # container's Config.Image stays a repository ref so the next one-click
    # upgrade derives the right repository instead of "sha256".
    payload: dict = {"Image": new_image_ref or new_image}
    for key in CONFIG_COPY_FIELDS:
        if key == "Env":
            continue
        if key in old_config and old_config[key] is not None:
            payload[key] = copy.deepcopy(old_config[key])

    merged_env = merge_container_env(
        old_config.get("Env"), old_image_env, new_image_env
    )
    if merged_env or "Env" in old_config:
        payload["Env"] = merged_env

    # Docker's default hostname is the container short ID. If the old hostname
    # was auto-generated, omit it so Docker assigns the new container ID as the
    # hostname and the restarted Go process finds itself directly. A custom
    # hostname is preserved.
    auto_hostname = bool(old_hostname) and bool(old_id) and (
        old_id.startswith(old_hostname) or old_hostname == old_id[:12]
    )
    if old_hostname and not auto_hostname:
        payload["Hostname"] = old_hostname

    host_config = build_host_config(old)
    if host_config:
        payload["HostConfig"] = host_config

    networks = (old.get("NetworkSettings") or {}).get("Networks") or {}
    endpoints: dict = {}
    if isinstance(networks, dict):
        for network_name, endpoint in networks.items():
            if not isinstance(endpoint, dict):
                continue
            endpoint_out: dict = {}
            aliases = endpoint.get("Aliases")
            if aliases:
                endpoint_out["Aliases"] = copy.deepcopy(aliases)
            ipam = endpoint.get("IPAMConfig")
            if isinstance(ipam, dict):
                clean_ipam = {
                    key: copy.deepcopy(ipam[key])
                    for key in ("IPv4Address", "IPv6Address", "LinkLocalIPs")
                    if ipam.get(key)
                }
                if clean_ipam:
                    endpoint_out["IPAMConfig"] = clean_ipam
            for key in ("Links", "DriverOpts"):
                if endpoint.get(key):
                    endpoint_out[key] = copy.deepcopy(endpoint[key])
            endpoints[str(network_name)] = endpoint_out
    if endpoints:
        payload["NetworkingConfig"] = {"EndpointsConfig": endpoints}
    return payload


def wait_until_ready(
    client: DockerClient,
    container_id: str,
    health_timeout: float,
    stable_seconds: float,
    poll_interval: float,
    sleep=time.sleep,
    clock=time.monotonic,
) -> None:
    deadline = clock() + max(0.0, health_timeout)
    running_since: float | None = None
    while True:
        info = client.inspect_container(container_id)
        state = info.get("State") or {}
        running = bool(state.get("Running"))
        status = str(state.get("Status") or "")
        restart_count = int(info.get("RestartCount") or 0)
        if restart_count >= 3:
            raise DockerError("新容器启动后反复重启")
        if status in ("exited", "dead", "removing"):
            raise DockerError("新容器启动后立即退出")
        if running:
            health = state.get("Health")
            health_status = str((health or {}).get("Status") or "") if isinstance(health, dict) else ""
            if health_status == "unhealthy":
                raise DockerError("新容器健康检查失败")
            if health:
                if health_status == "healthy":
                    return
            else:
                now = clock()
                if running_since is None:
                    running_since = now
                if now - running_since >= max(0.0, stable_seconds):
                    return
        now = clock()
        if now >= deadline:
            raise DockerError("等待新容器就绪超时")
        delay = min(max(0.05, poll_interval), max(0.05, deadline - now))
        sleep(delay)


def _restore_old_container(
    client: DockerClient, old_id: str, original_name: str, was_running: bool
) -> None:
    try:
        info = client.inspect_container(old_id)
        current_name = str(info.get("Name") or "").lstrip("/")
    except DockerError:
        current_name = ""
    try:
        if current_name != original_name:
            client.rename_container(old_id, original_name)
    except DockerError:
        # Renaming a running container is supported by modern Docker; as a
        # conservative fallback stop it, rename, then start.
        with contextlib.suppress(DockerError):
            client.stop_container(old_id)
        client.rename_container(old_id, original_name)
    if was_running:
        try:
            state = client.inspect_container(old_id).get("State") or {}
            if not state.get("Running"):
                client.start_container(old_id)
        except DockerError as exc:
            raise DockerError(f"恢复旧容器启动失败：{sanitize(exc)}") from exc


def perform_update(
    client: DockerClient,
    old_id: str,
    old_name: str,
    new_image: str,
    new_image_ref: str = "",
    health_timeout: float = 240.0,
    stable_seconds: float = 3.0,
    poll_interval: float = 1.0,
    sleep=time.sleep,
    clock=time.monotonic,
    log_fn=log,
) -> int:
    original_name = old_name.strip().lstrip("/")
    if not old_id or not original_name or not new_image:
        raise DockerError("缺少重建所需的容器或镜像参数")
    old = client.inspect_container(old_id)
    inspected_id = str(old.get("Id") or "")
    inspected_name = str(old.get("Name") or "").lstrip("/")
    if inspected_id != old_id:
        raise DockerError("目标容器 ID 校验失败")
    if inspected_name != original_name:
        raise DockerError("目标容器名称校验失败")
    old_state = old.get("State") or {}
    was_running = bool(old_state.get("Running"))
    if not was_running:
        raise DockerError("目标容器当前未运行")

    old_image_env = _inspect_image_env(
        client, str(old.get("Image") or ""), "旧镜像", log_fn
    )
    new_image_env = _inspect_image_env(client, new_image, "新镜像", log_fn)
    if new_image_env is None:
        log_fn("新镜像环境变量不可用，保留旧容器环境变量")

    timestamp = datetime.now(UTC).strftime("%Y%m%d%H%M%S")
    backup_name = f"{original_name}-old-{timestamp}"
    label = new_image_ref or new_image

    log_fn(f"准备重命名旧容器 {original_name} -> {backup_name}")
    try:
        client.rename_container(old_id, backup_name)
    except DockerError as exc:
        raise DockerError(f"重命名旧容器失败，现有容器未改动：{sanitize(exc)}") from exc

    payload = build_create_payload(
        old,
        new_image,
        new_image_ref,
        old_image_env=old_image_env,
        new_image_env=new_image_env,
    )
    new_id = ""
    try:
        new_id = client.create_container(original_name, payload)
        log_fn(f"已创建新容器 {original_name}，使用镜像 {label}")
    except DockerError as exc:
        # Old container was never stopped; only the name needs restoring.
        try:
            _restore_old_container(client, old_id, original_name, was_running)
        except DockerError as restore_exc:
            raise DockerError(
                f"创建新容器失败且恢复旧容器失败：{sanitize(exc)}；{sanitize(restore_exc)}"
            ) from exc
        raise DockerError(f"创建新容器失败，已恢复旧容器：{sanitize(exc)}") from exc

    try:
        client.stop_container(old_id)
    except DockerError as exc:
        with contextlib.suppress(DockerError):
            client.remove_container(new_id, force=True)
        try:
            _restore_old_container(client, old_id, original_name, was_running)
        except DockerError as restore_exc:
            raise DockerError(
                f"停止旧容器失败且恢复失败：{sanitize(exc)}；{sanitize(restore_exc)}"
            ) from exc
        raise DockerError(f"停止旧容器失败，已恢复旧容器：{sanitize(exc)}") from exc

    try:
        client.start_container(new_id)
        wait_until_ready(
            client,
            new_id,
            health_timeout=health_timeout,
            stable_seconds=stable_seconds,
            poll_interval=poll_interval,
            sleep=sleep,
            clock=clock,
        )
    except Exception as exc:
        cleanup_error = ""
        with contextlib.suppress(DockerError):
            client.stop_container(new_id)
        try:
            client.remove_container(new_id, force=True)
        except DockerError as remove_exc:
            cleanup_error = f"；清理新容器失败：{sanitize(remove_exc)}"
        try:
            _restore_old_container(client, old_id, original_name, was_running)
        except DockerError as restore_exc:
            raise DockerError(
                f"新容器启动失败：{sanitize(exc)}；恢复旧容器失败：{sanitize(restore_exc)}"
            ) from restore_exc
        raise DockerError(
            f"新容器启动失败，已恢复旧容器：{sanitize(exc)}{cleanup_error}"
        ) from exc

    try:
        client.remove_container(old_id, force=False)
    except DockerError as exc:
        log_fn(f"新容器已就绪，旧容器清理失败（可手动处理）：{sanitize(exc)}")
    log_fn(f"升级完成：{original_name} 已切换到 {label}，数据目录与挂载未改动")
    return 0


def parse_args(argv: list[str] | None = None) -> argparse.Namespace:
    parser = argparse.ArgumentParser(description="JavSP one-shot self-update helper")
    parser.add_argument("--socket", default=SOCKET_DEFAULT)
    parser.add_argument("--old-id", required=True)
    parser.add_argument("--old-name", required=True)
    parser.add_argument("--new-image", required=True)
    parser.add_argument("--new-image-ref", default="")
    parser.add_argument("--health-timeout", type=float, default=240.0)
    parser.add_argument("--stable-seconds", type=float, default=3.0)
    parser.add_argument("--poll-interval", type=float, default=1.0)
    return parser.parse_args(argv)


def main(argv: list[str] | None = None) -> int:
    args = parse_args(argv)
    client = DockerClient(args.socket)
    try:
        return perform_update(
            client,
            old_id=args.old_id,
            old_name=args.old_name,
            new_image=args.new_image,
            new_image_ref=args.new_image_ref,
            health_timeout=args.health_timeout,
            stable_seconds=args.stable_seconds,
            poll_interval=args.poll_interval,
        )
    except DockerError as exc:
        log(f"升级失败：{exc}", stream=sys.stderr)
        return 1
    except Exception as exc:  # noqa: BLE001 - never dump a traceback with config/env
        log(f"升级失败：{sanitize(exc)}", stream=sys.stderr)
        return 1


if __name__ == "__main__":
    raise SystemExit(main())
