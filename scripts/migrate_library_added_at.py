"""检查/执行影片首次入库时间迁移（只在指定的 tasks.db 副本上操作）。

默认 dry-run，只统计按影片身份可恢复与不可恢复的早期成功记录：

    python scripts/migrate_library_added_at.py --db D:/copy/tasks.db
    python scripts/migrate_library_added_at.py --db D:/copy/tasks.db --apply
    python scripts/migrate_library_added_at.py --db D:/copy/tasks.db --rollback

可恢复：同一影片身份下存在成功刮削记录的 finished_at；取最早一条作为首次入库。
不可恢复：只有扫描索引记录或缺少成功完成时间的身份，写入空 added_at 固定为未知，
排序回落到记录证据，绝不使用任务创建时间或文件 mtime 猜测。
"""
from __future__ import annotations

import argparse
import json
import sqlite3
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT))

from javsp_web import storage, task_store  # noqa: E402


def _open(path: Path):
    db = sqlite3.connect(f'file:{path.as_posix()}?mode=ro', uri=True)
    db.row_factory = sqlite3.Row
    return db


def _use(path: Path):
    storage.TASKS_DB_FILE = path
    storage.TASKS_FILE = path.with_name('tasks.json')


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument('--db', type=Path, default=storage.TASKS_DB_FILE, help='tasks.db 副本路径')
    parser.add_argument('--apply', action='store_true', help='写入首次入库时间与影片身份表')
    parser.add_argument('--rollback', action='store_true', help='删除迁移写入的首次入库数据')
    parser.add_argument('--json', action='store_true', help='输出单行 JSON')
    args = parser.parse_args()
    path = args.db.expanduser().resolve()
    if not path.is_file():
        raise SystemExit(f'tasks.db 不存在：{path}')
    if args.apply and args.rollback:
        raise SystemExit('--apply 与 --rollback 不能同时使用')
    if args.rollback:
        _use(path)
        with task_store.connection() as db:
            cleared = task_store.rollback_film_added(db)
        result = {'db': str(path), 'rolled_back_records': cleared}
    elif args.apply:
        _use(path)
        with task_store.connection() as db:
            result = {'db': str(path), 'applied': task_store.migrate_film_added(db)}
    else:
        with _open(path) as db:
            counts, _, _ = task_store._film_added_plan(db)
        result = {'db': str(path), 'dry_run': counts}
    print(json.dumps(result, ensure_ascii=False) if args.json else json.dumps(result, ensure_ascii=False, indent=2))
    return 0


if __name__ == '__main__':
    raise SystemExit(main())
