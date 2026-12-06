import assert from 'node:assert/strict';
import { test } from 'node:test';
import { copySavePayload, copySavedMessage, copySelection, previewCopy, translationErrorNeedsAiSettings, type CopyPreview } from '../src/features/film/film-copy.ts';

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

void test('save feedback identifies the durable record and NFO result', () => {
  assert.deepEqual(copySavedMessage({ ok: true, target: 'library', film_id: 'indexed-abc', nfo_path: '/media/ABC-123.nfo' }),
    { text: '已保存影片文案到影片库记录（indexed-abc）。NFO：/media/ABC-123.nfo', warning: false });
  assert.deepEqual(copySavedMessage({ ok: true, target: 'task', film_id: 'task-1', nfo_error: '目录不可写' }),
    { text: '已保存影片文案到任务资料（task-1）。NFO 未更新：目录不可写', warning: true });
  assert.equal(copySavedMessage({ ok: true, target: 'media' }).text, '已保存影片文案到媒体服务器资料。该记录没有本地 NFO。');
});

void test('AI configuration failures get the settings hint while other translation errors do not', () => {
  assert.equal(translationErrorNeedsAiSettings('未启用 AI 刮削。请在系统设置中开启'), true);
  assert.equal(translationErrorNeedsAiSettings('模型请求失败（HTTP 401）：API 密钥无效'), true);
  assert.equal(translationErrorNeedsAiSettings('译文改动了演员名或番号，未保存'), false);
});
