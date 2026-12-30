#!/usr/bin/env node
/* 309 · UI visual-style screenshot + audit runner.
 *
 * Usage: node screenshot.cjs [style ...] [--widths 1440,768,390] [--views library,film,work,settings]
 * Env:
 *   PLAYWRIGHT_MODULE  path/package of the playwright module
 *                      (defaults to the sibling no-underline worktree node_modules).
 *   PLAYWRIGHT_BROWSERS_PATH  optional; defaults to the machine's ms-playwright cache.
 *
 * Opens local file:// pages only; never touches a service or the network.
 * Captures per style/view/width: shots/<view>-<width>.png (1440×900, 768×1024, 390×844).
 * Extra preference captures per style: shots/library-dark-1440.png (colorScheme dark),
 *   shots/library-contrast-1440.png (contrast: more). Both with reducedMotion reduce.
 * Also screenshots overview.html (full page) once all styles have shots.
 */
const fs = require('node:fs');
const path = require('node:path');
const { pathToFileURL } = require('node:url');

const root = __dirname;
const playwrightModule =
  process.env.PLAYWRIGHT_MODULE ||
  'C:/Users/CRUZ/orca/workspaces/javsp-web-fnos/no-underline/frontend/node_modules/playwright';
const { chromium } = require(playwrightModule);

const argv = process.argv.slice(2);
const dirs = [];
let widths = [1440, 768, 390];
let views = ['library', 'film', 'work', 'settings'];
let skipOverview = false;
for (let i = 0; i < argv.length; i++) {
  const a = argv[i];
  if (a === '--widths') widths = argv[++i].split(',').map(Number);
  else if (a === '--views') views = argv[++i].split(',');
  else if (a === '--no-overview') skipOverview = true;
  else dirs.push(a);
}
if (!dirs.length) dirs.push('lumen', 'clay', 'brass');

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
    const broken = [...document.images]
      .filter((img) => !img.complete || img.naturalWidth === 0)
      .map((img) => img.getAttribute('src'));
    const clipped = [];
    for (const el of document.querySelectorAll('h1,h2,h3,h4,p,span,strong,em,dt,dd,a,button,label,li')) {
      const hasText = [...el.childNodes].some((n) => n.nodeType === 3 && n.textContent.trim());
      if (!hasText) continue;
      const r = el.getBoundingClientRect();
      if (r.width <= 0 || r.height <= 0) continue;
      const cs = getComputedStyle(el);
      if (cs.visibility === 'hidden' || cs.display === 'none' || cs.opacity === '0') continue;
      if (el.closest('.sprite')) continue;
      if (el.scrollWidth > el.clientWidth + 1 && cs.overflowX === 'visible' && cs.textOverflow !== 'ellipsis' && cs.whiteSpace !== 'nowrap') {
        clipped.push({ tag: el.tagName, cls: String(el.className).slice(0, 40), text: el.textContent.trim().slice(0, 36), scroll: el.scrollWidth, client: el.clientWidth });
      }
    }
    // 306 invariant: no underline/pseudo-bar/inset underline on current nav, category or tab items.
    const underline = [];
    for (const el of document.querySelectorAll('a[aria-current="page"], a.current, button[aria-pressed="true"], button[aria-current="page"]')) {
      const r = el.getBoundingClientRect();
      if (r.width <= 0 || r.height <= 0) continue;
      const cs = getComputedStyle(el);
      if (String(cs.textDecorationLine).includes('underline')) underline.push({ cls: el.className, kind: 'underline' });
      for (const pseudo of ['::before', '::after']) {
        const ps = getComputedStyle(el, pseudo);
        if (ps.content && ps.content !== 'none' && ps.content !== 'normal' && ps.width !== '0px' && ps.height !== '0px') {
          underline.push({ cls: el.className, kind: pseudo });
        }
      }
      // 306 removed an inset BOTTOM bar (box-shadow: inset 0 -2px var(--accent)); an inset ring/glow is not a bar.
      const bar = /inset\s+0(?:px)?\s+-\d/.test(cs.boxShadow) && !/inset\s+0(?:px)?\s+0(?:px)?\s+0(?:px)?\s+\d/.test(cs.boxShadow);
      if (bar) underline.push({ cls: el.className, kind: 'inset-bottom-bar' });
    }
    const smallTouch = [...document.querySelectorAll('a,button,label.privacy-toggle,a.logout')].filter((el) => {
      if (el.classList.contains('skip')) return false;
      const r = el.getBoundingClientRect();
      const cs = getComputedStyle(el);
      return r.width > 0 && r.height > 0 && cs.visibility !== 'hidden' && cs.display !== 'none' && r.height < 30;
    }).length;
    const q = (sel) => document.querySelector(sel);
    const cs = (sel, prop) => (q(sel) ? getComputedStyle(q(sel))[prop] : null);
    const sidebar = q('.sidebar');
    return {
      title: document.title,
      viewport: { w: innerWidth, h: innerHeight },
      doc: { scrollWidth: doc.scrollWidth, clientWidth: doc.clientWidth, scrollHeight: doc.scrollHeight },
      brokenImages: broken,
      clipped: clipped.slice(0, 10),
      clippedCount: clipped.length,
      currentUnderline: underline,
      smallInteractiveCount: smallTouch,
      signature: {
        bodyBg: getComputedStyle(body).backgroundColor,
        canvasBg: getComputedStyle(doc).backgroundColor,
        uiFont: cs('body', 'fontFamily'),
        h1Font: cs('h1', 'fontFamily'),
        h1Size: cs('h1', 'fontSize'),
        h1Weight: cs('h1', 'fontWeight'),
        posterRadius: cs('.poster-artwork', 'borderRadius'),
        posterShadow: cs('.poster-artwork', 'boxShadow'),
        panelRadius: cs('.panel', 'borderRadius'),
        panelShadow: cs('.panel', 'boxShadow'),
        sidebarBg: cs('.sidebar', 'backgroundImage') !== 'none' ? cs('.sidebar', 'backgroundImage') : cs('.sidebar', 'backgroundColor'),
        sidebarBackdrop: sidebar ? getComputedStyle(sidebar).backdropFilter || getComputedStyle(sidebar).webkitBackdropFilter : null,
        primaryBg: cs('.button.primary', 'backgroundImage') !== 'none' ? cs('.button.primary', 'backgroundImage') : cs('.button.primary', 'backgroundColor'),
        primaryRadius: cs('.button.primary', 'borderRadius'),
        chipRadius: cs('.chip', 'borderRadius'),
        chipFont: cs('.chip', 'fontFamily'),
        tabCurrentBg: cs('nav.library-categories .button[aria-current="page"], nav.workspace-tabs .button[aria-current="page"]', 'backgroundColor'),
        tabCurrentColor: cs('nav.library-categories .button[aria-current="page"], nav.workspace-tabs .button[aria-current="page"]', 'color'),
        selectedNavBg: cs('.sidebar nav a.current', 'backgroundColor'),
        selectedNavColor: cs('.sidebar nav a.current', 'color'),
      },
    };
  });
}

async function capture(browser, { file, out, viewport, media = {}, label }) {
  const context = await browser.newContext({ viewport, deviceScaleFactor: 1, reducedMotion: 'reduce', ...media });
  const page = await context.newPage();
  const errors = [];
  page.on('console', (m) => { if (m.type() === 'error') errors.push(m.text()); });
  page.on('pageerror', (e) => errors.push(String(e)));
  page.on('requestfailed', (r) => errors.push('REQUEST_FAILED ' + r.url()));
  await page.goto(pathToFileURL(file).href, { waitUntil: 'load' });
  await page.evaluate(async () => {
    await document.fonts.ready;
    await Promise.all([...document.images].map((img) => (img.complete ? Promise.resolve() : new Promise((res) => { img.onload = res; img.onerror = res; }))));
  });
  await page.waitForTimeout(140);
  const result = await audit(page);
  await page.screenshot({ path: out, fullPage: false });
  await context.close();
  const flags = [];
  if (result.doc.scrollWidth > viewport.width) flags.push('HSCROLL(' + result.doc.scrollWidth + ')');
  if (result.brokenImages.length) flags.push('BROKEN_IMG');
  if (result.clippedCount) flags.push('CLIPPED(' + result.clippedCount + ')');
  if (result.currentUnderline.length) flags.push('CURRENT_DECOR(' + result.currentUnderline.length + ')');
  if (errors.length) flags.push('ERRORS(' + errors.length + ')');
  console.log(`${label} -> ${path.relative(root, out).replaceAll('\\', '/')} ${viewport.width}x${viewport.height} ${flags.length ? '!! ' + flags.join(' ') : 'ok'}`);
  if (result.clippedCount) console.log('   clipped:', JSON.stringify(result.clipped.slice(0, 4)));
  if (result.currentUnderline.length) console.log('   current decoration:', JSON.stringify(result.currentUnderline.slice(0, 4)));
  if (errors.length) console.log('   errors:', errors.slice(0, 4));
  return { ...result, errors, flags };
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
        const out = path.join(outDir, `${view}-${width}.png`);
        const res = await capture(browser, { file, out, viewport: vp, label: `${dir}/${view}-${width}` });
        report.push({ dir, view, width, height: vp.height, mode: 'default', file: path.relative(root, out).replaceAll('\\', '/'), ...res });
      }
    }
    // extra captures: dark system preference + increased contrast (library page only)
    const lib = path.join(root, dir, 'library.html');
    if (fs.existsSync(lib)) {
      const outDark = path.join(outDir, 'library-dark-1440.png');
      const dark = await capture(browser, { file: lib, out: outDark, viewport: VIEWPORTS[1440], media: { colorScheme: 'dark' }, label: `${dir}/library-dark-1440` });
      report.push({ dir, view: 'library', width: 1440, height: 900, mode: 'colorScheme=dark', file: path.relative(root, outDark).replaceAll('\\', '/'), ...dark });
      const outMore = path.join(outDir, 'library-contrast-1440.png');
      const more = await capture(browser, { file: lib, out: outMore, viewport: VIEWPORTS[1440], media: { contrast: 'more' }, label: `${dir}/library-contrast-1440` });
      report.push({ dir, view: 'library', width: 1440, height: 900, mode: 'contrast=more', file: path.relative(root, outMore).replaceAll('\\', '/'), ...more });
    }
  }
  // Overview board (full page) when available
  const ov = path.join(root, 'overview.html');
  if (!skipOverview && fs.existsSync(ov) && dirs.length === 3) {
    const context = await browser.newContext({ viewport: { width: 1440, height: 900 }, deviceScaleFactor: 1, reducedMotion: 'reduce' });
    const page = await context.newPage();
    const errors = [];
    page.on('console', (m) => { if (m.type() === 'error') errors.push(m.text()); });
    page.on('requestfailed', (r) => errors.push('REQUEST_FAILED ' + r.url()));
    await page.goto(pathToFileURL(ov).href, { waitUntil: 'load' });
    await page.evaluate(async () => {
      await document.fonts.ready;
      await Promise.all([...document.images].map((img) => (img.complete ? Promise.resolve() : new Promise((res) => { img.onload = res; img.onerror = res; }))));
    });
    await page.waitForTimeout(150);
    const result = await audit(page);
    const png = path.join(root, 'overview-1440.png');
    await page.screenshot({ path: png, fullPage: true });
    report.push({ dir: 'overview', view: 'overview', width: 1440, height: result.doc.scrollHeight, mode: 'fullPage', file: 'overview-1440.png', ...result, errors, flags: errors.length ? ['ERRORS'] : [] });
    console.log('overview-1440 ->', path.relative(root, png).replaceAll('\\', '/'), result.doc.scrollWidth > 1440 ? '!! HSCROLL' : 'ok', errors.length ? '!! ERRORS' : '');
    await context.close();
  }
  await browser.close();
  fs.writeFileSync(path.join(root, 'shots-audit.json'), JSON.stringify(report, null, 2));
  const bad = report.filter((r) => r.flags && r.flags.length);
  console.log(`audit written to shots-audit.json (${report.length} captures, ${bad.length} flagged)`);
})().catch((err) => { console.error(err); process.exit(1); });
