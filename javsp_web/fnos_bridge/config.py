"""飞牛同步（fnos-nfo-bridge）的配置：环境变量给默认值，UI 修改后持久化到 data/fnos_bridge.json。"""
from __future__ import annotations

import json
import os
import tempfile
from dataclasses import asdict, dataclass, field
from pathlib import Path
from typing import Any

DEFAULT_MEDIA_EXTS = [
    ".3gp", ".avi", ".f4v", ".flv", ".iso", ".m2ts", ".m4v", ".mkv", ".mov",
    ".mp4", ".mpeg", ".rm", ".rmvb", ".ts", ".vob", ".webm", ".wmv", ".strm", ".mpg",
]
SETTINGS_FILE_NAME = "fnos_bridge.json"


def _env_bool(name: str, default: bool) -> bool:
    value = os.environ.get(name)
    if value is None or value == "":
        return default
    return value.strip().lower() in ("1", "true", "yes", "on", "y")


def _env_list(name: str, default: list[str], sep: str = ":") -> list[str]:
    value = os.environ.get(name)
    if not value:
        return list(default)
    return [item.strip() for item in value.split(sep) if item.strip()]


def _parse_path_map(value: str) -> dict[str, str]:
    mapping: dict[str, str] = {}
    for pair in (value or "").split(","):
        pair = pair.strip()
        if not pair or "=" not in pair:
            continue
        container, host = pair.split("=", 1)
        container = container.strip().rstrip("/")
        host = host.strip().rstrip("/")
        if container and host:
            mapping[container] = host
    return mapping


def to_host_path(path: str, path_map: dict[str, str]) -> str:
    """Translate by longest whole path prefix, preserving the case of fnOS paths."""
    normalized = path.replace('\\', '/')
    mappings = sorted(
        ((key.replace('\\', '/').rstrip('/'), value.rstrip('/')) for key, value in path_map.items()),
        key=lambda pair: len(pair[0]), reverse=True,
    )
    for container_prefix, host_prefix in mappings:
        if normalized == container_prefix or normalized.startswith(container_prefix + '/'):
            return host_prefix + normalized[len(container_prefix):]
    return path


@dataclass
class BridgeSettings:
    enabled: bool = True
    auto_sync_after_scrape: bool = True
    plot_backfill_enabled: bool = True
    plot_backfill_limit: int = 20
    plot_backfill_timeout: int = 60
    media_dirs: list[str] = field(default_factory=list)
    path_map: dict[str, str] = field(default_factory=dict)
    trim_db: str = ""
    trim_img_dir: str = ""
    cron: str = "5 2 * * *"
    schedule_mode: str = "incremental"
    overwrite: bool = True
    backup_db: bool = True
    download_actor_images: bool = True
    sync_artwork: bool = True
    sync_subtitles: bool = True
    proxy: str = ""
    http_timeout: int = 25
    max_img_bytes: int = 8 * 1024 * 1024
    media_exts: list[str] = field(default_factory=lambda: list(DEFAULT_MEDIA_EXTS))

    @classmethod
    def defaults(cls) -> "BridgeSettings":
        return cls(
            enabled=_env_bool("JAVSP_FNOS_BRIDGE_ENABLED", True),
            auto_sync_after_scrape=_env_bool("JAVSP_FNOS_AUTO_SYNC_AFTER_SCRAPE", True),
            plot_backfill_enabled=_env_bool("JAVSP_FNOS_PLOT_BACKFILL", True),
            plot_backfill_limit=int(os.environ.get("JAVSP_FNOS_PLOT_BACKFILL_LIMIT", "20") or 20),
            plot_backfill_timeout=int(os.environ.get("JAVSP_FNOS_PLOT_BACKFILL_TIMEOUT", "60") or 60),
            media_dirs=_env_list("JAVSP_FNOS_MEDIA_DIRS", ["/video"]),
            path_map=_parse_path_map(os.environ.get("JAVSP_FNOS_PATH_MAP", "/video=/vol1/1000/飞牛影视")),
            trim_db=os.environ.get("JAVSP_FNOS_TRIM_DB", "/trim/db/trimmedia.db"),
            trim_img_dir=os.environ.get("JAVSP_FNOS_TRIM_IMG_DIR", "/trim/img"),
            cron=os.environ.get("JAVSP_FNOS_CRON", "5 2 * * *"),
            schedule_mode=os.environ.get("JAVSP_FNOS_SCHEDULE_MODE", "incremental").strip().lower(),
            overwrite=_env_bool("JAVSP_FNOS_OVERWRITE", True),
            backup_db=_env_bool("JAVSP_FNOS_BACKUP_DB", True),
            download_actor_images=_env_bool("JAVSP_FNOS_DOWNLOAD_ACTOR_IMAGES", True),
            sync_artwork=_env_bool("JAVSP_FNOS_SYNC_ARTWORK", True),
            proxy=os.environ.get("JAVSP_FNOS_PROXY", ""),
            http_timeout=int(os.environ.get("JAVSP_FNOS_HTTP_TIMEOUT", "25") or 25),
            max_img_bytes=int(os.environ.get("JAVSP_FNOS_MAX_IMG_BYTES", str(8 * 1024 * 1024)) or 8 * 1024 * 1024),
            media_exts=[item.lower() for item in _env_list("JAVSP_FNOS_MEDIA_EXTS", DEFAULT_MEDIA_EXTS)],
        )

    def to_dict(self) -> dict[str, Any]:
        return asdict(self)

    def merged(self, payload: dict[str, Any]) -> "BridgeSettings":
        data = self.to_dict()
        for key, value in (payload or {}).items():
            if key not in data:
                continue
            if key == "media_dirs":
                if isinstance(value, str):
                    value = [item.strip() for item in value.split(":") if item.strip()]
                data[key] = [str(item).strip() for item in (value or []) if str(item).strip()]
            elif key == "media_exts":
                if isinstance(value, str):
                    value = [item.strip() for item in value.replace(",", ":").split(":") if item.strip()]
                data[key] = [str(item).strip().lower() for item in (value or []) if str(item).strip()]
            elif key == "path_map":
                if isinstance(value, str):
                    data[key] = _parse_path_map(value)
                elif isinstance(value, dict):
                    data[key] = {str(k).strip().rstrip("/"): str(v).strip().rstrip("/") for k, v in value.items() if str(k).strip() and str(v).strip()}
            elif key in ("overwrite", "backup_db", "download_actor_images", "sync_artwork", "sync_subtitles", "enabled", "auto_sync_after_scrape", "plot_backfill_enabled"):
                data[key] = value if isinstance(value, bool) else str(value).strip().lower() in ("1", "true", "yes", "on", "y")
            elif key == "schedule_mode":
                data[key] = str(value).strip().lower()
            elif key in ("http_timeout", "plot_backfill_limit", "plot_backfill_timeout"):
                data[key] = int(value)
            elif key == "max_img_bytes":
                data[key] = int(value)
            else:
                data[key] = str(value).strip()
        return BridgeSettings(**data)

    def validate(self) -> list[str]:
        problems: list[str] = []
        if not self.media_dirs:
            problems.append("媒体目录不能为空")
        from croniter import croniter  # 延迟导入，避免无依赖时导入失败

        if len(self.cron.split()) != 5 or not croniter.is_valid(self.cron):
            problems.append("cron 表达式无效（需要 5 段，例如 5 2 * * *）")
        if self.schedule_mode not in ("incremental", "full"):
            problems.append("定时同步范围只能是增量或全库")
        if not self.trim_db:
            problems.append("飞牛影视数据库路径不能为空")
        if not self.trim_img_dir:
            problems.append("飞牛影视图片目录不能为空")
        if not 1 <= int(self.http_timeout) <= 600:
            problems.append("下载超时需在 1~600 秒之间")
        if int(self.max_img_bytes) < 65536:
            problems.append("单张图片大小上限太小（至少 64KB）")
        if not 1 <= int(self.plot_backfill_limit) <= 200:
            problems.append("每批补抓简介数量需在 1~200 部之间")
        if not 5 <= int(self.plot_backfill_timeout) <= 300:
            problems.append("单条补抓简介超时需在 5~300 秒之间")
        if self.proxy and "://" not in self.proxy:
            problems.append("代理地址需要带协议，例如 http://192.168.1.2:7890")
        return problems


def settings_path() -> Path:
    from ..storage import DATA_DIR

    return Path(DATA_DIR) / SETTINGS_FILE_NAME


def load_settings() -> BridgeSettings:
    defaults = BridgeSettings.defaults()
    path = settings_path()
    if not path.is_file():
        return defaults
    try:
        payload = json.loads(path.read_text(encoding="utf-8") or "{}")
    except (OSError, json.JSONDecodeError):
        return defaults
    if not isinstance(payload, dict):
        return defaults
    try:
        return defaults.merged(payload)
    except (TypeError, ValueError):
        return defaults


def save_settings(settings: BridgeSettings) -> None:
    path = settings_path()
    path.parent.mkdir(parents=True, exist_ok=True)
    handle, temp_name = tempfile.mkstemp(dir=path.parent, prefix=".fnos_bridge.", suffix=".tmp")
    try:
        with os.fdopen(handle, "w", encoding="utf-8") as stream:
            json.dump(settings.to_dict(), stream, ensure_ascii=False, indent=2)
        os.chmod(temp_name, 0o600)
        os.replace(temp_name, path)
    except OSError:
        try:
            os.unlink(temp_name)
        except OSError:
            pass
        raise
