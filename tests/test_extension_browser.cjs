const assert = require('node:assert/strict');
const {test} = require('node:test');
const {chromium} = require('playwright');
const {createServer} = require('node:http');
const {readFileSync, writeFileSync, mkdtempSync, cpSync, rmSync} = require('node:fs');
const path = require('node:path');
const {tmpdir} = require('node:os');

const fixture = name => readFileSync(path.join(__dirname, 'fixtures', `javdb-${name}.html`), 'utf8');

test('MV3 JavDB lookup and confirmed JavSP preview', async () => {
  let queries = 0, saves = 0, drafts = 0, failure = false, timeout = false, rejectSave = true, saved;
  const draft = 'a'.repeat(43);
  const server = createServer(async (req, res) => {
    const route = new URL(req.url, 'http://localhost').pathname;
    if (route === '/' || route.startsWith('/assets/')) {
      const file = route === '/' ? 'index.html' : route.slice(1);
      res.setHeader('Content-Type', file.endsWith('.js') ? 'text/javascript' : file.endsWith('.css') ? 'text/css' : 'text/html');
      try { res.end(readFileSync(path.join(__dirname, '../javsp_web/web', file))); } catch { res.writeHead(404).end(); }
      return;
    }
    let raw = '';
    for await (const chunk of req) raw += chunk;
    const body = raw && JSON.parse(raw);
    const json = (value, status = 200) => res.writeHead(status, {'Content-Type': 'application/json'}).end(JSON.stringify(value));
    if (route === '/api/auth/me') return json({username: 'fixture', role: 'operator'});
    if (route === '/api/extension/owned') {
      queries++;
      if (timeout) return;
      if (failure) return json({}, 401);
      if (!req.headers.cookie?.includes('javsp_web_session=fixture')) return json({}, 401);
      return json({owned: body.ids.filter(id => id === 'ABC-123')});
    }
    if (route === '/api/extension/drafts') {
      drafts++;
      if (JSON.stringify(body.actress) !== '["Fixture actor"]') return json({detail: 'Fixture actor extraction failed'}, 422);
      return json({draft}, 201);
    }
    if (route === `/api/extension/drafts/${draft}`) return json({dvdid: 'ABC-123', title: '', actress: ['Fixture actor'], genre: ['Fixture tag']});
    if (route === '/api/tasks' && req.method === 'POST') {
      saves++;
      if (rejectSave) return json({detail: 'Fixture save failed'}, 400);
      saved = body;
      return json({tasks: [], count: 1, scan: true});
    }
    if (route === '/api/tasks') return json({items: [], total: 0});
    if (route === '/api/presets') return json([{id: 'default', name: '默认'}]);
    return json([]);
  });
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve));
  const nas = `http://127.0.0.1:${server.address().port}`;
  const extension = mkdtempSync(path.join(tmpdir(), 'javsp-extension-'));
  cpSync(path.resolve(__dirname, '../extension'), extension, {recursive: true});
  const manifestPath = path.join(extension, 'manifest.json');
  const manifest = JSON.parse(readFileSync(manifestPath, 'utf8'));
  // Grant loopback in the test copy because browser permission prompts are not in the page DOM.
  manifest.host_permissions = ['http://127.0.0.1/*'];
  writeFileSync(manifestPath, JSON.stringify(manifest));
  let context;
  try {
    context = await chromium.launchPersistentContext('', {channel: 'chromium', args: [`--disable-extensions-except=${extension}`, `--load-extension=${extension}`]});
    const worker = context.serviceWorkers()[0] || await context.waitForEvent('serviceworker');
    const options = await context.newPage();
    await options.goto(new URL('options.html', worker.url()).href);
    await options.getByRole('textbox').fill(nas);
    await options.getByRole('button', {name:'授权并保存'}).click();
    await options.getByText(/设置已保存/).waitFor({timeout: 3000});
    await options.close();
    await context.addCookies([{name:'javsp_web_session', value:'fixture', url:nas, httpOnly:true, sameSite:'Lax'}]);
    await context.route('https://javdb.com/**', route => {
      const pathname = new URL(route.request().url()).pathname;
      return route.fulfill({contentType: 'text/html; charset=utf-8', body: fixture(pathname === '/v/invalid' ? 'invalid' : pathname.startsWith('/v/') ? 'detail' : 'list')});
    });
    const page = context.pages()[0];
    await page.goto('https://javdb.com/');
    await page.getByText('已拥有', {exact:true}).waitFor();
    await page.getByText('未拥有', {exact:true}).waitFor();
    assert.equal(queries, 1);
    await page.locator('#more').click();
    await page.locator('.item').last().getByText('未拥有').waitFor();
    assert.equal(queries, 2);
    failure = true;
    await page.getByText('Next').click();
    await page.getByText(/状态未知.*登录/).first().waitFor();
    assert.equal(await page.getByText('未拥有', {exact:true}).count(), 0);
    failure = false;
    timeout = true;
    await page.reload();
    await page.getByText(/状态未知.*超时/).first().waitFor({timeout: 12000});
    timeout = false;
    await page.goto('https://javdb.com/v/invalid');
    await page.getByRole('button', {name:'回填到 JavSP'}).click();
    await page.getByText(/番号缺失或格式错误/).waitFor();
    await page.goto('https://javdb.com/v/owned');
    const open = async () => {
      const pending = context.waitForEvent('page');
      await page.getByRole('button', {name:'回填到 JavSP'}).evaluate(button => { button.click(); button.click(); });
      const preview = await pending;
      await preview.locator('#backfill-preview').waitFor();
      return preview;
    };
    const cancelled = await open();
    assert.equal(drafts, 1);
    assert.equal(saves, 0);
    await cancelled.getByRole('button', {name:'取消回填'}).click();
    await cancelled.locator('#backfill-preview').waitFor({state:'hidden'});
    assert.equal(saves, 0);
    const preview = await open();
    await preview.getByText(/缺少标题/).waitFor();
    assert.equal(await preview.getByLabel('番号', {exact:true}).inputValue(), 'ABC-123');
    await preview.getByLabel('标题', {exact:true}).fill('Edited title');
    await preview.locator('#input-directory').fill('/video/ABC-123.mp4');
    const confirm = preview.getByRole('button', {name:'确认回填并刮削'});
    await confirm.click();
    await preview.getByText('Fixture save failed').waitFor();
    assert.equal(await preview.getByLabel('标题', {exact:true}).inputValue(), 'Edited title');
    rejectSave = false;
    await confirm.evaluate(button => { button.click(); button.click(); });
    await preview.locator('#backfill-preview').waitFor({state:'hidden'});
    assert.equal(saves, 2);
    assert.equal(saved.backfill.title, 'Edited title');
    assert.equal(saved.input_directory, '/video/ABC-123.mp4');
    await new Promise(resolve => server.close(resolve));
    await page.goto('https://javdb.com/v/other');
    await page.getByText(/状态未知.*无法访问/).waitFor();
  } finally {
    await context?.close();
    server.close();
    server.closeAllConnections();
    rmSync(extension, {recursive: true, force: true});
  }
});
