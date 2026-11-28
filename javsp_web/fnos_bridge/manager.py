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
        self._auto_sync_due: float | None = None
        self._auto_sync_revision = 0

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
            self._next_run = None
            if not merged.auto_sync_after_scrape:
                self._auto_sync_due = None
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

    def history(self) -> list[dict]:
        from .history import load_runs
        try:
            records=load_runs()
            with self._lock:
                if self._last_run is None and records:
                    self._last_run=records[0]
            return records
        except (OSError,ValueError) as exc:
            self.log('[ERROR] 同步历史读取失败：%s' % exc)
            return []

    def status(self) -> dict[str, Any]:
        if self._last_run is None:
            self.history()
        settings = self.settings()
        with self._lock:
            last_run = dict(self._last_run) if self._last_run else None
            next_run = self._next_run
            syncing = self._syncing
            running = bool(self._thread and self._thread.is_alive())
            logs_tail = list(self._logs)[-5:]
            auto_due = self._auto_sync_due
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
            "auto_sync_pending": auto_due is not None,
            "auto_sync_due_ts": auto_due,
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
        with self._lock:
            self._auto_sync_due = None

    def notify_scrape_completed(self) -> bool:
        """Coalesce successful scrapes without blocking the scrape worker."""
        with self._lock:
            if not self.settings().auto_sync_after_scrape:
                return False
            first = self._auto_sync_due is None
            self._auto_sync_due = time.time() + 30
            self._auto_sync_revision += 1
            self._wake.set()
        if first:
            self.log("[INFO] 刮削成功，等待 30 秒合并后自动同步飞牛影视")
        return True

    def _tick(self, now: float) -> float:
        """Only run when a deadline is due; a 30s heartbeat is not a trigger."""
        settings = self.settings()
        with self._lock:
            if not settings.enabled:
                self._next_run = None
            elif self._next_run is None:
                self._next_run = next_run_timestamp(settings.cron, now)
            if not settings.auto_sync_after_scrape:
                self._auto_sync_due = None
            cron_due = self._next_run is not None and self._next_run <= now
            auto_due = self._auto_sync_due is not None and self._auto_sync_due <= now
            revision = self._auto_sync_revision
        if cron_due or auto_due:
            started = self.run_now().get("started")
            if started:
                with self._lock:
                    if cron_due:
                        self._next_run = next_run_timestamp(settings.cron, now)
                    if auto_due and self._auto_sync_revision == revision:
                        self._auto_sync_due = None
        with self._lock:
            deadlines = [value for value in (self._next_run, self._auto_sync_due) if value is not None]
        return max(1.0, min([30.0] + [value - now for value in deadlines]))

    def _loop(self) -> None:
        while not self._stop.is_set():
            try:
                self._wake.clear()
                self._wake.wait(self._tick(time.time()))
            except Exception as exc:  # noqa: BLE001
                self.log("[ERROR] 调度异常：%s" % exc)
                self._wake.wait(30)

    # ---------- 执行 ----------

    def edit_database(self, operation):
        """Serialize manual DB edits with sync starts and settings changes."""
        from .database import DatabaseError
        with self._lock:
            if self._syncing:
                raise DatabaseError('正在同步中，请等待同步完成后保存。', 409)
            result = operation(self.settings().trim_db)
            if result.get('changed'):
                self.log('[INFO] 数据库手动编辑已保存：%s' % ', '.join(result['changed']))
            return result

    def run_now(self, dry_run: bool = False, block: bool = False, *, refresh_subtitles: bool = False) -> dict[str, Any]:
        with self._lock:
            if self._syncing:
                return {"started": False, "reason": "正在同步中，请稍候"}
            self._syncing = True
        result: dict[str, Any] = {}

        def worker() -> None:
            nonlocal result
            try:
                summary = run_once(self.settings(), self.log, dry_run=dry_run)
                if refresh_subtitles and not dry_run:
                    from ..subtitles import refresh_fnos_subtitles

                    message = refresh_fnos_subtitles()
                    self.log(('[WARN] ' if message.startswith('飞牛字幕刷新失败') else '[INFO] ') + message)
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
                    from .history import append_run
                    try:
                        self._last_run=append_run(self._last_run or {})
                    except (OSError,ValueError) as exc:
                        self.log('[ERROR] 同步已结束，但历史保存失败：%s' % exc)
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
