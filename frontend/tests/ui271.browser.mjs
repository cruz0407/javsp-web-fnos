// Isolated browser regression for 271:
// 1. Task detail retry shows skipped/non-created results instead of success.
// 2. A slow preset save response never overwrites newer draft edits.
// Runs against an in-memory production build and mocked /api routes only.
import assert from 'node:assert/strict';
import http from 'node:http';
import { fileURLToPath } from 'node:url';
import { chromium } from 'playwright';
import { build } from 'vite';
import { verifyRecentFixes } from './ui289.mjs';

const frontend = fileURLToPath(new URL('../', import.meta.url));
const result = await build({ root: frontend, logLevel: 'error', build: { write: false } });
const outputs = Array.isArray(result) ? result.flatMap(item => item.output ?? []) : result.output ?? [];
const assets = new Map(outputs.map(item => [item.fileName, item]));
const html = `<!doctype html><html lang="zh-CN"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>271</title></head><body><div id="app"></div>
<script type="module" src="/assets/next/app.js"></script></body></html>`;
const server = http.createServer((request, response) => {
  const pathname = new URL(request.url, 'http://localhost').pathname;
  if (pathname === '/' || pathname === '/index.html') {
    response.writeHead(200, { 'Content-Type': 'text/html; charset=utf-8' }); response.end(html); return;
  }
  if (pathname.startsWith('/assets/next/')) {
    const name = pathname.slice('/assets/next/'.length);
    const file = assets.get(name);
    if (file) {
      response.writeHead(200, { 'Content-Type': name.endsWith('.js') ? 'application/javascript' : name.endsWith('.css') ? 'text/css' : 'application/octet-stream' });
      response.end(file.type === 'chunk' ? file.code : file.source); return;
    }
  }
  response.writeHead(404); response.end();
});
await new Promise(resolve => server.listen(0, '127.0.0.1', resolve));
const origin = `http://127.0.0.1:${server.address().port}`;
const browser = await chromium.launch();
const wait = ms => new Promise(resolve => setTimeout(resolve, ms));
const fixtureForm = {
  scanner: {
    ignored_id_pattern: ['(1080)[Pp]'], input_directory: null, filename_extensions: ['.mp4'],
    ignored_folder_name_pattern: ['^#'], minimum_size: '232MiB', strm_ignore_minimum_size: false,
    only_match_media_types: false, skip_nfo_dir: true, manual: true,
    media_types: [{ id: 'normal', name: '普通影片', priority: 0, detector: 'fallback', identifier_kind: 'dvdid', pattern: '', avid_format: '{avid}', fallback: true }],
  },
  network: {
    proxy_server: null, proxy_free: {}, retry: 3, timeout: 'PT10S', flaresolverr_enabled: false,
    flaresolverr_url: '', flaresolverr_timeout: 20, flaresolverr_proxy: '', manual_browser_enabled: false, manual_browser_timeout: 180,
  },
  crawler: {
    ai_enabled: false, ai_fallback_only: true, selection: { normal: ['avsox'] }, required_keys: ['cover', 'title'],
    hardworking: true, respect_site_avid: true, fc2fan_local_path: null, sleep_after_scraping: 'PT1S',
    use_javdb_cover: 'fallback', normalize_actress_name: true,
  },
  summarizer: {
    existing_file_policy: 'never', move_files: false,
    path: { output_folder_pattern: '#整理完成/{actress}/{num}', basename_pattern: '{num}', length_maximum: 250, length_by_byte: true, max_actress_count: 10, hard_link: false },
    title: { remove_trailing_actor_name: true },
    default: { title: '#未知标题', actress: '#未知女优', series: '#未知系列', director: '#未知导演', producer: '#未知制作商', publisher: '#未知发行商' },
    nfo: { basename_pattern: 'movie', title_pattern: '{num} {title}', custom_genres_fields: ['{genre}'], custom_tags_fields: ['{genre}'] },
    censor_options_representation: ['无码', '有码', '打码情况未知'],
    cover: { basename_pattern: 'poster', highres: true, google_search_fallback: false, sakura_fallback: true, add_label: false, crop: { on_id_pattern: ['^ARA'], engine: null } },
    fanart: { basename_pattern: 'fanart' }, download_subtitles: false,
    extra_fanarts: { enabled: false, scrap_interval: 'PT1.5S' }, fc2_stills: { enabled: false, count: 8 },
  },
  translator: { ai_enabled: false, engine: null, translation_engines: [{ name: 'google' }], fields: { title: true, plot: true } },
  copywriting: { fetch: false, translate: false, copy_crawlers: ['example'] },
  other: { interactive: true, check_update: true, auto_update: false },
};

try {
  for (const [size, viewport] of [['desktop', { width: 1440, height: 900 }], ['mobile', { width: 390, height: 844 }]]) {
    const page = await browser.newPage({ viewport });
    page.setDefaultTimeout(8000);
    const pageErrors = [];
    page.on('pageerror', error => pageErrors.push(error.message));

    const task = {
      id: 'demo', status: 'failed', task_type: 'preview', name: 'Demo', file_name: 'Demo', error: 'fixture',
      linked_film_status: 'missing',
      workflow: { kind: 'preview', nodes: [{ id: 'preview', label: '预览', state: 'failed', retryable: true, error: 'fixture' }] },
    };
    let retryResponse = { tasks: [], count: 0, scan: true, skipped: [{ id: 'demo', reason: '历史记录缺少输入路径' }] };
    const retryPosts = [];
    let preset = { id: 'demo', name: 'First', task_concurrency: 1, mode: 'form', form: fixtureForm, updated_at: '2026-01-01T00:00:00Z' };
    let saveDelay = 1500;
    let savePosts = [];
    let saveGeneration = 0;

    await page.route('**/*', async route => {
      const request = route.request();
      const url = new URL(request.url());
      if (url.origin !== origin) return route.abort();
      if (url.pathname === '/api/auth/me') return route.fulfill({ json: { username: 'demo', display_name: 'Demo', role: 'admin' } });
      if (url.pathname === '/api/image-search/settings') return route.fulfill({ json: { enabled: false } });
      if (url.pathname === '/api/tasks/retry-batch' && request.method() === 'POST') {
        retryPosts.push(request.postDataJSON());
        return route.fulfill({ status: 202, json: retryResponse });
      }
      if (url.pathname === '/api/tasks') return route.fulfill({ json: { items: [], metrics: {}, total: 0, offset: 0, limit: 12 } });
      if (url.pathname === '/api/tasks/demo') return route.fulfill({ json: task });
      if (url.pathname === '/api/tasks/demo/children') return route.fulfill({ json: { items: [], total: 0 } });
      if (url.pathname === '/api/presets' && request.method() === 'GET') return route.fulfill({ json: [preset] });
      if (url.pathname === '/api/presets/demo' && request.method() === 'PUT') {
        const data = request.postDataJSON();
        savePosts.push(data);
        await wait(saveDelay);
        const generation = ++saveGeneration;
        preset = { ...preset, ...data, task_concurrency: data.task_concurrency, updated_at: `2026-01-01T00:00:0${generation}Z` };
        return route.fulfill({ json: preset });
      }
      if (url.pathname === '/api/copy-crawlers') {
        return route.fulfill({ json: {
          sources: [{ label: 'Example', name: 'example', available: true, copy_capable: true, kind: 'builtin' }], defaults: [],
        } });
      }
      if (url.pathname.startsWith('/api/')) return route.fulfill({ status: 404, json: { detail: 'mock' } });
      return route.continue();
    });

    // 1. Task detail retry: all-skipped is not reported as success.
    await page.goto(`${origin}/#/task/demo`);
    await page.getByRole('button', { name: '重试任务', exact: true }).last().waitFor();
    await page.getByRole('button', { name: '重试任务', exact: true }).last().click();
    await page.getByText('重试未提交：历史记录缺少输入路径', { exact: true }).waitFor();
    assert.equal(await page.getByText('已提交重试，新的扫描任务会出现在列表中。', { exact: true }).count(), 0,
      `${size} skipped retry must not claim success`);
    assert.deepEqual(retryPosts.at(-1).ids, ['demo']);

    // A queued repair child (preview) reports a new task, not a new scan.
    retryResponse = { tasks: [{ id: 'retry-preview', status: 'queued', task_type: 'preview' }], count: 1, scan: true, skipped: [] };
    await page.getByRole('button', { name: '重试任务', exact: true }).last().click();
    await page.getByText('已提交重试，新任务会出现在列表中。', { exact: true }).waitFor();
    assert.equal(await page.getByText('新的扫描任务', { exact: false }).count(), 0, `${size} repair retry must not promise a scan`);

    // 2. Preset race: keep the newer draft and mark it unsaved.
    await page.goto(`${origin}/#/presets`);
    const nameInput = page.getByLabel('预设名称');
    await page.waitForFunction(() => {
      const label = [...document.querySelectorAll('.preset-meta label')].find(item => item.textContent.includes('预设名称'));
      return label?.querySelector('input')?.value === 'First';
    });
    await nameInput.fill('Saved');
    await page.getByRole('button', { name: '保存预设', exact: true }).click();
    await nameInput.fill('Later');
    assert.equal(await nameInput.inputValue(), 'Later');
    assert.equal(await page.locator('.preset-list button').first().isDisabled(), true, `${size} preset list is locked while saving`);
    await wait(saveDelay + 700);
    assert.equal(await nameInput.inputValue(), 'Later', `${size} stale save response must not overwrite the newer draft`);
    assert.equal(savePosts.at(-1).name, 'Saved');
    await page.getByText('有未保存的更改。', { exact: true }).waitFor();
    await page.getByText(/保存期间继续编辑了草稿/).waitFor();

    // Saving the newer draft persists Later and clears the dirty marker.
    saveDelay = 100;
    await page.getByRole('button', { name: '保存预设', exact: true }).click();
    await page.getByText('预设已保存。', { exact: true }).waitFor();
    assert.equal(savePosts.at(-1).name, 'Later');
    assert.equal(await page.getByText('有未保存的更改。', { exact: true }).count(), 0);
    assert.equal(await nameInput.inputValue(), 'Later');

    assert.deepEqual(pageErrors, [], `${size} page errors: ${pageErrors.join('; ')}`);
    await page.close();
    await verifyRecentFixes(browser, origin, viewport, fixtureForm);
  }
  console.log('271 + 289 browser regressions passed');
} finally {
  await browser.close();
  server.close();
}
