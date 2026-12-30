// 312 · Lumen Glass theme regression: coral primary actions, light/dark switch,
// localStorage persistence, system default, no-blue accent, computed contrast,
// layout stability across the toggle and real-Chromium screenshots.
// Run from frontend: node tests/ui312.browser.mjs
// No network and no saved session: every request is answered in-memory.
import assert from 'node:assert/strict';
import { readFile, mkdir } from 'node:fs/promises';
import { chromium } from 'playwright';
import { build } from 'vite';

const origin = 'http://127.0.0.1:3120';
const shotDir = '../docs/reports/312-lumen-implementation';
const logo = await readFile('../docs/assets/javsp-logo.png');
const nextHtml = await readFile('../javsp_web/web/next.html', 'utf8');
const bundle = await build({ logLevel: 'error', build: { write: false } });
const assets = new Map(bundle.output.map(file => ['/assets/next/' + file.fileName, file]));

// Same resolution as the inline script in javsp_web/web/next.html.
const shell = `<!doctype html><html lang="zh-CN"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="color-scheme" content="light dark"><link rel="stylesheet" href="/assets/next/app.css">
<script>try{var t=localStorage.getItem('javsp-theme');if(t!=='light'&&t!=='dark')t=matchMedia('(prefers-color-scheme: dark)').matches?'dark':'light';document.documentElement.dataset.theme=t;}catch(e){}</script>
<script type="module" src="/assets/next/app.js"></script></head><body><div id="app"></div></body></html>`;

const scenes = {
  login: 'library', library: 'library', search: 'library?q=海岸', empty: 'library', loading: 'library', error: 'library',
  collection: 'library?by=actress&group=Demo', series: 'library?by=series&group=Archive', only: 'library?collection=collection',
  film: 'film/demo', discover: 'discover', subscriptions: 'subscriptions', image: 'image-search', work: 'scrape',
  tasks: 'tasks', detail: 'task/demo', health: 'health', presets: 'presets', sources: 'crawlers', bridge: 'fnos-bridge',
  downloads: 'downloads', assistant: 'ai-scrape',
};
for (const tab of ['media', 'collection', 'ffmpeg', 'image-search', 'memory-monitor', 'account', 'plugins', 'system-update']) {
  scenes['s-' + tab] = 'settings?tab=' + tab;
}
const films = ['海岸', '远山', '晨雾', '星河', '秋日', '湖畔', '夜航', '白昼', '回声', '夏至', '潮汐', '林间'].map((title, i) => ({
  id: i ? `demo${i}` : 'demo', name: title, status: 'succeeded', task_type: 'scrape',
  progress: { metadata: { title, number: `DEMO-${101 + i}`, actress: ['Demo'], series: 'Archive' } },
}));
const empty = { items: [], total: 0, metrics: {}, lines: [], jobs: [], links: [], urls: {}, candidates: [], enabled: false };
const fixtures = new Map(Object.entries({
  '/api/auto-scrape-schedules': [],
  '/api/tasks/overview-groups': { groups: [], total: 0, offset: 0 },
  '/api/channel-health': { summary: { active: 0, ok: 0, unusable: 0, total: 0, tripped: 0, unchecked: 0 }, settings: {}, sources: [], threshold: 3 },
  '/api/crawler-config': { crawlers: [], disabled_built_ins: [], retired_crawlers: [] },
  '/api/fnos-bridge/status': { settings: { media_dirs: [], path_map: {}, trim_db: '', trim_img_dir: '', http_timeout: 10 }, incremental: {}, preflight: { trim_db: {}, trim_img_dir: {}, media_dirs: [] } },
  '/api/sakura/plugins': { plugins: [], required_files: ['manifest.json'], root: 'demo', config_file: 'demo' },
  '/api/library/collection/rules': { number_features: [], tag_names: [], suffix_number_features: [], duration_threshold_minutes: 120 },
  '/api/ffmpeg/settings': { mode: 'auto', source: 'setting', effective: { hardware: false }, platform: 'demo', modes: ['auto'], backends: [] },
  '/api/image-search/status': { enabled: true, ready: true, state: 'ready', films: 12, images: 12 },
  '/api/image-search/settings': { enabled: true },
  '/api/discovery/sources': { sources: [{ id: 'demo', name: '示例榜单', periods: ['daily', 'weekly', 'monthly'], default_period: 'weekly' }] },
  '/api/downloads': { takeover_enabled: true, downloaders: [{ id: 'demo', name: '示例下载器', items: films.slice(0, 3).map(({ name, id }) => ({
    hash: id, name, managed: true, state: 'downloading', progress: 0.4, size: 1048576, seeds: 1, peers: 2, download_speed: 2048,
    upload_speed: 0, eta: 300, ratio: 0, popularity: 0, category: '示例', tags: '', added_on: 0, completed_on: 0,
  })) }] },
}));
async function respond(route, scene) {
  const request = route.request();
  const { origin: host, pathname: path } = new URL(request.url());
  if (host !== origin) return route.abort();
  if (path === '/') return route.fulfill({ contentType: 'text/html', body: shell });
  const asset = assets.get(path);
  if (asset) return route.fulfill(asset.type === 'chunk' ? { contentType: 'text/javascript', body: asset.code } : { contentType: 'text/css', body: asset.source });
  if (path === '/assets/javsp-logo.png') return route.fulfill({ contentType: 'image/png', body: logo });
  if (request.resourceType() === 'image') {
    const i = Number(path.match(/demo(\d+)/)?.[1] || 0);
    return route.fulfill({ contentType: 'image/svg+xml', body: `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 300 430"><rect width="300" height="430" fill="hsl(${195 + i * 41},25%,36%)"/><circle cx="${80 + i * 13}" cy="135" r="65" fill="#ffe5c7"/><path fill="#141a2e" opacity=".55" d="M0 240 L140 ${160 + i * 14} 300 245 V430 H0Z"/><path fill="#182630" d="M0 360 L300 ${170 + i * 19} V430 H0Z"/></svg>` });
  }
  if (path === '/api/auth/me') return route.fulfill(scene === 'login' ? { status: 401, json: {} } : { json: { username: 'demo', role: 'admin' } });
  if (path.startsWith('/api/memory-monitor')) return route.fulfill({ json: {
    enabled: false, lines: [], samples_written: 0, file: 'demo.jsonl', interval_seconds: 60,
    max_file_bytes: 1048576, max_backups: 2, max_total_bytes: 3145728, max_line_bytes: 65536,
  } });
  if (fixtures.has(path)) return route.fulfill({ json: fixtures.get(path) });
  if (path === '/api/tasks') {
    const items = scene === 'empty' ? [] : scene === 'library' ? films : films.slice(0, scene === 'search' ? 1 : 3);
    const metrics = { total: items.length, succeeded: items.length, cancelled: 0, executing: 0, queued: 0, failed: 0 };
    return route.fulfill({ json: { items, total: items.length, metrics, offset: 0, limit: 12 } });
  }
  if (path === '/api/tasks/demo') return route.fulfill({ json: films[0] });
  if (['/api/users', '/api/media-servers', '/api/presets', '/api/ai/conversations'].includes(path)) return route.fulfill({ json: [] });
  if (path === '/api/copy-crawlers') return route.fulfill({ json: { sources: [], defaults: [] } });
  return route.fulfill({ json: empty });
}

const LIGHT = {
  accent: 'rgb(163, 55, 42)', accentFill: 'rgb(255, 150, 133)', accentInk: 'rgb(50, 21, 17)',
  canvas: 'rgb(238, 242, 251)', surface: 'rgb(255, 255, 255)', selected: 'rgb(255, 232, 226)',
  ink: 'rgb(15, 23, 42)', muted: 'rgb(71, 83, 107)', focus: 'rgb(10, 102, 216)', lineControl: 'rgb(110, 127, 155)',
};
const DARK = {
  accent: 'rgb(255, 153, 136)', accentFill: 'rgb(255, 153, 136)', accentInk: 'rgb(50, 21, 17)',
  canvas: 'rgb(10, 10, 10)', surface: 'rgb(22, 22, 22)', selected: 'rgb(56, 56, 56)',
  ink: 'rgb(245, 245, 245)', muted: 'rgb(176, 176, 176)', focus: 'rgb(46, 155, 255)', lineControl: 'rgb(124, 124, 124)',
};

const failures = [];
const browser = await chromium.launch();
const context = await browser.newContext({ reducedMotion: 'reduce', serviceWorkers: 'block' });
let page = await context.newPage();
page.on('pageerror', error => failures.push(['pageerror', error.message]));
await page.route('**/*', route => respond(route, 'library'));
await page.setViewportSize({ width: 1440, height: 900 });

async function open(scene, hash) {
  await page.unrouteAll();
  await page.route('**/*', route => respond(route, scene));
  // Reset the document so a repeated hash still boots a fresh app (and its API mocks).
  await page.goto('about:blank');
  await page.goto(`${origin}/#/${hash}`);
  await page.locator('h1, .state-error, .login-card').first().waitFor({ timeout: 5000 });
  await page.waitForTimeout(250);
}

const tokens = () => page.evaluate(() => {
  const style = getComputedStyle(document.documentElement);
  const read = name => style.getPropertyValue(name).trim();
  return {
    theme: document.documentElement.dataset.theme,
    accent: read('--accent'), accentFill: read('--accent-fill'), accentInk: read('--accent-ink'),
    canvas: read('--canvas'), surface: read('--surface'), selected: read('--selected'),
    ink: read('--ink'), muted: read('--muted'), focus: read('--focus'), lineControl: read('--line-control'),
    shell: getComputedStyle(document.querySelector('.sidebar')).backgroundColor,
    backdrop: getComputedStyle(document.querySelector('.sidebar')).backdropFilter,
  };
});
const channel = value => value.startsWith('#')
  ? [1, 3, 5].map(i => parseInt(value.slice(i, i + 2), 16))
  : value.match(/\d+/g).slice(0, 3).map(Number);
const toRgb = hex => `rgb(${channel(hex).join(', ')})`;

// The real HTML shell carries the pre-paint theme script.
assert.match(nextHtml, /localStorage\.getItem\('javsp-theme'\)/, 'next.html must resolve the saved theme before first paint');
assert.match(nextHtml, /document\.documentElement\.dataset\.theme\s*=\s*t/, 'next.html must set data-theme inline');
assert.match(nextHtml, /name="color-scheme" content="light dark"/, 'next.html must declare both colour schemes');

// ---------- 1. system default (light) ----------
await open('library', scenes.library);
await page.locator('.poster-card').first().waitFor();
let current = await tokens();
assert.equal(current.theme, 'light', 'no stored choice + system light resolves to light');
assert.equal(toRgb(current.canvas), LIGHT.canvas);
assert.equal(toRgb(current.accent), LIGHT.accent, 'light accent is the readable rust coral, not blue');
assert.equal(toRgb(current.accentFill), LIGHT.accentFill, 'light primary fill is the classic JavSP coral #ff9685');
assert.equal(toRgb(current.accentInk), LIGHT.accentInk);
assert.equal(toRgb(current.selected), LIGHT.selected);
assert.match(current.backdrop, /blur\(30px\)/, 'light shell is glass (blur 30px)');
assert.equal(await page.locator('.theme-toggle').getAttribute('aria-checked'), 'false');
assert.equal(await page.locator('.theme-toggle .lucide-sun').count(), 1, 'light shows the Sun icon');
assert.equal(await page.locator('.theme-toggle .theme-toggle-label').innerText(), '浅色');
assert.equal(await page.evaluate(() => localStorage.getItem('javsp-theme')), null, 'following the system must not write a stored choice');

// ---------- 2. coral primary button (login page) ----------
await open('login', scenes.login);
const primary = await page.locator('.login-card .button.primary').evaluate(node => {
  const style = getComputedStyle(node);
  return { bg: style.backgroundColor, color: style.color, radius: style.borderRadius };
});
assert.equal(primary.bg, LIGHT.accentFill, 'primary button uses the coral fill');
assert.equal(primary.color, LIGHT.accentInk, 'primary button uses dark ink on coral');
assert.ok(channel(primary.bg)[0] > channel(primary.bg)[2], 'primary button is not blue');

// ---------- 3. toggle: instant, persisted, no reflow, survives reload ----------
await open('library', scenes.library);
await page.locator('.poster-card').first().waitFor();
const geometry = () => page.evaluate(() => {
  const rect = selector => {
    const node = document.querySelector(selector);
    if (!node) return null;
    const box = node.getBoundingClientRect();
    return [Math.round(box.x), Math.round(box.y), Math.round(box.width), Math.round(box.height)];
  };
  return {
    sidebar: rect('.sidebar'), heading: rect('.page-heading h1'), firstCard: rect('.poster-card'),
    categories: rect('.library-categories'), search: rect('.search-box'), account: rect('.account'),
  };
});
const before = await geometry();
const urlBefore = page.url();
await page.locator('.sidebar .theme-toggle').click();
await page.waitForFunction(() => document.documentElement.dataset.theme === 'dark');
assert.equal(page.url(), urlBefore, 'toggling the theme does not navigate');
assert.equal(await page.evaluate(() => localStorage.getItem('javsp-theme')), 'dark');
assert.equal(await page.locator('.sidebar .theme-toggle').getAttribute('aria-checked'), 'true');
assert.equal(await page.locator('.theme-toggle .lucide-moon').count(), 1, 'dark shows the Moon icon');
assert.equal(await page.locator('.sidebar .theme-toggle .theme-toggle-label').innerText(), '深色');
let dark = await tokens();
assert.equal(toRgb(dark.canvas), DARK.canvas, 'dark canvas is the neutral #0a0a0a');
assert.equal(toRgb(dark.surface), DARK.surface, 'dark content surface is graphite #161616');
assert.equal(toRgb(dark.accent), DARK.accent, 'dark accent is the light coral #ff9988');
assert.equal(toRgb(dark.accentFill), DARK.accentFill);
assert.equal(toRgb(dark.selected), DARK.selected);
assert.match(dark.backdrop, /blur\(30px\)/, 'dark shell keeps neutral glass');
assert.deepEqual(await geometry(), before, 'no layout jump when switching appearance');
assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), 1440);

await page.reload();
await page.locator('.poster-card').first().waitFor();
assert.equal(await page.evaluate(() => document.documentElement.dataset.theme), 'dark', 'stored dark survives reload');
assert.equal(await page.evaluate(() => localStorage.getItem('javsp-theme')), 'dark');

// system light must not override an explicit dark choice
await page.emulateMedia({ colorScheme: 'light' });
await page.waitForTimeout(80);
assert.equal(await page.evaluate(() => document.documentElement.dataset.theme), 'dark', 'saved choice wins over a light system');
await page.emulateMedia({ colorScheme: null });

await page.locator('.sidebar .theme-toggle').click();
await page.waitForFunction(() => document.documentElement.dataset.theme === 'light');
assert.equal(await page.evaluate(() => localStorage.getItem('javsp-theme')), 'light');
assert.deepEqual(await geometry(), before, 'no layout jump when switching back');

// ---------- 4. cross-tab sync ----------
const second = await context.newPage();
await second.route('**/*', route => respond(route, 'library'));
await second.goto(`${origin}/#/library`);
await second.locator('.poster-card').first().waitFor();
await page.locator('.sidebar .theme-toggle').click();
await page.waitForFunction(() => document.documentElement.dataset.theme === 'dark');
await second.waitForFunction(() => document.documentElement.dataset.theme === 'dark', null, { timeout: 3000 });
await second.close();
await page.locator('.sidebar .theme-toggle').click();
await page.waitForFunction(() => document.documentElement.dataset.theme === 'light');

// ---------- 5. system dark default ----------
const darkContext = await browser.newContext({ colorScheme: 'dark', reducedMotion: 'reduce', serviceWorkers: 'block' });
const darkPage = await darkContext.newPage();
darkPage.on('pageerror', error => failures.push(['dark pageerror', error.message]));
await darkPage.route('**/*', route => respond(route, 'library'));
await darkPage.goto(`${origin}/#/library`);
await darkPage.locator('.poster-card').first().waitFor();
assert.equal(await darkPage.evaluate(() => document.documentElement.dataset.theme), 'dark', 'first visit follows system dark');
assert.equal(await darkPage.evaluate(() => getComputedStyle(document.documentElement).backgroundColor), DARK.canvas);
assert.equal(await darkPage.locator('.sidebar .theme-toggle').getAttribute('aria-checked'), 'true');
assert.equal(await darkPage.evaluate(() => localStorage.getItem('javsp-theme')), null);
await darkPage.locator('.sidebar .theme-toggle').click();
await darkPage.waitForFunction(() => document.documentElement.dataset.theme === 'light');
assert.equal(await darkPage.evaluate(() => localStorage.getItem('javsp-theme')), 'light');
await darkPage.emulateMedia({ colorScheme: 'light' });
await darkPage.emulateMedia({ colorScheme: 'dark' });
await darkPage.waitForTimeout(80);
assert.equal(await darkPage.evaluate(() => document.documentElement.dataset.theme), 'light', 'explicit light wins over a dark system');
// mobile drawer holds the same switch, reachable at 44px
await darkPage.setViewportSize({ width: 390, height: 844 });
await darkPage.goto(`${origin}/#/library`);
await darkPage.locator('.poster-card').first().waitFor();
assert.equal(await darkPage.locator('.sidebar .theme-toggle').isVisible(), false, 'sidebar is hidden on mobile');
await darkPage.getByRole('button', { name: '菜单', exact: true }).click();
const drawer = darkPage.getByRole('dialog', { name: '全部导航' });
await drawer.waitFor();
const drawerToggle = drawer.locator('.theme-toggle');
const box = await drawerToggle.boundingBox();
assert.ok(box.height >= 44, `drawer theme switch touch target is ${box.height}px`);
assert.ok(box.width >= 44, `drawer theme switch width is ${box.width}px`);
await drawerToggle.click();
await darkPage.waitForFunction(() => document.documentElement.dataset.theme === 'dark');
assert.equal(await drawer.locator('.theme-toggle').getAttribute('aria-checked'), 'true');
await darkPage.keyboard.press('Tab');
assert.ok(await darkPage.evaluate(() => document.activeElement.matches(':focus-visible')), 'theme switch keeps a visible keyboard focus');
await darkPage.keyboard.press('Escape');
await drawer.waitFor({ state: 'hidden' });
await darkContext.close();

// ---------- 6. current items + primary buttons are coral in both themes ----------
const currentSelectors = [
  ['.sidebar nav a.current', 'sidebar current'],
  ['.library-categories .button[aria-current="page"]', 'category current'],
  ['.workspace-tabs .button[aria-current="page"]', 'workspace tab current'],
  ['.scrape-metrics .button[aria-pressed="true"]', 'scrape metric pressed'],
  ['.segments .button[aria-pressed="true"]', 'segment pressed'],
  ['.settings-tabs .button[aria-current="page"]', 'settings tab current'],
];
async function accentAudit(targetPage, expect, label) {
  const problems = await targetPage.evaluate(({ selectors, accent, selected }) => {
    const out = [];
    for (const [selector, name] of selectors) {
      for (const element of document.querySelectorAll(selector)) {
        if (!element.offsetWidth) continue;
        const style = getComputedStyle(element);
        if (style.color !== accent) out.push([name, 'color', style.color]);
        const bg = style.backgroundColor;
        const [r, , b] = bg.match(/\d+/g).map(Number);
        if (b > r + 8 && b > 120) out.push([name, 'blue background', bg]);
        if (bg !== selected && bg !== 'rgba(0, 0, 0, 0)') out.push([name, 'background', bg]);
        if (Number(style.fontWeight) < 600) out.push([name, 'weight', style.fontWeight]);
        for (const pseudo of ['::before', '::after']) {
          if (getComputedStyle(element, pseudo).content !== 'none') out.push([name, pseudo, 'decoration']);
        }
        if (style.textDecorationLine.includes('underline')) out.push([name, 'underline', style.textDecorationLine]);
      }
    }
    for (const element of document.querySelectorAll('.button.primary')) {
      if (!element.offsetWidth) continue;
      const style = getComputedStyle(element);
      const [r, , b] = style.backgroundColor.match(/\d+/g).map(Number);
      if (b > r + 8) out.push(['primary button', 'blue fill', style.backgroundColor]);
    }
    return out;
  }, { selectors: currentSelectors, accent: expect.accent, selected: expect.selected });
  assert.deepEqual(problems, [], `${label}: current/accent audit`);
}

for (const [theme, expect] of [['light', LIGHT], ['dark', DARK]]) {
  await page.evaluate(value => { localStorage.setItem('javsp-theme', value); }, theme);
  await open('library', scenes.library);
  await page.locator('.poster-card').first().waitFor();
  await accentAudit(page, expect, `${theme} library`);
  await open('work', scenes.work);
  await accentAudit(page, expect, `${theme} work`);
  await open('discover', scenes.discover);
  await accentAudit(page, expect, `${theme} discover`);
  await open('s-ffmpeg', scenes['s-ffmpeg']);
  await accentAudit(page, expect, `${theme} settings`);
}

// ---------- 7. computed contrast in the real browser (both themes) ----------
async function contrast(theme, expect) {
  await page.evaluate(value => { localStorage.setItem('javsp-theme', value); }, theme);
  const ratios = [];
  for (const [scene, hash] of [['library', scenes.library], ['work', scenes.work], ['s-ffmpeg', scenes['s-ffmpeg']], ['login', scenes.login]]) {
    await open(scene, hash);
    const result = await page.evaluate(() => {
      const parse = value => {
        const parts = value.match(/[\d.]+/g).map(Number);
        return { r: parts[0], g: parts[1], b: parts[2], a: parts.length > 3 ? parts[3] : 1 };
      };
      const lum = ({ r, g, b }) => {
        const f = v => { const c = v / 255; return c <= 0.03928 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4; };
        return 0.2126 * f(r) + 0.7152 * f(g) + 0.0722 * f(b);
      };
      const over = (fg, bg) => ({ r: fg.r * fg.a + bg.r * (1 - fg.a), g: fg.g * fg.a + bg.g * (1 - fg.a), b: fg.b * fg.a + bg.b * (1 - fg.a), a: 1 });
      const opaqueBg = node => {
        const layers = [];
        for (let n = node; n; n = n.parentElement) {
          const bg = parse(getComputedStyle(n).backgroundColor);
          if (bg.a > 0) layers.push(bg);
          if (bg.a === 1) break;
        }
        let base = { r: 255, g: 255, b: 255, a: 1 };
        for (const layer of layers.reverse()) base = over(layer, base);
        return base;
      };
      const ratio = (node, colour) => {
        const fg = parse(colour);
        const bg = opaqueBg(node);
        const l1 = lum(fg.a < 1 ? over(fg, bg) : fg);
        const l2 = lum(bg);
        return (Math.max(l1, l2) + 0.05) / (Math.min(l1, l2) + 0.05);
      };
      const out = [];
      const probe = (label, node, colourProperty) => {
        if (!node || !node.offsetWidth) return;
        const colour = getComputedStyle(node)[colourProperty || 'color'];
        if (colour === 'rgba(0, 0, 0, 0)') return;
        out.push([label, Number(ratio(node, colour).toFixed(2))]);
      };
      probe('heading', document.querySelector('h1'));
      probe('body copy', document.querySelector('.panel p, .page-heading p, .login-card p'));
      probe('muted label', document.querySelector('small, .results-meta'));
      probe('chip', document.querySelector('.chip'));
      probe('button', document.querySelector('.button'));
      probe('primary button', document.querySelector('.button.primary'));
      probe('current nav', document.querySelector('.sidebar nav a.current, .library-categories .button[aria-current="page"]'));
      probe('field', document.querySelector('input:not([type=checkbox]), select'));
      probe('field placeholder', document.querySelector('input:not([type=checkbox])'), 'color');
      probe('sidebar link', document.querySelector('.sidebar nav a:not(.current)'));
      probe('account label', document.querySelector('.account-name'));
      probe('theme switch label', document.querySelector('.theme-toggle-label'));
      return out;
    });
    for (const [label, value] of result) ratios.push([scene, label, value]);
  }
  for (const [scene, label, value] of ratios) {
    assert.ok(value >= 4.5, `${theme} ${scene} ${label} contrast ${value} < 4.5`);
  }
  // Primary button ink on coral and the current item ink on selected.
  const ratio = (a, b) => {
    const lum = hex => {
      const [r, g, b] = channel(hex).map(v => { const c = v / 255; return c <= 0.03928 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4; });
      return 0.2126 * r + 0.7152 * g + 0.0722 * b;
    };
    return (Math.max(lum(a), lum(b)) + 0.05) / (Math.min(lum(a), lum(b)) + 0.05);
  };
  assert.ok(ratio(expect.accentInk, expect.accentFill) >= 4.5, `${theme} primary button ink on coral`);
  assert.ok(ratio(expect.accent, expect.selected) >= 4.5, `${theme} current item ink on selected`);
  assert.ok(ratio(expect.focus, expect.surface) >= 3, `${theme} focus ring on surface`);
  assert.ok(ratio(expect.lineControl, expect.surface) >= 3, `${theme} control boundary on surface`);
}
await contrast('light', LIGHT);
await contrast('dark', DARK);

// ---------- 8. screenshots: light and dark key scenes ----------
await mkdir(shotDir, { recursive: true });
const keyShots = [
  ['library', 'library', 1440, 900], ['library', 'library', 768, 1024], ['library', 'library', 390, 844],
  ['film', 'film', 1440, 900], ['film', 'film', 390, 844],
  ['work', 'work', 1440, 900],
  ['s-ffmpeg', 's-ffmpeg', 1440, 900], ['s-ffmpeg', 's-ffmpeg', 390, 844],
  ['discover', 'discover', 1440, 900],
  ['login', 'login', 1440, 900],
];
// Each capture gets a fresh tab (own session storage) so a remembered library
// scroll offset can never shift the frame, and follows the system appearance
// of its own context (no stored javsp-theme) like a first visit.

// Stray card shadows behind transparent boxes and unreadable text leaves would
// both point at a token that was mapped to the wrong role.
const pageAudit = () => {
  const out = [];
  const lum = c => { const f = v => { const x = v / 255; return x <= 0.03928 ? x / 12.92 : ((x + 0.055) / 1.055) ** 2.4; }; return 0.2126 * f(c[0]) + 0.7152 * f(c[1]) + 0.0722 * f(c[2]); };
  for (const node of document.querySelectorAll('*')) {
    if (!node.offsetWidth) continue;
    const style = getComputedStyle(node);
    const bg = style.backgroundColor;
    if (bg === 'rgba(0, 0, 0, 0)' && style.boxShadow !== 'none' && !style.backdropFilter.includes('blur')) {
      out.push(['shadow without surface', node.tagName + '.' + node.className]);
    }
    const alpha = Number((bg.match(/[\d.]+/g) || ['0', '0', '0', '0'])[3] ?? '1');
    if (alpha > 0.5 && node.childElementCount === 0 && node.textContent.trim()) {
      const fg = style.color.match(/[\d.]+/g).map(Number);
      const back = bg.match(/[\d.]+/g).map(Number);
      const l1 = lum(fg), l2 = lum(back);
      const ratio = (Math.max(l1, l2) + 0.05) / (Math.min(l1, l2) + 0.05);
      if (ratio < 3) out.push(['low contrast text', node.tagName + '.' + node.className, ratio.toFixed(2)]);
    }
  }
  return out;
};
async function capture(theme, name, scene, width, height, prepare) {
  const ctx = await browser.newContext({ colorScheme: theme, reducedMotion: 'reduce', serviceWorkers: 'block', viewport: { width, height } });
  const tab = await ctx.newPage();
  tab.on('pageerror', error => failures.push([theme, name, 'pageerror', error.message]));
  await tab.route('**/*', route => respond(route, scene));
  await tab.goto(`${origin}/#/${scenes[scene]}`);
  await tab.locator('h1, .state-error, .login-card').first().waitFor({ timeout: 5000 });
  if (scene === 'library') await tab.locator('.poster-card').first().waitFor();
  await tab.waitForTimeout(250);
  const state = await tab.evaluate(() => ({
    theme: document.documentElement.dataset.theme,
    width: document.documentElement.scrollWidth,
    scrollY: window.scrollY,
  }));
  if (state.theme !== theme) failures.push([theme, name, 'wrong theme', state.theme]);
  if (state.width !== width) failures.push([theme, name, width, 'horizontal overflow', state.width]);
  if (state.scrollY !== 0) failures.push([theme, name, width, 'unexpected scroll', state.scrollY]);
  for (const finding of await tab.evaluate(pageAudit)) failures.push([theme, name, ...finding]);
  if (prepare) await prepare(tab, ctx);
  await tab.screenshot({ path: `${shotDir}/${name}-${width}-${theme}.png`, animations: 'disabled' });
  await ctx.close();
}
for (const theme of ['light', 'dark']) {
  for (const [name, scene, width, height] of keyShots) {
    await capture(theme, name, scene, width, height);
  }
  await capture(theme, 'drawer', 'library', 390, 844, async tab => {
    await tab.getByRole('button', { name: '菜单', exact: true }).click();
    await tab.getByRole('dialog', { name: '全部导航' }).waitFor();
  });
  // Preference evidence: increased contrast, then reduced transparency.
  await capture(theme, 'library-contrast', 'library', 1440, 900, async (tab, ctx) => {
    const session = await ctx.newCDPSession(tab);
    await session.send('Emulation.setEmulatedMedia', { features: [{ name: 'prefers-contrast', value: 'more' }] });
    await tab.waitForTimeout(120);
  });
  await capture(theme, 'library-reduced-transparency', 'library', 1440, 900, async (tab, ctx) => {
    const session = await ctx.newCDPSession(tab);
    await session.send('Emulation.setEmulatedMedia', { features: [{ name: 'prefers-reduced-transparency', value: 'reduce' }] });
    await tab.waitForTimeout(120);
    const solid = await tab.locator('.sidebar').evaluate(node => ({ bg: getComputedStyle(node).backgroundColor, backdrop: getComputedStyle(node).backdropFilter }));
    if (solid.backdrop !== 'none' || solid.bg.includes('rgba')) failures.push([theme, 'reduced transparency sidebar', solid]);
    const visibility = await tab.locator('.sidebar').evaluate(node => ({ backdrop: getComputedStyle(node).backdropFilter }));
    if (visibility.backdrop !== 'none') failures.push([theme, 'reduced transparency backdrop', visibility]);
  });
}

// ---------- 9. dark matrix: every scene at five widths, no overflow or errors ----------
await context.close();
const darkMatrix = await browser.newContext({ colorScheme: 'dark', reducedMotion: 'reduce', serviceWorkers: 'block' });
await Promise.all([[1440, 900], [1024, 768], [768, 1024], [390, 844], [320, 568]].map(async ([width, height]) => {
  const tab = await darkMatrix.newPage();
  await tab.setViewportSize({ width, height });
  tab.on('pageerror', error => failures.push(['dark matrix pageerror', width, error.message]));
  for (const [scene, hash] of Object.entries(scenes)) {
    await tab.unrouteAll();
    await tab.route('**/*', route => respond(route, scene));
    await tab.goto(`${origin}/#/${hash}`);
    await tab.locator('h1, .state-error, .login-card, .workflow-scroller').first().waitFor({ timeout: 5000 });
    await tab.waitForTimeout(120);
    const report = await tab.evaluate(() => ({
      theme: document.documentElement.dataset.theme,
      width: document.documentElement.scrollWidth,
      text: document.body.innerText,
    }));
    if (report.theme !== 'dark') failures.push(['dark matrix theme', width, scene, report.theme]);
    if (report.width !== width) failures.push(['dark matrix overflow', width, scene, report.width]);
    if (/页面加载失败|\b(?:undefined|NaN)\b/.test(report.text)) failures.push(['dark matrix render', width, scene]);
    for (const finding of await tab.evaluate(pageAudit)) failures.push(['dark matrix', width, scene, ...finding]);
  }
  await tab.close();
}));
await darkMatrix.close();
await browser.close();
assert.deepEqual(failures, [], 'Lumen theme browser regressions');
console.log('312 Lumen theme browser checks passed');
