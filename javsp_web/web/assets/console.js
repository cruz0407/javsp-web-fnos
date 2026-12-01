/* Navigation and workflow presentation, independent of scraping implementation. */
(function (root, factory) {
  const ui = factory();
  if (typeof module === 'object' && module.exports) module.exports = ui;
  else root.JavspConsole = ui;
})(typeof window === 'undefined' ? globalThis : window, function () {
  'use strict';
  const views = {
    overview: { title: '媒体库', group: '日常操作', description: '浏览影片资料与封面，查看和编辑整理结果。' },
    scrape: { title: '刮削工作区', group: '影片整理', description: '创建刮削、查看进度、处理失败，在同一页完成。' },
    'fnos-bridge': { title: '飞牛同步', group: '日常操作', description: '将 NFO 资料和图片更新到飞牛影视中已扫描的视频。' },
    'auto-scrape': { title: '自动化规则', group: '影片整理', parent: 'scrape', admin: true, description: '定期发现并整理新影片。' },
    downloads: { title: '下载管理', group: '自动化', description: '查看下载进度，管理下载完成后的整理规则。' },
    'ai-scrape': { title: 'AI 助手', group: '辅助工具', admin: true, description: '查询资料、分析问题，辅助完成刮削。' },
    presets: { title: '刮削预设', group: '影片整理', parent: 'scrape', description: '管理资料来源、文件命名与整理规则。' },
    'crawler-config': { title: '资料来源', group: '影片整理', parent: 'scrape', admin: true, description: '测试和维护爬虫；使用顺序在刮削预设中设置。' },
    settings: { title: '系统设置', group: '配置', admin: true, description: '按用途管理服务连接、账号和维护选项。' },
  };
  function resolveView(value, role) {
    if (value === 'tasks' || value === 'dashboard') value = 'scrape';
    return Object.hasOwn(views, value) && (!views[value].admin || role === 'admin') ? value : 'scrape';
  }
  function initialView(hash, saved, role) {
    let value = saved || 'scrape';
    if (hash) { try { value = decodeURIComponent(hash.slice(1)); } catch { value = 'scrape'; } }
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
      if (button.dataset.view === (info.parent || view)) button.setAttribute('aria-current', 'page');
      else button.removeAttribute('aria-current');
    });
    if (historyMode !== 'none' && location.hash !== '#' + view) history[historyMode === 'replace' ? 'replaceState' : 'pushState'](null, '', '#' + view);
    doc.querySelector('.app-shell').classList.remove('mobile-nav-open');
    doc.querySelector('#mobile-nav-toggle').setAttribute('aria-expanded', 'false');
    try { localStorage.setItem('javsp-web.active-view', view); } catch { /* Navigation also works without storage. */ }
    return view;
  }
  function setupSettings(group) {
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
    if (['media','downloads','ai','account','maintenance'].includes(group)) panel.dataset.settingsGroup = group;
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
  return { views, resolveView, initialView, navigate, setupSettings };
});
