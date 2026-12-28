"""Check optional entrypoints and browser fixtures that are not imported by API tests."""
import ast
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
RETIRED = {'app_supervisor', 'app_update', 'updater', 'save_update_settings', 'get_update_settings'}


def test_no_python_entrypoint_depends_on_retired_update_modules():
    broken = []
    for folder in ('javsp_web', 'scripts', 'tests', 'frontend/tests'):
        for path in (ROOT / folder).rglob('*.py'):
            source = path.read_text(encoding='utf-8-sig')
            if not any(name in source for name in RETIRED):
                continue
            for node in ast.walk(ast.parse(source)):
                if isinstance(node, ast.ImportFrom):
                    if not (node.level or (node.module or '').startswith('javsp_web')):
                        continue
                    names = {(node.module or '').split('.')[-1], *(alias.name for alias in node.names)}
                elif isinstance(node, ast.Import):
                    names = {alias.name.split('.')[-1] for alias in node.names if alias.name.startswith('javsp_web.')}
                elif isinstance(node, ast.Attribute) and isinstance(node.value, ast.Name) and node.value.id == 'storage':
                    names = {node.attr}
                else:
                    continue
                if names & RETIRED:
                    broken.append((path.relative_to(ROOT), node.lineno))
    assert not broken
