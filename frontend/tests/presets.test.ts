import assert from 'node:assert/strict';
import { test } from 'node:test';
import {
  TABS, canSyncPresetDraft, cloneValues, collectUnknownPaths, copyChain, formForApi, getPath, labelForPath, mediaTypeIds, renameCategoryInValues,
  preparePresetSave, saveDraftOutcome, selectionValues, setPath, validatePreset,
} from '../src/features/presets/model.ts';

function presetValues(): Record<string, any> {
  return {
    scanner: {
      ignored_id_pattern: ['(1080)[Pp]'], input_directory: null, filename_extensions: ['.mp4', '.mkv'],
      ignored_folder_name_pattern: ['^#'], minimum_size: '232MiB', strm_ignore_minimum_size: false,
      only_match_media_types: false, skip_nfo_dir: true, manual: true,
      media_types: [{
        id: 'normal', name: '普通影片', priority: 0, detector: 'fallback', identifier_kind: 'dvdid',
        pattern: '', avid_format: '{avid}', fallback: true,
      }],
    },
    network: {
      proxy_server: null, proxy_free: { javdb: 'https://javdb368.com' }, retry: 3, timeout: 'PT10S',
      flaresolverr_enabled: false, flaresolverr_url: '', flaresolverr_timeout: 20, flaresolverr_proxy: '',
      manual_browser_enabled: false, manual_browser_timeout: 180,
    },
    crawler: {
      ai_enabled: false, ai_fallback_only: true, selection: { normal: ['avsox', 'javlib'] },
      required_keys: ['cover', 'title'], hardworking: true, respect_site_avid: true, fc2fan_local_path: null,
      sleep_after_scraping: 'PT1S', use_javdb_cover: 'fallback', normalize_actress_name: true,
    },
    summarizer: {
      existing_file_policy: 'never', move_files: true,
      path: { output_folder_pattern: '#整理完成/{actress}/{num}', basename_pattern: '{num}', length_maximum: 250, length_by_byte: true, max_actress_count: 10, hard_link: false },
      title: { remove_trailing_actor_name: true },
      default: { title: '#未知标题', actress: '#未知女优', series: '#未知系列', director: '#未知导演', producer: '#未知制作商', publisher: '#未知发行商' },
      nfo: { basename_pattern: 'movie', title_pattern: '{num} {title}', custom_genres_fields: ['{genre}'], custom_tags_fields: ['{genre}'] },
      censor_options_representation: ['无码', '有码', '打码情况未知'],
      cover: {
        basename_pattern: 'poster', highres: true, google_search_fallback: false, sakura_fallback: true, add_label: false,
        crop: { on_id_pattern: ['^ARA'], engine: null },
      },
      fanart: { basename_pattern: 'fanart' }, download_subtitles: true,
      extra_fanarts: { enabled: true, scrap_interval: 'PT1.5S' },
      fc2_stills: { enabled: false, count: 8 },
    },
    translator: { ai_enabled: false, engine: null, translation_engines: [{ name: 'google' }, { name: 'mymemory' }], fields: { title: true, plot: true } },
    copywriting: { fetch: false, translate: false },
    other: { interactive: true, check_update: true, auto_update: false },
  };
}

void test('retired update flags are tolerated in old presets but never editable', () => {
  assert.deepEqual(TABS.find(tab => tab.id === 'other')?.fields.map(field => field.path), ['other.interactive']);
  assert.deepEqual(collectUnknownPaths(presetValues()), []);
});

void test('unknown-key detection accepts dynamic crawler, proxy, engine, and media-type keys', () => {
  const values = presetValues();
  assert.deepEqual(collectUnknownPaths(values), []);
  const withKnownDynamic = cloneValues(values);
  setPath(withKnownDynamic, 'network.proxy_free.javlib', 'https://www.y78k.com');
  setPath(withKnownDynamic, 'translator.engine', { name: 'openai', url: 'https://api.example.com/v1', api_key: 'key', model: 'gpt' });
  setPath(withKnownDynamic, 'translator.translation_engines', [{ name: 'google' }, { name: 'openai', url: 'https://api.example.com/v1', api_key: 'key', model: 'gpt' }]);
  setPath(withKnownDynamic, 'summarizer.cover.crop.engine', { name: 'slimeface' });
  setPath(withKnownDynamic, 'scanner.media_types.0.pattern', '(?P<avid>NORMAL)');
  assert.deepEqual(collectUnknownPaths(withKnownDynamic), []);
});

void test('unknown-key detection reports unknown fields at their owning path without exposing values', () => {
  const values = presetValues();
  values.crawler.future_flag = true;
  values.crawler.cookies = { javdb: 'session-token' };
  values.future_section = { keep: 'me' };
  values.translator.engine = { name: 'slimeface', future_engine_key: 'x' };
  values.translator.translation_engines = [{ name: 'google', future_engine_key: 'x' }];
  setPath(values, 'scanner.media_types.0.future_rule', 'x');
  assert.deepEqual(collectUnknownPaths(values), [
    'crawler.cookies', 'crawler.future_flag', 'future_section',
    'scanner.media_types.0.future_rule', 'translator.engine.future_engine_key',
    'translator.translation_engines.0.future_engine_key',
  ]);
});

void test('config.yml saves the current YAML, not stale form timeouts, and can switch back', async () => {
  const options = { name: ' test ', taskConcurrency: '2' };
  const values = presetValues();
  const converted = formForApi(values);
  assert.equal(getPath(converted, 'network.flaresolverr_timeout'), 20);
  assert.equal(getPath(converted, 'network.manual_browser_timeout'), 180);
  const yaml = "network:\n  flaresolverr_timeout: '45'\n";
  setPath(converted, 'network.flaresolverr_timeout', '45');
  values.network.manual_browser_timeout = '';
  const saved = await preparePresetSave('yaml', values, yaml, options, async content => {
    assert.equal(content, yaml);
    return converted;
  });
  assert.deepEqual(saved.issues, []);
  assert.deepEqual(saved.body, { name: 'test', task_concurrency: 2, mode: 'yaml', content: yaml });
  const back = await preparePresetSave('form', converted, yaml, options, async () => assert.fail());
  assert.deepEqual(back.body, { name: 'test', task_concurrency: 2, mode: 'form', content: '', form: converted });
  await assert.rejects(preparePresetSave('yaml', values, yaml, options, async () => { throw new Error('invalid YAML'); }), /invalid YAML/);
});

void test('browser timeouts accept decimal integers only and enforce both ranges', () => {
  const values = presetValues();
  for (const [key, min, max] of [['flaresolverr_timeout', 5, 60], ['manual_browser_timeout', 30, 300]] as const) {
    for (const value of [min, String(max), min - 1, max + 1, 40.5, '', null, true, [45], 'PT45S', '0x2d', '4e1']) {
      values.network[key] = value;
      const issues = validatePreset(values, { name: 'test', taskConcurrency: 1 });
      assert.equal(issues.some(issue => issue.path === `network.${key}`), value !== min && value !== String(max), `${key}: ${value}`);
    }
  }
});

void test('preset validation catches ranges, durations, media rules, and engine credentials', () => {
  const values = presetValues();
  values.network.retry = -1;
  values.network.timeout = '10';
  values.translator.translation_engines = [{ name: 'baidu', app_id: '', api_key: '' }];
  values.scanner.media_types = [{
    id: 'Bad ID', name: '', priority: 'x', detector: 'regex', identifier_kind: 'dvdid',
    pattern: 'NO-GROUP', avid_format: 'bad', fallback: false,
  }];
  const issues = validatePreset(values, { name: '', taskConcurrency: 99 });
  const paths = issues.map(issue => issue.path);
  assert.ok(paths.includes('name'));
  assert.ok(paths.includes('task_concurrency'));
  assert.ok(paths.includes('network.retry'));
  assert.ok(paths.includes('network.timeout'));
  assert.ok(paths.includes('scanner.media_types'));
  assert.ok(paths.includes('scanner.media_types.0.id'));
  assert.ok(paths.includes('scanner.media_types.0.pattern'));
  assert.ok(paths.includes('scanner.media_types.0.avid_format'));
  assert.ok(paths.includes('scanner.media_types.0.priority'));
  assert.ok(paths.includes('translator.translation_engines.0.app_id'));
  assert.ok(paths.includes('translator.translation_engines.0.api_key'));
});

void test('copywriting switches are known, optional, and preserve their values', () => {
  const values = presetValues();
  setPath(values, 'copywriting.fetch', true);
  setPath(values, 'copywriting.translate', true);
  assert.deepEqual(collectUnknownPaths(values), []);
  assert.equal(labelForPath('copywriting.fetch'), '抓取日文简介');
  assert.deepEqual(validatePreset(values, { name: '默认配置', taskConcurrency: 2 }), []);
  const payload = formForApi(values);
  assert.deepEqual(getPath(payload, 'copywriting'), { fetch: true, translate: true });
  setPath(values, 'copywriting.fetch', false);
  assert.deepEqual(validatePreset(values, { name: '默认配置', taskConcurrency: 2 }).map(issue => issue.path),
    ['copywriting.translate']);
});

void test('copy drafts save the canonical MissAV name once without dropping unknown sources', () => {
  const values = presetValues();
  values.copywriting.copy_crawlers = ['dmm', 'missav', 'unknown', 'missavfix'];
  assert.deepEqual(getPath(formForApi(values), 'copywriting.copy_crawlers'), ['dmm', 'missavfix', 'unknown']);
  assert.equal(values.copywriting.copy_crawlers[1], 'missav');
});

void test('copy rows follow the draft and catalog rather than the last saved chain', () => {
  const saved = ['dmm', 'jav321', 'airavfix'].map(name => ({ name, label: name, kind: 'fix', available: true, copy_capable: true }));
  const fix = { ...saved[2], name: 'missavfix', label: 'MissAV（修复版）', effective: 'built_in', short_sha256: 'abcd' };
  const catalog = [...saved, fix];
  const draft = copyChain([...saved.map(s => s.name), 'missavfix'], catalog, saved);
  assert.deepEqual(draft.rows[3], fix);
  const disabled = { ...fix, available: false, reason: '已在资料来源中停用' };
  assert.deepEqual(copyChain(['missav', 'missavfix'], [disabled], [fix]).rows, [disabled]);
  assert.equal(copyChain(['missavfix'], [disabled], [fix]).allUnavailable, true);
  assert.equal(copyChain(['missavfix'], catalog, [disabled]).allUnavailable, false);
  assert.equal(copyChain([], catalog, [disabled]).allUnavailable, false);
  assert.equal(copyChain(['missavfix'], [], [fix]).allUnavailable, false);
  assert.equal(copyChain(['missavfix'], [{ ...fix, copy_capable: false }], [fix]).allUnavailable, true);
  assert.deepEqual(copyChain('missav', catalog).rows, [fix]);
  const missing = copyChain(['missavfix', 'unknown'], saved, [fix]);
  assert.equal(missing.allUnavailable, true);
  assert.equal(missing.rows[0].label, fix.label);
  assert.equal(missing.rows[0].kind, 'missing');
  assert.equal(missing.rows[1].reason, '未注册或文件缺失');
  assert.equal(copyChain(['missavfix'], saved, [disabled]).rows[0].reason, disabled.reason);
});

void test('copy crawler order is known, validated, and may explicitly be empty', () => {
  const values = presetValues();
  setPath(values, 'copywriting.copy_crawlers', ['airavfix', 'dmm', 'jav321']);
  assert.deepEqual(collectUnknownPaths(values), []);
  assert.deepEqual(validatePreset(values, { name: '默认配置', taskConcurrency: 2 }), []);
  assert.equal(labelForPath('copywriting.copy_crawlers'), '文案爬虫');
  assert.equal(labelForPath('copywriting.copy_crawlers.1'), '文案爬虫第 2 项');
  setPath(values, 'copywriting.copy_crawlers', []);
  assert.deepEqual(validatePreset(values, { name: '默认配置', taskConcurrency: 2 }), []);
  setPath(values, 'copywriting.copy_crawlers', ['dmm', 'dmm']);
  assert.ok(validatePreset(values, { name: '默认配置', taskConcurrency: 2 })
    .some(issue => issue.path === 'copywriting.copy_crawlers'));
  setPath(values, 'copywriting.copy_crawlers', ['Bad Name']);
  assert.ok(validatePreset(values, { name: '默认配置', taskConcurrency: 2 })
    .some(issue => issue.path === 'copywriting.copy_crawlers'));
});

void test('valid presets and disabled AI translation pass client validation', () => {
  const values = presetValues();
  assert.deepEqual(validatePreset(values, { name: '默认配置', taskConcurrency: 2 }), []);
  values.translator.ai_enabled = true;
  values.translator.translation_engines = [{ name: 'baidu', app_id: '', api_key: '' }];
  assert.deepEqual(validatePreset(values, { name: '默认配置', taskConcurrency: 2 }), []);
  values.translator.translation_engines = [{ name: 'openai', url: 'https://api.example.com/v1', api_key: 'key', model: 'gpt-4o-mini' }];
  assert.deepEqual(validatePreset(values, { name: '默认配置', taskConcurrency: 2 }), []);
});

void test('editing a field preserves unknown fields in the submitted form', () => {
  const values = presetValues();
  values.crawler.future_flag = true;
  values.crawler.cookies = { javdb: 'session-token' };
  const edited = cloneValues(values);
  setPath(edited, 'network.retry', 5);
  const payload = formForApi(edited);
  assert.equal(getPath(payload, 'network.retry'), 5);
  assert.equal(getPath(payload, 'crawler.future_flag'), true);
  assert.deepEqual(getPath(payload, 'crawler.cookies'), { javdb: 'session-token' });
});

void test('renaming a media category moves its crawler list without dropping the selection', () => {
  const values = presetValues();
  const renamed = renameCategoryInValues(values, 'normal', 'standard');
  assert.deepEqual(mediaTypeIds(renamed), ['normal']);
  assert.deepEqual(selectionValues(renamed), { standard: ['avsox', 'javlib'] });
  assert.deepEqual(selectionValues(values), { normal: ['avsox', 'javlib'] });
  assert.equal(labelForPath('scanner.media_types.0.pattern'), '影片分类第 1 项 / 文件名识别规则');
  assert.equal(labelForPath('network.retry'), '网络重试次数');
});

void test('translation engine chain supports order, add/remove validation, and legacy engine fallback', () => {
  const values = presetValues();
  assert.equal(labelForPath('translator.translation_engines.1.name'), '翻译引擎梯队第 2 项 / 引擎');
  values.translator.translation_engines = [{ name: 'mymemory' }, { name: 'google' }];
  assert.deepEqual(validatePreset(values, { name: '默认配置', taskConcurrency: 1 }), []);
  values.translator.translation_engines = [];
  assert.deepEqual(validatePreset(values, { name: '默认配置', taskConcurrency: 1 }), []);
  values.translator.translation_engines = [{ name: 'google' }, { name: 'unknown' }];
  assert.ok(validatePreset(values, { name: '默认配置', taskConcurrency: 1 })
    .some(issue => issue.path === 'translator.translation_engines.1.name'));
  const legacy = presetValues();
  delete legacy.translator.translation_engines;
  legacy.translator.engine = { name: 'baidu', app_id: '', api_key: '' };
  assert.ok(validatePreset(legacy, { name: '默认配置', taskConcurrency: 1 })
    .some(issue => issue.path === 'translator.engine.app_id'));
});

void test('a stale preset save keeps a newer draft and a switched editor context', () => {
  assert.equal(saveDraftOutcome({ savedContext: 1, currentContext: 1, savedVersion: 2, currentVersion: 2 }), 'apply');
  assert.equal(saveDraftOutcome({ savedContext: 1, currentContext: 1, savedVersion: 2, currentVersion: 3 }), 'keep-draft');
  assert.equal(saveDraftOutcome({ savedContext: 1, currentContext: 2, savedVersion: 2, currentVersion: 2 }), 'keep-context');
  assert.equal(saveDraftOutcome({ savedContext: 1, currentContext: 2, savedVersion: 2, currentVersion: 3 }), 'keep-context');
});

void test('preset refetch only replaces a clean draft or a preset switch', () => {
  assert.equal(canSyncPresetDraft(undefined, 'demo', false), true);
  assert.equal(canSyncPresetDraft('demo', 'demo', false), true);
  assert.equal(canSyncPresetDraft('demo', 'demo', true), false);
  assert.equal(canSyncPresetDraft('demo', 'other', true), true);
  assert.equal(canSyncPresetDraft('new', 'demo', true), true);
});
