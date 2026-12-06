"""Ordered Google → MyMemory translation for DMM copy and scrape enrichment."""
from __future__ import annotations

import sys
from types import SimpleNamespace

from . import ai, storage

DEFAULT_ENGINES = [{"name": "google"}, {"name": "mymemory"}]
_ENGINE_NAMES = {"google", "mymemory", "bing", "baidu", "claude", "openai"}


def _engine_dict(engine) -> dict:
    if isinstance(engine, dict):
        return dict(engine)
    if hasattr(engine, "model_dump"):
        return engine.model_dump()
    return {key: getattr(engine, key) for key in ("name", "app_id", "api_key", "url", "model")
            if hasattr(engine, key)}


def normalized(engines) -> list[dict]:
    result = []
    for engine in engines or []:
        if engine is None:
            continue
        item = _engine_dict(engine)
        name = str(item.get("name") or "").strip().lower()
        if name in _ENGINE_NAMES:
            item["name"] = name
            result.append(item)
    return result


def engines_from_config(config: dict) -> list[dict]:
    translator = (config or {}).get("translator") if isinstance(config, dict) else {}
    if not isinstance(translator, dict):
        return []
    if "translation_engines" in translator:
        return normalized(translator.get("translation_engines"))
    engine = translator.get("engine")
    return [engine] if isinstance(engine, dict) and engine.get("name") else []


def engines_for_preset(preset_id: str | None, item: dict | None = None) -> list[dict]:
    """Use a related preset's order when it has one; otherwise Google → MyMemory."""
    if preset_id:
        try:
            from .tasks import _preset_config_data

            config, _ = _preset_config_data(str(preset_id))
            engines = engines_from_config(config)
            if engines:
                return engines
        except Exception:
            pass
    return [dict(engine) for engine in DEFAULT_ENGINES]


def engines_for_item(item: dict | None) -> list[dict]:
    return engines_for_preset((item or {}).get("preset_id"), item)


def _vendor_translate():
    vendor = str(storage.VENDOR_DIR)
    if vendor not in sys.path:
        sys.path.insert(0, vendor)
    from javsp.web.translate import translate_with_engines

    return translate_with_engines


def translate_values_with_engines(identifier: str, actress, fields: dict, engines) -> tuple[dict | None, str, str]:
    """Translate title/plot independently through the ordered chain.

    Returns (translated fields or None, safe error text, engines that answered).
    A field that fails every engine stays absent; partial success is retained.
    """
    originals = {
        name: value.strip()
        for name in ("title", "plot")
        if isinstance((value := (fields or {}).get(name)), str) and value.strip()
    }
    chain = []
    for engine in normalized(engines):
        chain.append(SimpleNamespace(**engine))
    if not originals:
        return None, "", ""
    if not chain:
        return None, "当前预设未配置翻译引擎", ""
    translate_chain = _vendor_translate()
    translated: dict[str, str] = {}
    errors: list[str] = []
    used: list[str] = []
    for name, source in originals.items():
        result, _ = translate_chain(source, chain, [value for value in actress or [] if isinstance(value, str)])
        if isinstance(result, dict) and isinstance(result.get("trans"), str) and result["trans"].strip():
            translated[name] = result["trans"].strip()
            if result.get("engine"):
                used.append(str(result["engine"]))
            continue
        label = "标题" if name == "title" else "简介"
        reason = str(result.get("error") if isinstance(result, dict) else "翻译失败")
        errors.append(f"{label}：{ai.redact(reason)}")
    return (translated or None), "；".join(errors), " / ".join(dict.fromkeys(used))
