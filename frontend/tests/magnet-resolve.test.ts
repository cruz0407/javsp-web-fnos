import assert from 'node:assert/strict';
import { test } from 'node:test';
import {
  allState, buildCreatePayload, buildDirectPayload, canSubmitSelection, canWrapFolder, categoryState,
  countSelected, extensionOf, initialSelection, isResolveUnsupported, isVideoFile,
  resolutionStillCurrent, RESOLVE_UNSUPPORTED_NOTICE, selectedCountLabel, stripLastExtension, toggleAll, toggleCategory,
  validateWrapFolderName, VIDEO_EXTENSIONS, wrapFolderCandidate, WRAP_FOLDER_HINT,
} from '../src/features/downloads/resolve.ts';
import type { ResolveFile } from '../src/features/downloads/resolve.ts';

const files: ResolveFile[] = [
  { fileIndex: 0, fileName: 'ABC-123.mp4', fileSize: 2000, formattedSize: '2.0 KB', selected: true },
  { fileIndex: 1, fileName: 'readme.txt', fileSize: 1000, formattedSize: '1.0 KB', selected: false },
  { fileIndex: 2, fileName: 'Movie.MKV', fileSize: 4000, formattedSize: '4.0 KB', selected: true },
];

void test('video extensions match Guangyapan cloud-add filter', () => {
  assert.deepEqual(VIDEO_EXTENSIONS, ['mp4', 'mkv', 'avi', 'mov', 'wmv', 'flv', 'webm', 'ts', 'm4v', 'iso', 'rmvb']);
  assert.equal(isVideoFile('ABC-123.mp4'), true);
  assert.equal(isVideoFile('Movie.MKV'), true);
  assert.equal(isVideoFile('clip.rmvb'), true);
  assert.equal(isVideoFile('readme.txt'), false);
  assert.equal(isVideoFile('noext'), false);
  assert.equal(extensionOf('dir/name.V2.mp4'), 'mp4');
});

void test('default checked state comes strictly from backend selected flags', () => {
  assert.deepEqual(initialSelection(files), [true, false, true]);
  // Missing/false selected is never defaulted to checked.
  assert.deepEqual(initialSelection([
    { fileIndex: 0, fileName: 'a.mp4', fileSize: 1, formattedSize: '1 B', selected: false },
    { fileIndex: 1, fileName: 'b.mp4', fileSize: 1, formattedSize: '1 B', selected: undefined as unknown as boolean },
  ]), [false, false]);
  assert.equal(countSelected([true, false, true]), 2);
  assert.equal(selectedCountLabel(2), '已选2项');
});

void test('select all, video and other toggles follow Guangyapan rules', () => {
  const initial = initialSelection(files);
  assert.deepEqual(toggleAll(initial, true), [true, true, true]);
  assert.deepEqual(toggleAll(initial, false), [false, false, false]);
  assert.deepEqual(allState([true, true, true]), { checked: true, indeterminate: false });
  assert.deepEqual(allState([true, false, true]), { checked: false, indeterminate: true });
  assert.deepEqual(allState([false, false, false]), { checked: false, indeterminate: false });

  // Unchecking "其他" clears only readme.txt; checking it selects only non-video.
  assert.deepEqual(toggleCategory(files, initial, 'other', false), [true, false, true]);
  assert.deepEqual(toggleCategory(files, [true, false, true], 'other', true), [true, true, true]);
  assert.deepEqual(toggleCategory(files, [true, false, true], 'video', false), [false, false, false]);
  assert.deepEqual(toggleCategory(files, [false, false, false], 'video', true), [true, false, true]);

  assert.deepEqual(categoryState(files, [true, false, true], 'video'), { disabled: false, checked: true, indeterminate: false });
  assert.deepEqual(categoryState(files, [true, false, true], 'other'), { disabled: false, checked: false, indeterminate: false });
  assert.deepEqual(categoryState(files, [true, true, false], 'video'), { disabled: false, checked: false, indeterminate: true });
  const videoOnly: ResolveFile[] = [{ fileIndex: 0, fileName: 'a.mp4', fileSize: 1, formattedSize: '1 B', selected: true }];
  assert.deepEqual(categoryState(videoOnly, [true], 'other'), { disabled: true, checked: false, indeterminate: false });
});

void test('same-name folder shows only for no files or exactly one checked file', () => {
  assert.equal(canWrapFolder([], []), true);
  assert.equal(canWrapFolder(files, [false, false, false]), false);
  assert.equal(canWrapFolder(files, [true, false, false]), true);
  assert.equal(canWrapFolder(files, [false, false, true]), true);
  assert.equal(canWrapFolder(files, [true, false, true]), false);
  assert.equal(canWrapFolder(files, [true, true, false]), false);
  assert.match(WRAP_FOLDER_HINT, /同名/);
  assert.match(WRAP_FOLDER_HINT, /单个文件/);
});

void test('submit payload sends selection and only allows wrap when visible', () => {
  const single = buildCreatePayload({
    magnet: '  magnet:?xt=urn:btih:ABC  ', title: ' ABC-123 ', files,
    selection: [false, false, true], wrapFolder: true,
  });
  assert.deepEqual(single, {
    magnet: 'magnet:?xt=urn:btih:ABC',
    name: 'ABC-123',
    selection: { file_indexes: [2], file_names: [] },
    wrap_folder: true,
    wrap_folder_name: 'Movie',
  });

  const multi = buildCreatePayload({
    magnet: 'magnet:?xt=urn:btih:ABC', title: 'ABC-123', files,
    selection: [true, false, true], wrapFolder: true,
  });
  assert.equal(multi.wrap_folder, false, 'wrap must be dropped when multiple files are checked');
  assert.equal(multi.wrap_folder_name, undefined, 'multi-select must not send a folder name');
  assert.deepEqual(multi.selection, { file_indexes: [0, 2], file_names: [] });

  const noSubfiles = buildCreatePayload({
    magnet: 'magnet:?xt=urn:btih:ABC', title: 'Single Resource', files: [], selection: [], wrapFolder: true,
  });
  assert.deepEqual(noSubfiles, {
    magnet: 'magnet:?xt=urn:btih:ABC', name: 'Single Resource',
    selection: { file_indexes: [], file_names: [] }, wrap_folder: true,
    wrap_folder_name: 'Single Resource',
  });

  const plain = buildCreatePayload({
    magnet: 'magnet:?xt=urn:btih:ABC', title: 'ABC', files,
    selection: [true, false, true], wrapFolder: false,
  });
  assert.equal(plain.wrap_folder, false);
  assert.equal(plain.wrap_folder_name, undefined);
});

void test('a resolution result is bound to the magnet it was resolved from', () => {
  assert.equal(resolutionStillCurrent('magnet:?xt=urn:btih:AAA', ' magnet:?xt=urn:btih:AAA '), true);
  assert.equal(resolutionStillCurrent('magnet:?xt=urn:btih:AAA', 'magnet:?xt=urn:btih:BBB'), false);
  assert.equal(resolutionStillCurrent('', ''), false);
});

void test('same-name folder uses the single selected file name without its last extension', () => {
  assert.equal(stripLastExtension('LAFBD-41.H265.mp4'), 'LAFBD-41.H265');
  assert.equal(stripLastExtension('Movie.MKV'), 'Movie');
  assert.equal(stripLastExtension('noext'), 'noext');
  assert.equal(stripLastExtension('中文 空格 2026.MP4'), '中文 空格 2026');
  assert.equal(stripLastExtension('.hidden'), '.hidden');
  assert.equal(stripLastExtension('trailing.'), 'trailing.');

  const singleFile: ResolveFile[] = [
    { fileIndex: 0, fileName: 'LAFBD-41.H265.mp4', fileSize: 1, formattedSize: '1 B', selected: true },
    { fileIndex: 1, fileName: 'readme.txt', fileSize: 1, formattedSize: '1 B', selected: false },
  ];
  const payload = buildCreatePayload({
    magnet: 'magnet:?xt=urn:btih:ABC', title: '显示标题 保留', files: singleFile,
    selection: [true, false], wrapFolder: true,
  });
  assert.equal(payload.name, '显示标题 保留', 'display name stays independent from folder name');
  assert.equal(payload.wrap_folder_name, 'LAFBD-41.H265');
  assert.equal(wrapFolderCandidate({ title: '显示标题', files: singleFile, selection: [true, false] }), 'LAFBD-41.H265');

  const unicodeFile: ResolveFile[] = [
    { fileIndex: 0, fileName: '中文 标题 2026.mp4', fileSize: 1, formattedSize: '1 B', selected: true },
  ];
  assert.equal(wrapFolderCandidate({ title: 'x', files: unicodeFile, selection: [true] }), '中文 标题 2026');

  const noExt: ResolveFile[] = [
    { fileIndex: 0, fileName: 'LAFBD-41', fileSize: 1, formattedSize: '1 B', selected: true },
  ];
  assert.equal(wrapFolderCandidate({ title: 'x', files: noExt, selection: [true] }), 'LAFBD-41');

  // Multi-select yields no folder candidate; no-subfile uses the task title.
  assert.equal(wrapFolderCandidate({ title: 'x', files, selection: [true, false, true] }), '');
  assert.equal(wrapFolderCandidate({ title: ' Single Resource ', files: [], selection: [] }), 'Single Resource');
});

void test('same-name folder validation mirrors the backend safe-name rules', () => {
  for (const valid of ['LAFBD-41.H265', '中文 合集', '  中文 合集  ', '日本語 タイトル 2026']) {
    const result = validateWrapFolderName(valid);
    assert.equal(result.ok, true, valid);
    assert.equal(result.name, valid.trim());
  }
  const invalid = [
    '', '   ', 'a/b', 'a\\b', '..', '.', '../evil', 'a..b',
    'a\x00b', 'a\nb', 'a\tb', 'a\x7fb', 'a\u0085b', '影'.repeat(201),
  ];
  for (const raw of invalid) {
    const result = validateWrapFolderName(raw);
    assert.equal(result.ok, false, `expected invalid: ${JSON.stringify(raw)}`);
    assert.ok(result.error.length > 0);
  }
  assert.equal(validateWrapFolderName('影'.repeat(200)).ok, true);
  assert.equal(validateWrapFolderName('').error, '同名文件夹名称不能为空');
  assert.match(validateWrapFolderName('a/b').error, /路径分隔符/);
});

void test('selection submit validity and unsupported-resolution detection', () => {
  assert.equal(canSubmitSelection([], []), true);
  assert.equal(canSubmitSelection(files, [false, false, false]), false);
  assert.equal(canSubmitSelection(files, [false, true, false]), true);
  assert.equal(isResolveUnsupported({ status: 404 }), true);
  assert.equal(isResolveUnsupported({ status: 400 }), false);
  assert.equal(isResolveUnsupported(new Error('x')), false);
});

void test('older Guangyapan 404 falls back to the original direct payload and notice', () => {
  assert.deepEqual(buildDirectPayload('  magnet:?xt=urn:btih:ABC  ', '  Legacy Name '), {
    magnet: 'magnet:?xt=urn:btih:ABC', name: 'Legacy Name',
  });
  assert.deepEqual(buildDirectPayload('magnet:?xt=urn:btih:ABC', ''), {
    magnet: 'magnet:?xt=urn:btih:ABC', name: '',
  });
  assert.equal(RESOLVE_UNSUPPORTED_NOTICE, '光鸭版本不支持任务解析，已按原方式提交');
});
