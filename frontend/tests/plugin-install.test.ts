import assert from 'node:assert/strict';
import { test } from 'node:test';
import {
  isZipFile, marketEntryState, marketPath, marketPreflightPayload, pluginUploadForm,
} from '../src/features/settings/plugin-contract.ts';

void test('ZIP preflight accepts zip filenames and zip MIME types only', () => {
  assert.equal(isZipFile({ name: 'plugin.ZIP', type: '' }), true);
  assert.equal(isZipFile({ name: 'archive', type: 'application/zip' }), true);
  assert.equal(isZipFile({ name: 'archive', type: 'application/x-zip-compressed' }), true);
  assert.equal(isZipFile({ name: 'plugin.tar.gz', type: 'application/gzip' }), false);
  assert.equal(isZipFile({ name: 'plugin.zip.txt', type: 'text/plain' }), false);
});

void test('the ZIP preflight body is a multipart file field named file', () => {
  const form = pluginUploadForm(new File(['zip-bytes'], 'demo-plugin.zip', { type: 'application/zip' }));
  const file = form.get('file');
  assert.ok(file instanceof File);
  assert.equal(file.name, 'demo-plugin.zip');
  assert.equal(file.type, 'application/zip');
});

void test('market search encodes the query and keeps the empty index request stable', () => {
  assert.equal(marketPath(''), '/api/sakura/market?search=');
  assert.equal(marketPath('演员 榜单'), '/api/sakura/market?search=%E6%BC%94%E5%91%98%20%E6%A6%9C%E5%8D%95');
  assert.equal(marketPath('a/b?c&d'), '/api/sakura/market?search=a%2Fb%3Fc%26d');
});

void test('market preflight sends only the plugin id and version', () => {
  assert.deepEqual(marketPreflightPayload({ plugin_id: 'demo', version: '1.2.0' }), { plugin_id: 'demo', version: '1.2.0' });
});

void test('market entries distinguish new, outdated, and current installs', () => {
  assert.deepEqual(marketEntryState({ version: '2.0.0', installed_version: null }),
    { label: '未安装', action: 'install', installedVersion: '' });
  assert.deepEqual(marketEntryState({ version: '2.0.0', installed_version: '1.4.0' }),
    { label: '可更新', action: 'update', installedVersion: '1.4.0' });
  assert.deepEqual(marketEntryState({ version: '2.0.0', installed_version: '2.0.0' }),
    { label: '已是最新', action: null, installedVersion: '2.0.0' });
  assert.deepEqual(marketEntryState({ version: '2.0.0', installed_version: '  ' }),
    { label: '未安装', action: 'install', installedVersion: '' });
});
