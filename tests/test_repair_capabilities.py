"""Image contracts for Linux scheduling and DRM capability probes."""
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]


def test_repair_runtime_capabilities() -> None:
    image = (ROOT / 'Dockerfile.go').read_text(encoding='utf-8')
    assert 'intel-media-va-driver vainfo' in image
    assert 'command -v vainfo' in image
    workflow = (ROOT / '.github/workflows/docker-fnos.yml').read_text(encoding='utf-8')
    assert 'python3 /app/scripts/repair_priority_probe.py' in workflow
    probe = (ROOT / 'scripts/repair_priority_probe.py').read_text(encoding='utf-8')
    assert '--javsp-repair-launch-helper' in probe
    assert '3 << 13' in probe
