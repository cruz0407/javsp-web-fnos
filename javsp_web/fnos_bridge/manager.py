"""飞牛同步的后台调度器：持有状态、日志、定时线程。"""
from __future__ import annotations

import os
import threading
import time
from collections import deque
from datetime import datetime
from typing import Any
from zoneinfo import ZoneInfo

from croniter import croniter

from .config import BridgeSettings, load_settings, save_settings
from .runner import run_once

MAX_LOG_LINES = 800
# 调度与时区：cron 一律按这个时区计算，避免容器 TZ 不是东八区时跑偏
BRIDGE_TZ = ZoneInfo(os.environ.get("JAVSP_FNOS_TZ", "Asia/Shanghai"))


def next_run_timestamp(cron: str, now: float | None = None) -> float:
    """按 BRIDGE_TZ 计算下一次执行时间（epoch 秒）。"""
    base = datetime.fromtimestamp(now if now is not None else time.time(), BRIDGE_TZ)
    return croniter(cron, base).get_next(datetime).timestamp()


class BridgeManager:
    def __init__(self) -> None:
        self._lock = threading.RLock()
        self._wake = threading.Event()
        self._stop = threading.Event()
        self._thread: threading.Thread | None = None
        self._settings: BridgeSettings | None = None
        self._logs: deque[str] = deque(maxlen=MAX_LOG_LINES)
        self._syncing = False
        self._last_run: dict[str, Any] | None = None
        self._next_run: float | None = None

    # ---------- 配置 ----------

    def settings(self) -> BridgeSettings:
        with self._lock:
            if self._settings is None:
                self._settings = load_settings()
            return self._settings

    def save_settings(self, payload: dict[str, Any]) -> tuple[BridgeSettings, list[str]]:
        current = self.settings()
        try:
            merged = current.merged(payload)
        except (TypeError, ValueError) as exc:
            return current, ["设置格式不正确：%s" % exc]
        problems = merged.validate()
        if problems:
            return current, problems
        with self._lock:
            self._settings = merged
            save_settings(merged)
            self._wake.set()
        self.log("[INFO] 设置已保存" + ("（定时已更新）" if merged.cron != current.cron else ""))
        return merged, []

    def reload_settings(self) -> BridgeSettings:
        with self._lock:
            self._settings = load_settings()
            return self._settings

    # ---------- 日志 ----------

    def log(self, message: str) -> None:
        stamp = time.strftime("%H:%M:%S")
        with self._lock:
            self._logs.append("%s %s" % (stamp, message))

    def logs(self, limit: int = 200) -> list[str]:
        with self._lock:
            items = list(self._logs)
        if limit > 0:
            items = items[-limit:]
        return items

    # ---------- 状态 ----------

    def status(self) -> dict[str, Any]:
        settings = self.settings()
        with self._lock:
            last_run = dict(self._last_run) if self._last_run else None
            next_run = self._next_run
            syncing = self._syncing
            running = bool(self._thread and self._thread.is_alive())
            logs_tail = list(self._logs)[-5:]
        return {
            "running": running,
            "syncing": syncing,
            "enabled": settings.enabled,
            "settings": settings.to_dict(),
            "last_run": last_run,
            "next_run": datetime.fromtimestamp(next_run, BRIDGE_TZ).strftime("%Y-%m-%d %H:%M:%S") if next_run else None,
            "next_run_tz": str(BRIDGE_TZ),
            "next_run_ts": next_run,
            "logs_tail": logs_tail,
            "preflight": self.preflight(settings),
        }

    def preflight(self, settings: BridgeSettings | None = None) -> dict[str, Any]:
        settings = settings or self.settings()
        dirs = []
        for item in settings.media_dirs:
            dirs.append({"path": item, "exists": os.path.isdir(item)})
        return {
            "media_dirs": dirs,
            "trim_db": {"path": settings.trim_db, "exists": os.path.isfile(settings.trim_db)},
            "trim_img_dir": {"path": settings.trim_img_dir, "exists": os.path.isdir(settings.trim_img_dir)},
        }

    # ---------- 调度 ----------

    def start(self) -> None:
        with self._lock:
            if self._thread and self._thread.is_alive():
                return
            self._stop.clear()
            self._thread = threading.Thread(target=self._loop, name="fnos-bridge-scheduler", daemon=True)
            self._thread.start()
        self.log("[INFO] 飞牛同步调度器已启动")
        if os.environ.get("JAVSP_FNOS_RUN_ON_START", "").strip().lower() in ("1", "true", "yes", "on"):
            self.log("[INFO] 容器启动后先执行一次同步")
            self.run_now()

    def stop(self) -> None:
        self._stop.set()
        self._wake.set()
        thread = self._thread
        if thread and thread.is_alive():
            thread.join(timeout=2)

    def _loop(self) -> None:
        while not self._stop.is_set():
            try:
                settings = self.settings()
                if not settings.enabled:
                    with self._lock:
                        self._next_run = None
                    self._wake.wait(30)
                    self._wake.clear()
                    continue
                now = time.time()
                with self._lock:
                    if self._next_run is None or self._next_run <= now:
                        self._next_run = next_run_timestamp(settings.cron, now)
                remaining = max(1.0, self._next_run - now)
                if self._wake.wait(min(remaining, 30)):
                    self._wake.clear()
                    # 设置变化：重新计算下一次时间
                    with self._lock:
                        self._next_run = None
                    continue
                self.run_now()
            except Exception as exc:  # noqa: BLE001
                self.log("[ERROR] 调度异常：%s" % exc)
                time.sleep(30)

    # ---------- 执行 ----------

    def run_now(self, dry_run: bool = False, block: bool = False) -> dict[str, Any]:
        with self._lock:
            if self._syncing:
                return {"started": False, "reason": "正在同步中，请稍候"}
            self._syncing = True
        result: dict[str, Any] = {}

        def worker() -> None:
            nonlocal result
            try:
                summary = run_once(self.settings(), self.log, dry_run=dry_run)
                summary["dry_run"] = bool(dry_run)
                with self._lock:
                    self._last_run = summary
                result.update(summary)
            except Exception as exc:  # noqa: BLE001
                self.log("[ERROR] 同步失败：%s" % exc)
                with self._lock:
                    self._last_run = {
                        "dry_run": bool(dry_run),
                        "started_at": time.time(),
                        "finished_at": time.time(),
                        "found": 0,
                        "updated": 0,
                        "skipped": 0,
                        "failed": 0,
                        "duration": 0.0,
                        "error": str(exc),
                        "results": [],
                    }
                result.update(self._last_run or {})
            finally:
                with self._lock:
                    self._syncing = False

        thread = threading.Thread(target=worker, name="fnos-bridge-run", daemon=True)
        thread.start()
        if block:
            thread.join()
            return {"started": True, **result}
        return {"started": True}

    def wait_idle(self, timeout: float = 60.0) -> None:
        deadline = time.time() + timeout
        while time.time() < deadline:
            with self._lock:
                if not self._syncing:
                    return
            time.sleep(0.1)


manager = BridgeManager()
