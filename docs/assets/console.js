/* Navigation and workflow presentation, independent of scraping implementation. */
(function (root, factory) {
  const ui = factory();
  if (typeof module === 'object' && module.exports) module.exports = ui;
  else root.JavspConsole = ui;
})(typeof window === 'undefined' ? globalThis : window, function () {
  'use strict';
  const views = {
    dashboard: { title: '工作台', group: '日常操作', description: '从文件整理到飞牛影视，查看每一步的处理情况。' },
    overview: { title: '媒体库', group: '日常操作', description: '浏览影片资料与封面，查看和编辑整理结果。' },
    scrape: { title: '刮削整理', group: '日常操作', description: '选择文件与预设，生成 NFO、封面和影片资料。' },
    tasks: { title: '任务记录', group: '日常操作', description: '查看全部刮削与扫描任务，追踪进度、失败原因和日志。' },
    'fnos-bridge': { title: '飞牛同步', group: '日常操作', description: '将 NFO 资料和图片更新到飞牛影视中已扫描的视频。' },
    'auto-scrape': { title: '定时刮削', group: '自动化', admin: true, description: '定期发现并整理新影片。' },
    downloads: { title: '下载管理', group: '自动化', description: '查看下载进度，管理下载完成后的整理规则。' },
    'ai-scrape': { title: 'AI 助手', group: '辅助工具', admin: true, description: '查询资料、分析问题，辅助完成刮削。' },
    presets: { title: '刮削预设', group: '配置', description: '管理资料来源、文件命名与整理规则。' },
    'crawler-config': { title: '资料来源', group: '配置', admin: true, description: '测试和维护爬虫；使用顺序在刮削预设中设置。' },
    settings: { title: '系统设置', group: '配置', admin: true, description: '按用途管理服务连接、账号和维护选项。' },
  };
  function resolveView(value, role) {
    return Object.hasOwn(views, value) && (!views[value].admin || role === 'admin') ? value : 'dashboard';
  }
  function initialView(hash, saved, role) {
    let value = saved || 'dashboard';
    if (hash) { try { value = decodeURIComponent(hash.slice(1)); } catch { value = 'dashboard'; } }
    return resolveView(value, role);
  }
  function navigate(value, role, historyMode = 'push') {
    const view = resolveView(value, role);
    const info = views[view];
    const doc = document;
    doc.querySelector('#section-title').textContent = info.title;
    doc.querySelector('#section-eyebrow').textContent = info.group;
    doc.querySelector('#section-description').textContent = info.description;
    doc.querySelectorAll('[data-view]').forEach(button => {
      if (button.dataset.view === view) button.setAttribute('aria-current', 'page');
      else button.removeAttribute('aria-current');
    });
    if (location.hash !== '#' + view) history[historyMode === 'replace' ? 'replaceState' : 'pushState'](null, '', '#' + view);
    doc.querySelector('.app-shell').classList.remove('mobile-nav-open');
    doc.querySelector('#mobile-nav-toggle').setAttribute('aria-expanded', 'false');
    try { localStorage.setItem('javsp-web.active-view', view); } catch { /* Navigation also works without storage. */ }
    return view;
  }
  let dashboardLoading = false;
  async function loadDashboard(api) {
    if (dashboardLoading) return;
    dashboardLoading = true;
    const results = await Promise.allSettled([api('/api/tasks?view=all&limit=5&offset=0'), api('/api/fnos-bridge/status')]);
    dashboardLoading = false;
    if (!document.querySelector('[data-panel="dashboard"].active')) return;
    const $ = selector => document.querySelector(selector);
    const taskData = results[0].status === 'fulfilled' ? results[0].value : null;
    const bridge = results[1].status === 'fulfilled' ? results[1].value : null;
    $('#dashboard-task-count').textContent = taskData?.metrics?.total ?? '—';
    $('#dashboard-running').textContent = taskData?.metrics?.running ?? '—';
    const list = $('#dashboard-recent');
    list.replaceChildren();
    if (!taskData || !taskData.items?.length) {
      const empty = document.createElement('p');
      empty.className = 'console-empty';
      empty.textContent = taskData ? '还没有任务。从「刮削整理」选择第一部影片。' : '任务读取失败，可点击刷新重试。';
      list.append(empty);
    }
    const labels = { queued: '排队中', running: '处理中', succeeded: '已完成', failed: '失败', cancelled: '已停止' };
    for (const task of taskData?.items || []) {
      const row = document.createElement('button');
      row.type = 'button'; row.className = 'console-recent-row'; row.dataset.taskDetail = task.id;
      const name = document.createElement('span'); name.textContent = task.file_name || task.title || task.name || task.input_directory || '刮削任务';
      const badge = document.createElement('span'); badge.className = 'badge ' + (Object.hasOwn(labels, task.status) ? task.status : ''); badge.textContent = labels[task.status] || '未知';
      row.append(name, badge); list.append(row);
    }
    $('#dashboard-sync-state').textContent = !bridge ? '读取失败' : bridge.syncing ? '正在同步' : bridge.auto_sync_pending ? '等待合并同步' : bridge.last_run?.error ? '同步异常' : bridge.last_run ? '已有同步记录' : '尚未同步';
    $('#dashboard-sync-summary').textContent = !bridge ? '无法读取飞牛状态，请刷新重试。' : bridge.last_run?.error || (bridge.last_run ? window.JavspBridge.resultSummary(bridge.last_run) : '先确认路径映射，再试运行一次。');
    $('#dashboard-auto-sync').textContent = bridge ? (bridge.settings?.auto_sync_after_scrape ? '刮削成功后自动同步已开启，30 秒内连续完成的任务会合并处理。' : '刮削后自动同步已关闭，可在飞牛同步中开启。') : '同步状态暂不可用。';
    $('#dashboard-refresh-message').textContent = results.some(item => item.status === 'rejected') ? '部分状态读取失败；数据每 5 秒自动重试。' : '状态已更新';
  }
  function setupSettings() {
    const panel = document.querySelector('[data-panel="settings"]');
    if (!panel) return;
    let tabs = panel.querySelector('.settings-sections');
    if (!tabs) {
      tabs = document.createElement('nav'); tabs.className = 'settings-sections'; tabs.setAttribute('aria-label', '设置分类');
      const groups = [['media','媒体连接'], ['downloads','下载联动'], ['ai','AI 接入'], ['account','账号管理'], ['maintenance','维护']];
      for (const [id, label] of groups) {
        const button = document.createElement('button'); button.type = 'button'; button.textContent = label; button.dataset.settingsGroup = id;
        button.addEventListener('click', () => { panel.dataset.settingsGroup = id; applySettingsGroups(); });
        tabs.append(button);
      }
      panel.prepend(tabs); panel.dataset.settingsGroup = 'media';
      new MutationObserver(applySettingsGroups).observe(panel, { childList: true });
    }
    applySettingsGroups();
  }
  function applySettingsGroups() {
    const panel = document.querySelector('[data-panel="settings"]');
    if (!panel) return;
    const current = panel.dataset.settingsGroup || 'media';
    for (const child of panel.children) {
      if (!child.classList.contains('panel')) continue;
      const group = child.id.startsWith('ai-') || child.classList.contains('ai-settings-card') ? 'ai' : child.id === 'update-settings-panel' ? 'maintenance' : child.id === 'media-server-panel' ? 'media' : child.id === 'path-mapping-panel' || child.querySelector('#downloader-list') ? 'downloads' : child.querySelector('#users-table') ? 'account' : 'media';
      child.classList.toggle('settings-section-hidden', group !== current);
    }
    panel.querySelectorAll('[data-settings-group]').forEach(button => {
      button.setAttribute('aria-current', button.dataset.settingsGroup === current ? 'true' : 'false');
    });
  }
  return { views, resolveView, initialView, navigate, loadDashboard, setupSettings };
});
