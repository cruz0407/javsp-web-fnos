"""302 · docker_self_update helper unit tests with an in-process mock Docker API.

No real Docker daemon/socket is used. The script's request flow is exercised
through a fake DockerClient so success, rollback, rename failure and preserved
container configuration are verified offline.
"""
from __future__ import annotations

import copy
import importlib.util
from pathlib import Path

import pytest

ROOT = Path(__file__).resolve().parent.parent
SCRIPT = ROOT / 'scripts' / 'docker_self_update.py'


def load_helper():
    spec = importlib.util.spec_from_file_location('docker_self_update', SCRIPT)
    assert spec is not None
    loader = spec.loader
    assert loader is not None
    module = importlib.util.module_from_spec(spec)
    loader.exec_module(module)
    return module


helper = load_helper()


def old_container():
    return {
        'Id': 'oldcontainer0123456789',
        'Name': '/javsp-web-fnos',
        'Image': 'sha256:oldimage',
        'Config': {
            'Hostname': 'oldcontainer',
            'Image': 'ghcr.io/cruz0407/javsp-web-fnos:latest',
            'Env': ['TZ=Asia/Shanghai', 'JAVSP_WEB_DATA_DIR=/app/data'],
            'Cmd': ['/app/docker-entrypoint-go.sh'],
            'Entrypoint': None,
            'User': '0',
            'WorkingDir': '/app',
            'Labels': {'com.docker.compose.project': 'javsp'},
            'ExposedPorts': {'8090/tcp': {}, '8091/tcp': {}},
            'Healthcheck': {'Test': ['CMD', 'true'], 'Interval': 30000000000},
            'StopSignal': 'SIGTERM',
        },
        'HostConfig': {
            'Binds': ['./data:/app/data', '/vol1/1000/飞牛影视/11:/video'],
            'Devices': [{'PathOnHost': '/dev/dri/renderD128', 'PathInContainer': '/dev/dri/renderD128'}],
            'PortBindings': {'8090/tcp': [{'HostPort': '8090'}]},
            'RestartPolicy': {'Name': 'unless-stopped'},
            'NetworkMode': 'javsp_default',
            'Privileged': False,
            'SecurityOpt': ['label:disable'],
            'Tmpfs': {'/run/cache': 'rw'},
            'ShmSize': 67108864,
            'ExtraHosts': ['host.docker.internal:host-gateway'],
            'LogConfig': {'Type': 'json-file', 'Config': {'max-size': '10m'}},
            'GroupAdd': ['video'],
            'CapAdd': ['SYS_NICE'],
            'CapDrop': ['MKNOD'],
            'IpcMode': 'private',
            'PidMode': '',
            'Ulimits': [{'Name': 'nofile', 'Soft': 1024, 'Hard': 2048}],
        },
        'Mounts': [
            {'Type': 'bind', 'Source': '/host/data', 'Destination': '/app/data', 'ReadOnly': False},
        ],
        'NetworkSettings': {
            'Networks': {
                'javsp_default': {
                    'Aliases': ['javsp-web-fnos', 'oldcontainer0123'],
                    'IPAMConfig': {'IPv4Address': '172.18.0.5'},
                    'NetworkID': 'should-not-copy',
                    'Gateway': '172.18.0.1',
                },
            },
        },
        'State': {'Running': True, 'Status': 'running'},
    }


def test_build_create_payload_preserves_mounts_devices_ports_network_and_drops_readonly_fields():
    old = old_container()
    payload = helper.build_create_payload(old, 'sha256:newimage')
    assert payload['Image'] == 'sha256:newimage'
    # Auto-generated hostname equals the old ID prefix: omit so Docker assigns
    # the new container ID and Go finds itself directly.
    assert 'Hostname' not in payload
    assert payload['Env'] == old['Config']['Env']
    assert payload['Labels'] == old['Config']['Labels']
    assert payload['ExposedPorts'] == old['Config']['ExposedPorts']
    assert payload['Healthcheck'] == old['Config']['Healthcheck']
    assert payload['WorkingDir'] == '/app'

    host = payload['HostConfig']
    for key in ('Binds', 'Devices', 'PortBindings', 'RestartPolicy', 'NetworkMode',
                'Privileged', 'SecurityOpt', 'Tmpfs', 'ShmSize', 'ExtraHosts',
                'LogConfig', 'GroupAdd', 'CapAdd', 'CapDrop', 'IpcMode', 'PidMode',
                'Ulimits'):
        assert host[key] == old['HostConfig'][key], key
    # Top-level mounts already covered by Binds are not duplicated.
    assert 'Mounts' not in host

    endpoints = payload['NetworkingConfig']['EndpointsConfig']
    assert set(endpoints) == {'javsp_default'}
    assert endpoints['javsp_default']['Aliases'] == ['javsp-web-fnos', 'oldcontainer0123']
    assert endpoints['javsp_default']['IPAMConfig'] == {'IPv4Address': '172.18.0.5'}
    assert 'NetworkID' not in endpoints['javsp_default']
    assert 'Gateway' not in endpoints['javsp_default']


def test_build_create_payload_prefers_pullable_reference_over_image_id():
    old = old_container()
    ref = 'ghcr.io/cruz0407/javsp-web-fnos:latest'
    payload = helper.build_create_payload(old, 'sha256:newimage', ref)
    assert payload['Image'] == ref
    # Without a reference the image ID is still used (legacy callers).
    assert helper.build_create_payload(old, 'sha256:newimage')['Image'] == 'sha256:newimage'


def test_build_create_payload_preserves_custom_hostname_and_long_syntax_mounts():
    old = old_container()
    old['Config']['Hostname'] = 'my-javsp'
    old['HostConfig'].pop('Binds')
    old['Mounts'] = [
        {'Type': 'bind', 'Source': '/host/certs', 'Destination': '/certs', 'ReadOnly': True},
        {'Type': 'volume', 'Name': 'javsp_data', 'Source': '/var/lib/docker/volumes/x', 'Destination': '/app/data'},
    ]
    payload = helper.build_create_payload(old, 'sha256:newimage')
    assert payload['Hostname'] == 'my-javsp'
    mounts = payload['HostConfig']['Mounts']
    assert {'Type': 'bind', 'Source': '/host/certs', 'Target': '/certs', 'ReadOnly': True} in mounts
    assert {'Type': 'volume', 'Source': 'javsp_data', 'Target': '/app/data'} in mounts


def test_env_merge_drops_removed_old_image_defaults_updates_release_and_adds_new_keys():
    old_image_env = [
        'PATH=/usr/bin',
        'JAVSP_REPAIR_ENABLED=0',
        'JAVSP_REPAIR_ROOT=',
        'JAVSP_WEB_RELEASE_COMMIT=oldcommit',
        'JAVSP_WEB_RELEASE_LABEL=oldlabel',
        'JAVSP_WEB_PORT=8090',
        'REMOVED_DEFAULT=old',
    ]
    old_env = [
        'PATH=/usr/bin',
        'JAVSP_REPAIR_ENABLED=0',
        'JAVSP_REPAIR_ROOT=',
        'JAVSP_WEB_RELEASE_COMMIT=oldcommit',
        'JAVSP_WEB_RELEASE_LABEL=oldlabel',
        'JAVSP_WEB_PORT=8090',
        'REMOVED_DEFAULT=old',
        'USER_CUSTOM=a=b',
    ]
    new_image_env = [
        'PATH=/usr/local/sbin:/usr/bin',
        'JAVSP_WEB_RELEASE_COMMIT=newcommit',
        'JAVSP_WEB_RELEASE_LABEL=newlabel',
        'JAVSP_WEB_PORT=8090',
        'NEW_IMAGE_ENV=1',
    ]
    assert helper.merge_container_env(old_env, old_image_env, new_image_env) == [
        'PATH=/usr/local/sbin:/usr/bin',
        'JAVSP_WEB_RELEASE_COMMIT=newcommit',
        'JAVSP_WEB_RELEASE_LABEL=newlabel',
        'JAVSP_WEB_PORT=8090',
        'USER_CUSTOM=a=b',
        'NEW_IMAGE_ENV=1',
    ]


def test_env_merge_keeps_user_overrides_for_changed_and_removed_keys():
    old_image_env = ['JAVSP_REPAIR_ENABLED=0', 'JAVSP_REPAIR_ROOT=', 'TZ=UTC', 'PATH=/usr/bin']
    old_env = [
        'JAVSP_REPAIR_ENABLED=1',
        'JAVSP_REPAIR_ROOT=/vol/repair',
        'TZ=Asia/Shanghai',
        'PATH=/usr/bin',
        'CUSTOM=1',
    ]
    new_image_env = ['TZ=UTC', 'PATH=/usr/local/bin:/usr/bin', 'NEWONLY=x']
    assert helper.merge_container_env(old_env, old_image_env, new_image_env) == [
        'JAVSP_REPAIR_ENABLED=1',
        'JAVSP_REPAIR_ROOT=/vol/repair',
        'TZ=Asia/Shanghai',
        'PATH=/usr/local/bin:/usr/bin',
        'CUSTOM=1',
        'NEWONLY=x',
    ]


def test_env_merge_preserves_container_value_for_new_image_key_not_in_old_image():
    merged = helper.merge_container_env(
        ['PATH=/usr/bin', 'JAVSP_WEB_PORT=9000'],
        ['PATH=/usr/bin'],
        ['PATH=/usr/bin', 'JAVSP_WEB_PORT=8090'],
    )
    assert merged == ['PATH=/usr/bin', 'JAVSP_WEB_PORT=9000']


def test_env_merge_always_uses_new_image_release_metadata():
    merged = helper.merge_container_env(
        [
            'JAVSP_WEB_RELEASE_COMMIT=customsha',
            'JAVSP_WEB_RELEASE_LABEL=customlabel',
            'OTHER=1',
        ],
        ['JAVSP_WEB_RELEASE_COMMIT=oldsha', 'JAVSP_WEB_RELEASE_LABEL=oldlabel'],
        ['JAVSP_WEB_RELEASE_COMMIT=newsha'],
    )
    assert merged == ['JAVSP_WEB_RELEASE_COMMIT=newsha', 'OTHER=1']


def test_env_merge_old_image_failure_preserves_container_env_but_updates_release_and_adds_new_keys():
    merged = helper.merge_container_env(
        [
            'JAVSP_REPAIR_ENABLED=1',
            'JAVSP_REPAIR_ROOT=/custom',
            'JAVSP_WEB_RELEASE_COMMIT=old',
            'USER=1',
        ],
        None,
        ['JAVSP_REPAIR_ENABLED=0', 'JAVSP_WEB_RELEASE_COMMIT=new', 'NEW_KEY=1'],
    )
    assert merged == [
        'JAVSP_REPAIR_ENABLED=1',
        'JAVSP_REPAIR_ROOT=/custom',
        'JAVSP_WEB_RELEASE_COMMIT=new',
        'USER=1',
        'NEW_KEY=1',
    ]


def test_env_merge_new_image_failure_keeps_old_env_unchanged():
    old_env = [
        'JAVSP_REPAIR_ENABLED=0',
        'JAVSP_REPAIR_ROOT=',
        'JAVSP_WEB_RELEASE_COMMIT=old',
    ]
    assert helper.merge_container_env(old_env, ['JAVSP_REPAIR_ENABLED=0'], None) == old_env


def test_env_merge_dedupes_keys_with_stable_order():
    old_env = ['B=1', 'A=old', 'B=2', 'A=new']
    old_image_env = ['A=imgold', 'B=1', 'C=oldonly']
    new_image_env = ['A=imgnew', 'D=4', 'B=5']
    first = helper.merge_container_env(old_env, old_image_env, new_image_env)
    second = helper.merge_container_env(old_env, old_image_env, new_image_env)
    assert first == second == ['B=2', 'A=new', 'D=4']
    keys = [item.split('=', 1)[0] for item in first]
    assert len(keys) == len(set(keys))


def test_build_create_payload_merges_env_from_old_and_new_image_config():
    old = old_container()
    old['Config']['Env'] = [
        'PATH=/usr/bin',
        'JAVSP_REPAIR_ENABLED=0',
        'JAVSP_REPAIR_ROOT=',
        'JAVSP_WEB_RELEASE_COMMIT=oldsha',
        'JAVSP_WEB_DATA_DIR=/app/data',
    ]
    payload = helper.build_create_payload(
        old,
        'sha256:newimage',
        'ghcr.io/cruz0407/javsp-web-fnos:latest',
        old_image_env=[
            'PATH=/usr/bin',
            'JAVSP_REPAIR_ENABLED=0',
            'JAVSP_REPAIR_ROOT=',
            'JAVSP_WEB_RELEASE_COMMIT=oldsha',
        ],
        new_image_env=[
            'PATH=/usr/local/sbin:/usr/bin',
            'JAVSP_WEB_RELEASE_COMMIT=newsha',
            'JAVSP_WEB_DATA_DIR=/app/data',
        ],
    )
    assert payload['Env'] == [
        'PATH=/usr/local/sbin:/usr/bin',
        'JAVSP_WEB_RELEASE_COMMIT=newsha',
        'JAVSP_WEB_DATA_DIR=/app/data',
    ]
    assert payload['HostConfig']['Devices'] == old['HostConfig']['Devices']
    assert payload['HostConfig']['Binds'] == old['HostConfig']['Binds']
    assert payload['HostConfig']['PortBindings'] == old['HostConfig']['PortBindings']


class FakeDocker:
    def __init__(self, old, *, rename_error=False, create_error=False, new_health='healthy',
                 new_running=True, new_status='running', images=None):
        self.containers = {old['Id']: copy.deepcopy(old)}
        self.old_id = old['Id']
        self.rename_error = rename_error
        self.create_error = create_error
        self.new_health = new_health
        self.new_running = new_running
        self.new_status = new_status
        self.images = images or {}
        self.calls = []
        self.created_payloads = []
        self.counter = 0

    def inspect_container(self, container_id):
        self.calls.append(('inspect', container_id))
        if container_id not in self.containers:
            raise helper.DockerError('目标容器不存在')
        return copy.deepcopy(self.containers[container_id])

    def inspect_image(self, image_ref):
        self.calls.append(('inspect_image', image_ref))
        if image_ref not in self.images:
            raise helper.DockerError('目标镜像不存在')
        env = self.images[image_ref]
        return {
            'Id': image_ref,
            'Config': {'Env': list(env) if env is not None else None},
        }

    def rename_container(self, container_id, new_name):
        self.calls.append(('rename', container_id, new_name))
        if self.rename_error:
            raise helper.DockerError('rename conflict')
        self.containers[container_id]['Name'] = '/' + new_name.lstrip('/')

    def create_container(self, name, payload):
        self.calls.append(('create', name))
        self.created_payloads.append((name, copy.deepcopy(payload)))
        if self.create_error:
            raise helper.DockerError('port already allocated')
        self.counter += 1
        new_id = f'newcontainer{self.counter:04d}'
        self.containers[new_id] = {
            'Id': new_id,
            'Name': '/' + name,
            'Image': payload['Image'],
            'Config': {'Hostname': new_id[:12]},
            'HostConfig': payload.get('HostConfig', {}),
            'NetworkSettings': payload.get('NetworkingConfig', {}),
            'State': {'Running': False, 'Status': 'created'},
            'RestartCount': 0,
        }
        return new_id

    def stop_container(self, container_id, timeout=25):
        self.calls.append(('stop', container_id))
        if container_id not in self.containers:
            raise helper.DockerError('no such container')
        self.containers[container_id]['State'] = {'Running': False, 'Status': 'exited'}

    def start_container(self, container_id):
        self.calls.append(('start', container_id))
        if container_id not in self.containers:
            raise helper.DockerError('no such container')
        state = {'Running': self.new_running, 'Status': self.new_status}
        if container_id != self.old_id:
            if self.new_health:
                state['Health'] = {'Status': self.new_health}
        else:
            state = {'Running': True, 'Status': 'running'}
        self.containers[container_id]['State'] = state

    def remove_container(self, container_id, force=False):
        self.calls.append(('remove', container_id, force))
        self.containers.pop(container_id, None)


def run_update(client, **kwargs):
    logs = []
    code = helper.perform_update(
        client,
        old_id=client.old_id,
        old_name='javsp-web-fnos',
        new_image='sha256:newimage',
        new_image_ref='ghcr.io/cruz0407/javsp-web-fnos:latest',
        health_timeout=0.2,
        stable_seconds=0,
        poll_interval=0.01,
        sleep=lambda _: None,
        log_fn=logs.append,
        **kwargs,
    )
    return code, logs


def test_success_recreates_container_and_removes_old_but_not_images_or_volumes():
    old = old_container()
    client = FakeDocker(old)
    code, logs = run_update(client)
    assert code == 0
    names = [call[0] for call in client.calls]
    assert names.index('rename') < names.index('create') < names.index('stop') < names.index('start')
    backup = next(c for c in client.calls if c[0] == 'rename')[2]
    assert backup.startswith('javsp-web-fnos-old-')
    create_name, payload = client.created_payloads[0]
    assert create_name == 'javsp-web-fnos'
    # The recreated container keeps the repository reference, not the raw ID,
    # so the next one-click upgrade derives the right repository.
    assert payload['Image'] == 'ghcr.io/cruz0407/javsp-web-fnos:latest'
    assert payload['Image'] != 'sha256:newimage'
    assert payload['HostConfig']['Devices'][0]['PathOnHost'] == '/dev/dri/renderD128'
    assert payload['HostConfig']['Binds'] == old['HostConfig']['Binds']
    assert payload['HostConfig']['PortBindings'] == old['HostConfig']['PortBindings']
    assert payload['NetworkingConfig']['EndpointsConfig']['javsp_default']['Aliases']
    # Old container removed only after the new one is healthy; no prune calls.
    assert any(call[0] == 'remove' and call[1] == old['Id'] for call in client.calls)
    assert all(call[0] != 'prune' for call in client.calls)
    assert any('升级完成' in line for line in logs)


def test_unhealthy_new_container_rolls_back_and_restarts_old():
    old = old_container()
    client = FakeDocker(old, new_health='unhealthy')
    with pytest.raises(helper.DockerError) as excinfo:
        run_update(client)
    assert '已恢复旧容器' in str(excinfo.value)
    old_live = client.containers[old['Id']]
    assert old_live['Name'] == '/javsp-web-fnos'
    assert old_live['State']['Running'] is True
    # The failed new container was stopped and removed.
    new_ids = [cid for cid in client.containers if cid.startswith('newcontainer')]
    assert new_ids == []
    assert any(call[0] == 'remove' and call[1].startswith('newcontainer') for call in client.calls)
    assert ('start', old['Id']) in client.calls


def test_new_container_exit_rolls_back():
    old = old_container()
    client = FakeDocker(old, new_running=False, new_status='exited')
    with pytest.raises(helper.DockerError):
        run_update(client)
    assert client.containers[old['Id']]['Name'] == '/javsp-web-fnos'
    assert client.containers[old['Id']]['State']['Running'] is True


def test_rename_failure_leaves_old_container_untouched():
    old = old_container()
    client = FakeDocker(old, rename_error=True)
    with pytest.raises(helper.DockerError) as excinfo:
        run_update(client)
    assert '重命名旧容器失败' in str(excinfo.value)
    kinds = [call[0] for call in client.calls]
    assert 'create' not in kinds
    assert 'stop' not in kinds
    assert 'remove' not in kinds
    assert client.containers[old['Id']]['Name'] == '/javsp-web-fnos'
    assert client.containers[old['Id']]['State']['Running'] is True


def test_create_failure_restores_old_name_without_stopping_it():
    old = old_container()
    client = FakeDocker(old, create_error=True)
    with pytest.raises(helper.DockerError) as excinfo:
        run_update(client)
    assert '已恢复旧容器' in str(excinfo.value)
    assert client.containers[old['Id']]['Name'] == '/javsp-web-fnos'
    assert client.containers[old['Id']]['State']['Running'] is True
    assert ('stop', old['Id']) not in client.calls


def test_wait_timeout_rolls_back_with_monotonic_clock():
    old = old_container()
    client = FakeDocker(old, new_health='starting')
    ticks = iter([0.0, 0.0, 0.01, 0.5, 1.0, 2.0, 3.0])
    with pytest.raises(helper.DockerError) as excinfo:
        helper.perform_update(
            client,
            old_id=old['Id'],
            old_name='javsp-web-fnos',
            new_image='sha256:newimage',
            health_timeout=0.1,
            stable_seconds=0,
            poll_interval=0.01,
            sleep=lambda _: None,
            clock=lambda: next(ticks, 10.0),
            log_fn=lambda _: None,
        )
    assert '等待新容器就绪超时' in str(excinfo.value) or '已恢复旧容器' in str(excinfo.value)
    assert client.containers[old['Id']]['Name'] == '/javsp-web-fnos'
    assert client.containers[old['Id']]['State']['Running'] is True


def test_perform_update_merges_image_env_during_rebuild():
    old = old_container()
    old['Config']['Env'] = [
        'PYTHONUNBUFFERED=1',
        'JAVSP_REPAIR_ENABLED=0',
        'JAVSP_REPAIR_ROOT=',
        'JAVSP_WEB_RELEASE_COMMIT=oldsha',
        'JAVSP_WEB_RELEASE_LABEL=oldlabel',
        'USER_CUSTOM=keep',
    ]
    client = FakeDocker(
        old,
        images={
            'sha256:oldimage': [
                'PYTHONUNBUFFERED=1',
                'JAVSP_REPAIR_ENABLED=0',
                'JAVSP_REPAIR_ROOT=',
                'JAVSP_WEB_RELEASE_COMMIT=oldsha',
                'JAVSP_WEB_RELEASE_LABEL=oldlabel',
            ],
            'sha256:newimage': [
                'PYTHONUNBUFFERED=1',
                'JAVSP_WEB_RELEASE_COMMIT=newsha',
                'JAVSP_WEB_RELEASE_LABEL=newlabel',
                'NEW_IMAGE_ONLY=yes',
            ],
        },
    )
    code, _ = run_update(client)
    assert code == 0
    assert ('inspect_image', 'sha256:oldimage') in client.calls
    assert ('inspect_image', 'sha256:newimage') in client.calls
    _, payload = client.created_payloads[0]
    assert payload['Env'] == [
        'PYTHONUNBUFFERED=1',
        'JAVSP_WEB_RELEASE_COMMIT=newsha',
        'JAVSP_WEB_RELEASE_LABEL=newlabel',
        'USER_CUSTOM=keep',
        'NEW_IMAGE_ONLY=yes',
    ]


def test_perform_update_image_inspect_failure_falls_back_conservatively():
    old = old_container()
    old['Config']['Env'] = ['JAVSP_REPAIR_ENABLED=0', 'JAVSP_WEB_RELEASE_COMMIT=oldsha']
    client = FakeDocker(old)
    code, logs = run_update(client)
    assert code == 0
    _, payload = client.created_payloads[0]
    assert payload['Env'] == old['Config']['Env']
    assert any('保守回退' in line for line in logs)
    assert any('新镜像环境变量不可用' in line for line in logs)


def test_script_has_no_shell_or_external_dependency():
    text = SCRIPT.read_text(encoding='utf-8')
    assert 'subprocess' not in text
    assert 'requests' not in text
    assert 'docker import' not in text
    assert 'AF_UNIX' in text
    assert 'http.client' in text
