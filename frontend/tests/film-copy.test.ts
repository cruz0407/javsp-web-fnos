import assert from 'node:assert/strict';
import { test } from 'node:test';
import { copyAttemptLabel, copyAttemptSummary, copySavePayload, copySavedMessage, copySelection, copySourceLabel, previewCopy, translationErrorNeedsAiSettings, type CopyPreview } from '../src/features/film/film-copy.ts';

const preview: CopyPreview = {
  code: 'TEST-001', source: 'dmm', source_url: 'https://video.dmm.co.jp/av/content/?id=test00001',
  original: { plot: 'Original plot' },
  translated: { plot: '中文简介' },
  translation_error: '',
  existing: { plot: 'Manual plot', manual: true },
};

void test('source label names the fallback that actually answered', () => {
  assert.equal(copySourceLabel('dmm'), 'DMM/FANZA');
  assert.equal(copySourceLabel('jav321'), 'Jav321 备用来源');
  assert.equal(copySourceLabel('airavfix'), 'AirAV（修复版）');
  assert.equal(copySourceLabel('missavfix'), 'MissAV（修复版）');
});

void test('preview shows the translated plot only when translation was requested', () => {
  assert.deepEqual(previewCopy(preview, false), { plot: 'Original plot' });
  assert.deepEqual(previewCopy(preview, true), { plot: '中文简介' });
});

void test('preview falls back to the original plot when translation is missing', () => {
  const partial = { ...preview, translated: {} };
  assert.deepEqual(previewCopy(partial, true), { plot: 'Original plot' });
});

void test('translation failure keeps the original plot and still allows saving it', () => {
  const failed = { ...preview, translated: null, translation_error: '翻译失败' };
  assert.deepEqual(previewCopy(failed, true), { plot: 'Original plot' });
  assert.deepEqual(copySavePayload(failed, true, { plot: true }), { plot: 'Original plot', original_plot: 'Original plot' });
});

void test('save payload contains only a selected non-empty plot', () => {
  assert.deepEqual(copySavePayload(preview, true, { plot: true }), { plot: '中文简介', original_plot: 'Original plot' });
  assert.deepEqual(copySavePayload(preview, false, { plot: true }), { plot: 'Original plot', original_plot: 'Original plot' });
  assert.deepEqual(copySavePayload(preview, true, { plot: false }), { plot: '' });
  const missing: CopyPreview = { ...preview, original: { plot: '' }, translated: null };
  assert.deepEqual(copySelection(missing), { plot: false });
  assert.deepEqual(copySavePayload(missing, true, copySelection(missing)), { plot: '' });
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

void test('film copy attempts and summaries expose order and classified results', () => {
  const withAttempts: CopyPreview = {
    ...preview,
    attempts: [
      { source: 'dmm', label: 'DMM/FANZA', status: 'skipped', result: 'not_found', reason: '未找到' },
      { source: 'jav321', label: 'Jav321', status: 'success', result: 'success' },
    ],
    attempt_summary: { kind: 'success', total: 2, success: 1, success_source: 'jav321' },
  };
  assert.equal(copyAttemptLabel(withAttempts.attempts![0]), '未收录');
  assert.equal(copyAttemptLabel(withAttempts.attempts![1]), '已采用');
  assert.match(copyAttemptSummary(withAttempts), /jav321/);
  assert.match(copyAttemptSummary({ ...withAttempts, attempt_summary: { kind: 'all_empty', total: 2, failed: 0 } }), /渠道故障/);
});
