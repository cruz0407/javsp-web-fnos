#!/usr/bin/env node
/* 309 · WCAG contrast audit for the three visual styles.
 * Computes relative luminance per WCAG 2.x from the token hex values used in
 * each style's style.css and writes contrast-audit.json.
 * Text pairs must be >= 4.5:1 (Apple Design Skill web-build.md uses 4.5:1 for
 * all text, stricter than Apple's 3:1 floor for large/bold text).
 * UI control boundaries are reported against 3:1 (WCAG 1.4.11) as informational.
 */
const fs = require('node:fs');
const path = require('node:path');

function rgb(hex) {
  const h = hex.replace('#', '');
  const full = h.length === 3 ? h.split('').map((c) => c + c).join('') : h;
  return [0, 2, 4].map((i) => parseInt(full.slice(i, i + 2), 16));
}
function lum(hex) {
  const [r, g, b] = rgb(hex).map((v) => {
    const c = v / 255;
    return c <= 0.03928 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4;
  });
  return 0.2126 * r + 0.7152 * g + 0.0722 * b;
}
function ratio(a, b) {
  const la = lum(a), lb = lum(b);
  const hi = Math.max(la, lb), lo = Math.min(la, lb);
  return (hi + 0.05) / (lo + 0.05);
}

const text = (name, fg, bg, note = '') => ({ name, fg, bg, kind: 'text', note });
const ui = (name, fg, bg, note = '') => ({ name, fg, bg, kind: 'ui-boundary', note });

const SCHEMES = [
  {
    style: 'lumen',
    scheme: 'light',
    pairs: [
      text('ink / canvas', '#0f172a', '#eef2fb'),
      text('ink / surface', '#0f172a', '#ffffff'),
      text('label-2 / canvas', '#47536b', '#eef2fb'),
      text('label-2 / surface', '#47536b', '#ffffff'),
      text('label-3 (captions) / surface', '#5f6b82', '#ffffff'),
      text('label-3 / canvas', '#5f6b82', '#eef2fb'),
      text('accent text / surface', '#005ec4', '#ffffff', 'links, search submit'),
      text('accent text / canvas', '#005ec4', '#eef2fb'),
      text('on-accent / accent-fill', '#ffffff', '#0066d6', 'primary button'),
      text('selected-ink / selected', '#004c9f', '#e3edff', 'current nav / table'),
      text('chip ink / chip bg', '#33405a', '#eef3fb'),
      text('notice ink / notice bg', '#7a4d00', '#fff6e5'),
      text('success / surface', '#0f7a3d', '#ffffff'),
      text('warn / surface', '#8a5a00', '#ffffff'),
      text('danger / surface', '#c0261c', '#ffffff'),
      ui('control border / surface', '#7486a4', '#ffffff'),
      ui('control border / canvas', '#7486a4', '#eef2fb'),
      text('focus ring / surface', '#0a66d8', '#ffffff', 'focus indicator 3:1+'),
    ],
  },
  {
    style: 'lumen',
    scheme: 'dark (prefers-color-scheme)',
    pairs: [
      text('ink / canvas', '#f2f5fb', '#0b1018'),
      text('ink / surface', '#f2f5fb', '#121926'),
      text('label-2 / canvas', '#b3bfd2', '#0b1018'),
      text('label-2 / surface', '#b3bfd2', '#121926'),
      text('label-3 / surface', '#8d9ab0', '#121926'),
      text('accent text / surface', '#6fb2ff', '#121926'),
      text('on-accent / accent-fill', '#06121f', '#6fb2ff'),
      text('selected-ink / selected', '#a8d0ff', '#1b2c47'),
      text('chip ink / chip bg', '#c3cede', '#1a2333'),
      text('notice ink / notice bg', '#f0c987', '#33291a'),
      ui('control border / surface', '#5c6b82', '#121926'),
    ],
  },
  {
    style: 'clay',
    scheme: 'light',
    pairs: [
      text('ink / canvas', '#2b2117', '#f4eee2'),
      text('ink / surface', '#2b2117', '#fffdf8'),
      text('label-2 / canvas', '#5c4d3b', '#f4eee2'),
      text('label-2 / surface', '#5c4d3b', '#fffdf8'),
      text('label-3 / surface', '#7a6a55', '#fffdf8'),
      text('label-3 / canvas', '#7a6a55', '#f4eee2'),
      text('accent text / surface', '#3f5c1f', '#fffdf8'),
      text('accent text / canvas', '#3f5c1f', '#f4eee2'),
      text('on-accent / accent-fill', '#fffdf8', '#476a22'),
      text('selected-ink / selected', '#334d17', '#e6eed6'),
      text('chip ink / chip bg', '#4a3c2c', '#f5eedf'),
      text('notice ink / notice bg', '#7c4a0e', '#fdf2df'),
      text('success / surface', '#3c6b2e', '#fffdf8'),
      text('warn / surface', '#9a4f18', '#fffdf8'),
      text('danger / surface', '#a03224', '#fffdf8'),
      ui('control border / surface', '#9a876a', '#fffdf8'),
      ui('control border / canvas', '#9a876a', '#f4eee2'),
      text('focus ring / surface', '#2f6a2f', '#fffdf8'),
    ],
  },
  {
    style: 'clay',
    scheme: 'dark (prefers-color-scheme)',
    pairs: [
      text('ink / canvas', '#f3ecdd', '#1c1913'),
      text('ink / surface', '#f3ecdd', '#26221a'),
      text('label-2 / canvas', '#cbbda5', '#1c1913'),
      text('label-2 / surface', '#cbbda5', '#26221a'),
      text('label-3 / surface', '#a99a80', '#26221a'),
      text('accent text / surface', '#cfe39a', '#26221a'),
      text('on-accent / accent-fill', '#141a0b', '#b4cf77'),
      text('selected-ink / selected', '#dbe9b6', '#384024'),
      text('chip ink / chip bg', '#d8cbb4', '#332d21'),
      text('notice ink / notice bg', '#f0c98d', '#352a1c'),
      ui('control border / surface', '#7a6f5c', '#26221a'),
    ],
  },
  {
    style: 'brass',
    scheme: 'dark (single appearance)',
    pairs: [
      text('ink / canvas', '#ece2d3', '#1c1714'),
      text('ink / surface', '#ece2d3', '#251e19'),
      text('label-2 / surface', '#c4b49c', '#251e19'),
      text('label-2 / canvas', '#c4b49c', '#1c1714'),
      text('label-3 / surface', '#a3947e', '#251e19'),
      text('label-3 / rail', '#a3947e', '#17120f'),
      text('accent text / surface', '#d5b56c', '#251e19'),
      text('accent text / canvas', '#d5b56c', '#1c1714'),
      text('on-accent / accent-fill', '#1c1714', '#c9a962', 'primary button'),
      text('selected-ink / selected', '#e2c27c', '#3a2c1e'),
      text('chip ink / chip bg', '#d5c2a4', '#2e2620'),
      text('notice ink / notice bg', '#f0b9a8', '#33231c'),
      text('success / surface', '#a9c487', '#251e19'),
      text('warn / surface', '#e0ad5a', '#251e19'),
      text('danger / surface', '#e89898', '#251e19'),
      ui('control border / surface', '#8c7a62', '#251e19'),
      ui('control border / canvas', '#8c7a62', '#1c1714'),
      text('focus ring / surface', '#f0d38a', '#251e19'),
    ],
  },
];

const failures = [];
const report = SCHEMES.map((s) => {
  const results = s.pairs.map((p) => {
    const r = ratio(p.fg, p.bg);
    const threshold = p.kind === 'text' ? 4.5 : 3.0;
    const pass = p.kind === 'text' ? r >= 4.5 : r >= threshold;
    if (!pass) failures.push({ style: s.style, scheme: s.scheme, name: p.name, ratio: +r.toFixed(2), threshold });
    return { ...p, ratio: +r.toFixed(2), threshold, pass };
  });
  return { style: s.style, scheme: s.scheme, results };
});

const out = path.join(__dirname, 'contrast-audit.json');
fs.writeFileSync(out, JSON.stringify(report, null, 2));
for (const s of report) {
  console.log(`\n${s.style} — ${s.scheme}`);
  for (const r of s.results) {
    console.log(`  ${r.pass ? 'ok  ' : 'FAIL'} ${r.ratio.toFixed(2).padStart(5)}  ${r.kind === 'text' ? 'T' : 'U'}  ${r.name}`);
  }
}
if (failures.length) {
  console.error('\nCONTRAST FAILURES:', JSON.stringify(failures, null, 2));
  process.exit(1);
}
console.log('\nall contrast checks passed →', out);
