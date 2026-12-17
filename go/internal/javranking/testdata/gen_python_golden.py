"""Regenerate testdata/python_golden.json from CPython 3.12.

Run from anywhere: `python go/internal/javranking/testdata/gen_python_golden.py`.
The script imports javsp_web.javranking from the repository checkout and writes
the golden file next to itself (LF line endings, UTF-8) so the Go parity tests
(go/internal/javranking/python_golden_test.go) replay the exact Python outputs.
"""
import json
import sys
import tempfile
from datetime import UTC, datetime
from pathlib import Path
from unittest.mock import patch

REPO = Path(__file__).resolve().parents[4]
sys.path.insert(0, str(REPO))
from javsp_web import javranking as j  # noqa: E402


def markdown(slug, rows, title='榜单'):
    lines = [f'# {title}', '', f'Canonical HTML: {j.BASE}{slug}/',
             '更新于: 2026-01-02T03:04:05.000Z', '', '## 完整榜单', '',
             '| Rank | Code | Title | Video |', '| ---: | --- | --- | --- |']
    for rank, code, name, video in rows:
        name = name if name is not None else ''
        video = f'[查看榜单]({j.SITE}videos/{video}/)' if video else ''
        lines.append(f'| {rank} | {code} | {name} | {video} |')
    return '\n'.join(lines) + '\n'


def month_index(months):
    lines = ['# 榜单目录', '', f'Canonical HTML: {j.BASE}', '']
    for period in months:
        lines.append(f'- [DMM]({j.BASE}dmm-monthly-{period}/) · '
                     f'Markdown: {j.BASE}dmm-monthly-{period}.md')
    return '\n'.join(lines) + '\n'


def board_page(covers):
    films = [{'code': code, 'coverUrl': cover} for code, cover in covers.items()]
    return ('<html><script type="application/json" data-films-json>'
            f'{json.dumps(films, ensure_ascii=False)}</script></html>')


def awarded_markdown(ids):
    return (f'# 全站神作总榜 TOP 100\n\nCanonical HTML: {j.SITE}{j.AWARDED}/\n\n'
            + f'- [算法]({j.SITE}algorithm.md)\n'
            + '\n'.join(f'- [作品]({j.SITE}videos/{key}/)' for key in ids) + '\n')


def detail(code, cover=''):
    script = f'<script type="application/ld+json">{json.dumps({"@type": "Movie", "image": cover})}</script>' if cover else ''
    return f'<html><p class="video-code">{code}</p>{script}</html>'


golden = {}

parse_table_cases = []
def add_table(name, slug, content):
    entry = {"name": name, "slug": slug, "content": content}
    try:
        rows = j.parse_table(content, slug)
    except j.JavRankingError as exc:
        entry["error"] = str(exc)
        entry["rows"] = []
    else:
        entry["error"] = ""
        entry["rows"] = rows
    parse_table_cases.append(entry)

add_table("dmm_weekly_sample", "dmm-weekly", markdown("dmm-weekly", [(1, 'ABC-001', 'First', '1'), (3, 'DEF-002', 'Second', '2')]))
add_table("weekly_hot_sample", "javranking-hottest-top250-weekly", markdown("javranking-hottest-top250-weekly", [(1, 'GHI-003', 'Hot', '3')]))
add_table("javlibrary_sample", "javlibrary-top250", markdown("javlibrary-top250", [(1, 'JKL-004', 'Rated', '4')]))
add_table("full_width_dedup", "dmm-weekly", markdown("dmm-weekly", [
    (1, 'ＡＢＣ＿００１', 'Full width', '10'),
    (3, 'ABC001', 'Duplicate', '11'),
    (4, 'XYZ-9', '', None),
    (7, 'DEF-2', 'Second', '12'),
]))
add_table("monthly_gaps", "dmm-monthly-2026-10", markdown("dmm-monthly-2026-10", [
    (1, 'MON-001', 'First', '11'), (3, 'MON-003', 'Third', '12'), (100, 'MON-100', 'Last', '13')]))
add_table("monthly_slug_mismatch", "dmm-monthly-2026-11", markdown("dmm-monthly-2026-10", [(1, 'MON-001', 'First', '11')]))
add_table("unknown_slug_source", "custom-board", markdown("custom-board", [(1, 'ABC-001', 'First', '1')]))
add_table("no_canonical", "dmm-weekly", '| Rank | Code |\n| --- | --- |')
add_table("no_header", "dmm-weekly", f'Canonical HTML: {j.BASE}dmm-weekly/\n')
add_table("empty_table", "dmm-weekly", f'Canonical HTML: {j.BASE}dmm-weekly/\n| Rank | Code | Title | Video |\n| --- | --- | --- | --- |\n')
add_table("too_many_invalid", "dmm-weekly", f'Canonical HTML: {j.BASE}dmm-weekly/\n| Rank | Code | Title | Video |\n| --- | --- | --- | --- |\n| 1 | ABC-001 | Ok | |\n| 2 | invalid | Bad | |\n')
add_table("rank_zero", "dmm-weekly", f'Canonical HTML: {j.BASE}dmm-weekly/\n| Rank | Code | Title | Video |\n| --- | --- | --- | --- |\n| 0 | ABC-001 | Ok | |\n')
add_table("rank_negative", "dmm-weekly", f'Canonical HTML: {j.BASE}dmm-weekly/\n| Rank | Code | Title | Video |\n| --- | --- | --- | --- |\n| -1 | ABC-001 | Ok | |\n')
add_table("rank_nonnumeric", "dmm-weekly", f'Canonical HTML: {j.BASE}dmm-weekly/\n| Rank | Code | Title | Video |\n| --- | --- | --- | --- |\n| x | ABC-001 | Ok | |\n')
add_table("out_of_order", "dmm-weekly", f'Canonical HTML: {j.BASE}dmm-weekly/\n| Rank | Code | Title | Video |\n| --- | --- | --- | --- |\n| 3 | ABC-003 | A | |\n| 1 | ABC-001 | B | |\n| 2 | ABC-002 | C | |\n')
add_table("dup_codes", "dmm-weekly", f'Canonical HTML: {j.BASE}dmm-weekly/\n| Rank | Code | Title | Video |\n| --- | --- | --- | --- |\n| 3 | ABC-003 | A | |\n| 1 | ABC-003 | B | |\n| 2 | abc003 | C | |\n')
add_table("two_cells", "dmm-weekly", f'Canonical HTML: {j.BASE}dmm-weekly/\n| Rank | Code | Title | Video |\n| --- | --- | --- | --- |\n| 2 | ABC-001 |\n')
add_table("leading_double_pipe", "dmm-weekly", f'Canonical HTML: {j.BASE}dmm-weekly/\n| Rank | Code | Title | Video |\n| --- | --- | --- | --- |\n|| 1 | ABC-001 | Ok | |\n')
add_table("separator_alt", "dmm-weekly", f'Canonical HTML: {j.BASE}dmm-weekly/\n| Rank | Code | Title | Video |\n|:--|--:|---|---|\n| 1 | ABC-001 | Ok | |\n')
add_table("blank_line_stops", "dmm-weekly", f'Canonical HTML: {j.BASE}dmm-weekly/\n| Rank | Code | Title | Video |\n| --- | --- | --- | --- |\n| 2 | ABC-002 | A | |\n\n| 1 | ABC-001 | B | |\n')
golden["parse_table"] = parse_table_cases

golden["month_period"] = []
for value in ('2026-11', '2026-1', '2026-13', '2026-00', '1999-12', '2101-01', '2026/11', '', None, 202611):
    golden["month_period"].append({"value": value, "period": j.month_period(value)})

month_index_cases = []
def add_month_index(name, content):
    entry = {"name": name, "content": content}
    try:
        entry["months"] = list(j.parse_month_index(content))
        entry["error"] = ""
    except j.JavRankingError as exc:
        entry["months"] = []
        entry["error"] = str(exc)
    month_index_cases.append(entry)

add_month_index("valid_and_invalid", month_index(['2026-11', '2026-10', '2025-12', '2026-13', '2024-00', '2026-11']))
add_month_index("single", f'Canonical HTML: {j.BASE}\n- {j.BASE}dmm-monthly-2027-01.md\n')
add_month_index("no_canonical", '- dmm-monthly-2026-11.md')
add_month_index("no_links", f'Canonical HTML: {j.BASE}\n')
add_month_index("trimmed_canonical", f'  Canonical HTML: {j.BASE}  \n')
golden["parse_month_index"] = month_index_cases

norm_cases = []
for value in ('ＡＢＣ＿００１', 'abc-001', ' FC2-PPV-1234567 ', 'abc001', 'XYZ-9', 'DEF-2', '123456',
              'Heydouga_1234', 'ｆｃ２\u3000ｐｐｖ\u3000１２３４５６７', 'ABC-001\n', 'ABC 001',
              'ABC_001', 'ABC+001', 'ABC.001', '', None):
    norm_cases.append({
        "value": value,
        "valid_code": j.valid_code(value) if isinstance(value, str) else None,
        "normalize": j.normalize_number(value),
    })
golden["normalize_number"] = norm_cases

cover_cases = []
for value in (
    'https://static.javranking.cc/video/cover/12.webp',
    'https://static.javranking.cc/video/cover/1.jpg',
    'https://static.javranking.cc/video/cover/1.jpeg',
    'https://static.javranking.cc/video/cover/1.png',
    'https://static.javranking.cc/video/cover/1.gif',
    'https://static.javranking.cc/video/cover/1234567890123.webp',
    'https://c0.jdbstatic.com/covers/x8/X8N5.jpg',
    'https://jdbstatic.com/covers/x8/X8N5.jpg',
    'https://evil.javranking.cc/video/cover/1.webp',
    'http://static.javranking.cc/video/cover/1.webp',
    'https://user:pass@static.javranking.cc/video/cover/1.webp',
    'https://user@static.javranking.cc/video/cover/1.webp',
    'https://@static.javranking.cc/video/cover/1.webp',
    'https://STATIC.JAVRANKING.CC/video/cover/1.webp',
    'https://static.javranking.cc/video/cover/1.webp?x=1',
    'https://static.javranking.cc/video/cover/01.webp#frag',
    'https://jdbstatic.com/covers/X8N5.webp',
    'https://jdbstatic.com/covers/a/b-c_d.jpg',
    'https://jdbstatic.com/covers/.webp',
    'notaurl', '', None,
    'https://static.javranking.cc:443/video/cover/1.webp',
):
    cover_cases.append({"value": value, "url": j.cover_url(value)})
golden["cover_url"] = cover_cases

board_cover_cases = []
def add_board_covers(name, content):
    board_cover_cases.append({"name": name, "content": content, "covers": j.parse_board_covers(content)})

add_board_covers("empty", '<html></html>')
add_board_covers("broken_json", '<html><script data-films-json>[</script></html>')
add_board_covers("http_cover", '<script data-films-json>[{"code":"ABC-001","coverUrl":"http://static.javranking.cc/video/cover/1.webp"}]</script>')
add_board_covers("wrong_path", '<script data-films-json>[{"code":"ABC-001","coverUrl":"https://static.javranking.cc/video/other/x.webp"}]</script>')
add_board_covers("jdb_both_keys", '<script data-films-json>[{"videoId":928,"code":"MEK-008","coverUrl":"https://c0.jdbstatic.com/covers/x8/X8N5.jpg"}]</script>')
add_board_covers("jdb_bool_id", '<script data-films-json>[{"videoId":true,"code":"MEK-008","coverUrl":"https://c0.jdbstatic.com/covers/x8/X8N5.jpg"}]</script>')
add_board_covers("jdb_zero_id", '<script data-films-json>[{"videoId":0,"code":"MEK-008","coverUrl":"https://c0.jdbstatic.com/covers/x8/X8N5.jpg"}]</script>')
add_board_covers("jdb_float_id", '<script data-films-json>[{"videoId":928.0,"code":"MEK-008","coverUrl":"https://c0.jdbstatic.com/covers/x8/X8N5.jpg"}]</script>')
add_board_covers("override_cover", '<script data-films-json>[{"videoId":928,"code":"MEK-008","coverUrl":"https://c0.jdbstatic.com/covers/x8/X8N5.jpg"},{"videoId":928,"code":"","coverUrl":"https://static.javranking.cc/video/cover/2.webp"}]</script>')
add_board_covers("not_list", '<script data-films-json>{"a":1}</script>')
add_board_covers("mixed_list", '<script data-films-json>[1,"x",null,{"code":"","coverUrl":""}]</script>')
add_board_covers("typed_script", '<script type="application/json" data-films-json>[{"code":"ABC-001","coverUrl":"https://static.javranking.cc/video/cover/1.webp"}]</script>')
add_board_covers("two_scripts", '<script data-films-json>[{"code":"ABC-001","coverUrl":"https://static.javranking.cc/video/cover/1.webp"}]</script><script data-films-json>[{"code":"ZZZ-001","coverUrl":"https://static.javranking.cc/video/cover/9.webp"}]</script>')
golden["parse_board_covers"] = board_cover_cases

detail_cases = []
def add_detail(name, content):
    entry = {"name": name, "content": content}
    try:
        code, cover = j.parse_video_detail(content)
    except j.JavRankingError as exc:
        entry.update({"code": "", "cover": "", "error": str(exc)})
    else:
        entry.update({"code": code, "cover": cover, "error": ""})
    detail_cases.append(entry)

add_detail("basic", '<html><p class="video-code">abc-001</p></html>')
add_detail("trim", '<html><p class="video-code">  ABC-001  </p></html>')
add_detail("class_tokens", '<html><p class="a video-code b">ABC-001</p></html>')
add_detail("comment_inside", '<html><p class="video-code">ABC-0<!-- x -->01</p></html>')
add_detail("two_codes", '<html><p class="video-code">ABC-001</p><p class="video-code">DEF-002</p></html>')
add_detail("empty", '<html><p class="video-code"></p></html>')
add_detail("invalid", '<html><p class="video-code">invalid</p></html>')
add_detail("entity", '<html><p class="video-code">ABC&#45;001</p></html>')
add_detail("single_quote", "<html><p class='video-code'>ABC-001</p></html>")
add_detail("unclosed", '<p class="video-code">ABC-001')
add_detail("self_closing", '<p class="video-code"/>ABC-001')
add_detail("upper_tag", '<P CLASS=video-code>ABC-001</P>')
add_detail("tab_class", '<p class="video-code\tx">ABC-001</p>')
add_detail("nested_tag", '<p class="video-code">ABC-0<b>01</b></p>')
add_detail("duplicate_class_win", '<p class="x" class="video-code">ABC-001</p>')
add_detail("duplicate_class_lose", '<p class="video-code" class="x">ABC-001</p>')
add_detail("wrong_tag", '<div class="video-code">ABC-001</div>')
add_detail("escaped_lt", '<p class="video-code">&lt;ABC-001&gt;</p>')
add_detail("numeric_entity", '<p class="video-code">&#65;BC-001</p>')
add_detail("hex_entity", '<p class="video-code">ABC&#x2d;001</p>')
add_detail("ld_cover", '<script type="application/ld+json">{"@type":"Movie","image":"https://static.javranking.cc/video/cover/5.webp"}</script><p class="video-code">ABC-001</p>')
add_detail("ld_cover_obj", '<script TYPE="application/ld+json">{"image":{"url":"https://static.javranking.cc/video/cover/6.webp"}}</script><p class="video-code">ABC-001</p>')
add_detail("ld_bad_then_good", '<script type="application/ld+json">{bad json}</script><script type="application/ld+json">{"image":"https://static.javranking.cc/video/cover/7.webp"}</script><p class="video-code">ABC-001</p>')
add_detail("ld_list", '<script type="application/ld+json">[{"a":{"b":1}},{"image":"https://static.javranking.cc/video/cover/8.webp"}]</script><p class="video-code">ABC-001</p>')
add_detail("ld_evil", '<script type="application/ld+json">{"image":"https://evil.example/x.webp"}</script><p class="video-code">ABC-001</p>')
golden["parse_video_detail"] = detail_cases

ids = [str(i) for i in range(1, 101)]
awarded_cases = []
def add_awarded(name, content):
    entry = {"name": name, "content": content}
    try:
        entry["ids"] = j.parse_awarded_ids(content)
        entry["error"] = ""
    except j.JavRankingError as exc:
        entry["ids"] = []
        entry["error"] = str(exc)
    awarded_cases.append(entry)

add_awarded("ok", awarded_markdown(ids))
add_awarded("too_few", awarded_markdown(ids[:99]))
add_awarded("duplicate", awarded_markdown(ids[:99] + ['1']))
add_awarded("extra_text", awarded_markdown(ids).replace(f'- [作品]({j.SITE}videos/1/)', f'- [作品]({j.SITE}videos/1/) extra'))
add_awarded("no_canonical", '- [作品](https://javranking.cc/zh-hans/videos/1/)\n')
golden["parse_awarded_ids"] = awarded_cases

schedule_cases = []
with patch.object(j, 'local_now', return_value=datetime(2026, 12, 14, 4, 20, tzinfo=UTC)):
    for name, stored in (
        ("fresh", None),
        ("enabled", {"enabled": True, "cron": "20 4 * * 1", "last_run_key": "k",
                     "last_run_at": "2026-12-07T04:20:05+00:00",
                     "last_result": "已刷新 4/4 个榜单", "last_failed": []}),
        ("disabled", {"enabled": False, "cron": "0 5 * * *"}),
        ("invalid_cron", {"enabled": True, "cron": "bad"}),
    ):
        with tempfile.TemporaryDirectory() as temp:
            path = Path(temp) / 'schedule.json'
            if stored is not None:
                path.write_text(json.dumps(stored, ensure_ascii=False, indent=2), encoding='utf-8')
            sync = j.JavRankingSync(path, None, clock=lambda: 1000)
            settings = sync.settings()
            schedule_cases.append({"name": name, "stored": stored, "settings": settings,
                                   "settings_json": json.dumps(settings, ensure_ascii=False, separators=(',', ':'))})
golden["schedule_settings"] = schedule_cases


def sync_run_case(name, fail=()):
    """Run JavRankingSync.refresh_all against a deterministic fake cache."""
    class FakeCache:
        def get(self, source, period, refresh=False):
            if source in fail:
                from javsp_web.discovery import SourceError
                raise SourceError('来源超时')
            return {'items': [{'code': 'ABC-001', 'rank': 1}], 'stale': False, 'error': ''}

    with tempfile.TemporaryDirectory() as temp:
        path = Path(temp) / 'schedule.json'
        with patch.object(j, 'local_now', return_value=datetime(2026, 12, 14, 4, 20, tzinfo=UTC)):
            sync = j.JavRankingSync(path, FakeCache(), clock=lambda: 1000)
            sync.configure(True, '20 4 * * 1')
            if not sync.refresh_all():
                raise RuntimeError('refresh_all refused to start')
            result = sync.wait(timeout=3)
            if result is None:
                raise RuntimeError('sync.wait returned None')
            settings = sync.settings()
            return {
                "name": name,
                "message": result['message'],
                "result_sources": list(result['results'].keys()),
                "error_sources": list(result['errors'].keys()),
                "result_values": list(result['results'].values()),
                "settings": settings,
                "settings_json": json.dumps(settings, ensure_ascii=False, separators=(',', ':')),
                # Normalise Windows text-mode CRLF so the golden matches the Linux
                # (production) bytes Python writes with storage._write_json.
                "file": path.read_bytes().decode('utf-8').replace('\r\n', '\n'),
            }


golden["sync_run"] = [
    sync_run_case("all_four_ok"),
    sync_run_case("awarded_fails", fail={'javranking_awarded'}),
]

golden["json_files"] = {
    "months": json.dumps({'timestamp': 10000.0, 'months': ['2026-11', '2026-10']}, ensure_ascii=False, indent=2),
    "months_empty": json.dumps({'timestamp': 10000.0, 'months': []}, ensure_ascii=False, indent=2),
    "schedule": json.dumps({'enabled': True, 'cron': '20 4 * * 1'}, ensure_ascii=False, indent=2),
}

out = Path(sys.argv[1]) if len(sys.argv) > 1 else Path(__file__).resolve().parent / "python_golden.json"
out.parent.mkdir(parents=True, exist_ok=True)
out.write_bytes((json.dumps(golden, ensure_ascii=False, indent=1) + "\n").encode('utf-8'))
print("wrote", out, out.stat().st_size)
