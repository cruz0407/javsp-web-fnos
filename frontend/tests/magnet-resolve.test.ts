import assert from 'node:assert/strict';
import { test } from 'node:test';
import {
  allState, buildCreatePayload, buildDirectPayload, canSubmitSelection, canWrapFolder, categoryState,
  countSelected, extensionOf, initialSelection, isResolveUnsupported, isVideoFile,
  RESOLVE_UNSUPPORTED_NOTICE, selectedCountLabel, toggleAll, toggleCategory, VIDEO_EXTENSIONS,
  WRAP_FOLDER_HINT,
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
  });

  const multi = buildCreatePayload({
    magnet: 'magnet:?xt=urn:btih:ABC', title: 'ABC-123', files,
    selection: [true, false, true], wrapFolder: true,
  });
  assert.equal(multi.wrap_folder, false, 'wrap must be dropped when multiple files are checked');
  assert.deepEqual(multi.selection, { file_indexes: [0, 2], file_names: [] });

  const noSubfiles = buildCreatePayload({
    magnet: 'magnet:?xt=urn:btih:ABC', title: 'Single Resource', files: [], selection: [], wrapFolder: true,
  });
  assert.deepEqual(noSubfiles, {
    magnet: 'magnet:?xt=urn:btih:ABC', name: 'Single Resource',
    selection: { file_indexes: [], file_names: [] }, wrap_folder: true,
  });

  const plain = buildCreatePayload({
    magnet: 'magnet:?xt=urn:btih:ABC', title: 'ABC', files,
    selection: [true, false, true], wrapFolder: false,
  });
  assert.equal(plain.wrap_folder, false);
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
