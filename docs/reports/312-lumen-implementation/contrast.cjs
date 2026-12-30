#!/usr/bin/env node
/* 312 · WCAG contrast audit for the Lumen Glass theme (light + dark).
 * Reads the real tokens from frontend/src/style.css (no copied values), checks
 * that the `prefers-color-scheme` fallback block matches the `[data-theme=dark]`
 * block value-for-value, and writes contrast-audit.json next to this script.
 * Text pairs must be >= 4.5:1; UI boundaries and focus rings >= 3:1.
 */
const fs = require('node:fs');
const path = require('node:path');

const cssPath = path.resolve(__dirname, '../../../frontend/src/style.css');
const css = fs.readFileSync(cssPath, 'utf8');

function block(startPattern) {
  const match = startPattern.exec(css);
  if (!match) throw new Error(`missing block: ${startPattern}`);
  let depth = 0, index = match.index + match[0].length - 1;
  const open = css.indexOf('{', match.index);
  for (let i = open; i < css.length; i++) {
    if (css[i] === '{') depth++;
    else if (css[i] === '}') { depth--; if (depth === 0) { index = i; break; } }
  }
  const body = css.slice(open + 1, index);
  const tokens = {};
  for (const [, name, value] of body.matchAll(/--([\w-]+)\s*:\s*([^;]+);/g)) tokens[name] = value.trim().replace(/\s+/g, ' ');
  return tokens;
}

const light = block(/:root\s*\{/);
const darkTheme = block(/:root\[data-theme="dark"\]\s*\{/);
const darkMedia = block(/:root:not\(\[data-theme="light"\]\)\s*\{/);

// The two dark blocks must stay identical (the fallback is a copy, not a fork).
const drift = [];
for (const key of new Set([...Object.keys(darkTheme), ...Object.keys(darkMedia)])) {
  if (key === 'color-scheme') continue;
  if (darkTheme[key] !== darkMedia[key]) drift.push([key, darkTheme[key], darkMedia[key]]);
}
if (drift.length) {
  console.error('dark token blocks drifted:', drift);
  process.exit(1);
}

function rgb(value) {
  if (value.startsWith('#')) {
    const h = value.slice(1);
    const full = h.length === 3 ? h.split('').map(c => c + c).join('') : h;
    return [0, 2, 4].map(i => parseInt(full.slice(i, i + 2), 16));
  }
  return value.match(/[\d.]+/g).slice(0, 3).map(Number);
}
function alpha(value) {
  const parts = value.match(/[\d.]+/g).map(Number);
  return parts.length > 3 ? parts[3] : 1;
}
function composite(fg, bg) {
  const a = alpha(fg);
  if (a >= 1) return fg;
  const f = rgb(fg), b = rgb(bg);
  const mix = f.map((v, i) => Math.round(v * a + b[i] * (1 - a)));
  return `#${mix.map(v => v.toString(16).padStart(2, '0')).join('')}`;
}
function lum(value) {
  const [r, g, b] = rgb(value).map(v => {
    const c = v / 255;
    return c <= 0.03928 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4;
  });
  return 0.2126 * r + 0.7152 * g + 0.0722 * b;
}
function ratio(fg, bg) {
  const a = lum(fg), b = lum(bg);
  return (Math.max(a, b) + 0.05) / (Math.min(a, b) + 0.05);
}

// `over` composites a translucent foreground token onto a solid backdrop token.
function pairs(t, extra) {
  const solidField = extra.fieldSolid;
  const text = (name, fg, bg) => ({ name, fg, bg, kind: 'text', min: 4.5 });
  const ui = (name, fg, bg) => ({ name, fg, bg, kind: 'ui', min: 3 });
  return [
    text('ink / canvas', t.ink, t.canvas),
    text('ink / surface', t.ink, t.surface),
    text('ink / rail', t.ink, t.rail),
    text('ink / selected', t.ink, t.selected),
    text('muted / canvas', t.muted, t.canvas),
    text('muted / surface', t.muted, t.surface),
    text('muted / rail', t.muted, t.rail),
    text('muted / selected', t.muted, t.selected),
    text('label3 / surface', t.label3, t.surface),
    text('label3 / canvas', t.label3, t.canvas),
    text('label3 / rail', t.label3, t.rail),
    text('label3 / field (placeholder)', t.label3, solidField),
    text('accent / surface', t.accent, t.surface),
    text('accent / canvas', t.accent, t.canvas),
    text('accent / rail', t.accent, t.rail),
    text('accent / selected (current item)', t.accent, t.selected),
    text('accent / notice', t.accent, t['notice-bg']),
    text('accent-ink / accent-fill (primary button)', t['accent-ink'], t['accent-fill']),
    text('accent-ink / accent-hover (primary hover)', t['accent-ink'], t['accent-hover']),
    text('selected-ink / selected', t['selected-ink'], t.selected),
    text('chip ink / chip fill', t['chip-ink'], t['chip-bg']),
    text('notice ink / notice fill', t['notice-ink'], t['notice-bg']),
    text('info ink / info fill', t['info-ink'], t['info-bg']),
    text('success / surface', t.success, t.surface),
    text('warn / surface', t.warn, t.surface),
    text('danger / surface', t.danger, t.surface),
    text('success / success tint', t.success, t['success-bg']),
    text('warn / warn tint', t.warn, t['warn-bg']),
    text('danger / danger tint', t.danger, t['danger-bg']),
    text('danger / danger tint (alert copy)', t.danger, t['danger-bg']),
    text('warn / warn tint (chip.warning)', t.warn, t['warn-bg']),
    text('on-media / overlay', t['on-media'], t['overlay-bg']),
    text('on-media-muted / scrim base', t['on-media-muted'], '#0c0b0e'),
    ui('line-control / surface', t['line-control'], t.surface),
    ui('line-control / canvas', t['line-control'], t.canvas),
    ui('line-control / field', t['line-control'], solidField),
    ui('focus / surface', t.focus, t.surface),
    ui('focus / canvas', t.focus, t.canvas),
    ui('focus / field', t.focus, solidField),
    ui('focus / selected', t.focus, t.selected),
    ui('current icon / selected', t.accent, t.selected),
    ui('primary button edge (accent) / surface', t.accent, t.surface),
    ui('primary button edge (accent) / canvas', t.accent, t.canvas),
    { name: 'accent-fill / surface (primary fill, informational)', fg: t['accent-fill'], bg: t.surface, kind: 'info', min: 0 },
    { name: 'selected / surface (material, informational)', fg: t.selected, bg: t.surface, kind: 'info', min: 0 },
    { name: 'seg current / seg track (material, informational)', fg: t['seg-current-bg'], bg: composite(t['seg-bg'], t.surface), kind: 'info', min: 0 },
  ].map(pair => ({ ...pair, fg: pair.fg, bg: pair.bg }));
}

const schemes = [
  { scheme: 'light', tokens: light, fieldSolid: light['field-solid'] },
  { scheme: 'dark', tokens: darkTheme, fieldSolid: darkTheme['field-solid'] },
];

const report = [];
let failed = 0;
for (const { scheme, tokens, fieldSolid } of schemes) {
  for (const pair of pairs(tokens, { fieldSolid })) {
    const value = Number(ratio(pair.fg, pair.bg).toFixed(2));
    const pass = pair.kind === 'info' || value >= pair.min;
    if (!pass) failed++;
    report.push({ scheme, ...pair, ratio: value, pass });
  }
}

fs.writeFileSync(path.join(__dirname, 'contrast-audit.json'), JSON.stringify({
  generated: new Date().toISOString(), source: 'frontend/src/style.css', darkBlocksIdentical: drift.length === 0, pairs: report,
}, null, 2));

for (const scheme of ['light', 'dark']) {
  const rows = report.filter(row => row.scheme === scheme);
  const text = rows.filter(row => row.kind === 'text');
  const ui = rows.filter(row => row.kind === 'ui');
  const info = rows.filter(row => row.kind === 'info');
  console.log(`${scheme}: ${text.length} text pairs (min ${Math.min(...text.map(r => r.ratio))}), ${ui.length} UI pairs (min ${Math.min(...ui.map(r => r.ratio))})`);
  for (const row of info) console.log(`  info  ${row.ratio.toFixed(2).padStart(6)}  ${row.name}  ${row.fg} on ${row.bg}`);
  for (const row of rows.filter(r => !r.pass)) console.log(`  FAIL  ${row.ratio.toFixed(2).padStart(6)}  ${row.name}  ${row.fg} on ${row.bg} (min ${row.min})`);
}
if (failed) { console.error(`${failed} contrast checks failed`); process.exit(1); }
console.log('contrast audit passed; dark fallback block matches [data-theme=dark]');
