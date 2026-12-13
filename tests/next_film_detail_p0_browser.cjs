/**
 * Route C first-screen browser measurement for the film detail page.
 *
 * Runs the isolated preview fixture, adds a real 40-frame sized preview sheet to
 * one film, then records what the detail page requests before any interaction:
 * title time, hero decode time, resource count/bytes and whether the preview
 * sheet and the preview status endpoint are fetched on their own.
 *
 *   node tests/next_film_detail_p0_browser.cjs
 *
 * Set NEXT_FILM_DETAIL_P0_MEASUREMENTS=/path/file.json to keep the numbers.
 */
const assert = require('node:assert/strict');
const { execFileSync, spawn } = require('node:child_process');
const { writeFile } = require('node:fs/promises');
const path = require('node:path');
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || '../frontend/node_modules/playwright');

const root = path.resolve(__dirname, '..');
const measurements = process.env.NEXT_FILM_DETAIL_P0_MEASUREMENTS;
const port = Number(process.env.NEXT_FILM_DETAIL_P0_PORT || 8126);
const film = process.env.NEXT_FILM_DETAIL_P0_FILM || 'preview-001';
const python = process.env.PYTHON?.trim() || 'python';

async function start() {
  const url = `http://127.0.0.1:${port}`;
  const child = spawn(python, ['scripts/next_preview.py', '--port', String(port)],
    { cwd: root, stdio: ['ignore', 'pipe', 'pipe'] });
  let stdout = '';
  let spawnError;
  child.once('error', error => { spawnError = error; });
  child.stdout.setEncoding('utf8').on('data', data => { stdout += data; });
  child.stderr.on('data', data => process.stderr.write(data));
  try {
    for (let attempt = 0; attempt < 300; attempt++) {
      if (spawnError) throw spawnError;
      const fixture = stdout.match(/Fixture root: (.+)\r?\n/)?.[1].trim();
      if (fixture && (await fetch(`${url}/health`).catch(() => null))?.ok) return { url, fixture, stop: () => child.kill() };
      if (child.exitCode !== null) break;
      await new Promise(resolve => setTimeout(resolve, 100));
    }
    throw Error(`Preview did not start on ${port}: ${stdout}`);
  } catch (error) {
    child.kill();
    throw error;
  }
}

async function login(page, url) {
  await page.goto(`${url}/next`);
  await page.getByLabel('用户名').fill('preview');
  await page.getByLabel('密码').fill('javsp-local-preview');
  await page.getByRole('button', { name: '登录', exact: true }).click();
  await page.getByRole('heading', { name: '影片库', exact: true }).waitFor();
}

/** A decodable 40-frame sheet: big enough that downloading it is visible. */
function writePreviewSheet(folder) {
  const target = path.join(folder, 'preview.jpg');
  execFileSync(python, ['-c', [
    'import sys',
    'from PIL import Image, ImageDraw',
    'image = Image.new("RGB", (1920, 3000), "#101018")',
    'draw = ImageDraw.Draw(image)',
    'for index in range(40):',
    '    column, row = index % 5, index // 5',
    '    x, y = column * 384, row * 375',
    '    draw.rectangle((x + 4, y + 4, x + 380, y + 371), fill=("#2a4a6a" if index % 2 else "#6a2a4a"))',
    '    draw.text((x + 16, y + 16), str(index + 1), fill="#ffffff")',
    'image.save(sys.argv[1], quality=86)',
  ].join('\n'), target], { stdio: 'ignore' });
  return target;
}

async function firstScreen(page, url) {
  const resources = [];
  page.on('response', async response => {
    const request = response.request();
    const type = request.resourceType();
    if (!['xhr', 'fetch', 'image', 'script', 'stylesheet', 'document'].includes(type)) return;
    let bytes = 0;
    try { bytes = (await response.body()).length; } catch { bytes = Number(response.headers()['content-length'] || 0); }
    resources.push({ url: response.url(), type, status: response.status(), bytes });
  });
  await page.goto(`${url}/#film/${film}`);
  await page.getByTestId('film-title').waitFor();
  const titleAt = await page.evaluate(() => performance.now());
  await page.waitForFunction(() => {
    const image = document.querySelector('.film-artwork img');
    return Boolean(image && image.complete && image.naturalWidth > 0);
  });
  const heroAt = await page.evaluate(() => performance.now());
  // Give late independent requests (playback, status, preview) a moment to start.
  await page.waitForTimeout(600);
  const entries = await page.evaluate(() => performance.getEntriesByType('resource').map(entry => ({
    name: entry.name, initiatorType: entry.initiatorType,
    transferSize: entry.transferSize, duration: Math.round(entry.duration),
  })));
  return { titleAt, heroAt, resources, entries };
}

function summarize({ resources, entries, titleAt, heroAt }) {
  const previewStatus = entries.filter(entry => /\/preview\/status$/.test(entry.name));
  const previewSheet = entries.filter(entry => /\/preview\?/.test(entry.name) || /\/preview$/.test(entry.name));
  const playback = entries.filter(entry => /\/playback$/.test(entry.name));
  // The lightbox asks for the unbounded original; thumbnails always carry a width.
  const originals = entries.filter(entry => /\/fanart\/\d+\?/.test(entry.name) && !/[?&]width=/.test(entry.name));
  const artwork = entries.filter(entry => /\/(cover|fanart|backdrop)\//.test(entry.name) || /\/backdrop\?/.test(entry.name));
  const total = entries.reduce((sum, entry) => sum + (entry.transferSize || 0), 0);
  return {
    title_ms: Math.round(titleAt), hero_decoded_ms: Math.round(heroAt),
    resources: entries.length,
    transfer_bytes: total,
    preview_status_requests: previewStatus.length,
    preview_sheet_requests: previewSheet.length,
    original_still_requests: originals.length,
    playback_requests: playback.length,
    artwork_requests: artwork.length,
    artwork_bytes: artwork.reduce((sum, entry) => sum + (entry.transferSize || 0), 0),
    sheet_bytes: previewSheet.reduce((sum, entry) => sum + (entry.transferSize || 0), 0),
    requests: entries.map(entry => ({ name: entry.name.replace(/^http:\/\/[^/]+/, ''), bytes: entry.transferSize })),
  };
}

async function main() {
  const server = await start();
  const browser = await chromium.launch();
  try {
    const folder = path.join(server.fixture, 'media', 'DEMO-001');
    const sheet = writePreviewSheet(folder);
    const page = await browser.newPage({ viewport: { width: 1440, height: 900 } });
    await login(page, server.url);
    const screen = summarize(await firstScreen(page, server.url));

    // The sheet rendered on this screen; it must be fetched exactly once.
    await page.waitForFunction(() => {
      const image = document.querySelector('.film-preview-stage img');
      return Boolean(image && image.complete && image.naturalWidth > 0);
    }, null, { timeout: 5000 });

    // Opening the lightbox is what may pull the unbounded still.
    await page.locator('.film-detail-stills .still').first().click();
    await page.waitForFunction(() => {
      const image = document.querySelector('.still-lightbox-stage img');
      return Boolean(image && image.complete && image.naturalWidth > 0);
    }, null, { timeout: 5000 });
    const afterOpen = await page.evaluate(() => performance.getEntriesByType('resource')
      .filter(entry => /\/fanart\/\d+\?/.test(entry.name) && !/[?&]width=/.test(entry.name)).length);

    const result = {
      film, sheet_bytes_on_disk: require('node:fs').statSync(sheet).size,
      first_screen: screen,
      original_stills_after_lightbox: afterOpen,
    };
    if (measurements) await writeFile(measurements, JSON.stringify(result, null, 2));
    console.log(JSON.stringify(result, null, 2));

    assert.equal(screen.preview_status_requests, 0,
      'the task payload already carries the preview state; no extra status request on the first screen');
    assert.equal(screen.preview_sheet_requests, 1,
      'the preview sheet is one first-screen ressource and must not be fetched twice');
    assert.equal(screen.original_still_requests, 0,
      'no unbounded still may download before the lightbox is opened');
    assert.ok(afterOpen >= 1, 'the lightbox pulls the unbounded still when it opens');
  } finally {
    await browser.close();
    server.stop();
  }
}

void main().catch(error => { console.error(error); process.exitCode = 1; });