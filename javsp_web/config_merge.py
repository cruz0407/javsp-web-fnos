"""Single recursive merge shared by defaults, user config, presets and tasks.

Dictionaries merge key by key; every other value replaces the previous one,
including ``False``, ``0``, ``None``, lists and plugin-defined fields. Inputs
are never modified. Untouched values keep the shallow copy callers already had,
so nested objects without an override stay shared with the base.
"""
from __future__ import annotations


def merge_config(base: dict, override: dict) -> dict:
    result = dict(base)
    for key, value in override.items():
        existing = result.get(key)
        if isinstance(value, dict) and isinstance(existing, dict):
            result[key] = merge_config(existing, value)
        else:
            result[key] = value
    return result