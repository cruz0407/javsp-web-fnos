// Task-detail workflow graph: desktop horizontal, mobile vertical, parallel
// split/join, running highlight, failure expansion/retry, completion and no
// extra requests from the workflow component.
const assert = require('node:assert/strict');
const { spawn } = require('node:child_process');
const { mkdir, readFile } = require('node:fs/promises');
const path = require('node:path');
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || '../frontend/node_modules/playwright');

const root = path.resolve(__dirname, '..');
const shots = process.env.NEXT_TASK_WORKFLOW_SCREENSHOTS && path.resolve(root, process.env.NEXT_TASK_WORKFLOW_SCREENSHOTS);

async function shot(page, name) {
  if (shots) await mkdir(shots, { recursive: true });
  await page.mouse.move(0, 0);
  const workflow = page.locator('.task-workflow');
  const original = page.viewportSize();
  const theme = await page.evaluate(() => document.documentElement.dataset.theme);
  for (const width of [1440, 768, 390]) {
    await page.setViewportSize({ width, height: width === 390 ? 844 : 900 });
    for (const mode of ['light', 'dark']) {
      await page.evaluate(value => { document.documentElement.dataset.theme = value; }, mode);
      if (shots) await workflow.screenshot({ path: path.join(shots, `${name}-${width}-${mode}.png`), animations: 'disabled' });
      assert(await workflow.evaluate(section => document.documentElement.scrollWidth <= innerWidth &&
        [section, section.querySelector('.workflow-scroller'), ...section.querySelectorAll('.workflow-node')]
          .every(el => el.scrollWidth <= el.clientWidth + 1) &&
        [...section.querySelectorAll('.workflow-node')].every(button => {
          const state = button.querySelector('.workflow-node-state').innerText;
          return button.offsetHeight >= 44 && button.title.includes(state) &&
            button.getAttribute('aria-label').includes(state) && button.querySelector('svg');
        })), `${name} ${width} ${mode}: overflow, target size or missing accessible state`);
    }
  }
  await page.evaluate(value => { document.documentElement.dataset.theme = value; }, theme);
  await page.setViewportSize(original);
}

async function start(port) {
  const url = `http://127.0.0.1:${port}`;
  const child = spawn(process.env.PYTHON?.trim() || 'python', ['scripts/next_preview.py', '--port', String(port), '--task-detail'],
    { cwd: root, stdio: ['ignore', 'pipe', 'pipe'] });
  let stdout = '';
  let spawnError;
  child.once('error', error => { spawnError = error; });
  child.stdout.setEncoding('utf8').on('data', data => { stdout += data; });
  child.stderr.on('data', data => process.stderr.write(data));
  try {
    for (let attempt = 0; attempt < 200; attempt++) {
      if (spawnError) throw spawnError;
      if ((await fetch(url + '/health').catch(() => null))?.ok) return { url, stop: () => child.kill() };
      if (child.exitCode !== null) break;
      await new Promise(resolve => setTimeout(resolve, 100));
    }
    throw Error(`Preview did not start on ${port}: ${stdout}`);
  } catch (error) { child.kill(); throw error; }
}

async function login(page, url) {
  await page.goto(`${url}/next#/scrape`);
  await page.getByLabel('用户名').fill('preview-admin');
  await page.getByLabel('密码').fill('javsp-local-preview');
  await page.getByRole('button', { name: '登录', exact: true }).click();
  await page.getByRole('heading', { name: '新建刮削', exact: true }).waitFor();
}

async function overrideTask(page, id, mutate) {
  await page.route(new RegExp(`/api/tasks/${id}$`), async route => {
    if (route.request().method() !== 'GET') return route.continue();
    const response = await route.fetch();
    const json = await response.json();
    mutate(json);
    await route.fulfill({ response, json });
  });
}

async function previewRoutes(page, id, status, collage) {
  await page.route(new RegExp(`/api/tasks/${id}/preview/status$`), route => route.fulfill({ json: status }));
  await page.route(new RegExp(`/api/tasks/${id}/preview(\\?.*)?$`), route => {
    if (route.request().method() === 'GET') {
      return route.fulfill({ status: 200, contentType: 'image/jpeg', body: collage });
    }
    return route.continue();
  });
}

async function openTask(page, url, id) {
  await page.goto(`${url}/next#/task/${encodeURIComponent(id)}`);
  await page.locator('.task-detail').waitFor();
  await page.locator('.task-workflow').waitFor();
}

const workflowBoxes = page => page.evaluate(() => {
  const box = element => {
    const rect = element.getBoundingClientRect();
    return { x: Math.round(rect.x), y: Math.round(rect.y), w: Math.round(rect.width), h: Math.round(rect.height) };
  };
  const workflow = document.querySelector('.task-workflow');
  const track = workflow.querySelector('.workflow-track');
  const nodes = [...workflow.querySelectorAll('.workflow-node')].map(node => ({
    id: node.dataset.nodeId, state: node.dataset.state, ...box(node),
    text: node.innerText.replace(/\s+/g, ' ').trim(),
    ariaLabel: node.getAttribute('aria-label'),
    ariaCurrent: node.getAttribute('aria-current'),
  }));
  const parallel = workflow.querySelector('.workflow-parallel');
  return {
    kind: workflow.dataset.workflowKind,
    current: workflow.dataset.workflowCurrent,
    trackDirection: getComputedStyle(track).flexDirection,
    nodes,
    parallel: parallel ? {
      branches: [...parallel.querySelectorAll('.workflow-branches .workflow-node')].map(node => ({
        id: node.dataset.nodeId, state: node.dataset.state, ...box(node),
      })),
      branchListLabel: parallel.querySelector('.workflow-branches')?.getAttribute('aria-label') || '',
      groupLabel: parallel.querySelector('.workflow-group-label').innerText,
    } : null,
    docOverflow: document.documentElement.scrollWidth - window.innerWidth,
    runningAnimation: (() => {
      const running = workflow.querySelector('.workflow-node.is-running .workflow-node-icon');
      return running ? getComputedStyle(running).animationName : '';
    })(),
  };
});

(async () => {
  const live = await start(Number(process.env.NEXT_TASK_WORKFLOW_PORT || 18998));
  const browser = await chromium.launch();
  const collage = await readFile(path.join(root, 'tests/fixtures/preview-collage.jpg'));
  try {
    const page = await browser.newPage({ viewport: { width: 1440, height: 900 } });
    page.setDefaultTimeout(15000);
    const errors = [];
    page.on('pageerror', error => errors.push(error.message));
    await login(page, live.url);

    // 1) Completed scrape task: backend-shaped fields, all nodes done, parallel
    // preview + images branches, desktop horizontal layout, accessible states.
    await overrideTask(page, 'preview-classic', task => {
      task.preview_gap = true;
      task.preview_status = 'done';
      task.preview_stage = 'done';
      task.frames_done = 40;
      task.frames_total = 40;
      task.preview_columns = 4;
    });
    await previewRoutes(page, 'preview-classic', {
      status: 'done', frames_done: 40, frames_total: 40, columns: 4, stage: 'done', error: '',
    }, collage);
    const requests = [];
    page.on('request', request => requests.push({ method: request.method(), url: request.url() }));
    await openTask(page, live.url, 'preview-classic');
    const done = await workflowBoxes(page);
    assert.equal(done.kind, 'scrape');
    assert.equal(done.current, 'complete');
    assert.equal(done.trackDirection, 'row', 'desktop workflow is horizontal');
    assert.ok(done.nodes.length >= 5, `workflow nodes: ${done.nodes.map(node => node.id).join(',')}`);
    for (const id of ['identify', 'metadata', 'images', 'preview', 'organize', 'complete']) {
      const node = done.nodes.find(item => item.id === id);
      assert(node, `missing node ${id}`);
      assert.equal(node.state, 'done', `${id} completed state`);
      assert(node.text.includes('已完成'), `${id} exposes text state, not colour only: ${node.text}`);
      assert(node.ariaLabel && node.ariaLabel.includes('已完成'), `${id} aria label: ${node.ariaLabel}`);
    }
    // Horizontal sequence: identify → metadata → images/preview branch → organize → complete.
    const ordered = ['identify', 'metadata', 'images', 'organize', 'complete'].map(id => done.nodes.find(node => node.id === id));
    for (let index = 1; index < ordered.length; index += 1) {
      assert.ok(ordered[index].x > ordered[index - 1].x, `${ordered[index].id} sits right of ${ordered[index - 1].id}`);
    }
    assert(done.parallel, 'completed task shows the parallel group');
    assert.deepEqual(done.parallel.branches.map(node => node.id), ['images', 'preview']);
    assert.ok(done.parallel.branches[1].y > done.parallel.branches[0].y, 'desktop branches stack vertically inside the split');
    assert.ok(done.parallel.branches[0].x === done.parallel.branches[1].x, 'desktop branches align at the split/join line');
    assert.equal(done.parallel.groupLabel, '并行处理');
    assert.match(done.parallel.branchListLabel, /并行处理：图片下载、预览抽帧/);
    assert.equal(done.docOverflow <= 0, true, `desktop overflow ${done.docOverflow}`);

    // Accessibility: real ordered lists, state text and keyboard-operable buttons.
    const a11y = await page.evaluate(() => {
      const workflow = document.querySelector('.task-workflow');
      const headings = document.querySelectorAll('.task-workflow h3');
      return {
        label: workflow.getAttribute('aria-labelledby'),
        headingMatches: workflow.getAttribute('aria-labelledby') === headings[0]?.id,
        nodeButtons: workflow.querySelectorAll('button.workflow-node').length,
        nodeListItems: workflow.querySelectorAll('.workflow-track > li').length,
        branchItems: workflow.querySelectorAll('.workflow-branches > li').length,
      };
    });
    assert.equal(await page.locator('.workflow-track li > li').count(), 0, 'each list item belongs to a list');
    assert.equal(await page.locator('.workflow-node.is-done').first().evaluate(el => getComputedStyle(el).backgroundColor), 'rgba(0, 0, 0, 0)');
    assert.equal(a11y.headingMatches, true, 'workflow section is labelled by its heading');
    assert.ok(a11y.nodeButtons >= 5 && a11y.nodeListItems >= 4 && a11y.branchItems === 2);

    // Clicking a node expands details without any network request.
    const beforeClick = requests.length;
    await page.locator('.workflow-node[data-node-id="images"]').click();
    await page.locator('.workflow-inspector').waitFor();
    assert.match(await page.locator('.workflow-inspector').innerText(), /图片下载[\s\S]*已完成/);
    await page.locator('.workflow-node[data-node-id="preview"]').click();
    assert.match(await page.locator('.workflow-inspector').innerText(), /预览抽帧[\s\S]*40 帧/);
    await page.locator('.workflow-node[data-node-id="preview"]').click();
    await page.locator('.workflow-inspector').waitFor({ state: 'hidden' });
    await page.waitForTimeout(150);
    assert.equal(requests.length, beforeClick, 'inspecting workflow nodes makes no network requests');
    await page.waitForTimeout(900);
    const detailCalls = requests.filter(item => new RegExp('/api/tasks/preview-classic$').test(item.url));
    assert.equal(detailCalls.length, 1, `completed detail must not be re-requested by the workflow: ${detailCalls.length}`);
    assert.equal(requests.length, beforeClick, 'idle completed workflow makes no extra requests');
    await shot(page, 'completed');

    // 2) Running task: images done, preview extracting, current step highlighted
    // and animated; the parallel split/join is visible with frames progress.
    await page.unroute(new RegExp('/api/tasks/preview-classic$'));
    await page.unroute(new RegExp('/api/tasks/preview-classic/preview/status$'));
    await page.unroute(new RegExp('/api/tasks/preview-classic/preview(\\?.*)?$'));
    await overrideTask(page, 'preview-running-cover', task => {
      task.preview_gap = true;
      task.preview_status = 'running';
      task.preview_stage = 'extract';
      task.frames_done = 12;
      task.frames_total = 40;
      task.preview_columns = 4;
      task.progress = {
        ...task.progress,
        stages: {
          concurrent: { done: 2, total: 2, percent: 100 },
          summary: { done: 1, total: 1, percent: 100 },
          images: { done: 13, total: 13, percent: 100 },
        },
        images: {
          cover_status: 'completed', cover_done: 1, fanart_done: 12, fanart_total: 12,
          fanart_status: 'completed', failed: false, errors: [],
        },
      };
    });
    await previewRoutes(page, 'preview-running-cover', {
      status: 'running', frames_done: 12, frames_total: 40, columns: 4, stage: 'extract', error: '',
    }, collage);
    await openTask(page, live.url, 'preview-running-cover');
    const running = await workflowBoxes(page);
    assert.equal(running.current, 'preview');
    const runningPreview = running.nodes.find(node => node.id === 'preview');
    const runningImages = running.nodes.find(node => node.id === 'images');
    assert.equal(runningImages.state, 'done');
    assert.equal(runningPreview.state, 'running');
    assert.equal(runningPreview.ariaCurrent, 'step', 'running node exposes aria-current=step');
    assert(runningPreview.text.includes('进行中'), 'running node text');
    assert.match(runningPreview.text, /12\/40 帧/);
    assert.ok(running.runningAnimation && running.runningAnimation !== 'none', `running animation: ${running.runningAnimation}`);
    assert(running.parallel, 'running task keeps the parallel group');
    assert.ok(running.parallel.branches.every(node => node.id !== 'organize'));
    const organize = running.nodes.find(node => node.id === 'organize');
    assert.equal(organize.state, 'pending', 'join waits for preview branch');
    await shot(page, 'preview');

    // 3) Structured backend workflow payload (Go projection shape) is consumed
    // directly instead of re-derived.
    await page.unroute(new RegExp('/api/tasks/preview-running-cover$'));
    await page.unroute(new RegExp('/api/tasks/preview-running-cover/preview/status$'));
    await page.unroute(new RegExp('/api/tasks/preview-running-cover/preview(\\?.*)?$'));
    await overrideTask(page, 'preview-running-poster', task => {
      task.workflow = {
        version: 1, kind: 'scrape', current: 'preview',
        nodes: [
          { id: 'identify', label: '识别影片', state: 'done', detail: '已识别番号 DEMO-083' },
          { id: 'metadata', label: '元数据抓取', state: 'running', detail: '2 个来源 · 1 完成', progress: { done: 1, total: 2, percent: 50 } },
          { id: 'images', label: '图片下载', state: 'running', group: 'media', detail: '封面已完成 · 剧照 2/6', progress: { done: 3, total: 7, percent: 43 } },
          { id: 'preview', label: '预览抽帧', state: 'running', group: 'media', detail: '抽帧中 6/40 帧', frames_done: 6, frames_total: 40, columns: 4 },
          { id: 'organize', label: '整理输出', state: 'pending' },
          { id: 'complete', label: '完成入库', state: 'pending' },
        ],
        groups: [{ id: 'media', label: '并行处理', nodes: ['images', 'preview'] }],
      };
    });
    await previewRoutes(page, 'preview-running-poster', {
      status: 'running', frames_done: 6, frames_total: 40, columns: 4, stage: 'extract', error: '',
    }, collage);
    await openTask(page, live.url, 'preview-running-poster');
    const structured = await workflowBoxes(page);
    assert.equal(structured.kind, 'scrape');
    assert.equal(structured.current, 'preview');
    const structuredPreview = structured.nodes.find(node => node.id === 'preview');
    assert.equal(structuredPreview.state, 'running');
    assert.match(structuredPreview.text, /6\/40 帧/);
    assert.match(structured.nodes.find(node => node.id === 'metadata').ariaLabel, /2 个来源/);
    assert.equal(structured.nodes.filter(node => node.state === 'running').length, 3);
    await shot(page, 'parallel');
    await page.locator('.workflow-node[data-node-id="images"]').focus();
    await page.keyboard.press('Tab');
    const focused = page.locator('.workflow-node[data-node-id="preview"]:focus-visible');
    assert(await focused.evaluate(el => getComputedStyle(el).outlineStyle !== 'none'));
    await page.keyboard.press('Enter');
    assert.equal(await focused.getAttribute('aria-controls'), await page.locator('.workflow-inspector').getAttribute('id'));
    await shot(page, 'inspector');

    // 4) Failed task: failure summary, expandable details and the existing retry
    // entry stay operable.
    await page.unroute(new RegExp('/api/tasks/preview-running-poster$'));
    await page.unroute(new RegExp('/api/tasks/preview-running-poster/preview/status$'));
    await page.unroute(new RegExp('/api/tasks/preview-running-poster/preview(\\?.*)?$'));
    await overrideTask(page, 'preview-images-failed', task => {
      task.image_retry_available = true;
      task.preview_gap = true;
      task.preview_status = 'missing';
    });
    let imageRetries = 0;
    const imageResponse = Promise.withResolvers();
    await page.route(/\/api\/tasks\/preview-images-failed\/images\/retry$/, route => {
      imageRetries += 1;
      return imageResponse.promise.then(() => route.fulfill({ status: 202, json: { status: 'queued' } }));
    });
    await openTask(page, live.url, 'preview-images-failed');
    const failed = await workflowBoxes(page);
    assert.equal(failed.current, 'images');
    const failedImages = failed.nodes.find(node => node.id === 'images');
    assert.equal(failedImages.state, 'failed');
    assert(failedImages.text.includes('失败'), 'failed node has text state');
    assert.match(failedImages.text, /封面下载失败/);
    assert.equal(failed.nodes.find(node => node.id === 'preview').state, 'skipped');
    await page.locator('.workflow-node[data-node-id="images"]').click();
    const inspector = page.locator('.workflow-inspector');
    await inspector.waitFor();
    assert.match(await inspector.innerText(), /封面下载失败：远程服务器返回 502/);
    assert.match(await inspector.innerText(), /剧照 1：剧照下载超时/);
    await shot(page, 'failed-skipped');
    await inspector.getByRole('button', { name: '重试失败图片' }).click();
    const busyImages = inspector.getByRole('button', { name: '正在重试图片…' });
    await busyImages.waitFor();
    assert(await busyImages.isDisabled());
    imageResponse.resolve();
    await busyImages.waitFor({ state: 'hidden' });
    assert.equal(imageRetries, 1, 'workflow inspector uses the existing image retry endpoint');
    assert.equal(await page.locator('.task-detail').getByRole('button', { name: '重试任务' }).count(), 1,
      'existing task retry entry stays available');
    await page.locator('.task-workflow').scrollIntoViewIfNeeded();


    // 5) Mobile: vertical flow, branches side by side, no horizontal overflow.
    await page.setViewportSize({ width: 390, height: 844 });
    await page.reload();
    await page.locator('.task-workflow').waitFor();
    await page.locator('.task-workflow').scrollIntoViewIfNeeded();
    const mobile = await workflowBoxes(page);
    assert.equal(mobile.trackDirection, 'column', 'mobile workflow flows vertically');
    const mobileOrder = ['identify', 'metadata', 'organize', 'complete'].map(id => mobile.nodes.find(node => node.id === id));
    for (let index = 1; index < mobileOrder.length; index += 1) {
      assert.ok(mobileOrder[index].y > mobileOrder[index - 1].y, `${mobileOrder[index].id} sits below ${mobileOrder[index - 1].id}`);
    }
    assert.equal(mobile.nodes.find(node => node.id === 'identify').x, mobile.nodes.find(node => node.id === 'complete').x);
    assert(mobile.parallel, 'mobile keeps the parallel group');
    assert.equal(mobile.parallel.groupLabel, '并行处理');
    assert.ok(mobile.parallel.branches[1].x > mobile.parallel.branches[0].x, 'mobile branches split side by side');
    assert.ok(Math.abs(mobile.parallel.branches[1].y - mobile.parallel.branches[0].y) <= 2, 'mobile branches align vertically');
    assert.equal(mobile.docOverflow <= 0, true, `mobile horizontal overflow ${mobile.docOverflow}`);

    await overrideTask(page, 'preview-running-cover', task => {
      task.workflow = { kind: 'scrape', current: 'identify', nodes: [
        { id: 'identify', label: '识别影片', state: 'running', detail: '正在识别影片' },
        { id: 'metadata', label: '元数据抓取', state: 'pending' },
        { id: 'images', label: '图片下载', state: 'pending', group: 'media' },
        { id: 'preview', label: '预览抽帧', state: 'pending', group: 'media' },
        { id: 'organize', label: '整理输出', state: 'pending' },
        { id: 'complete', label: '完成入库', state: 'pending' },
      ] };
    });
    await openTask(page, live.url, 'preview-running-cover');
    await page.locator('.task-workflow[data-workflow-current="identify"]').waitFor();
    await shot(page, 'identify');

    // A retryable non-image failure uses the task retry action, not the image endpoint.
    await overrideTask(page, 'preview-images-failed', task => {
      task.status = 'failed';
      task.workflow = { kind: 'scrape', current: 'metadata', nodes: [
        { id: 'metadata', label: '元数据抓取', state: 'failed', retryable: true, error: '来源超时' },
      ] };
    });
    const retryResponse = Promise.withResolvers();
    await page.route('**/api/tasks/retry-batch', route => retryResponse.promise.then(() =>
      route.fulfill({ json: { tasks: [], errors: [] } })));
    // Start a fresh detail query rather than reusing the cached image failure.
    await page.goto(`${live.url}/next#/task/preview-images-failed`);
    await page.reload();
    await page.locator('.workflow-node[data-node-id="metadata"][data-state="failed"]').click();
    const retryRequest = page.waitForRequest('**/api/tasks/retry-batch');
    await inspector.getByRole('button', { name: '重试任务' }).click();
    assert.deepEqual((await retryRequest).postDataJSON(), { ids: ['preview-images-failed'] });
    assert(await inspector.getByRole('button', { name: '正在提交重试…' }).isDisabled());
    retryResponse.resolve();
    await inspector.getByRole('button', { name: '重试任务' }).waitFor();
    await inspector.getByRole('button', { name: '收起' }).click();
    assert.equal(await page.locator('.workflow-node:focus').getAttribute('data-node-id'), 'metadata');

    // Reduced motion disables the running spin.
    const reduced = await browser.newPage({ viewport: { width: 1440, height: 900 }, reducedMotion: 'reduce' });
    await reduced.context().addCookies(await page.context().cookies());
    await overrideTask(reduced, 'preview-running-poster', task => {
      task.workflow = {
        version: 1, kind: 'scrape', current: 'preview',
        nodes: [
          { id: 'preview', label: '预览抽帧', state: 'running', detail: '抽帧中 6/40 帧' },
          { id: 'complete', label: '完成入库', state: 'pending' },
        ],
      };
    });
    await previewRoutes(reduced, 'preview-running-poster', {
      status: 'running', frames_done: 6, frames_total: 40, columns: 4, stage: 'extract', error: '',
    }, collage);
    await reduced.goto(`${live.url}/next#/task/preview-running-poster`);
    await reduced.locator('.task-workflow').waitFor();
    const reducedAnimation = await reduced.evaluate(() => {
      const node = document.querySelector('.workflow-node.is-running');
      const icon = node.querySelector('.workflow-node-icon');
      return { node: getComputedStyle(node).animationName, icon: getComputedStyle(icon).animationName };
    });
    assert.equal(reducedAnimation.node, 'none', 'reduced motion stops node pulse');
    assert.equal(reducedAnimation.icon, 'none', 'reduced motion stops icon spin');
    await reduced.close();

    // 6) Scan detail has no film workflow graph.
    await page.setViewportSize({ width: 1440, height: 900 });
    await page.goto(`${live.url}/next#/task/preview-scan`);
    await page.locator('.task-detail').waitFor();
    assert.equal(await page.locator('.task-workflow').count(), 0, 'scan detail has no film workflow');

    assert.deepEqual(errors, [], `page errors: ${errors.join('; ')}`);
    console.log('task workflow browser checks passed');
  } finally {
    await browser.close();
    live.stop();
  }
})().catch(error => { console.error(error); process.exitCode = 1; });
