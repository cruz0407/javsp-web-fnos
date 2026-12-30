#!/usr/bin/env node
/* 307 UI directions screenshot + layout audit.
 * Usage:
 *   node screenshot.cjs [direction ...] [--widths 1440,768,390] [--views library,film,work,settings]
 * Env:
 *   PLAYWRIGHT_MODULE  absolute path (or package name) of the playwright module.
 *   PLAYWRIGHT_BROWSERS_PATH  optional browser path (defaults to the machine's ms-playwright cache).
 * Serves nothing: pages are opened from file:// and never touch a network service.
 */
const fs = require('node:fs');
const path = require('node:path');
const { pathToFileURL } = require('node:url');

const root = __dirname;
const playwrightModule = process.env.PLAYWRIGHT_MODULE
  || 'C:/Users/CRUZ/orca/workspaces/javsp-web-fnos/no-underline/frontend/node_modules/playwright';
const { chromium } = require(playwrightModule);

const argv = process.argv.slice(2);
const dirs = [];
let widths = [1440, 768, 390];
let views = ['library', 'film', 'work', 'settings'];
for (let i = 0; i < argv.length; i++) {
  const a = argv[i];
  if (a === '--widths') widths = argv[++i].split(',').map(Number);
  else if (a === '--views') views = argv[++i].split(',');
  else dirs.push(a);
}
if (!dirs.length) dirs.push('cinema', 'console', 'catalog');

const VIEWPORTS = {
  1440: { width: 1440, height: 900 },
  768: { width: 768, height: 1024 },
  390: { width: 390, height: 844 },
};

const FILES = { library: 'library.html', film: 'film.html', work: 'work.html', settings: 'settings.html' };

async function audit(page) {
  return page.evaluate(() => {
    const doc = document.documentElement;
    const body = document.body;
    const imgs = [...document.images];
    const broken = imgs.filter(img => !img.complete || img.naturalWidth === 0).map(img => img.getAttribute('src'));
    // Visible text leaves that overflow their own box without an ellipsis/clip contract.
    const clipped = [];
    for (const el of document.querySelectorAll('h1,h2,h3,h4,p,span,strong,em,dt,dd,a,button,label,li')) {
      if (!el.childNodes.length) continue;
      const hasText = [...el.childNodes].some(n => n.nodeType === 3 && n.textContent.trim());
      if (!hasText) continue;
      const r = el.getBoundingClientRect();
      if (r.width <= 0 || r.height <= 0) continue;
      const cs = getComputedStyle(el);
      if (cs.visibility === 'hidden' || cs.display === 'none' || cs.opacity === '0') continue;
      if (el.closest('.sprite')) continue;
      const scroll = el.scrollWidth;
      const client = el.clientWidth;
      if (scroll > client + 1 && cs.overflowX === 'visible' && cs.textOverflow !== 'ellipsis' && cs.whiteSpace !== 'nowrap') {
        clipped.push({ tag: el.tagName, cls: el.className, text: el.textContent.trim().slice(0, 40), scroll, client });
      }
    }
    const smallTouch = [...document.querySelectorAll('a,button,summary')].filter(el => {
      const r = el.getBoundingClientRect();
      const cs = getComputedStyle(el);
      return r.width > 0 && r.height > 0 && cs.visibility !== 'hidden' && r.height < 30;
    }).length;
    return {
      title: document.title,
      viewport: { w: innerWidth, h: innerHeight },
      doc: { scrollWidth: doc.scrollWidth, clientWidth: doc.clientWidth, scrollHeight: doc.scrollHeight },
      bodyScrollWidth: body.scrollWidth,
      brokenImages: broken,
      clipped: clipped.slice(0, 12),
      clippedCount: clipped.length,
      smallInteractiveCount: smallTouch,
      fonts: { body: getComputedStyle(body).fontFamily, h1: document.querySelector('h1') ? getComputedStyle(document.querySelector('h1')).fontFamily : null },
      h1Size: document.querySelector('h1') ? getComputedStyle(document.querySelector('h1')).fontSize : null,
    };
  });
}

(async () => {
  const browser = await chromium.launch({ headless: true });
  const report = [];
  for (const dir of dirs) {
    const outDir = path.join(root, dir, 'shots');
    fs.mkdirSync(outDir, { recursive: true });
    for (const view of views) {
      const file = path.join(root, dir, FILES[view]);
      if (!fs.existsSync(file)) { console.log('SKIP missing', file); continue; }
      for (const width of widths) {
        const vp = VIEWPORTS[width] || { width, height: 900 };
        const context = await browser.newContext({ viewport: vp, deviceScaleFactor: 1, reducedMotion: 'reduce' });
        const page = await context.newPage();
        const errors = [];
        page.on('console', msg => { if (msg.type() === 'error') errors.push(msg.text()); });
        page.on('pageerror', err => errors.push(String(err)));
        page.on('requestfailed', req => errors.push('REQUEST_FAILED ' + req.url()));
        await page.goto(pathToFileURL(file).href, { waitUntil: 'load' });
        await page.evaluate(async () => {
          await document.fonts.ready;
          await Promise.all([...document.images].map(img => img.complete ? Promise.resolve() : new Promise(res => { img.onload = res; img.onerror = res; })));
        });
        await page.waitForTimeout(120);
        const auditResult = await audit(page);
        const png = path.join(outDir, `${view}-${width}.png`);
        await page.screenshot({ path: png, fullPage: false });
        const item = { dir, view, width, height: vp.height, file: path.relative(root, png).replaceAll('\\', '/'), errors, ...auditResult };
        report.push(item);
        const flag = [];
        if (auditResult.doc.scrollWidth > vp.width) flag.push('HSCROLL(' + auditResult.doc.scrollWidth + ')');
        if (auditResult.brokenImages.length) flag.push('BROKEN_IMG');
        if (auditResult.clippedCount) flag.push('CLIPPED(' + auditResult.clippedCount + ')');
        if (errors.length) flag.push('ERRORS(' + errors.length + ')');
        console.log(`${dir}/${view}-${width} ${vp.width}x${vp.height} -> ${item.file} ${flag.length ? '!! ' + flag.join(' ') : 'ok'}`);
        if (auditResult.clippedCount) console.log('   clipped:', JSON.stringify(auditResult.clipped.slice(0, 4)));
        if (errors.length) console.log('   errors:', errors.slice(0, 4));
        await context.close();
      }
    }
  }
  // Overview board (1440 only)
  if (fs.existsSync(path.join(root, 'overview.html'))) {
    const context = await browser.newContext({ viewport: { width: 1440, height: 900 }, deviceScaleFactor: 1, reducedMotion: 'reduce' });
    const page = await context.newPage();
    const errors = [];
    page.on('console', msg => { if (msg.type() === 'error') errors.push(msg.text()); });
    page.on('requestfailed', req => errors.push('REQUEST_FAILED ' + req.url()));
    await page.goto(pathToFileURL(path.join(root, 'overview.html')).href, { waitUntil: 'load' });
    await page.evaluate(async () => {
      await document.fonts.ready;
      await Promise.all([...document.images].map(img => img.complete ? Promise.resolve() : new Promise(res => { img.onload = res; img.onerror = res; })));
    });
    const auditResult = await audit(page);
    const png = path.join(root, 'overview-1440.png');
    await page.screenshot({ path: png, fullPage: false });
    report.push({ dir: 'overview', view: 'overview', width: 1440, height: 900, file: 'overview-1440.png', errors, ...auditResult });
    console.log('overview-1440 -> overview-1440.png ' + (auditResult.doc.scrollWidth > 1440 ? '!! HSCROLL' : 'ok') + (errors.length ? ' !! ERRORS ' + errors.length : ''));
    await context.close();
  }
  await browser.close();
  fs.writeFileSync(path.join(root, 'shots-audit.json'), JSON.stringify(report, null, 2));
  console.log('audit written to shots-audit.json (' + report.length + ' captures)');
})().catch(err => { console.error(err); process.exit(1); });
