// Verifies the discovery ranking's owned marker: solid high-contrast tag with
// a check icon next to the rank, readable on light/dark covers and in privacy
// mode, without moving or covering the title or changing card navigation.
// Run from frontend/: MEASURE_LABEL=before|after node tests/ranking-inlibrary-badge.browser.cjs
const assert = require('node:assert/strict');
const { spawn } = require('node:child_process');
const { existsSync } = require('node:fs');
const { mkdir, writeFile } = require('node:fs/promises');
const net = require('node:net');
const path = require('node:path');
const { chromium } = require('playwright');

const root = path.resolve(__dirname, '../..');
const label = process.env.MEASURE_LABEL || 'after';
const shots = path.join(root, 'docs/previews/next-ranking-inlibrary-badge');
const viewports = { desktop: { width: 1440, height: 900 }, mobile: { width: 390, height: 844 } };

function freePort() {
  return new Promise((resolve, reject) => {
    const server = net.createServer();
    server.once('error', reject);
    server.listen(0, '127.0.0.1', () => {
      const { port } = server.address();
      server.close(() => resolve(port));
    });
  });
}

async function start(port) {
  const configured = process.env.PYTHON?.trim();
  const handle = spawn(configured && existsSync(configured) ? configured : 'python',
    ['scripts/next_preview.py', '--port', String(port)], {
    cwd: root, stdio: ['ignore', 'pipe', 'pipe'],
  });
  let stdout = '';
  let spawnError;
  handle.once('error', error => { spawnError = error; });
  handle.stdout.setEncoding('utf8').on('data', data => { stdout += data; });
  handle.stderr.on('data', data => process.stderr.write(data));
  for (let attempt = 0; attempt < 200; attempt++) {
    if (spawnError) throw spawnError;
    if (stdout.includes('Fixture root:') && (await fetch(`http://127.0.0.1:${port}/health`).catch(() => null))?.ok) {
      return { url: `http://127.0.0.1:${port}`, stop: () => handle.kill() };
    }
    if (handle.exitCode !== null) break;
    await new Promise(resolve => setTimeout(resolve, 100));
  }
  handle.kill();
  throw Error(`Preview did not start: ${stdout}`);
}

function coverSvg(width, height, fill, textFill) {
  return `<svg xmlns="http://www.w3.org/2000/svg" width="${width}" height="${height}" viewBox="0 0 ${width} ${height}">
    <rect width="${width}" height="${height}" fill="${fill}"/>
    <circle cx="${width * .72}" cy="${height * .34}" r="${Math.min(width, height) * .16}" fill="${textFill}" opacity=".18"/>
    <text x="${width / 2}" y="${height / 2}" fill="${textFill}" font-family="sans-serif"
      font-size="${Math.min(width, height) * .09}" font-weight="700" text-anchor="middle">${fill === '#f2ead9' ? '浅色封面' : '深色封面'}</text>
  </svg>`;
}

function rgba(value) {
  const match = value.match(/^rgba?\(([^)]+)\)$/);
  if (!match) throw Error(`Unexpected color: ${value}`);
  const [r, g, b, alpha = 1] = match[1].split(/[, /]+/).filter(Boolean).map(Number);
  return { r, g, b, alpha };
}

function luminance({ r, g, b }) {
  const channel = value => {
    const v = value / 255;
    return v <= 0.03928 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4;
  };
  return 0.2126 * channel(r) + 0.7152 * channel(g) + 0.0722 * channel(b);
}

function contrast(a, b) {
  const [light, dark] = [luminance(a), luminance(b)].sort((x, y) => y - x);
  return (light + 0.05) / (dark + 0.05);
}

async function measure(page) {
  return page.evaluate(() => {
    const rect = element => {
      const box = element.getBoundingClientRect();
      return { left: box.left, top: box.top, right: box.right, bottom: box.bottom,
        width: box.width, height: box.height };
    };
    const overlap = (a, b) => Math.max(0, Math.min(a.right, b.right) - Math.max(a.left, b.left))
      * Math.max(0, Math.min(a.bottom, b.bottom) - Math.max(a.top, b.top));
    const grid = document.querySelector('.ranking-grid');
    const indicators = grid.querySelector('.poster-indicators');
    const gridBox = grid.getBoundingClientRect();
    return {
      overflow: document.documentElement.scrollWidth - innerWidth,
      gridBox: rect(grid),
      gap: parseFloat(getComputedStyle(indicators).columnGap),
      cards: [...grid.querySelectorAll('.poster-card')].map(card => {
        const surface = card.querySelector(':scope > a, :scope > .poster-static');
        const rank = card.querySelector('.poster-indicators > .media-badge:first-child');
        const owned = card.querySelector('.owned-badge');
        const title = card.querySelector('.poster-caption h2');
        const cardBox = rect(surface);
        const ownedBox = owned ? rect(owned) : null;
        const rankBox = rank ? rect(rank) : null;
        const titleBox = title ? rect(title) : null;
        const style = owned ? getComputedStyle(owned) : null;
        const icon = owned?.querySelector('svg');
        const iconBox = icon ? rect(icon) : null;
        return {
          code: card.querySelector('.poster-caption span')?.textContent || '',
          titleText: title?.textContent || '',
          rankText: rank?.textContent || '',
          ownedText: owned?.textContent || '',
          hasIcon: Boolean(icon),
          iconBox,
          owns: Boolean(owned),
          placeholder: Boolean(card.querySelector('.artwork-missing')),
          href: surface instanceof HTMLAnchorElement ? surface.getAttribute('href') : null,
          cardBox,
          ownedBox,
          rankBox,
          titleBox,
          badge: owned ? {
            background: style.backgroundColor,
            color: style.color,
            opacity: style.opacity,
            filter: style.filter,
            font: style.font,
            padding: [style.paddingTop, style.paddingRight, style.paddingBottom, style.paddingLeft],
          } : null,
          imageFilter: card.querySelector('img') ? getComputedStyle(card.querySelector('img')).filter : null,
          titleInside: titleBox ? titleBox.left >= cardBox.left - 0.5 && titleBox.right <= cardBox.right + 0.5
            && titleBox.top >= cardBox.top - 0.5 && titleBox.bottom <= cardBox.bottom + 0.5 : false,
          ownedInside: ownedBox ? ownedBox.left >= cardBox.left - 0.5 && ownedBox.top >= cardBox.top - 0.5
            && ownedBox.right <= cardBox.right + 0.5 && ownedBox.bottom <= cardBox.bottom + 0.5 : false,
          titleOverlap: ownedBox && titleBox ? overlap(ownedBox, titleBox) : 0,
          gap: ownedBox && rankBox ? ownedBox.left - rankBox.right : null,
          rowAlignment: ownedBox && rankBox
            ? Math.abs((ownedBox.top + ownedBox.bottom) / 2 - (rankBox.top + rankBox.bottom) / 2) : null,
          badgeAreaRatio: ownedBox ? ownedBox.width * ownedBox.height / (cardBox.width * cardBox.height) : null,
          clipped: owned ? owned.scrollWidth > owned.clientWidth + 1 : false,
        };
      }),
      gridInside: gridBox.left >= 0 && gridBox.right <= innerWidth + 0.5,
    };
  });
}

async function verify(browser, server, name, viewport) {
  const page = await browser.newPage({ viewport });
  page.setDefaultTimeout(10000);
  const errors = [];
  page.on('pageerror', error => errors.push(error));
  const origin = `http://127.0.0.1:${new URL(server.url).port}`;
  const light = `${origin}/ranking-badge/light.svg`;
  const dark = `${origin}/ranking-badge/dark.svg`;
  const missing = `${origin}/ranking-badge/missing.svg`;
  await page.route('**/ranking-badge/light.svg*', route => route.fulfill({
    status: 200, contentType: 'image/svg+xml', body: coverSvg(800, 538, '#f2ead9', '#17130f'),
  }));
  await page.route('**/ranking-badge/dark.svg*', route => route.fulfill({
    status: 200, contentType: 'image/svg+xml', body: coverSvg(800, 538, '#101820', '#f7f4ee'),
  }));
  await page.route('**/ranking-badge/missing.svg*', route => route.fulfill({ status: 404, body: '' }));

  const base = { source: 'javranking_dmm_weekly', source_url: '', released_at: '2026-12-08' };
  const longTitle = '浅色封面上的已入库影片标题特别长也需要保持清晰不遮挡字幕与名次';
  const items = [
    { ...base, rank: 1, code: 'BADGE-001', title: '深色封面已入库', cover: '', source_cover: '',
      owned: true, film_id: 'preview-001', backdrop: dark },
    { ...base, rank: 2, code: 'BADGE-002', title: longTitle, cover: '', source_cover: '',
      owned: true, film_id: 'preview-002', backdrop: light },
    { ...base, rank: 3, code: 'BADGE-003', title: '无封面已入库', cover: '', source_cover: '',
      owned: true, film_id: 'preview-001', backdrop: missing },
    { ...base, rank: 4, code: 'BADGE-004', title: '未入库浅色封面', cover: light, source_cover: light,
      owned: false, film_id: null },
    { ...base, rank: 5, code: 'BADGE-005', title: '未入库无封面', cover: missing, source_cover: missing,
      owned: false, film_id: null },
    { ...base, rank: 6, code: 'BADGE-006', title: '未入库深色封面', cover: dark, source_cover: dark,
      owned: false, film_id: null },
  ];
  await page.route('**/api/discovery/rankings?*', async route => {
    const response = await route.fetch();
    const json = await response.json();
    await route.fulfill({ response, json: { ...json, items } });
  });
  const subscriptionItem = {
    code: 'BADGE-001', title: '深色封面已入库', cover: '/api/tasks/preview-001/cover/0?thumbnail=true',
    source_cover: '', source: 'javranking_dmm_weekly', owned: true, film_id: 'preview-001',
    backdrop: '/api/tasks/preview-001/backdrop', released_at: '2026-12-08',
  };
  await page.route('**/api/subscriptions', route => route.fulfill({
    status: 200, contentType: 'application/json',
    body: JSON.stringify({
      refreshing: false,
      items: [{
        id: 'preview-actor', kind: 'actor', name: '林遥', value: 'DemoActor1', source_url: '', paused: false,
        last_checked_at: null, last_result: 'ok', last_error: '', refreshing: false, items: [subscriptionItem],
      }],
    }),
  }));

  try {
    await page.goto(`${server.url}/next`);
    await page.getByLabel('用户名').fill('preview');
    await page.getByLabel('密码').fill('javsp-local-preview');
    await page.getByRole('button', { name: '登录', exact: true }).click();
    await page.getByRole('link', { name: '发现', exact: true }).click();
    await page.getByText('#1', { exact: true }).waitFor();
    await page.waitForFunction(() => {
      const cards = [...document.querySelectorAll('.ranking-grid .poster-card')];
      return cards.length === 6 && cards.every(card => card.querySelector('.artwork-missing')
        || [...card.querySelectorAll('img')].every(image => image.complete && image.naturalWidth > 0));
    });
    const rankings = await measure(page);
    await page.screenshot({ path: path.join(shots, `${label}-${name}-rankings.png`), animations: 'disabled' });

    if (label === 'after') {
      const owned = rankings.cards.filter(card => card.owns);
      assert.equal(owned.length, 3, `${label} ${name} marks only owned ranking cards`);
      for (const card of owned) {
        assert.equal(card.rankText, `#${rankings.cards.indexOf(card) + 1}`, `${label} ${name} ${card.code} keeps its rank`);
        assert.equal(card.ownedText, '已入库', `${label} ${name} ${card.code} keeps the owned text`);
        assert.equal(card.hasIcon, true, `${label} ${name} ${card.code} shows a check icon`);
        assert.ok(card.iconBox.width >= 12 && card.iconBox.height >= 12, `${label} ${name} ${card.code} icon is visible`);
        const background = rgba(card.badge.background);
        const color = rgba(card.badge.color);
        assert.equal(background.alpha, 1, `${label} ${name} ${card.code} badge has an opaque background`);
        assert.equal(card.badge.opacity, '1', `${label} ${name} ${card.code} badge is not translucent`);
        assert.ok(contrast(background, color) >= 4.5,
          `${label} ${name} ${card.code} badge contrast ${contrast(background, color).toFixed(2)} >= 4.5`);
        assert.ok(card.gap >= 4 && card.gap <= 12, `${label} ${name} ${card.code} badge sits ${card.gap}px from rank`);
        assert.ok(card.rowAlignment <= 2, `${label} ${name} ${card.code} badge shares the rank row`);
        assert.equal(card.ownedInside, true, `${label} ${name} ${card.code} badge stays inside the card`);
        assert.equal(card.titleOverlap, 0, `${label} ${name} ${card.code} badge does not cover the title`);
        assert.equal(card.clipped, false, `${label} ${name} ${card.code} badge text is not clipped`);
        assert.ok(card.badgeAreaRatio < 0.05, `${label} ${name} ${card.code} badge covers ${(card.badgeAreaRatio * 100).toFixed(1)}% of the card`);
        assert.ok(card.titleInside, `${label} ${name} ${card.code} title stays inside the card`);
        assert.match(card.href, new RegExp(`/film/${card.code === 'BADGE-002' ? 'preview-002' : 'preview-001'}$`));
      }
      assert.equal(rankings.cards[2].placeholder, true, `${label} ${name} keeps the no-cover placeholder`);
      assert.equal(rankings.cards.filter(card => !card.owns).length, 3, `${label} ${name} leaves unowned cards unmarked`);
      assert.equal(rankings.overflow, 0, `${label} ${name} has no horizontal page overflow`);
      assert.equal(rankings.gridInside, true, `${label} ${name} keeps the grid inside the viewport`);
    }

    const switchInput = page.locator('input[role="switch"]:visible');
    await switchInput.click();
    await page.waitForFunction(() => document.documentElement.dataset.privacyMode === '1');
    const privacy = await measure(page);
    await page.screenshot({ path: path.join(shots, `${label}-${name}-privacy.png`), animations: 'disabled' });
    if (label === 'after') {
      const owned = privacy.cards.find(card => card.owns);
      assert.equal(owned.badge.filter, 'none', `${label} ${name} badge stays sharp in privacy mode`);
      assert.equal(rgba(owned.badge.background).alpha, 1, `${label} ${name} badge stays opaque in privacy mode`);
      assert.equal(owned.imageFilter, 'blur(18px)', `${label} ${name} cover is still blurred in privacy mode`);
    }
    await switchInput.click();
    await page.waitForFunction(() => document.documentElement.dataset.privacyMode === '0');

    await page.goto(`${server.url}/next#/discover?tab=subscriptions`);
    await page.getByText('BADGE-001', { exact: true }).waitFor();
    const subscriptionCard = page.locator('.subscription-results .poster-card').filter({ hasText: 'BADGE-001' });
    await subscriptionCard.locator('img').waitFor();
    const subscriptionBadge = await subscriptionCard.locator('.media-badge').evaluate(badge => ({
      className: badge.className,
      text: badge.textContent,
      hasIcon: Boolean(badge.querySelector('svg')),
      background: getComputedStyle(badge).backgroundColor,
    }));
    await page.screenshot({ path: path.join(shots, `${label}-${name}-subscriptions.png`), animations: 'disabled' });
    if (label === 'after') {
      assert.equal(subscriptionBadge.className, 'media-badge', `${label} ${name} subscription marker keeps its class`);
      assert.equal(subscriptionBadge.text, '已入库');
      assert.equal(subscriptionBadge.hasIcon, false, `${label} ${name} subscription marker keeps its text-only style`);
      assert.ok(rgba(subscriptionBadge.background).alpha < 1, `${label} ${name} subscription marker stays translucent`);
    }

    await page.goto(`${server.url}/next#/discover`);
    await page.getByText('#1', { exact: true }).waitFor();
    const clickable = label === 'after'
      ? page.locator('.ranking-grid .poster-card').filter({ hasText: 'BADGE-001' }).locator('.owned-badge')
      : page.locator('.ranking-grid .poster-card').filter({ hasText: 'BADGE-001' }).locator('a');
    await clickable.click();
    await page.waitForURL(/\/film\/preview-001$/, { timeout: 10000 });
    assert.deepEqual(errors, []);
    return { viewport, rankings, privacy, subscriptionBadge, clickedOwnedBadge: true };
  } finally {
    await page.close();
  }
}

(async () => {
  const port = await freePort();
  const server = await start(port);
  const browser = await chromium.launch();
  try {
    await mkdir(shots, { recursive: true });
    const report = {};
    for (const [name, viewport] of Object.entries(viewports)) {
      report[name] = await verify(browser, server, name, viewport);
      console.log(`${label} ${name}: owned marker checked on light/dark/no-cover cards, privacy, subscription isolation and detail jump`);
    }
    await writeFile(path.join(shots, `${label}-measurements.json`), JSON.stringify(report, null, 2) + '\n');
  } finally {
    await browser.close();
    server.stop();
  }
})().catch(error => { console.error(error); process.exit(1); });
