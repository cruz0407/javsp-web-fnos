#!/usr/bin/env python3
"""Record/compare Python javsp.nfo.write_nfo goldens for go/internal/nfo.

Usage (from the repo root, or anywhere):
  python go/internal/nfo/testdata/record_golden.py
      Re-record testdata/golden/*.nfo + testdata/golden_manifest.json from
      synthetic cases and every vendor/JavSP/unittest/data fixture using the
      real Python write_nfo. The script re-execs itself with PYTHONHASHSEED=0
      so Python's list(set(...)) genre/tag order is reproducible for the
      golden snapshot.

  python go/internal/nfo/testdata/record_golden.py --compare <go-output-dir>
      Compare Go outputs dumped by:
        go test ./internal/nfo -run TestParityAgainstPythonGolden \
            -args -parity-out <go-output-dir>
      against the recorded Python goldens and print a byte-diff parity table.
      Differences are classified as exact / genre_tag_order (only the order of
      contiguous <genre> or <tag> blocks differs, attributable to Python's
      randomized set iteration) / diff (everything else, failure).
"""

from __future__ import annotations

import argparse
import copy
import hashlib
import importlib
import json
import os
import re
import shutil
import subprocess
import sys
import tempfile
from pathlib import Path

HERE = Path(__file__).resolve().parent
REPO = HERE.parents[3]
VENDOR = REPO / "vendor" / "JavSP"

SYNTHETIC_CASES = HERE / "synthetic_cases.json"
GOLDEN_DIR = HERE / "golden"
MANIFEST = HERE / "golden_manifest.json"


def ensure_hash_seed() -> None:
    if os.environ.get("PYTHONHASHSEED") == "0":
        return
    if os.environ.get("_NFO_GOLDEN_REEXEC") == "1":
        return
    env = dict(os.environ)
    env["PYTHONHASHSEED"] = "0"
    env["_NFO_GOLDEN_REEXEC"] = "1"
    result = subprocess.run(
        [sys.executable, str(Path(__file__).resolve())] + sys.argv[1:],
        env=env,
    )
    raise SystemExit(result.returncode)


def slugify(case_id: str) -> str:
    slug = re.sub(r"[^A-Za-z0-9._-]+", "_", case_id).strip("_")
    return slug or "case"


def deep_merge(base: dict, override: dict) -> dict:
    result = copy.deepcopy(base)
    for key, value in (override or {}).items():
        if isinstance(value, dict) and isinstance(result.get(key), dict):
            result[key] = deep_merge(result[key], value)
        else:
            result[key] = copy.deepcopy(value)
    return result


def load_vendor_modules():
    sys.path.insert(0, str(VENDOR))
    yaml = importlib.import_module("yaml")
    confz = importlib.import_module("confz")
    javsp_config = importlib.import_module("javsp.config")
    javsp_datatype = importlib.import_module("javsp.datatype")
    javsp_nfo = importlib.import_module("javsp.nfo")
    return (
        yaml,
        confz.DataSource,
        javsp_config.Cfg,
        javsp_config.scoped_config,
        javsp_datatype.MovieInfo,
        javsp_nfo.write_nfo,
    )


def vendor_title_pattern(MovieInfo, Cfg) -> str:
    pattern = Cfg().summarizer.nfo.title_pattern
    return pattern


def make_movie_info(data: dict, MovieInfo):
    dvdid = data.get("dvdid")
    cid = data.get("cid")
    if isinstance(dvdid, str) and dvdid:
        info = MovieInfo(dvdid)
    elif isinstance(cid, str) and cid:
        info = MovieInfo(None, cid=cid)
    else:
        info = MovieInfo("__nfo_golden_placeholder__")
        info.dvdid = None
        info.cid = None
    allowed = set(vars(info).keys())
    for key, value in data.items():
        if key in allowed:
            setattr(info, key, value)
    return info


def load_synthetic_cases() -> list[dict]:
    raw = json.loads(SYNTHETIC_CASES.read_text(encoding="utf-8"))
    cases = []
    for item in raw:
        case = {
            "id": item["id"],
            "source": "synthetic",
            "info": copy.deepcopy(item.get("info", {})),
            "nfo_title": item.get("nfo_title"),
            "config": copy.deepcopy(item.get("config", {})),
        }
        if "ori_plot" in item:
            case["ori_plot"] = item["ori_plot"]
        if "expect_error" in item and item["expect_error"]:
            case["declared_error"] = item["expect_error"]
        cases.append(case)
    return cases


def load_vendor_cases(Cfg, MovieInfo, title_pattern: str) -> list[dict]:
    cases = []
    data_dir = VENDOR / "unittest" / "data"
    for path in sorted(data_dir.glob("*.json")):
        raw = json.loads(path.read_text(encoding="utf-8"))
        info = MovieInfo(from_file=str(path))
        dic = info.get_info_dic()
        nfo_title = title_pattern.format(**dic)
        cases.append(
            {
                "id": "vendor/" + path.stem,
                "source": "vendor/JavSP/unittest/data/" + path.name,
                "info": raw,
                "nfo_title": nfo_title,
                "config": {},
            }
        )
    return cases


def load_constructed_cases(MovieInfo, title_pattern: str) -> list[dict]:
    cases = []

    def from_fixture(name: str, case_id: str, mutate):
        path = VENDOR / "unittest" / "data" / name
        raw = json.loads(path.read_text(encoding="utf-8"))
        info_snapshot = copy.deepcopy(raw)
        mutate(info_snapshot)
        info = make_movie_info(info_snapshot, MovieInfo)
        dic = info.get_info_dic()
        nfo_title = title_pattern.format(**dic)
        return {
            "id": case_id,
            "source": "constructed from vendor/JavSP/unittest/data/" + name,
            "info": info_snapshot,
            "nfo_title": nfo_title,
            "config": {},
        }

    def translated_plot(data: dict):
        data["plot"] = "翻訳済みの紹介文 & <b>test</b> — 改行\n二行目「」"

    case = from_fixture("ABP-647 (airav).json", "constructed/translated_plot", translated_plot)
    source_raw = json.loads(
        (VENDOR / "unittest" / "data" / "ABP-647 (airav).json").read_text(encoding="utf-8")
    )
    case["ori_plot"] = source_raw.get("plot") or ""
    cases.append(case)

    def manual_title(data: dict):
        return

    case = from_fixture("080719-976 (airav).json", "constructed/manual_nfo_title", manual_title)
    case["nfo_title"] = "[MANUAL] " + case["info"].get("dvdid", "") + " カスタム <タイトル> & 测试"
    case["ori_plot"] = case["info"].get("plot") or ""
    cases.append(case)
    return cases


def record() -> int:
    yaml, DataSource, Cfg, scoped_config, MovieInfo, write_nfo = load_vendor_modules()
    base_cfg = yaml.safe_load((VENDOR / "config.yml").read_text(encoding="utf-8"))
    title_pattern = vendor_title_pattern(MovieInfo, Cfg)

    cases = []
    cases.extend(load_synthetic_cases())
    cases.extend(load_constructed_cases(MovieInfo, title_pattern))
    cases.extend(load_vendor_cases(Cfg, MovieInfo, title_pattern))

    seen_ids: set[str] = set()
    seen_slugs: dict[str, str] = {}
    for case in cases:
        if case["id"] in seen_ids:
            raise SystemExit(f"duplicate case id: {case['id']}")
        seen_ids.add(case["id"])
        slug = slugify(case["id"])
        if slug in seen_slugs:
            digest = hashlib.sha256(case["id"].encode("utf-8")).hexdigest()[:8]
            slug = f"{slug}_{digest}"
        seen_slugs[slug] = case["id"]
        case["_slug"] = slug

    if GOLDEN_DIR.exists():
        shutil.rmtree(GOLDEN_DIR)
    GOLDEN_DIR.mkdir(parents=True, exist_ok=True)

    manifest_cases = []
    ok_count = 0
    error_count = 0
    mismatched_declared = []
    with tempfile.TemporaryDirectory(prefix="nfo-golden-") as tmp:
        tmp_root = Path(tmp)
        for index, case in enumerate(cases):
            case_cfg = deep_merge(base_cfg, case.get("config") or {})
            info = make_movie_info(case["info"], MovieInfo)
            if "ori_plot" in case:
                info.ori_plot = case["ori_plot"]
            nfo_title = case.get("nfo_title")
            if nfo_title is not None:
                info.nfo_title = nfo_title
            elif "nfo_title" not in case:
                # Mirror write_nfo reading a missing runtime attribute.
                pass
            else:
                info.nfo_title = nfo_title

            out = tmp_root / f"{index:04d}.nfo"
            error = None
            data = None
            try:
                with scoped_config([DataSource(data=case_cfg)]):
                    write_nfo(info, out)
                data = out.read_bytes()
            except Exception as exc:  # noqa: BLE001 - record exact exception class
                error = type(exc).__name__
                if out.exists():
                    out.unlink()

            declared = case.get("declared_error")
            if declared and error != declared:
                mismatched_declared.append(
                    f"{case['id']}: declared {declared}, got {error or 'success'}"
                )
            if declared and not error:
                mismatched_declared.append(f"{case['id']}: declared {declared}, got success")

            golden_rel = None
            sha = None
            size = 0
            if data is not None:
                golden_rel = f"golden/{case['_slug']}.nfo"
                golden_path = HERE / golden_rel
                golden_path.write_bytes(data)
                sha = hashlib.sha256(data).hexdigest()
                size = len(data)
                ok_count += 1
            else:
                error_count += 1

            entry = {
                "id": case["id"],
                "slug": case["_slug"],
                "source": case["source"],
                "info": case["info"],
                "nfo_title": case.get("nfo_title"),
                "config": case.get("config") or {},
                "expect_error": error,
                "golden": golden_rel,
                "sha256": sha,
                "bytes": size,
            }
            if "ori_plot" in case:
                entry["ori_plot"] = case["ori_plot"]
            manifest_cases.append(entry)

    manifest = {
        "generated_by": "go/internal/nfo/testdata/record_golden.py",
        "python": sys.version.split()[0],
        "lxml": __import__("lxml.etree", fromlist=["LXML_VERSION"]).LXML_VERSION,
        "hash_seed": "0",
        "note": (
            "Python write_nfo output recorded with PYTHONHASHSEED=0. "
            "Vendor/constructed nfo_title is built by the caller with the "
            "default title_pattern over MovieInfo.get_info_dic()."
        ),
        "cases": manifest_cases,
    }
    MANIFEST.write_text(
        json.dumps(manifest, ensure_ascii=False, indent=2) + "\n",
        encoding="utf-8",
        newline="\n",
    )

    print(f"recorded {len(manifest_cases)} cases: {ok_count} goldens, {error_count} error cases")
    if mismatched_declared:
        print("DECLARED ERROR MISMATCHES:")
        for line in mismatched_declared:
            print("  " + line)
        return 1
    return 0


GENRE_TAG_RE = re.compile(r"  <(genre|tag)>.*?</\1>\n", re.DOTALL)


def canonicalize(data: bytes) -> bytes | None:
    try:
        text = data.decode("utf-8")
    except UnicodeDecodeError:
        return None
    matches = list(GENRE_TAG_RE.finditer(text))
    if not matches:
        return data
    first = matches[0].start()
    last = matches[-1].end()
    joined = "".join(m.group(0) for m in matches)
    if text[first:last] != joined:
        return None
    blocks = [m.group(0) for m in matches]
    tags = [m.group(1) for m in matches]
    rebuilt = []
    i = 0
    while i < len(blocks):
        j = i + 1
        while j < len(blocks) and tags[j] == tags[i]:
            j += 1
        rebuilt.extend(sorted(blocks[i:j]))
        i = j
    canonical = text[:first] + "".join(rebuilt) + text[last:]
    return canonical.encode("utf-8")


def compare(go_dir: Path) -> int:
    manifest = json.loads(MANIFEST.read_text(encoding="utf-8"))
    counts = {"exact": 0, "genre_tag_order": 0, "error": 0, "diff": 0}
    rows = []
    for case in manifest["cases"]:
        slug = case["slug"]
        go_path = go_dir / f"{slug}.nfo"
        if case["expect_error"]:
            if go_path.exists():
                counts["diff"] += 1
                rows.append((case["id"], "diff", f"expected error {case['expect_error']} but Go wrote output"))
            else:
                counts["error"] += 1
                rows.append((case["id"], "error", case["expect_error"]))
            continue
        golden_path = HERE / case["golden"]
        if not go_path.exists():
            counts["diff"] += 1
            rows.append((case["id"], "diff", "missing Go output"))
            continue
        py_bytes = golden_path.read_bytes()
        go_bytes = go_path.read_bytes()
        if py_bytes == go_bytes:
            kind = "exact"
            detail = f"{len(go_bytes)}B"
        elif canonicalize(py_bytes) is not None and canonicalize(py_bytes) == canonicalize(go_bytes):
            kind = "genre_tag_order"
            detail = "only <genre>/<tag> block order differs"
        else:
            kind = "diff"
            detail = first_diff(py_bytes, go_bytes)
        counts[kind] += 1
        rows.append((case["id"], kind, detail))

    print(f"{'case':<58} {'parity':<16} detail")
    for case_id, kind, detail in rows:
        print(f"{case_id:<58} {kind:<16} {detail}")
    print(
        "summary: "
        + ", ".join(f"{key}={value}" for key, value in counts.items())
    )
    return 0 if counts["diff"] == 0 else 1


def first_diff(a: bytes, b: bytes) -> str:
    limit = min(len(a), len(b))
    pos = limit
    for i in range(limit):
        if a[i] != b[i]:
            pos = i
            break
    return f"first byte diff at {pos} (python {len(a)}B, go {len(b)}B)"


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--compare", metavar="GO_OUTPUT_DIR", help="compare Go outputs with goldens")
    args = parser.parse_args()
    if args.compare:
        return compare(Path(args.compare))
    ensure_hash_seed()
    return record()


if __name__ == "__main__":
    raise SystemExit(main())
