# Generates the golden task_fingerprint values pinned by
# TestPreviewTaskFingerprintGolden. Replicates local_preview.task_fingerprint
# (javsp_web/local_preview.py) without importing the web package.
# Run: python -X utf8 gen_preview_fingerprint.py
import hashlib
import json


def task_fingerprint(item):
    organizer = item.get('file_organizer')
    if not isinstance(organizer, dict):
        organizer = {}
    progress = item.get('progress')
    if not isinstance(progress, dict):
        progress = {}
    output = progress.get('output')
    if not isinstance(output, dict):
        output = {}
    payload = {
        'id': str(item.get('id') or ''),
        'task_type': str(item.get('task_type') or ''),
        'input_directory': str(item.get('input_directory') or ''),
        'input_files': [str(path) for path in item.get('input_files') or [] if path],
        'organized_files': [str(path) for path in organizer.get('organized_files') or [] if path],
        'save_dir': str(output.get('save_dir') or item.get('save_dir') or ''),
    }
    text = json.dumps(payload, ensure_ascii=False, sort_keys=True)
    return hashlib.sha256(text.encode('utf-8')).hexdigest()[:32], text


ITEMS = [
    {"id": "task-1", "task_type": "scrape", "input_directory": "/video/ABP-123.mp4",
     "input_files": ["/video/ABP-123.mp4"],
     "file_organizer": {"organized_files": ["/out/ABP-123/ABP-123.mp4"]},
     "progress": {"output": {"save_dir": "/out/ABP-123"}}},
    {"id": "\u4efb\u52a1-2", "task_type": "",
     "input_directory": "/video/\u4e2d\u6587 \u76ee\u5f55/FC2-1234567.mp4",
     "input_files": ["/video/\u4e2d\u6587 \u76ee\u5f55/FC2-1234567.mp4", ""],
     "save_dir": "/out/\u4e2d\u6587"},
    {},
]

if __name__ == '__main__':
    for item in ITEMS:
        fingerprint, text = task_fingerprint(item)
        print(fingerprint)
        print(text)
