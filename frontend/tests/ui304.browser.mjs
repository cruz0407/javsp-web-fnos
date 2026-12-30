// From frontend: node tests/ui304.browser.mjs [before|after]. No argument = checks only.
// Append 305 to run the full five-width redesign matrix and its extra checks.
// Append 306 to run the same matrix with no-underline/current-state checks and capture the 306 review set.
// Append 312 to run the same five-width matrix against the Lumen Glass theme (coral current state, light appearance).
import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import { chromium } from 'playwright';
import { build } from 'vite';

const lumen = process.argv[3] === '312';
const noUnderline = process.argv[3] === '306' || lumen;
const redesign = process.argv[3] === '305' || noUnderline;
const phase = process.argv[2] || undefined;
assert.ok([undefined, 'before', 'after'].includes(phase));
const origin = 'http://127.0.0.1:3040';
const logo = await readFile('../docs/assets/javsp-logo.png');
const bundle = await build({ logLevel: 'error', build: { write: false } });
const assets = new Map(bundle.output.map(file => ['/assets/next/' + file.fileName, file]));
const scenes = {
  login: 'library', library: 'library', search: 'library?q=海岸', empty: 'library', loading: 'library', error: 'library',
  collection: 'library?by=actress&group=Demo', series: 'library?by=series&group=Archive', only: 'library?collection=collection',
  film: 'film/demo', discover: 'discover', subscriptions: 'subscriptions', image: 'image-search', work: 'scrape',
  tasks: 'tasks', detail: 'task/demo', health: 'health', presets: 'presets', sources: 'crawlers', bridge: 'fnos-bridge',
  downloads: 'downloads', assistant: 'ai-scrape',
};
for (const tab of ['media','collection','ffmpeg','image-search','memory-monitor','account','plugins','system-update']) {
  scenes['s-' + tab] = 'settings?tab=' + tab;
}
const films = ['海岸','远山','晨雾','星河','秋日','湖畔','夜航','白昼','回声','夏至','潮汐','林间'].map((title, i) => ({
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
  '/api/discovery/sources': { sources: [{ id: 'demo', name: '示例榜单', periods: ['daily','weekly','monthly'], default_period: 'weekly' }] },
  '/api/downloads': { takeover_enabled: true, downloaders: [{ id: 'demo', name: '示例下载器', items: films.slice(0,3).map(({ name, id }) => ({
    hash: id, name, managed: true, state: 'downloading', progress: 0.4, size: 1048576, seeds: 1, peers: 2, download_speed: 2048,
    upload_speed: 0, eta: 300, ratio: 0, popularity: 0, category: '示例', tags: '', added_on: 0, completed_on: 0,
  })) }] },
}));
async function respond(route, scene) {
  const request = route.request();
  const { origin: host, pathname: path } = new URL(request.url());
  if (host !== origin) return route.abort();
  if (path === '/') return route.fulfill({ contentType: 'text/html', body: '<!doctype html><html lang="zh-CN"><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><link rel="stylesheet" href="/assets/next/app.css"><div id="app"></div><script type="module" src="/assets/next/app.js"></script></html>' });
  const asset = assets.get(path);
  if (asset) return route.fulfill(asset.type === 'chunk' ? { contentType: 'text/javascript', body: asset.code } : { contentType: 'text/css', body: asset.source });
  if (path === '/assets/javsp-logo.png') return route.fulfill({ contentType: 'image/png', body: logo });
  if (request.resourceType() === 'image') {
    const i = Number(path.match(/demo(\d+)/)?.[1] || 0);
    return route.fulfill({ contentType: 'image/svg+xml', body: `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 300 430"><rect width="300" height="430" fill="hsl(${195+i*41},25%,36%)"/><circle cx="${80+i*13}" cy="135" r="65" fill="#ffe5c7"/><path fill="#141a2e" opacity=".55" d="M0 240 L140 ${160+i*14} 300 245 V430 H0Z"/><path fill="#182630" d="M0 360 L300 ${170+i*19} V430 H0Z"/></svg>` });
  }
  if (path === '/api/auth/me') return route.fulfill(scene === 'login' ? { status: 401, json: {} } : { json: { username: 'demo', role: 'admin' } });
  if (path.startsWith('/api/memory-monitor')) return route.fulfill({ json: {
    enabled: false, lines: [], samples_written: 0, file: 'demo.jsonl', interval_seconds: 60,
    max_file_bytes: 1048576, max_backups: 2, max_total_bytes: 3145728, max_line_bytes: 65536,
  } });
  if (fixtures.has(path)) return route.fulfill({ json: fixtures.get(path) });
  if (path === '/api/tasks') {
    if (scene === 'loading') return;
    if (scene === 'error') return route.fulfill({ status: 400, json: { detail: '连接中断，请重试' } });
    const items = scene === 'empty' ? [] : scene === 'library' ? films : films.slice(0, scene === 'search' ? 1 : 3);
    const metrics = { total: items.length, succeeded: items.length, cancelled: 0, executing: 0, queued: 0, failed: 0 };
    return route.fulfill({ json: { items, total: items.length, metrics, offset: 0, limit: 12 } });
  }
  if (path === '/api/tasks/demo') return route.fulfill({ json: films[0] });
  if (['/api/users','/api/media-servers','/api/presets','/api/ai/conversations'].includes(path)) return route.fulfill({ json: [] });
  if (path === '/api/copy-crawlers') return route.fulfill({ json: { sources: [], defaults: [] } });
  return route.fulfill({ json: empty });
}
async function checkLibrary(page, width) {
  const categories = page.locator('.library-categories a');
  assert.equal(await categories.count(), 5);
  assert.equal(await categories.evaluateAll(nodes => new Set(nodes.map(n => n.offsetTop)).size), 1);
  const card = page.locator('.poster-card a').first();
  assert.equal(await card.evaluate(node => getComputedStyle(node).transitionDuration), '0s');
  if (width <= 390) {
    await page.getByRole('button', { name: '菜单', exact: true }).click();
    const drawer = page.getByRole('dialog', { name: '全部导航' });
    await drawer.waitFor();
    const current = drawer.locator('nav [aria-current="page"]');
    assert.equal(await current.innerText(), '影片库');
    if (noUnderline) {
      const style = await current.evaluate(node => {
        const span = node.querySelector('span');
        return {
          color: getComputedStyle(node).color,
          background: getComputedStyle(node).backgroundColor,
          weight: getComputedStyle(node).fontWeight,
          decoration: getComputedStyle(node).textDecorationLine,
          spanDecoration: getComputedStyle(span).textDecorationLine,
          after: getComputedStyle(node, '::after').content,
          shadow: getComputedStyle(node).boxShadow,
        };
      });
      // Lumen Glass light: readable rust coral text on the coral-tinted selected surface.
      assert.deepEqual(style, {
        color: 'rgb(163, 55, 42)', background: 'rgb(255, 232, 226)', weight: '650',
        decoration: 'none', spanDecoration: 'none', after: 'none', shadow: 'none',
      }, `drawer current at ${width}`);
    }
    await page.keyboard.press('Escape');
    await drawer.waitFor({ state: 'hidden' });
  }
}

async function checkNoUnderline(page, scene, width, required = []) {
  const { findings, counts } = await page.evaluate(() => {
    const ACCENT = 'rgb(163, 55, 42)';
    const SELECTED = 'rgb(255, 232, 226)';
    const groups = [
      ['.sidebar nav a.current', 'sidebar current'],
      ['.bottom-nav a.current', 'bottom-nav current'],
      ['.library-categories .button[aria-current="page"]', 'library category current'],
      ['.workspace-tabs .button[aria-current="page"]', 'workspace tab current'],
      ['.migration-tabs .button[aria-current="page"]', 'migration tab current'],
      ['.segments .button[aria-pressed="true"]', 'segment pressed'],
      ['.scrape-metrics .button[aria-pressed="true"]', 'scrape metric pressed'],
    ];
    const out = [];
    const counts = {};
    for (const [selector, label] of groups) {
      for (const element of document.querySelectorAll(selector)) {
        if (!element.offsetWidth) continue;
        counts[label] = (counts[label] || 0) + 1;
        const style = getComputedStyle(element);
        const decorations = [element, ...element.querySelectorAll('span, strong, small')].map(node => getComputedStyle(node).textDecorationLine);
        if (decorations.some(value => value.includes('underline'))) out.push([label, 'underline', decorations]);
        for (const pseudo of ['::before', '::after']) {
          const content = getComputedStyle(element, pseudo).content;
          if (content !== 'none') out.push([label, pseudo, content]);
        }
        if (/inset/.test(style.boxShadow)) out.push([label, 'inset shadow', style.boxShadow]);
        if (style.color !== ACCENT) out.push([label, 'color', style.color]);
        if (style.backgroundColor !== SELECTED) out.push([label, 'background', style.backgroundColor]);
        if (Number(style.fontWeight) < 600) out.push([label, 'weight', style.fontWeight]);
        const icon = element.querySelector('svg');
        if (icon && icon.offsetWidth && getComputedStyle(icon).color !== ACCENT) out.push([label, 'icon color', getComputedStyle(icon).color]);
      }
    }
    for (const nav of document.querySelectorAll('nav.workspace-tabs')) {
      if (nav.offsetWidth && getComputedStyle(nav).borderBottomWidth !== '0px') out.push(['workspace-tabs border', getComputedStyle(nav).borderBottomWidth]);
    }
    return { findings: out, counts };
  });
  assert.deepEqual(findings, [], `${scene} @${width} current-state findings`);
  const expected = [...required];
  if (scene === 'library') expected.push('library category current', width > 700 ? 'sidebar current' : 'bottom-nav current');
  if (scene === 'work') expected.push('workspace tab current', 'scrape metric pressed');
  if (scene === 'discover' || scene === 'subscriptions') expected.push('segment pressed');
  if (scene.startsWith('s-') && width > 700) expected.push('migration tab current');
  for (const label of expected) assert.ok((counts[label] || 0) > 0, `${scene} @${width} expected visible ${label}, saw ${JSON.stringify(counts)}`);
}

const keyShots = new Set(['library-1440', 'library-390', 'work-1440', 'work-768', 's-ffmpeg-1440', 's-ffmpeg-390', 'film-768', 'detail-768']);
const browser = await chromium.launch();
const failures = [];
try {
  await Promise.all([[1440,900],[768,1024],[390,844],[320,568],[1024,768]].map(async ([width,height]) => {
    for (const [scene, hash] of Object.entries(scenes)) {
      const boundary = !redesign && [320,1024].includes(width) && !['library','work','downloads','s-ffmpeg','s-memory-monitor'].includes(scene);
      if (boundary && phase === 'before') continue;
      const page = await browser.newPage({ viewport: { width, height }, reducedMotion: 'reduce', serviceWorkers: 'block' });
      page.on('pageerror', error => failures.push([scene, error.message]));
      page.on('console', msg => { if (msg.type() === 'error' && msg.text().includes('Error:')) console.warn(scene, msg.text().slice(0,160)); });
      await page.route('**/*', route => respond(route, scene));
      await page.goto(`${origin}/#/${hash}`);
      await page.locator('h1, .state-error, .login-card, .workflow-scroller').first().waitFor({ timeout: 5000 });
      await page.waitForTimeout(350);
      if (scene === 'tasks') await page.locator('#workbench-tasks').evaluate(node => node.scrollIntoView()).catch(() => failures.push([scene, width, 'missing tasks']));
      if (/页面加载失败|\b(?:undefined|NaN)\b/.test(await page.locator('body').innerText())) failures.push([scene, width, 'render or fixture error']);
      if (scene === 'library') {
        await page.locator('.poster-card').first().waitFor();
        await page.keyboard.press('Tab');
        const focused = await page.evaluate(() => document.activeElement.matches(':focus-visible') && getComputedStyle(document.activeElement).outlineStyle !== 'none');
        if (!focused) failures.push([scene, width, 'missing keyboard focus']);
        await page.evaluate(() => document.activeElement.blur());
      }
      const report = await page.evaluate(() => ({
        width: document.documentElement.scrollWidth,
        title: document.querySelector('h1')?.textContent || document.body.innerText.slice(-50),
        state: document.querySelector('.state')?.innerText,
        targets: [...new Set([...document.querySelectorAll('.mobile-header button, .library-categories a, .settings-tabs a, .workspace-tabs a, .search-box button, .bottom-nav a, .library-view select, .segments button, .login-card button, .film-back, .scrape-queue button, .scrape-task-select')].filter(n => n.offsetWidth).map(n => Math.min(n.offsetWidth,n.offsetHeight)))],
      }));
      console.log(scene, width, JSON.stringify(report));
      if (report.width !== width || !report.title || (phase !== 'before' && width <= 390 && report.targets.some(v => v < 44))) failures.push([scene, width, report]);
      if (phase && !boundary && !lumen) {
        if (noUnderline) {
          if (keyShots.has(`${scene}-${width}`)) await page.screenshot({ path: `../docs/reports/306-no-underline/${scene}-${width}.png`, animations: 'disabled' });
        } else {
          await page.screenshot({ path: `../docs/reports/${redesign ? '305' : '304'}-ui-apple/${phase}/${scene}-${width}.png`, animations: 'disabled' });
        }
      }
      if (scene === 'library' && phase !== 'before') await checkLibrary(page, width);
      if (noUnderline && phase !== 'before') await checkNoUnderline(page, scene, width);
      if (redesign && (scene === 'library' || scene === 's-ffmpeg')) {
        const top = await page.locator(scene === 'library' ? '.poster-artwork' : '.settings-content').first().evaluate(n => Math.round(n.getBoundingClientRect().top));
        console.log('start', scene, width, top);
        if (phase !== 'before') {
          if (scene === 'library') {
            const ceiling = width >= 1024 ? 190 : width === 768 ? 250 : 315;
            assert.ok(top < ceiling, `gallery starts at ${top} on ${width}`);
            const search = page.getByRole('searchbox');
            await search.focus();
            assert.equal(await page.locator('.search-box').evaluate(n => getComputedStyle(n).outlineWidth), '3px');
          }
          if (scene === 's-ffmpeg' && width <= 390) {
            assert.ok(top < 245, `settings start at ${top}`);
            const toggle = page.getByRole('button', { name: /设置分类/ });
            assert.ok((await toggle.boundingBox()).height >= 44);
            await toggle.focus();
            await page.keyboard.press('Enter');
            if (noUnderline) await checkNoUnderline(page, scene, width, ['migration tab current']);
            await page.keyboard.press('Tab');
            await page.keyboard.press('Escape');
            assert.ok(await toggle.evaluate(n => n === document.activeElement));
            await page.keyboard.press('Enter');
            const link = page.locator('.settings-tabs a[href$="tab=account"]');
            assert.ok((await link.boundingBox()).height >= 44);
            await link.click();
            await page.waitForURL(/tab=account$/);
            assert.equal(await toggle.getAttribute('aria-expanded'), 'false');
            assert.ok(await toggle.evaluate(n => n === document.activeElement));
          }
        }
      }
      await page.close();
    }
  }));
} finally { await browser.close(); }
assert.deepEqual(failures, []);
