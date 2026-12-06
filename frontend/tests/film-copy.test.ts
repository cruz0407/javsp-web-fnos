import assert from 'node:assert/strict';
import { test } from 'node:test';
import { copySavePayload, copySelection, previewCopy, type CopyPreview } from '../src/features/film/film-copy.ts';

const preview: CopyPreview = {
  code: 'TEST-001', source: 'dmm', source_url: 'https://video.dmm.co.jp/av/content/?id=test00001',
  original: { title: 'Original title', plot: 'Original plot' },
  translated: { title: '中文标题', plot: '中文简介' },
  translation_error: '',
  existing: { title: 'Manual title', plot: 'Manual plot', manual: true },
};

void test('preview shows the translation only when it was requested', () => {
  assert.deepEqual(previewCopy(preview, false), { title: 'Original title', plot: 'Original plot' });
  assert.deepEqual(previewCopy(preview, true), { title: '中文标题', plot: '中文简介' });
});

void test('preview falls back field by field when a translation is missing', () => {
  const partial = { ...preview, translated: { title: '中文标题' } };
  assert.deepEqual(previewCopy(partial, true), { title: '中文标题', plot: 'Original plot' });
});

void test('translation failure keeps the original copy and still allows saving it', () => {
  const failed = { ...preview, translated: null, translation_error: '翻译失败' };
  assert.deepEqual(previewCopy(failed, true), { title: 'Original title', plot: 'Original plot' });
  assert.deepEqual(copySavePayload(failed, true, { title: true, plot: true }),
    { title: 'Original title', plot: 'Original plot' });
});

void test('save payload contains only explicitly selected non-empty fields', () => {
  assert.deepEqual(copySavePayload(preview, true, { title: false, plot: true }), { plot: '中文简介' });
  assert.deepEqual(copySavePayload(preview, false, { title: true, plot: false }), { title: 'Original title' });
  const missing: CopyPreview = { ...preview, original: { title: 'Original title', plot: '' }, translated: null };
  assert.deepEqual(copySelection(missing), { title: true, plot: false });
  assert.deepEqual(copySavePayload(missing, true, copySelection(missing)), { title: 'Original title' });
});
