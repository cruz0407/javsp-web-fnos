'use strict';
const stages = {
  prepare: '校验安装包并准备本地镜像', doctor: '核对挂载、设备、端口、空间与配置',
  apply: '停止业务、备份数据并验收候选实例', promote: '复验并放行写入',
  verify_live: '确认新版本与挂载资源', verify_restored: '验收旧版本与挂载资源',
  manual: '需要人工处理：更新在放行阶段出现异常。请保持停机，保留数据和备份，不要重复提交或覆盖数据。',
  blocked: '准备或预检未通过，未切换。请核对任务、候选、空间与配置后重试。',
  restored: '更新未完成，已恢复旧版本并重新启动。请核对原因后再安排。',
  live: '更新成功，新版本已开放。请重新打开 JavSP 核对版本、任务和硬解。',
};
const reasons = {
  drift: '容器、Compose、镜像或挂载与安装记录不一致（配置漂移）。请先恢复一致后重新检查。',
  tasks: '有正在运行或排队的任务。请等待任务完成或取消后再更新。',
  space: '备份空间或 Docker 空间不足。请清理空间后重试。',
  data: '数据目录异常或不可读，请检查权限和目录结构。',
  'no-candidate': '没有已校验的固定版本候选。请上传离线发布包或选择 GitHub Release 固定版本。',
  'version-not-newer': '候选版本必须高于当前版本，不能回退或重复。',
  'candidate-invalid': '候选校验失败（元数据、哈希、版本或平台不符）。请重新上传。',
  'signature-required': '已配置发布公钥，但当前候选没有通过签名校验。请重新上传签名和包。',
  'invalid-key': '发布公钥不可读或格式无效。',
  untrusted: '当前没有可用的可信候选。',
};
const errors = {
  401: '请验证独立管理员密码。', 429: '尝试过多，请稍后再登录。',
  409: '确认已过期、候选变化或正在操作，正在重新检查。',
  400: '请求或候选包校验失败，请检查文件后重试。',
  403: '来源校验失败或当前网络不在允许的局域网。',
  507: '磁盘空间不足。',
};
const uploadErrors = {
  'file-not-allowed': '文件名不在允许列表。', 'too-large': '文件超过大小限制。',
  'sums-mismatch': 'SHA256SUMS 与发布文件不一致。', 'archive-mismatch': '归档大小或 SHA-256 不一致。',
  'missing-signature': '缺少 release.json.sig，已配置公钥时必需。', 'bad-signature': '发布签名校验失败。',
  'invalid-metadata': 'release.json 元数据无效或不是本仓库正式版本。',
  'version-not-newer': '候选版本必须高于当前版本。', 'not-official-release': '只允许本仓库正式 GitHub Release。',
  'download-failed': '下载失败，候选未变更。', 'network-failed': '网络请求失败，候选未变更。',
  'missing-file': '缺少 release.json、SHA256SUMS 或镜像归档。', 'busy': '已有操作进行中，请稍后。',
  'insufficient-space': '磁盘空间不足。', 'upload-failed': '上传中断或失败。',
};
function reasonText(view) {
  return reasons[view.reason] || '核对版本和候选后，点击「备份并更新」将自动准备、备份、切换并检查健康。';
}
function message(view) {
  if (view.reason) return reasonText(view);
  if (view.job) return stages[view.job.stage] || '未知状态，请停止操作并检查更新助手。';
  return reasonText(view);
}
function controller(request, show, upload) {
  let view = {}, busy = false;
  async function refreshOnly() {
    try { view = await request('/status'); show(view); return view; }
    catch (error) { show({error: error.status || 503}); return null; }
  }
  async function perform(path, data, phase) {
    if (busy) return false;
    busy = true;
    try {
      if (data !== undefined) {
        await request(path, data, view.csrf);
        if (phase === 'verify') return await refreshOnly();
      }
      return await (refreshOnly());
    } catch (error) {
      if (phase === 'submit') return await refreshOnly();
      show({error: error.status || 503, code: error.code});
      return null;
    } finally { busy = false; }
  }
  return {
    refresh: () => perform(null, undefined, 'refresh'),
    start: async () => {
      if (busy || !view.ticket) return false;
      const result = await perform('/update', {ticket: view.ticket}, 'submit');
      return Boolean(result);
    },
    logout: async () => {
      try { await request('/logout', {}, view.csrf); } catch { /* reload */ }
      if (typeof location !== 'undefined') location.reload();
    },
    verifyUpload: async files => {
      if (busy || !view.csrf) return false;
      busy = true;
      try {
        for (const [name, file] of files) {
          if (file) await upload('/upload', name, file, view.csrf);
        }
        await request('/candidate/verify', {}, view.csrf);
        await refreshOnly();
        return true;
      } catch (error) {
        show({error: error.status || 503, code: error.code, upload: true});
        return false;
      } finally { busy = false; }
    },
    onlineCheck: async () => {
      if (busy || !view.csrf) return null;
      busy = true;
      try {
        const result = await request('/online/check', {}, view.csrf);
        return result.versions || [];
      } catch (error) { show({error: error.status || 503, code: error.code, online: true}); return null; }
      finally { busy = false; }
    },
    onlineFetch: async version => {
      if (busy || !view.csrf || typeof version !== 'string') return false;
      busy = true;
      try {
        await request('/online/fetch', {version}, view.csrf);
        await refreshOnly();
        return true;
      } catch (error) { show({error: error.status || 503, code: error.code, online: true}); return false; }
      finally { busy = false; }
    },
  };
}
if (typeof module !== 'undefined') module.exports = {controller, message, reasonText, stages, reasons};
else {
  const el = id => document.querySelector('#' + id);
  let timer;
  async function request(path, data, proof) {
    const response = await fetch(path, {method: data === undefined ? 'GET' : 'POST',
      body: data === undefined ? undefined : JSON.stringify(data),
      headers: {'Content-Type': 'application/json', 'X-CSRF': proof || ''}, redirect: 'error', cache: 'no-store',
      signal: AbortSignal.timeout(path === '/online/fetch' ? 3600000 : 60000)});
    if (!response.ok) {
      let code = '';
      try { code = (await response.json()).error || ''; } catch { code = ''; }
      const failure = new Error('request failed');
      failure.status = response.status;
      failure.code = code;
      throw failure;
    }
    return response.json();
  }
  async function upload(path, name, file, proof) {
    const response = await fetch(path, {method: 'POST', body: file,
      headers: {'Content-Type': 'application/octet-stream', 'X-File': name, 'X-CSRF': proof || ''},
      redirect: 'error', cache: 'no-store', signal: AbortSignal.timeout(3600000)});
    if (!response.ok) {
      let code = '';
      try { code = (await response.json()).error || ''; } catch { code = ''; }
      const failure = new Error('upload failed');
      failure.status = response.status;
      failure.code = code;
      throw failure;
    }
    return response.json();
  }
  function errorText(view) {
    if (view.code && uploadErrors[view.code]) return uploadErrors[view.code];
    return errors[view.error] || '更新助手未配置、断线或异常；只会重新查询状态，不会自动提交。';
  }
  function render(view) {
    clearTimeout(timer);
    const login = el('login');
    el('start').disabled = true;
    const needsLogin = [401, 429].includes(view.error);
    login.hidden = !needsLogin;
    el('panel').hidden = el('logout').hidden = Boolean(view.error);
    if (view.error) {
      el('notice').textContent = errorText(view);
      if (!needsLogin) timer = setTimeout(page.refresh, 5000);
      return;
    }
    el('notice').textContent = message(view);
    const pageInfo = view.page || {};
    const candidate = view.candidate;
    el('current').textContent = `${view.current.version} · ${view.current.healthy ? '健康' : '实时状态未确认'}`;
    el('digest').textContent = view.current.id;
    el('candidate').textContent = candidate ? candidate.version : '无可用候选';
    el('next').textContent = candidate ? candidate.id : '';
    const meta = pageInfo.candidate || {};
    el('candidateMeta').textContent = candidate
      ? (meta.signature === 'verified' ? '发布签名：已验证'
        : (pageInfo.key_configured ? '发布签名：未通过（需重新校验）' : '发布公钥未配置：仅校验 SHA256SUMS 与哈希'))
      : '';
    el('reason').textContent = reasonText(view);
    const dataDir = pageInfo.data_dir || '';
    el('dataDir').textContent = `JavSP 数据目录：${dataDir}`;
    el('scope').textContent = `备份范围：仅备份数据目录（含 tasks.db/WAL、配置与任务记录）。媒体与挂载目录保持原路径，不整盘复制。备份保存在 ${pageInfo.state_dir || ''}/<任务号>/cutover/backup，成功后保留供人工清理。`;
    el('mounts').textContent = `保留挂载：${(pageInfo.mounts || []).join('、') || '无额外挂载'}`;
    const hardware = pageInfo.hardware || {};
    el('hardware').textContent = hardware.configured
      ? `硬解：已配置更新探针（需通过登录与 /api/ffmpeg/verify 验证）。`
      : (hardware.devices ? `硬解：已保留 ${hardware.devices} 个设备映射，但未配置探针，硬解未验证。`
        : '硬解：未配置设备映射，未验证。');
    el('task').textContent = view.job ? `最近任务 · ${view.job.target} · ${view.job.id}` : '暂无任务';
    el('events').replaceChildren(...(view.job?.events || []).map(([stage, time]) => {
      const item = document.createElement('li');
      item.textContent = new Date(time * 1000).toLocaleString() + ' · ' + (stages[stage] || stage);
      return item;
    }));
    el('start').textContent = '备份并更新' + (candidate ? '到 ' + candidate.version : '');
    el('start').disabled = !(view.ticket && candidate);
    el('onlineSection').hidden = !pageInfo.online;
    if (pageInfo.download) el('onlineStatus').textContent = `正在下载固定版本 ${pageInfo.download.version}…`;
    if (view.job && !['manual', 'live', 'restored', 'blocked'].includes(view.job.stage)) {
      timer = setTimeout(page.refresh, 3000);
    }
  }
  const page = controller(request, render, upload);
  el('login').onsubmit = async event => {
    event.preventDefault();
    const secret = el('secret').value;
    el('secret').value = '';
    try { await request('/login', {secret}); await page.refresh(); }
    catch (error) { render({error: error.status || 503}); }
  };
  el('logout').onclick = () => page.logout();
  el('refresh').onclick = () => { el('start').disabled = true; page.refresh(); };
  el('start').onclick = () => {
    el('start').disabled = true;
    el('notice').textContent = '正在提交，请勿重复操作…';
    page.start();
  };
  el('uploadBtn').onclick = async () => {
    el('uploadBtn').disabled = true;
    el('uploadStatus').textContent = '正在上传并校验，请勿刷新…';
    const files = [['release.json', el('releaseFile').files[0]], ['SHA256SUMS', el('sumsFile').files[0]],
      ['release.json.sig', el('sigFile').files[0]], ['image.tar.gz', el('archiveFile').files[0]]];
    const ok = await page.verifyUpload(files);
    el('uploadBtn').disabled = false;
    el('uploadStatus').textContent = ok ? '候选校验通过。' : el('notice').textContent;
  };
  el('onlineCheck').onclick = async () => {
    el('onlineCheck').disabled = true;
    el('onlineStatus').textContent = '正在读取 GitHub Release…';
    const versions = await page.onlineCheck();
    el('onlineCheck').disabled = false;
    if (!versions) { el('onlineStatus').textContent = el('notice').textContent; return; }
    el('onlineStatus').textContent = versions.length ? '请选择固定版本下载：' : '没有高于当前版本的正式固定版本。';
    el('onlineVersions').replaceChildren(...versions.map(version => {
      const button = document.createElement('button');
      button.textContent = version;
      button.onclick = async () => {
        button.disabled = true;
        el('onlineStatus').textContent = `正在下载并校验 ${version}…`;
        const ok = await page.onlineFetch(version);
        button.disabled = false;
        el('onlineStatus').textContent = ok ? `候选 ${version} 校验通过。` : el('notice').textContent;
      };
      return button;
    }));
  };
  page.refresh();
}
