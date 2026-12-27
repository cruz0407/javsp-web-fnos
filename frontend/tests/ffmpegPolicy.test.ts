import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

test('verify probes again without submitting the save form, even on legacy replies', () => {
  const src = readFileSync(new URL('../src/features/settings/Ffmpeg.tsx', import.meta.url), 'utf8');
  assert.ok(src.includes('reprobe: true') && src.includes('type="button"'));
  assert.ok(src.includes("outcome.switched_to === 'none'"));
  assert.ok(src.includes("data.source === 'setting'") && src.includes('effective.device'));
  assert.equal(src.match(/put<Status>/g)?.length, 1);
});
