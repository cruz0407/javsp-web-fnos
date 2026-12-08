// Verifies the JavLibrary content script extracts visible rows only, receives
// no import token, and uploads only after a user click.
// Run: node frontend/tests/javlibrary-extension-content.browser.cjs
const assert = require('node:assert/strict');
const path = require('node:path');
const { chromium } = require('playwright');

const extension = path.resolve(__dirname, '../../extension');
const TOKEN = 'SECRET-TOKEN-MUST-NOT-REACH-CONTENT';

function card(index) {
  return `<div class="video"><a href="/cn/?v=javli${index}"><div class="id">ABC-${String(index).padStart(3, '0')}</div>`
    + `<div class="title">第 ${index} 名作品</div><img src="https://pics.dmm.co.jp/cover${index}.jpg"></a></div>`;
}

function fixture(count = 25) {
  return '<html><body><div class="videothumblist"><div class="videos">'
    + Array.from({ length: count }, (_, index) => card(index + 1)).join('') + '</div></div></body></html>';
}

async function openBoard(browser, url, html, state = {pending: true, source: 'javlibrary_top', period: 'monthly', expires_at: '2026-12-08T03:10:00+00:00'}) {
  const page = await browser.newPage({ viewport: { width: 1280, height: 900 } });
  await page.route('https://www.f101w.com/**', route => route.fulfill({ status: 200, contentType: 'text/html; charset=utf-8', body: html }));
  await page.addInitScript(({initialState, token}) => {
    window.__javspMessages = [];
    window.__javspState = {...initialState, token};
    window.__javspReply = { ok: true, count: 25, imported_at: '2026-12-08T03:00:00+00:00' };
    window.chrome = { runtime: {
      onMessage: { addListener: listener => { window.__javspListener = listener; } },
      sendMessage: async message => {
        window.__javspMessages.push(message);
        if (message.type === 'javsp-ranking-state') return window.__javspState;
        if (message.type === 'javsp-ranking-upload') return window.__javspReply;
        return {};
      },
    } };
  }, { initialState: state, token: TOKEN });
  await page.goto(url, { waitUntil: 'domcontentloaded' });
  await page.addScriptTag({ path: path.join(extension, 'content.js') });
  return page;
}

(async () => {
  const browser = await chromium.launch();
  try {
    const monthly = await openBoard(browser,
      'https://www.f101w.com/cn/vl_bestrated.php?&mode=1&page=1', fixture());
    try {
      const panel = monthly.locator('.javsp-ranking');
      await panel.waitFor();
      assert.match(await panel.locator('p').first().innerText(), /JavLibrary 高评价 · 月榜 · 第 1 页 25 条/);
      assert.equal((await panel.innerText()).includes(TOKEN), false, 'token must not be rendered');
      assert.equal(await monthly.evaluate(() => window.__javspMessages.filter(message => message.type === 'javsp-ranking-upload').length), 0,
        'content script must not upload before the user clicks');
      await panel.getByRole('button', { name: '回传当前榜单到 JavSP' }).click();
      await panel.locator('.javsp-ranking-feedback').getByText('已回传 25 条月榜排名').waitFor();
      const [message] = await monthly.evaluate(() => window.__javspMessages.filter(item => item.type === 'javsp-ranking-upload'));
      assert.deepEqual(Object.keys(message).sort(), ['items', 'page_url', 'type']);
      assert.equal(JSON.stringify(message).includes(TOKEN), false, 'token must not be sent by content');
      assert.equal(message.page_url, 'https://www.f101w.com/cn/vl_bestrated.php?&mode=1&page=1');
      assert.equal(message.items.length, 25);
      assert.deepEqual(message.items[0], {
        rank: 1, code: 'ABC-001', title: '第 1 名作品',
        source_url: 'https://www.f101w.com/cn/?v=javli1',
        cover: 'https://pics.dmm.co.jp/cover1.jpg',
      });
      assert.deepEqual(message.items.at(-1), {
        rank: 25, code: 'ABC-025', title: '第 25 名作品',
        source_url: 'https://www.f101w.com/cn/?v=javli25',
        cover: 'https://pics.dmm.co.jp/cover25.jpg',
      });
      assert.equal(JSON.stringify(message).toLowerCase().includes('cookie'), false);
      const evidence = await monthly.evaluate(() => ({
        href: location.href, hash: location.hash, name: window.name,
        html: document.documentElement.outerHTML,
        localStorage: JSON.stringify(localStorage), sessionStorage: JSON.stringify(sessionStorage),
      }));
      assert.equal(JSON.stringify(evidence).includes(TOKEN), false, 'token must not appear in the source DOM/URL/storage');
    } finally { await monthly.close(); }

    const total = await openBoard(browser,
      'https://www.f101w.com/cn/vl_bestrated.php?&mode=2&page=1', fixture(),
      { pending: true, source: 'javlibrary_top', period: 'all', expires_at: '2026-12-08T03:10:00+00:00' });
    try {
      const panel = total.locator('.javsp-ranking');
      await panel.waitFor();
      assert.match(await panel.locator('p').first().innerText(), /总榜/);
      await panel.getByRole('button', { name: '回传当前榜单到 JavSP' }).click();
      await panel.locator('.javsp-ranking-feedback').getByText('已回传 25 条总榜排名').waitFor();
      const [message] = await total.evaluate(() => window.__javspMessages.filter(item => item.type === 'javsp-ranking-upload'));
      assert.equal(message.page_url, 'https://www.f101w.com/cn/vl_bestrated.php?&mode=2&page=1');
    } finally { await total.close(); }

    const noPending = await openBoard(browser,
      'https://www.f101w.com/cn/vl_bestrated.php?&mode=1&page=1', fixture(), { pending: false });
    try {
      await noPending.waitForTimeout(500);
      assert.equal(await noPending.locator('.javsp-ranking').count(), 0, 'manually opened boards stay untouched');
      assert.equal(await noPending.evaluate(() => window.__javspMessages.length), 1);
    } finally { await noPending.close(); }

    const expired = await openBoard(browser,
      'https://www.f101w.com/cn/vl_bestrated.php?&mode=1&page=1', fixture(),
      { pending: false, expired: true, expected_source: 'javlibrary_top', expected_period: 'monthly' });
    try {
      const panel = expired.locator('.javsp-ranking');
      await panel.waitFor();
      assert.match(await panel.locator('p').first().innerText(), /导入请求已过期/);
      assert.equal(await panel.getByRole('button', { name: '回传当前榜单到 JavSP' }).isDisabled(), true);
    } finally { await expired.close(); }

    const mismatched = await openBoard(browser,
      'https://www.f101w.com/cn/vl_bestrated.php?&mode=2&page=1', fixture(),
      { pending: false, mismatch: true, expected_source: 'javlibrary_top', expected_period: 'monthly',
        actual_source: 'javlibrary_top', actual_period: 'all' });
    try {
      const panel = mismatched.locator('.javsp-ranking');
      await panel.waitFor();
      assert.match(await panel.locator('p').first().innerText(), /导入请求为 JavLibrary 高评价 · 月榜，当前页为 JavLibrary 高评价 · 总榜/);
      assert.equal(await panel.getByRole('button', { name: '回传当前榜单到 JavSP' }).isDisabled(), true);
    } finally { await mismatched.close(); }

    const short = await openBoard(browser,
      'https://www.f101w.com/cn/vl_bestrated.php?&mode=1&page=1', fixture(19));
    try {
      const panel = short.locator('.javsp-ranking');
      await panel.waitFor();
      assert.match(await panel.locator('p').first().innerText(), /少于 20 条/);
      assert.equal(await panel.getByRole('button', { name: '回传当前榜单到 JavSP' }).isDisabled(), true);
    } finally { await short.close(); }

    const failed = await openBoard(browser,
      'https://www.f101w.com/cn/vl_mostwanted.php?&mode=2&page=1', fixture(),
      { pending: true, source: 'javlibrary_wanted', period: 'all', expires_at: '2026-12-08T03:10:00+00:00' });
    try {
      await failed.evaluate(() => { window.__javspReply = { error: '导入请求已过期或已使用，请回到 JavSP 重新点击「浏览器刷新」' }; });
      const panel = failed.locator('.javsp-ranking');
      await panel.waitFor();
      assert.match(await panel.locator('p').first().innerText(), /JavLibrary 最想要 · 总榜/);
      await panel.getByRole('button', { name: '回传当前榜单到 JavSP' }).click();
      await panel.locator('.javsp-ranking-feedback').getByText('回传失败').waitFor();
      assert.equal(await panel.getByRole('button', { name: '回传当前榜单到 JavSP' }).isEnabled(), true);
    } finally { await failed.close(); }

    console.log('JavLibrary content extraction checks passed');
  } finally {
    await browser.close();
  }
})().catch(error => { console.error(error); process.exitCode = 1; });
