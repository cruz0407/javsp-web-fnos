#!/usr/bin/env node
/* 309 visual-style prototypes — generates the static HTML for three skins.
 *
 * Every page keeps the 306 JavSP layout skeleton (sidebar 208px / tablet rail
 * 108px / mobile header + bottom nav, library page-heading + filter-bar +
 * results-meta + masonry poster wall, workbench two-column workspace, settings
 * index + panel, film hero + sections). Only <style>/style.css differs.
 *
 * Usage: node build.mjs   (writes <style>/{library,film,work,settings}.html and overview.html)
 */
const fs = require('node:fs');
const path = require('node:path');

const ROOT = __dirname;

const STYLES = [
  { dir: 'lumen', name: '流光玻璃 · Lumen Glass', short: '流光玻璃' },
  { dir: 'clay', name: '和光陶土 · Warm Clay', short: '和光陶土' },
  { dir: 'brass', name: '玄木铜金 · Nocturne Brass', short: '玄木铜金' },
];

const SPRITE = `<svg class="sprite" aria-hidden="true" focusable="false">
  <symbol id="i-clapper" viewBox="0 0 24 24"><path d="M20.2 6 3 11l-.9-2.4c-.3-1.1.3-2.2 1.3-2.5l13.5-4c1.1-.3 2.2.3 2.5 1.3Z"/><path d="m6.2 5.3 3.1 3.9"/><path d="m12.4 3.4 3.1 4"/><path d="M3 11h18v8a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2Z"/></symbol>
  <symbol id="i-compass" viewBox="0 0 24 24"><circle cx="12" cy="12" r="9"/><path d="m15.5 8.5-2 5-5 2 2-5 5-2Z"/></symbol>
  <symbol id="i-image" viewBox="0 0 24 24"><rect x="3" y="3" width="18" height="18" rx="2"/><circle cx="9" cy="9" r="2"/><path d="m21 15-3.1-3.1a2 2 0 0 0-2.8 0L6 21"/></symbol>
  <symbol id="i-video" viewBox="0 0 24 24"><rect x="2" y="6" width="13" height="12" rx="2"/><path d="m22 8-7 4 7 4Z"/></symbol>
  <symbol id="i-folder" viewBox="0 0 24 24"><path d="M2 9V5a2 2 0 0 1 2-2h3.9a2 2 0 0 1 1.69.9l.81 1.2a2 2 0 0 0 1.67.9H20a2 2 0 0 1 2 2v10a2 2 0 0 1-2 2H4a2 2 0 0 1-2-2v-1"/><path d="M2 13h10"/><path d="m9 16 3-3-3-3"/></symbol>
  <symbol id="i-sync" viewBox="0 0 24 24"><path d="M21 12a9 9 0 0 0-9-9 9.75 9.75 0 0 0-6.74 2.74L3 8"/><path d="M3 3v5h5"/><path d="M3 12a9 9 0 0 0 9 9 9.75 9.75 0 0 0 6.74-2.74L21 16"/><path d="M16 16h5v5"/></symbol>
  <symbol id="i-refresh" viewBox="0 0 24 24"><path d="M21 12a9 9 0 0 0-9-9 9.75 9.75 0 0 0-6.74 2.74L3 8"/><path d="M3 3v5h5"/><path d="M3 12a9 9 0 0 0 9 9 9.75 9.75 0 0 0 6.74-2.74L21 16"/><path d="M16 16h5v5"/></symbol>
  <symbol id="i-download" viewBox="0 0 24 24"><path d="M12 3v12"/><path d="m7 10 5 5 5-5"/><path d="M5 21h14"/></symbol>
  <symbol id="i-spark" viewBox="0 0 24 24"><path d="m12 3 1.9 5.8L20 11l-6.1 2.2L12 19l-1.9-5.8L4 11l6.1-2.2Z"/><path d="m19 3 .9 2.1L22 6l-2.1.9L19 9l-.9-2.1L16 6l2.1-.9Z"/></symbol>
  <symbol id="i-settings" viewBox="0 0 24 24"><circle cx="12" cy="12" r="3"/><path d="M19.4 15a1.65 1.65 0 0 0 .33 1.82l.06.06a2 2 0 1 1-2.83 2.83l-.06-.06a1.65 1.65 0 0 0-1.82-.33 1.65 1.65 0 0 0-1 1.51V21a2 2 0 0 1-4 0v-.09a1.65 1.65 0 0 0-1.08-1.51 1.65 1.65 0 0 0-1.82.33l-.06.06a2 2 0 1 1-2.83-2.83l.06-.06a1.65 1.65 0 0 0 .33-1.82 1.65 1.65 0 0 0-1.51-1H3a2 2 0 0 1 0-4h.09a1.65 1.65 0 0 0 1.51-1.08 1.65 1.65 0 0 0-.33-1.82l-.06-.06a2 2 0 1 1 2.83-2.83l.06.06a1.65 1.65 0 0 0 1.82.33h.01a1.65 1.65 0 0 0 1-1.51V3a2 2 0 0 1 4 0v.09a1.65 1.65 0 0 0 1 1.51 1.65 1.65 0 0 0 1.82-.33l.06-.06a2 2 0 1 1 2.83 2.83l-.06.06a1.65 1.65 0 0 0-.33 1.82v.01a1.65 1.65 0 0 0 1.51 1H21a2 2 0 0 1 0 4h-.09a1.65 1.65 0 0 0-1.51 1Z"/></symbol>
  <symbol id="i-search" viewBox="0 0 24 24"><circle cx="11" cy="11" r="7"/><path d="m20 20-3.5-3.5"/></symbol>
  <symbol id="i-chev" viewBox="0 0 24 24"><path d="m6 9 6 6 6-6"/></symbol>
  <symbol id="i-menu" viewBox="0 0 24 24"><path d="M4 6h16"/><path d="M4 12h16"/><path d="M4 18h16"/></symbol>
  <symbol id="i-arrow-left" viewBox="0 0 24 24"><path d="M19 12H5"/><path d="m12 19-7-7 7-7"/></symbol>
  <symbol id="i-plus" viewBox="0 0 24 24"><path d="M12 5v14"/><path d="M5 12h14"/></symbol>
  <symbol id="i-eye" viewBox="0 0 24 24"><path d="M2 12s3.5-7 10-7 10 7 10 7-3.5 7-10 7-10-7-10-7Z"/><circle cx="12" cy="12" r="3"/></symbol>
  <symbol id="i-logout" viewBox="0 0 24 24"><path d="M9 21H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h4"/><path d="m16 17 5-5-5-5"/><path d="M21 12H9"/></symbol>
  <symbol id="i-link" viewBox="0 0 24 24"><path d="M9 17H7A5 5 0 0 1 7 7h2"/><path d="M15 7h2a5 5 0 1 1 0 10h-2"/><path d="M8 12h8"/></symbol>
  <symbol id="i-layers" viewBox="0 0 24 24"><path d="m12 2 9 5-9 5-9-5 9-5Z"/><path d="m3 12 9 5 9-5"/><path d="m3 17 9 5 9-5"/></symbol>
  <symbol id="i-film" viewBox="0 0 24 24"><rect x="3" y="3" width="18" height="18" rx="2"/><path d="M7 3v18"/><path d="M17 3v18"/><path d="M3 8h4"/><path d="M3 16h4"/><path d="M17 8h4"/><path d="M17 16h4"/></symbol>
  <symbol id="i-activity" viewBox="0 0 24 24"><path d="M22 12h-4l-3 9L9 3l-3 9H2"/></symbol>
  <symbol id="i-users" viewBox="0 0 24 24"><path d="M16 21v-2a4 4 0 0 0-4-4H6a4 4 0 0 0-4 4v2"/><circle cx="9" cy="7" r="4"/><path d="M22 21v-2a4 4 0 0 0-3-3.87"/><path d="M16 3.13a4 4 0 0 1 0 7.75"/></symbol>
  <symbol id="i-box" viewBox="0 0 24 24"><path d="M21 8a2 2 0 0 0-1-1.73l-7-4a2 2 0 0 0-2 0l-7 4A2 2 0 0 0 3 8v8a2 2 0 0 0 1 1.73l7 4a2 2 0 0 0 2 0l7-4A2 2 0 0 0 21 16Z"/><path d="m3.3 7 8.7 5 8.7-5"/><path d="M12 22V12"/></symbol>
</svg>`;

const NAV = {
  browse: [
    { id: 'library', label: '影片库', href: 'library.html', icon: 'i-clapper' },
    { id: 'discover', label: '发现', href: '#', icon: 'i-compass' },
    { id: 'image', label: '图搜', href: '#', icon: 'i-image' },
  ],
  manage: [
    { id: 'work', label: '整理与刮削', href: 'work.html', icon: 'i-folder' },
    { id: 'fnos', label: '飞牛同步', href: '#', icon: 'i-sync' },
    { id: 'downloads', label: '下载管理', href: '#', icon: 'i-download' },
  ],
  tools: [
    { id: 'assistant', label: 'AI 助手', href: '#', icon: 'i-spark' },
    { id: 'settings', label: '系统设置', href: 'settings.html', icon: 'i-settings' },
  ],
};

const BOTTOM_NAV = [
  { id: 'library', label: '影片库', href: 'library.html', icon: 'i-clapper' },
  { id: 'discover', label: '发现', href: '#', icon: 'i-compass' },
  { id: 'work', label: '整理与刮削', href: 'work.html', icon: 'i-folder' },
  { id: 'downloads', label: '下载管理', href: '#', icon: 'i-download' },
];

const TITLES = ['海岸', '远山', '晨雾', '星河', '秋日', '湖畔', '夜航', '白昼', '回声', '夏至', '晴空', '潮汐'];

function icon(id, cls = 'icon') {
  return `<svg class="${cls}" aria-hidden="true"><use href="#${id}"/></svg>`;
}

function navGroup(label, items, current) {
  return `<div class="navigation-section">${label}</div>
    <nav aria-label="${label}">
      ${items
        .map(
          (it) =>
            `<a href="${it.href}"${it.id === current ? ' class="current" aria-current="page"' : ''}>${icon(it.icon)}<span>${it.label}</span></a>`,
        )
        .join('\n      ')}
    </nav>`;
}

function sidebar(current) {
  return `<aside class="sidebar" aria-label="主导航">
    <a class="brand" href="library.html"><img src="../_fixtures/javsp-logo.png" alt="" width="34" height="34"><span class="brand-name">JavSP</span><span class="brand-sub">WEB</span></a>
    ${navGroup('浏览', NAV.browse, current)}
    ${navGroup('媒体管理', NAV.manage, current)}
    ${navGroup('工具与设置', NAV.tools, current)}
    <div class="account">
      <div class="account-name"><span class="avatar" aria-hidden="true">D</span><span>demo</span></div>
      <label class="privacy-toggle"><input type="checkbox" aria-label="隐私模式"><span class="privacy-label">隐私模式</span>${icon('i-eye')}</label>
      <a class="logout" href="#">${icon('i-logout', 'icon icon-sm')}<span>退出</span></a>
    </div>
  </aside>`;
}

function mobileHeader() {
  return `<header class="mobile-header">
    <button class="nav-button" type="button" aria-label="打开导航">${icon('i-menu')}</button>
    <a class="brand" href="library.html"><img src="../_fixtures/javsp-logo.png" alt="" width="34" height="34"><span class="brand-name">JavSP</span><span class="brand-sub">WEB</span></a>
    <label class="privacy-toggle compact"><input type="checkbox" aria-label="隐私模式"><span class="sr-only">隐私模式</span>${icon('i-eye')}</label>
  </header>`;
}

function bottomNav(current) {
  return `<nav class="bottom-nav" aria-label="底部导航">
    <nav>
      ${BOTTOM_NAV.map(
        (it) =>
          `<a href="${it.href}"${it.id === current ? ' class="current" aria-current="page"' : ''}>${icon(it.icon)}<span>${it.label}</span></a>`,
      ).join('\n      ')}
    </nav>
  </nav>`;
}

const PAGES = {
  library: {
    title: '影片库',
    nav: 'library',
    bottom: 'library',
    body: `<div class="library-view">
  <header class="page-heading">
    <h1>影片库</h1>
    <nav class="library-categories" aria-label="影片分类">
      <a class="button" href="library.html" aria-current="page">全部影片</a>
      <a class="button" href="#">女优</a>
      <a class="button" href="#">片商</a>
      <a class="button" href="#">年份</a>
      <a class="button" href="#">媒体库</a>
    </nav>
    <a class="button primary" href="work.html">${icon('i-clapper')}<span>整理影片</span></a>
  </header>
  <div class="filter-bar">
    <label class="search-box">
      ${icon('i-search')}
      <input type="search" placeholder="番号、标题、演员或路径" aria-label="搜索影片">
      <button class="search-submit" type="button">搜索</button>
    </label>
    <span class="select-wrap">
      <select aria-label="合集状态"><option>全部合集状态</option><option>仅已收藏</option><option>未收藏</option></select>
      ${icon('i-chev', 'icon icon-sm select-chev')}
    </span>
    <span class="select-wrap">
      <select aria-label="排序方式"><option>最近入库</option><option>最近发行</option><option>按标题</option></select>
      ${icon('i-chev', 'icon icon-sm select-chev')}
    </span>
    <button class="button" type="button">${icon('i-refresh')}<span>刷新</span></button>
  </div>
  <p class="results-meta"><strong>12</strong> 部影片 <span>已显示 12 部</span></p>
  <div class="masonry">
    ${TITLES.map((t, i) => {
      const n = String(i + 1).padStart(2, '0');
      return `<article class="poster-card">
      <a href="film.html" aria-label="${t}">
        <div class="poster-artwork"><img src="../_fixtures/cover-${n}.png" alt="${t} 封面" width="210" height="300"></div>
        <div class="poster-caption"><h2>${t}</h2><small>Demo</small></div>
      </a>
    </article>`;
    }).join('\n    ')}
  </div>
</div>`,
  },

  film: {
    title: '海岸 · 影片详情',
    nav: 'library',
    bottom: 'library',
    body: `<div class="film-detail">
  <div class="film-detail-backdrop" aria-hidden="true">
    <div class="film-detail-backdrop-image"></div>
    <div class="film-detail-veil"></div>
  </div>
  <div class="film-detail-shell">
    <a class="film-back" href="library.html" aria-label="返回影片库">${icon('i-arrow-left')}</a>
    <div class="film-detail-hero">
      <div class="film-artwork"><img src="../_fixtures/cover-01.png" alt="海岸 横图"></div>
      <div class="film-poster-thumb"><img src="../_fixtures/cover-01.png" alt="海岸 封面"></div>
    </div>
    <div class="film-detail-heading">
      <h1>海岸</h1>
      <div class="film-meta-line">
        <span class="film-hint">未找到可用的外部播放入口。</span>
        <span class="chip">已完成</span>
      </div>
    </div>
    <div class="film-detail-body">
      <section class="film-detail-section film-detail-stills">
        <div class="section-heading"><h2>剧照</h2><span>0 张</span></div>
        <p>暂无剧照。</p>
      </section>
      <section class="film-detail-section">
        <h2>影片预览</h2>
        <div class="film-preview-empty">
          <div><strong>尚未生成预览</strong><p>生成后显示 40 帧拼图；不会修改影片文件。</p></div>
          <button class="button primary" type="button">生成预览</button>
        </div>
      </section>
      <section class="film-detail-section">
        <h2>简介</h2>
        <p>暂无简介。</p>
      </section>
      <section class="film-detail-section">
        <h2>影片资料</h2>
        <dl class="facts">
          <div><dt>演员</dt><dd class="demo-value">Demo</dd></div>
          <div><dt>系列</dt><dd>未记录</dd></div>
          <div><dt>发行日期</dt><dd>未记录</dd></div>
          <div><dt>制作商</dt><dd>未记录</dd></div>
          <div><dt>发行商</dt><dd>未记录</dd></div>
          <div><dt>导演</dt><dd>未记录</dd></div>
        </dl>
      </section>
    </div>
  </div>
</div>`,
  },

  work: {
    title: '整理与刮削',
    nav: 'work',
    bottom: 'work',
    body: `<header class="page-heading">
  <div>
    <h1>整理与刮削</h1>
    <p>新建刮削、定时同步和任务进度在同一工作台；渠道健康、刮削预设与资料来源于下方切换。</p>
  </div>
</header>
<nav class="workspace-tabs" aria-label="工作区">
  <a class="button" href="work.html" aria-current="page">工作台</a>
  <a class="button" href="#">渠道健康</a>
  <a class="button" href="#">刮削预设</a>
  <a class="button" href="#">资料来源</a>
</nav>
<div class="scrape-workspace">
  <div class="scrape-workspace-left">
    <section class="panel scrape-new-panel">
      <h2>新建刮削</h2>
      <p>选择源路径与预设，直接提交一次后台扫描；提交后留在本页查看进度。</p>
      <div class="organize-form">
        <div class="field">
          <label for="src-path">源路径</label>
          <div class="input-actions">
            <input id="src-path" type="text" placeholder="服务端的视频文件或目录" value="">
            <button class="button" type="button">${icon('i-folder')}<span>选择路径</span></button>
          </div>
        </div>
        <div class="field">
          <label for="preset">预设</label>
          <span class="select-wrap block">
            <select id="preset"><option value=""></option></select>
            ${icon('i-chev', 'icon icon-sm select-chev')}
          </span>
        </div>
      </div>
      <p>没有可用预设，请先在工作台的“刮削预设”中创建。</p>
      <p class="help">提交后留在工作台查看后台进度。智能刮削立即在“任务与进度”创建一条计划，在后台只读检查本地 NFO、标题/简介、海报/横图/剧照与影片预览，完成时只为缺口创建修复任务；全量刮削会重新获取资料，待检查或暂缓项会在后台终止本次扫描并给出原因。</p>
      <div class="actions">
        <button class="button primary" type="button">${icon('i-spark')}<span>智能刮削</span></button>
        <button class="button" type="button" disabled>${icon('i-refresh')}<span>全量刮削</span></button>
      </div>
    </section>
    <section class="schedule-block">
      <h2>定时同步</h2>
      <p>按 Cron 定时扫描目录，提交同一套刮削任务。</p>
      <div class="panel sync-rule">
        <div class="sync-head">
          <div>
            <h3>同步规则</h3>
            <p>按 Cron 定时扫描目录并提交刮削。启用的规则与手动整理共用同一套任务流程。</p>
          </div>
          <button class="button" type="button">${icon('i-plus')}<span>新建定时规则</span></button>
        </div>
        <p class="muted">暂无定时同步规则。点击「新建定时规则」创建第一条规则。</p>
      </div>
    </section>
  </div>
  <div class="scrape-workspace-right">
    <div class="section-heading">
      <div>
        <h2>任务与进度</h2>
        <p>手动、定时和下载联动任务；点任务卡进入详情，查看实时日志、封面、来源与剧照。</p>
      </div>
      <button class="button" type="button">${icon('i-refresh')}<span>刷新</span></button>
    </div>
    <div class="scrape-metrics" role="group" aria-label="任务统计">
      <button class="metric" type="button" aria-pressed="true"><strong>3</strong><span>全部</span></button>
      <button class="metric" type="button" aria-pressed="false"><strong>0</strong><span>已取消</span></button>
      <button class="metric" type="button" aria-pressed="false"><strong>0</strong><span>执行中</span></button>
      <button class="metric" type="button" aria-pressed="false"><strong>0</strong><span>排队中</span></button>
      <button class="metric" type="button" aria-pressed="false"><strong>0</strong><span>失败</span></button>
      <button class="metric" type="button" aria-pressed="false"><strong>3</strong><span>已完成</span></button>
    </div>
    <div>
      <p class="queue-label">搜索任务</p>
      <div class="queue-tools">
        <label class="search-box">
          <input type="search" placeholder="路径、标题、番号或演员" aria-label="搜索任务">
        </label>
        <button class="button" type="button">搜索</button>
        <button class="button" type="button">全选筛选结果 (3)</button>
      </div>
      <ul class="task-list">
        ${['海岸', '远山', '晨雾']
          .map(
            (t) => `<li class="task-row">
          <div class="task-head"><span class="task-title">${t}</span><span class="chip">已完成</span></div>
          <div class="task-meta"><label class="task-select"><input type="checkbox"><span>选择任务</span></label><span>手动</span></div>
        </li>`,
          )
          .join('\n        ')}
      </ul>
      <div class="pagination">
        <span>第 1–3 条，共 3 条</span>
        <div class="pager">
          <button class="button" type="button">上一页</button>
          <button class="button" type="button">下一页</button>
        </div>
      </div>
    </div>
  </div>
</div>`,
  },

  settings: {
    title: '系统设置',
    nav: 'settings',
    bottom: null,
    body: `<header class="page-heading">
  <div>
    <h1>系统设置</h1>
    <p>下载联动请前往「下载管理」，模型接入请前往「AI 助手」。</p>
  </div>
</header>
<div class="settings-layout">
  <div class="settings-index" data-open="false">
    <button class="settings-toggle" type="button" aria-expanded="false" onclick="var i=this.parentNode;i.dataset.open=i.dataset.open==='true'?'false':'true';this.setAttribute('aria-expanded',i.dataset.open)">设置分类<strong>FFmpeg 视频处理</strong>${icon('i-chev')}</button>
    <nav class="settings-tabs" aria-label="设置分类">
      <a class="button" href="#">${icon('i-link')}<span>媒体连接</span></a>
      <a class="button" href="#">${icon('i-layers')}<span>合集判定</span></a>
      <a class="button" href="settings.html" aria-current="page">${icon('i-film')}<span>FFmpeg 视频处理</span></a>
      <a class="button" href="#">${icon('i-image')}<span>以图搜片</span></a>
      <a class="button" href="#">${icon('i-activity')}<span>内存监控</span></a>
      <a class="button" href="#">${icon('i-users')}<span>账号管理</span></a>
      <a class="button" href="#">${icon('i-box')}<span>插件管理</span></a>
      <a class="button" href="#">${icon('i-refresh')}<span>系统更新</span></a>
    </nav>
  </div>
  <section class="panel settings-panel">
    <h2>FFmpeg 视频处理</h2>
    <p>影片预览图和 FC2 本地剧照由 FFmpeg 抽帧。保存策略后下一次预览/抽帧生效，无需重启服务。</p>
    <dl class="migration-metrics">
      <div>
        <dt>保存的策略</dt>
        <dd>自动（推荐，探测到可用设备才启用）<br><span class="sub">当前策略：auto · 来源：设置文件</span></dd>
      </div>
      <div>
        <dt>实际生效</dt>
        <dd>软件解码</dd>
      </div>
      <div>
        <dt>FFmpeg</dt>
        <dd>未安装<br><span class="sub">—</span></dd>
      </div>
    </dl>
    <div class="settings-form">
      <label for="hw-decode">硬件解码策略</label>
      <span class="select-wrap block">
        <select id="hw-decode"><option>自动（推荐，探测到可用设备才启用）</option><option>完全关闭硬解</option></select>
        ${icon('i-chev', 'icon icon-sm select-chev')}
      </span>
      <p>只加速解码；画面仍由原有滤镜缩放并编码为同样的 JPEG。硬件失败会自动重试一次软件解码。</p>
    </div>
    <div class="actions">
      <button class="button primary" type="button">保存设置</button>
      <button class="button" type="button">重新探测并验证硬解</button>
    </div>
    <div class="notice"><span>未找到 ffmpeg，预览与抽帧都无法运行，请检查安装或镜像。</span></div>
  </section>
</div>`,
  },
};

function page(style, pageId) {
  const p = PAGES[pageId];
  return `<!DOCTYPE html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>${p.title} · JavSP ${style.short}</title>
<link rel="stylesheet" href="../_shared/layout.css">
<link rel="stylesheet" href="style.css">
</head>
<body>
<a class="skip" href="#main-content">跳到主要内容</a>
${SPRITE}
${sidebar(p.nav)}
${mobileHeader()}
<main id="main-content" tabindex="-1">
${p.body}
</main>
${p.bottom ? bottomNav(p.bottom) : ''}
</body>
</html>
`;
}

function overview() {
  const card = (src, label, cls = '') =>
    `<figure class="ov-card ${cls}"><img src="${src}" alt="${label}" loading="lazy"><figcaption>${label}</figcaption></figure>`;
  return `<!DOCTYPE html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<title>309 · JavSP UI 视觉风格对比</title>
<style>
  * { box-sizing: border-box; }
  body { margin: 0; background: #0d0f13; color: #eef1f6; font-family: "Segoe UI", system-ui, sans-serif; padding: 22px 24px 32px; }
  h1 { margin: 0 0 4px; font-size: 22px; letter-spacing: -.01em; }
  p.lead { margin: 0 0 16px; color: #9aa4b5; font-size: 13px; }
  .row { display: grid; grid-template-columns: repeat(4, minmax(0, 1fr)); gap: 12px; margin-bottom: 16px; }
  h2 { font-size: 13px; font-weight: 600; color: #aab4c6; margin: 14px 0 8px; text-transform: uppercase; letter-spacing: .08em; }
  .ov-card { margin: 0; background: #141821; border: 1px solid #252c3a; border-radius: 12px; overflow: hidden; }
  .ov-card img { display: block; width: 100%; height: auto; }
  .ov-card figcaption { padding: 7px 10px 8px; font-size: 11.5px; color: #b9c3d4; border-top: 1px solid #222937; }
  .ov-card.baseline { border-color: #4a3d3a; }
  .ov-card.baseline figcaption { color: #e8b3a6; }
  .ov-card.lumen figcaption { color: #7fb6f0; }
  .ov-card.clay figcaption { color: #b9cf8c; }
  .ov-card.brass figcaption { color: #d9ba74; }
  .four { display: grid; grid-template-columns: repeat(4, minmax(0, 1fr)); gap: 12px; }
  .two { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 12px; margin-bottom: 16px; }
  .two img { width: 100%; height: auto; display: block; }
  .two figure { margin: 0; background: #141821; border: 1px solid #252c3a; border-radius: 12px; overflow: hidden; }
  .two figcaption { padding: 7px 10px; font-size: 11.5px; color: #b9c3d4; border-top: 1px solid #222937; }
</style>
</head>
<body>
  <h1>309 · 同一布局（306 海报墙）下的三个 UI 视觉风格</h1>
  <p class="lead">所有页面为本地静态 HTML/CSS，在 Chromium 1440×900 / 768×1024 / 390×844 真实渲染；布局骨架与 306 一致，仅视觉语言（色彩、材质、字体、形状、层次、动效）不同。</p>
  <h2>影片库 · 1440×900：306 现状 vs 三个方向</h2>
  <div class="row">
    ${card('baseline/306-library-1440.png', '306 现状 · 深炭灰 + 珊瑚', 'baseline')}
    ${card('lumen/shots/library-1440.png', 'A 流光玻璃 Lumen Glass', 'lumen')}
    ${card('clay/shots/library-1440.png', 'B 和光陶土 Warm Clay', 'clay')}
    ${card('brass/shots/library-1440.png', 'C 玄木铜金 Nocturne Brass', 'brass')}
  </div>
  <h2>整理与刮削 · 1440×900</h2>
  <div class="row">
    ${card('baseline/306-work-1440.png', '306 现状', 'baseline')}
    ${card('lumen/shots/work-1440.png', 'A 流光玻璃', 'lumen')}
    ${card('clay/shots/work-1440.png', 'B 和光陶土', 'clay')}
    ${card('brass/shots/work-1440.png', 'C 玄木铜金', 'brass')}
  </div>
  <h2>系统设置 · 1440×900</h2>
  <div class="row">
    ${card('baseline/306-settings-1440.png', '306 现状', 'baseline')}
    ${card('lumen/shots/settings-1440.png', 'A 流光玻璃', 'lumen')}
    ${card('clay/shots/settings-1440.png', 'B 和光陶土', 'clay')}
    ${card('brass/shots/settings-1440.png', 'C 玄木铜金', 'brass')}
  </div>
  <h2>影片详情 · 1440×900（基线为 305 的同布局详情页）</h2>
  <div class="row">
    ${card('baseline/305-film-1440.png', '305/306 现状', 'baseline')}
    ${card('lumen/shots/film-1440.png', 'A 流光玻璃', 'lumen')}
    ${card('clay/shots/film-1440.png', 'B 和光陶土', 'clay')}
    ${card('brass/shots/film-1440.png', 'C 玄木铜金', 'brass')}
  </div>
  <h2>手机 390×844 · 影片库</h2>
  <div class="row">
    ${card('baseline/306-library-390.png', '306 现状', 'baseline')}
    ${card('lumen/shots/library-390.png', 'A 流光玻璃', 'lumen')}
    ${card('clay/shots/library-390.png', 'B 和光陶土', 'clay')}
    ${card('brass/shots/library-390.png', 'C 玄木铜金', 'brass')}
  </div>
  <h2>311 · Lumen Glass 深色重做 · 1440×900：旧深色（309）→ 新深色（311）</h2>
  <div class="two">
    ${card('lumen/shots/library-dark-1440-before.png', 'A 流光玻璃 · 旧深色（309）：蓝紫极光 / 深蓝玻璃 / 浅蓝塑料按钮', 'baseline')}
    ${card('lumen/shots/library-dark-1440.png', 'A 流光玻璃 · 新深色（311）：中性黑灰 + Apple 蓝', 'lumen')}
  </div>
  <h2>311 · Lumen Glass 新深色 · 四页 1440×900</h2>
  <div class="row">
    ${card('lumen/shots/library-dark-1440.png', '影片库 · 深色', 'lumen')}
    ${card('lumen/shots/film-dark-1440.png', '影片详情 · 深色', 'lumen')}
    ${card('lumen/shots/work-dark-1440.png', '整理与刮削 · 深色', 'lumen')}
    ${card('lumen/shots/settings-dark-1440.png', '系统设置 · 深色', 'lumen')}
  </div>
</body>
</html>
`;
}

for (const style of STYLES) {
  const dir = path.join(ROOT, style.dir);
  fs.mkdirSync(dir, { recursive: true });
  for (const id of Object.keys(PAGES)) {
    fs.writeFileSync(path.join(dir, `${id}.html`), page(style, id));
  }
  console.log('wrote', style.dir, Object.keys(PAGES).join(', '));
}
fs.writeFileSync(path.join(ROOT, 'overview.html'), overview());
console.log('wrote overview.html');
