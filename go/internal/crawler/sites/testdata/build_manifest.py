#!/usr/bin/env python3
# pyright: reportMissingImports=false
"""Build a sha256 + field-shape manifest for P1 fixtures/goldens (no explicit text).

Records hashes and structural shape only (key sets, list lengths, value types,
tri-state flags) so the parity baseline is auditable without quoting content.
Usage: python go/internal/crawler/sites/testdata/build_manifest.py
"""
import hashlib
import json
from pathlib import Path

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[4]
P0_GOLD = ROOT / "go/internal/provider/testdata/golden"
P0_MANIFEST = ROOT / "go/internal/provider/testdata/golden_manifest.json"


def sha(p):
    return hashlib.sha256(p.read_bytes()).hexdigest()


def shape(v):
    if v is None:
        return "null"
    if isinstance(v, bool):
        return f"bool:{v}"
    if isinstance(v, str):
        return f"str(len={len(v)})"
    if isinstance(v, list):
        return f"list(len={len(v)})"
    if isinstance(v, dict):
        return f"map(len={len(v)})"
    return type(v).__name__


# Map P1 golden -> P0 live golden filename (when a live re-record exists).
P0_MATCH = {
    "jav321fix_DCV-137": "DCV-137 (jav321).json",
    "jav321fix_IPX-177": "IPX-177 (jav321).json",
    "airavfix_IPX-177": "IPX-177 (airav).json",
    "avwiki_300MIUM-1001": "300MIUM-1001 (avwiki).json",
    "avwiki_SSIS-698": "SSIS-698 (avwiki).json",
    "dl_getchu_GETCHU-4049233": "GETCHU-4049233 (dl_getchu).json",
    "dl_getchu_GETCHU-4052694": "GETCHU-4052694 (dl_getchu).json",
    "gyutto_GYUTTO-266923": "GYUTTO-266923 (gyutto).json",
    "javmenu_FC2-718323": "FC2-718323 (javmenu).json",
    "javmenu_IPX-177": "IPX-177 (javmenu).json",
    "javmenu_FC2-1899973": "FC2-1899973 (javmenu).json",
    "javmenu_FC2-2764073": "FC2-2764073 (javmenu).json",
}

goldens = {}
for p in sorted((HERE / "golden").glob("*.json")):
    d = json.loads(p.read_text(encoding="utf-8"))
    name = p.stem
    goldens[name] = {
        "sha256": sha(p),
        "field_count": len(d),
        "keys": sorted(d.keys()),
        "shape": {k: shape(v) for k, v in d.items()},
        "genre_len": len(d.get("genre") or []),
        "genre_id_len": len(d.get("genre_id") or []),
        "p0_live_golden": P0_MATCH.get(name),
        "provenance": "live-replay" if name in P0_MATCH else "offline-legacy-shape",
    }

fixtures = {}
for p in sorted(HERE.rglob("*.html")):
    rel = p.relative_to(HERE).as_posix()
    raw = p.read_bytes()
    enc = "euc-jp" if ("/dl_getchu/" in rel or "/gyutto/" in rel) else "utf-8"
    fixtures[rel] = {"sha256": hashlib.sha256(raw).hexdigest(), "bytes": len(raw), "encoding": enc}

err = json.loads((HERE / "error_semantics.json").read_text(encoding="utf-8"))
err_counts = {site: len(sc) for site, sc in err.items()}

manifest = {
    "goldens": goldens,
    "fixtures": fixtures,
    "error_semantics_scenario_counts": err_counts,
    "error_semantics_sha256": sha(HERE / "error_semantics.json"),
    "note": "Shapes/hashes only; no explicit content. live-replay goldens equal P0 live Python re-records; offline-legacy-shape goldens reproduce legacy fixture shape for sites whose live pages are CF/offline/region-blocked (see P0 golden_manifest.json).",
}
(HERE / "manifest.json").write_text(json.dumps(manifest, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
print("goldens:", len(goldens), "fixtures:", len(fixtures), "error scenarios:", sum(err_counts.values()))
print("live-replay:", sum(1 for g in goldens.values() if g["provenance"] == "live-replay"),
      "offline-legacy-shape:", sum(1 for g in goldens.values() if g["provenance"] == "offline-legacy-shape"))
