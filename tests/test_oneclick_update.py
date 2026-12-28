"""301 · 个人版一键升级（Watchtower 侧车）的部署/文档静态约束。

不启动 Docker、不访问 GHCR、不接触 NAS；只校验 Compose override、安装脚本和
前端设置页的固定契约，防止无意中放开安全边界或退回旧的上传/签名流程。
"""
import shutil
import subprocess
import sys
from pathlib import Path

import yaml

ROOT = Path(__file__).resolve().parent.parent
ONECLICK = ROOT / 'deploy' / 'oneclick'
EXPECTED_IMAGE = 'ghcr.io/cruz0407/javsp-web-fnos:latest'
EXPECTED_REPO = 'ghcr.io/cruz0407/javsp-web-fnos'
EXPECTED_AUTH_PLACEHOLDER = '${JAVSP_UPDATE_TOKEN:-javsp-oneclick-local}'


def test_override_only_adds_watchtower_sidecar_and_fixed_env():
    override_path = ONECLICK / 'docker-compose.override.yml'
    override_text = override_path.read_text(encoding='utf-8')
    compose = yaml.safe_load(override_text)
    services = compose['services']
    assert set(services) == {'javsp-web-fnos', 'javsp-watchtower'}

    app = services['javsp-web-fnos']
    assert app['image'] == EXPECTED_IMAGE
    assert app['labels']['com.centurylinklabs.watchtower.enable'] == 'true'
    assert app['environment'] == {
        'JAVSP_UPDATE_URL': 'http://javsp-watchtower:8080',
        'JAVSP_UPDATE_TOKEN': EXPECTED_AUTH_PLACEHOLDER,
        'JAVSP_UPDATE_IMAGE': EXPECTED_REPO,
    }
    # The override must not replace the user's volumes/devices/ports/network.
    for key in ('volumes', 'devices', 'ports', 'networks', 'command',
                'entrypoint', 'privileged'):
        assert key not in app, key
    assert 'docker.sock' not in override_text.split('javsp-watchtower')[0]

    wt = services['javsp-watchtower']
    wt_env = wt['environment']
    app_env = app['environment']
    assert wt['image'] == 'containrrr/watchtower:1.7.1'
    assert wt['container_name'] == 'javsp-watchtower'
    assert wt['restart'] == 'unless-stopped'
    assert wt['volumes'] == ['/var/run/docker.sock:/var/run/docker.sock']
    assert wt['labels']['com.centurylinklabs.watchtower.enable'] == 'false'
    assert wt_env['WATCHTOWER_HTTP_API_UPDATE'] == 'true'
    assert wt_env['WATCHTOWER_HTTP_API_TOKEN'] == EXPECTED_AUTH_PLACEHOLDER
    assert wt_env['WATCHTOWER_LABEL_ENABLE'] == 'true'
    assert wt_env['TZ'] == 'Asia/Shanghai'
    # No published ports, no project mounts, no polling, no auto-cleanup.
    for key in ('ports', 'expose', 'privileged', 'network_mode'):
        assert key not in wt, key
    env_keys = {key.upper() for key in wt_env}
    periodic = [key for key in env_keys
                if 'POLL' in key or 'CLEANUP' in key or 'SCHEDULE' in key]
    assert periodic == []
    assert wt_env['WATCHTOWER_HTTP_API_TOKEN'] == app_env['JAVSP_UPDATE_TOKEN']


def test_install_script_is_safe_and_never_overwrites_or_prints_token():
    script = ONECLICK / 'install.sh'
    text = script.read_text(encoding='utf-8')
    if sys.platform != 'win32':
        assert script.stat().st_mode & 0o111
    assert 'set -eu' in text
    assert 'docker-compose.override.yml' in text
    assert 'javsp-oneclick-local' not in text  # no token value in script
    # Existence check aborts before copying the override.
    assert (text.index('if [ -e "$override" ]')
            < text.index('install -m 0644 "$src" "$override"'))
    assert '不会覆盖' in text
    assert ('docker compose up -d --no-deps javsp-web-fnos javsp-watchtower'
            in text)
    # First install must pull latest explicitly: an existing local latest tag
    # is not refreshed by `up -d`, leaving users on the old settings page.
    pull = 'docker compose pull javsp-web-fnos javsp-watchtower'
    assert pull in text
    assert text.index(pull) < text.index('docker compose up -d --no-deps')
    assert 'if ! (cd "$dir" && ' + pull + '); then' in text
    assert 'rm -f "$override"' in text
    assert 'config --services' in text and 'javsp-web-fnos' in text
    # Never touches the old personal helper/service nor stops other services.
    assert 'deploy/fnos-personal' not in text
    assert 'systemctl' not in text
    assert 'docker compose stop javsp-web-fnos' not in text
    shell = shutil.which('sh')
    if shell:
        result = subprocess.run([shell, '-n', str(script)], capture_output=True, check=False)
        assert result.returncode == 0, result.stderr


def test_oneclick_doc_covers_personal_steps_and_limits():
    doc = (ROOT / 'docs' / 'oneclick-update.md').read_text(encoding='utf-8')
    for required in (
        'install.sh', 'docker-compose.override.yml', '系统设置 → 系统更新',
        '一键升级到最新版', EXPECTED_REPO, '不做自动备份', '短暂重启', '仓库名',
        '私有 GHCR', 'docker compose stop javsp-watchtower', 'docker compose logs',
        'update-javsp.sh', '一个 Compose 网络', 'Watchtower', '已是最新',
        'docker compose pull javsp-web-fnos javsp-watchtower',
    ):
        assert required in doc, required
    assert 'http://javsp-watchtower:8080' in doc
    assert 'WATCHTOWER_HTTP_API_UPDATE' in doc
    # Old docs stay, but are clearly marked non-default.
    old = (ROOT / 'docs' / 'inapp-update.md').read_text(encoding='utf-8')
    assert '非默认' in old and 'oneclick-update.md' in old
    readme = (ROOT / 'README.md').read_text(encoding='utf-8')
    assert 'docs/oneclick-update.md' in readme and '非默认' in readme


def test_settings_page_uses_simple_panel_and_no_legacy_helper_flow():
    settings = (ROOT / 'frontend' / 'src' / 'pages' / 'Settings.tsx').read_text(
        encoding='utf-8')
    assert ("import { SystemUpdate } from "
            "'../features/settings/SystemUpdate';") in settings
    assert ("{!legacyMaintenance && tab === 'system-update' && "
            "<SystemUpdate />}") in settings
    assert "const canManage = user.role === 'admin';" in settings
    removed_legacy = ('独立更新管理', 'deploy/fnos-personal/install.sh',
                      '上传固定版本发布包', '独立管理员密码')
    for removed in removed_legacy:
        assert removed not in settings, removed

    settings_dir = ROOT / 'frontend' / 'src' / 'features' / 'settings'
    panel = (settings_dir / 'SystemUpdate.tsx').read_text(encoding='utf-8')
    helpers = (settings_dir / 'system-update.ts').read_text(encoding='utf-8')
    assert '一键升级到最新版' in panel
    assert "method: 'POST'" in panel
    assert '<input' not in panel and 'type="password"' not in panel
    for forbidden in ('上传', '签名', '确认号'):
        assert forbidden not in panel, forbidden
    # Tokens/URLs never reach the browser: no request carries a body or query.
    assert 'body:' not in panel
    assert 'Authorization' not in panel and 'token' not in panel.lower()
    assert 'localStorage' in panel and 'SYSTEM_UPDATE_MARKER_KEY' in helpers
    assert "state === 'failed'" in helpers and 'timeout' in helpers


def test_302_direct_socket_is_the_personal_default():
    """302: one Compose socket line is the only user action; no scripts/sidecar."""
    doc = (ROOT / 'docs' / 'oneclick-update.md').read_text(encoding='utf-8')
    for required in (
        '/var/run/docker.sock:/var/run/docker.sock',
        'JAVSP_DOCKER_SOCKET',
        'docker_self_update.py',
        'already_latest',
        'AutoRemove',
        '回滚',
        '唯一的一次性动作',
    ):
        assert required in doc, required
    assert doc.index('## 首次启用') < doc.index('## 兼容：已使用 301')

    settings_dir = ROOT / 'frontend' / 'src' / 'features' / 'settings'
    panel = (settings_dir / 'SystemUpdate.tsx').read_text(encoding='utf-8')
    helpers = (settings_dir / 'system-update.ts').read_text(encoding='utf-8')
    # The settings page default view no longer points at Watchtower/override/install.sh.
    for removed in (
        'install.sh', 'docker-compose.override.yml', 'Watchtower',
        'JAVSP_UPDATE_URL', 'JAVSP_UPDATE_TOKEN', 'JAVSP_UPDATE_IMAGE',
    ):
        assert removed not in panel, removed
    assert 'SYSTEM_UPDATE_COMPOSE_SNIPPET' in panel
    assert 'SYSTEM_UPDATE_SOCKET_HINT' in panel
    assert 'volumes:\\n  - /var/run/docker.sock:/var/run/docker.sock' in helpers
    assert '给 javsp-web-fnos 的 Compose volumes 加一行' in helpers
    assert "rolled_back" in helpers
    assert '已是最新版本' in panel
    # Only the admin settings panel renders it (Settings.tsx already tested).
    errors = (ROOT / 'go' / 'internal' / 'sysupdate' / 'service.go').read_text(encoding='utf-8')
    docker_api = (ROOT / 'scripts' / 'docker_self_update.py').read_text(encoding='utf-8')
    assert 'JAVSP_DOCKER_SOCKET' in errors and '/var/run/docker.sock' in errors
    assert '--old-id' in docker_api and '--new-image' in docker_api
    assert 'AutoRemove' in docker_api  # HostConfig whitelist copy when present
