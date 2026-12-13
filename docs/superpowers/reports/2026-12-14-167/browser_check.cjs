const fs = require('node:fs');
const path = require('node:path');
const { chromium } = require('playwright');

const BASE = 'http://127.0.0.1:8791';
const SHOTS = process.argv[2];
fs.mkdirSync(SHOTS, { recursive: true });

const out = { checks: [], requests: {}, shots: [] };
const ok = (name, value) => { out.checks.push({ name, ok: Boolean(value), value }); if (!value) out.fail = out.fail || []; if (!value) out.fail.push(name); };

async function login(context) {
  const response = await context.request.post(`${BASE}/api/auth/login`, { data: { username: 'admin', password: 'admin' } });
  if (!response.ok()) throw new Error(`login ${response.status()}`);
}

async function board(page) {
  return page.evaluate(() => {
    const heading = document.querySelector('.section-heading h2');
    const info = document.querySelector('.rank-info');
    const cards = [...document.querySelectorAll('.poster-card')];
    const link = info && info.querySelector('a');
    return {
      heading: heading ? heading.innerText : null,
      info: info ? info.innerText : null,
      link: link ? link.getAttribute('href') : null,
      linkTarget: link ? link.getAttribute('target') : null,
      cards: cards.length,
      codes: cards.slice(0, 5).map(card => ((card.innerText || '').split('\n')[1] || '').trim()),
      overflow: document.documentElement.scrollWidth - window.innerWidth,
    };
  });
}

async function apiCodes(context, source, period) {
  const response = await context.request.get(`${BASE}/api/discovery/rankings?${new URLSearchParams({ source, period })}`);
  const data = await response.json();
  return data.items.slice(0, 5).map(item => item.code);
}

async function run(browser, viewport, tag) {
  const context = await browser.newContext({ viewport });
  await login(context);
  const page = await context.newPage();
  const requests = [];
  page.on('request', request => {
    const url = new URL(request.url());
    if (url.pathname === '/api/discovery/rankings') {
      requests.push({ source: url.searchParams.get('source'), period: url.searchParams.get('period'), refresh: url.searchParams.get('refresh') });
    }
  });
  await page.goto(`${BASE}/#/discover`);
  await page.getByLabel('来源').waitFor();
  await page.getByLabel('来源').selectOption('javranking_dmm_monthly');
  await page.getByLabel('月份').waitFor();
  await page.locator('.poster-card').first().waitFor();
  out.requests[tag] = requests;

  const months = await page.getByLabel('月份').evaluate(select => [...select.options].map(option => option.text));
  ok(`${tag}: month options newest first`, months[0] === '2026年11月' && months[1] === '2026年10月');

  let current = await board(page);
  ok(`${tag}: default month is 2026-11`, current.heading && current.heading.includes('2026年11月'));
  ok(`${tag}: 11月 shows 100`, current.heading.includes('100 部'));
  ok(`${tag}: 11月 source link`, current.link === 'https://javranking.cc/zh-hans/rankings/dmm-monthly-2026-11/' && current.linkTarget === '_blank');
  ok(`${tag}: update time visible`, /更新时间/.test(current.info));
  ok(`${tag}: codes match API`, JSON.stringify(current.codes) === JSON.stringify(await apiCodes(context, 'javranking_dmm_monthly', '2026-11')));
  ok(`${tag}: no horizontal overflow`, current.overflow <= 0);
  await page.screenshot({ path: path.join(SHOTS, `${tag}-default.png`) });
  out.shots.push(`${tag}-default.png`);

  await page.getByLabel('月份').selectOption('2026-10');
  await page.locator('.section-heading h2', { hasText: '2026年10月' }).waitFor();
  current = await board(page);
  ok(`${tag}: 10月 shows 92`, current.heading.includes('92 部'));
  ok(`${tag}: 10月 source link`, current.link === 'https://javranking.cc/zh-hans/rankings/dmm-monthly-2026-10/');
  ok(`${tag}: 10月 codes match API`, JSON.stringify(current.codes) === JSON.stringify(await apiCodes(context, 'javranking_dmm_monthly', '2026-10')));
  await page.screenshot({ path: path.join(SHOTS, `${tag}-october.png`) });
  out.shots.push(`${tag}-october.png`);

  const before = current.info;
  const refresh = page.waitForResponse(response => response.url().includes('/api/discovery/rankings?') && response.url().includes('refresh=true'));
  await page.getByRole('button', { name: '更新榜单' }).click();
  const refreshed = await refresh;
  ok(`${tag}: refresh hits 2026-10`, refreshed.url().includes('period=2026-10') && refreshed.url().includes('source=javranking_dmm_monthly'));
  await page.locator('.section-heading h2', { hasText: '92 部' }).waitFor();
  current = await board(page);
  ok(`${tag}: refresh keeps 10月`, current.heading.includes('2026年10月') && current.link.endsWith('dmm-monthly-2026-10/'));
  ok(`${tag}: refresh keeps source link`, current.link.endsWith('/dmm-monthly-2026-10/'));

  // Rapid month switches must settle on the last selected month only.
  await page.getByLabel('月份').selectOption('2026-11');
  await page.getByLabel('月份').selectOption('2026-10');
  await page.getByLabel('月份').selectOption('2026-11');
  await page.locator('.section-heading h2', { hasText: '2026年11月' }).waitFor();
  await page.waitForTimeout(1500);
  current = await board(page);
  const monthly = requests.filter(item => item.source === 'javranking_dmm_monthly' && item.refresh !== 'true');
  ok(`${tag}: switch settles on last month`, current.heading.includes('2026年11月') && current.heading.includes('100 部'));
  ok(`${tag}: rendered month matches its own request history`, monthly.every(item => item.period === '2026-11' || item.period === '2026-10') && current.link.endsWith('dmm-monthly-2026-11/'));
  ok(`${tag}: no mixed codes`, JSON.stringify(current.codes) === JSON.stringify(await apiCodes(context, 'javranking_dmm_monthly', '2026-11')));
  await page.screenshot({ path: path.join(SHOTS, `${tag}-switched-back.png`) });
  out.shots.push(`${tag}-switched-back.png`);

  await page.getByLabel('来源').selectOption('javranking_weekly_hot');
  await page.locator('.section-heading h2', { hasText: '250 部' }).waitFor();
  current = await board(page);
  ok(`${tag}: weekly source still renders 250`, current.heading.includes('总榜') && current.heading.includes('250 部'));
  await page.screenshot({ path: path.join(SHOTS, `${tag}-weekly.png`) });
  out.shots.push(`${tag}-weekly.png`);

  await page.getByRole('group', { name: '发现页面' }).getByRole('button', { name: '订阅' }).click();
  await page.getByRole('heading', { name: /订阅/ }).first().waitFor();
  ok(`${tag}: subscriptions tab independent of month`, await page.getByLabel('月份').count() === 0);
  await page.screenshot({ path: path.join(SHOTS, `${tag}-subscriptions.png`) });
  out.shots.push(`${tag}-subscriptions.png`);

  await context.close();
}

(async () => {
  const browser = await chromium.launch();
  try {
    await run(browser, { width: 1440, height: 900 }, 'desktop');
    await run(browser, { width: 390, height: 844 }, 'mobile');
  } finally {
    await browser.close();
  }
  console.log(JSON.stringify(out, null, 2));
  if (out.fail && out.fail.length) process.exitCode = 1;
})();