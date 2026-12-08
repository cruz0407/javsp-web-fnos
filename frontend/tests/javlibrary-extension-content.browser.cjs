// Verifies the JavLibrary content script extracts the current board in order,
// keeps the import token from the JavSP URL fragment, and uploads only after a
// user click. Run: node frontend/tests/javlibrary-extension-content.browser.cjs
const assert = require('node:assert/strict');
const path = require('node:path');
const { chromium } = require('playwright');

const extension = path.resolve(__dirname, '../../extension');

function card(index) {
  return `<div class="video"><a href="/cn/?v=javli${index}"><div class="id">ABC-${String(index).padStart(3, '0')}</div>`
    + `<div class="title">第 ${index} 名作品</div><img src="https://pics.dmm.co.jp/cover${index}.jpg"></a></div>`;
}

function fixture(count = 25) {
  return '<html><body><div class="videothumblist"><div class="videos">'
    + Array.from({ length: count }, (_, index) => card(index + 1)).join('') + '</div></div></body></html>';
}

async function openBoard(browser, url, html) {
  const page = await browser.newPage({ viewport: { width: 1280, height: 900 } });
  await page.route('https://www.f101w.com/**', route => route.fulfill({ status: 200, contentType: 'text/html; charset=utf-8', body: html }));
  await page.addInitScript(() => {
    window.__javspMessages = [];
    window.__javspReply = { ok: true, count: 25, imported_at: '2026-12-08T03:00:00+00:00' };
    window.chrome = { runtime: {
      onMessage: { addListener: listener => { window.__javspListener = listener; } },
      sendMessage: async message => {
        window.__javspMessages.push(message);
        return window.__javspReply;
      },
    } };
  });
  await page.goto(url);
  await page.addScriptTag({ path: path.join(extension, 'content.js') });
  return page;
}

(async () => {
  const browser = await chromium.launch();
  try {
    const monthly = await openBoard(browser,
      'https://www.f101w.com/cn/vl_bestrated.php?&mode=1&page=1#javsp_import=TOKEN-123',
      fixture());
    try {
      const panel = monthly.locator('.javsp-ranking');
      await panel.waitFor();
      assert.match(await panel.locator('p').first().innerText(), /JavLibrary 高评价 · 月榜 · 第 1 页 25 条/);
      assert.equal(await monthly.evaluate(() => window.__javspMessages.length), 0,
        'content script must not upload before the user clicks');
      await panel.getByRole('button', { name: '回传当前榜单到 JavSP' }).click();
      await panel.locator('.javsp-ranking-feedback').getByText('已回传 25 条月榜排名').waitFor();
      const [message] = await monthly.evaluate(() => window.__javspMessages);
      assert.equal(message.type, 'ranking-import');
      assert.equal(message.payload.token, 'TOKEN-123');
      assert.equal(message.payload.source, 'javlibrary_top');
      assert.equal(message.payload.period, 'monthly');
      assert.equal(message.payload.page_url, 'https://www.f101w.com/cn/vl_bestrated.php?&mode=1&page=1');
      assert.equal(message.payload.items.length, 25);
      assert.deepEqual(message.payload.items[0], {
        rank: 1, code: 'ABC-001', title: '第 1 名作品',
        source_url: 'https://www.f101w.com/cn/?v=javli1',
        cover: 'https://pics.dmm.co.jp/cover1.jpg',
      });
      assert.deepEqual(message.payload.items.at(-1), {
        rank: 25, code: 'ABC-025', title: '第 25 名作品',
        source_url: 'https://www.f101w.com/cn/?v=javli25',
        cover: 'https://pics.dmm.co.jp/cover25.jpg',
      });
      assert.equal(JSON.stringify(message).toLowerCase().includes('cookie'), false);
    } finally { await monthly.close(); }

    const total = await openBoard(browser,
      'https://www.f101w.com/cn/vl_bestrated.php?&mode=2&page=1#javsp_import=TOKEN-ALL',
      fixture());
    try {
      const panel = total.locator('.javsp-ranking');
      await panel.waitFor();
      assert.match(await panel.locator('p').first().innerText(), /总榜/);
      await panel.getByRole('button', { name: '回传当前榜单到 JavSP' }).click();
      await panel.locator('.javsp-ranking-feedback').getByText('已回传 25 条总榜排名').waitFor();
      const [message] = await total.evaluate(() => window.__javspMessages);
      assert.equal(message.payload.period, 'all');
      assert.equal(message.payload.source, 'javlibrary_top');
    } finally { await total.close(); }

    const noPeriod = await openBoard(browser,
      'https://www.f101w.com/cn/vl_bestrated.php#javsp_import=TOKEN-NO-MODE', fixture());
    try {
      const panel = noPeriod.locator('.javsp-ranking');
      await panel.waitFor();
      assert.match(await panel.locator('p').first().innerText(), /模式|mode=1/);
      assert.equal(await panel.getByRole('button', { name: '回传当前榜单到 JavSP' }).isDisabled(), true);
      assert.equal(await noPeriod.evaluate(() => window.__javspMessages.length), 0);
    } finally { await noPeriod.close(); }

    const secondPage = await openBoard(browser,
      'https://www.f101w.com/cn/vl_bestrated.php?&mode=1&page=2#javsp_import=TOKEN-PAGE-2', fixture());
    try {
      const panel = secondPage.locator('.javsp-ranking');
      await panel.waitFor();
      assert.match(await panel.locator('p').first().innerText(), /不是榜单第一页/);
      assert.equal(await panel.getByRole('button', { name: '回传当前榜单到 JavSP' }).isDisabled(), true);
    } finally { await secondPage.close(); }

    const short = await openBoard(browser,
      'https://www.f101w.com/cn/vl_bestrated.php?&mode=1&page=1#javsp_import=TOKEN-SHORT', fixture(19));
    try {
      const panel = short.locator('.javsp-ranking');
      await panel.waitFor();
      assert.match(await panel.locator('p').first().innerText(), /少于 20 条/);
      assert.equal(await panel.getByRole('button', { name: '回传当前榜单到 JavSP' }).isDisabled(), true);
    } finally { await short.close(); }

    const failed = await openBoard(browser,
      'https://www.f101w.com/cn/vl_mostwanted.php?&mode=2&page=1#javsp_import=TOKEN-FAIL', fixture());
    try {
      await failed.evaluate(() => { window.__javspReply = { error: '导入请求已过期或已使用，请回到 JavSP 重新点击「浏览器刷新」' }; });
      const panel = failed.locator('.javsp-ranking');
      await panel.waitFor();
      assert.match(await panel.locator('p').first().innerText(), /JavLibrary 最想要 · 总榜/);
      await panel.getByRole('button', { name: '回传当前榜单到 JavSP' }).click();
      await panel.locator('.javsp-ranking-feedback').getByText('回传失败').waitFor();
      assert.equal(await panel.getByRole('button', { name: '回传当前榜单到 JavSP' }).isEnabled(), true);
      const [message] = await failed.evaluate(() => window.__javspMessages);
      assert.equal(message.payload.source, 'javlibrary_wanted');
    } finally { await failed.close(); }

    console.log('JavLibrary content extraction checks passed');
  } finally {
    await browser.close();
  }
})().catch(error => { console.error(error); process.exitCode = 1; });
