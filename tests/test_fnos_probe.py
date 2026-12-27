import runpy
from pathlib import Path

import pytest

probe = runpy.run_path(str(Path(__file__).parents[1] / 'scripts' / 'fnos_probe.py'))['probe']


def test_probe_requires_unchanged_summary_and_cold_mode():
    calls = []
    def api(route, body=None):
        calls.append(route)
        if route.endswith('login'):
            return {'role': 'admin'}
        if route.endswith('verify'):
            assert body == {}
            return {'ok': False, 'backend': 'none', 'device': '', 'mode': 'none'}
        if route.endswith('presets'):
            return [{'id': 'default'}]
        return {'items': [{'id': 'one', 'status': 'succeeded'}], 'total': 1}
    baseline = probe(api, {}, None)
    assert '/api/ffmpeg/verify' not in calls
    baseline['mode'] = 'none'
    report = probe(api, {}, baseline)
    assert report['cold_policy'] and not report['hardware'] and report['library']
    assert '/api/ffmpeg/settings' not in calls
    with pytest.raises(ValueError):
        probe(api, {}, dict(baseline, tasks='different'))
