import assert from 'node:assert/strict';
import { test } from 'node:test';
import { nfoLabel } from '../src/features/film/nfo.ts';

void test('a real NFO file wins over missing task records', () => {
  assert.equal(nfoLabel({ id: 'a', status: 'succeeded', nfo_status: 'present', nfo_file: '/v/ABC-123.nfo' }),
    '已存在 · /v/ABC-123.nfo');
});

void test('missing and unreadable folders are reported differently', () => {
  assert.equal(nfoLabel({ id: 'a', status: 'succeeded', nfo_status: 'missing' }), '目录中没有 NFO');
  assert.equal(nfoLabel({ id: 'a', status: 'succeeded', nfo_status: 'unknown' }),
    '无法确认 · 目录不可读、未映射或 NFO 无法对应本片');
});

void test('legacy generated-file records survive an unreadable or cleaned folder', () => {
  assert.equal(nfoLabel({
    id: 'a', status: 'succeeded', nfo_status: 'unknown',
    file_organizer: { generated_files: ['/v/ABC-123.nfo'] },
  }), '任务报告已生成 · /v/ABC-123.nfo（目录不可读，未核对）');
  assert.equal(nfoLabel({
    id: 'a', status: 'succeeded', nfo_status: 'missing',
    file_organizer: { generated_files: ['/v/ABC-123.nfo'] },
  }), '任务报告曾生成 NFO，但目录中已找不到');
});

void test('scan availability, media entries and unchecked tasks stay distinguishable', () => {
  assert.equal(nfoLabel({ id: 'a', status: 'succeeded', availability: { nfo: false } }), '索引报告缺少 NFO');
  assert.equal(nfoLabel({ id: 'a', status: 'succeeded', availability: { nfo: true } }), '索引报告已存在');
  assert.equal(nfoLabel({ id: 'a', status: 'succeeded' }), '尚未检查');
  assert.equal(nfoLabel({ id: 'a', status: 'succeeded', task_type: 'media' }), '媒体库条目，未核对本地 NFO');
  assert.equal(nfoLabel({ id: 'a', status: 'succeeded', nfo_status: 'present', nfo_file: '/v/a.nfo', availability: { nfo: false } }),
    '已存在 · /v/a.nfo');
});
