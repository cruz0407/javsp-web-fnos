// Pure helpers for the two-step magnet resolve/selection flow. Keeping them
// free of React makes the default-selection and same-name-folder rules
// directly testable with the repository's node:test setup.

export type ResolveFile = {
  fileIndex: number;
  fileName: string;
  fileSize: number;
  formattedSize: string;
  selected: boolean;
};

export type ResolveResult = {
  success: boolean;
  type: string;
  title: string;
  totalSize: number;
  formattedTotalSize: string;
  url: string;
  hasSubfiles: boolean;
  files: ResolveFile[];
  error?: string;
  code?: string;
};

export type ResolveSelection = { file_indexes: number[]; file_names: string[] };

export type CreateJobPayload = {
  magnet: string;
  name: string;
  selection: ResolveSelection;
  wrap_folder: boolean;
  wrap_folder_name?: string;
};

// Must stay aligned with Guangyapan's cloud-add file filter.
export const VIDEO_EXTENSIONS = ['mp4', 'mkv', 'avi', 'mov', 'wmv', 'flv', 'webm', 'ts', 'm4v', 'iso', 'rmvb'];

export const WRAP_FOLDER_HINT = '勾选后将在目标目录下创建与所选文件名同名（去掉最后扩展名）的文件夹，并把选中的单个文件放进去';

export const RESOLVE_UNSUPPORTED_NOTICE = '光鸭版本不支持任务解析，已按原方式提交';

export function extensionOf(fileName: string): string {
  const base = String(fileName || '').split(/[\\/]/).pop() || '';
  const dot = base.lastIndexOf('.');
  if (dot < 0 || dot === base.length - 1) return '';
  return base.slice(dot + 1).toLowerCase();
}

/** Removes only the final extension; a leading dot or trailing dot is not an extension. */
export function stripLastExtension(fileName: string): string {
  const name = String(fileName ?? '');
  const dot = name.lastIndexOf('.');
  if (dot <= 0 || dot === name.length - 1) return name;
  return name.slice(0, dot);
}

export type WrapFolderValidation = { ok: boolean; name: string; error: string };

/**
 * Mirrors the backend's unified safe-folder rule (261 L-6): trim, reject path
 * separators, control characters, dot segments (`..`), empty and overlong
 * names; Unicode characters and internal spaces are preserved.
 */
export function validateWrapFolderName(raw: string): WrapFolderValidation {
  const value = String(raw ?? '');
  for (const ch of value) {
    if (ch === '/' || ch === '\\') return { ok: false, name: '', error: '同名文件夹名称不能包含路径分隔符' };
    const code = ch.codePointAt(0) ?? 0;
    if (code < 0x20 || (code >= 0x7f && code <= 0x9f)) {
      return { ok: false, name: '', error: '同名文件夹名称不能包含控制字符' };
    }
  }
  const name = value.trim();
  if (!name) return { ok: false, name: '', error: '同名文件夹名称不能为空' };
  if (name === '.' || name === '..' || name.includes('..')) {
    return { ok: false, name: '', error: '同名文件夹名称不能包含 . 或 .. 路径段' };
  }
  if ([...name].length > 200) return { ok: false, name: '', error: '同名文件夹名称过长（最多 200 个字符）' };
  return { ok: true, name, error: '' };
}

/**
 * Same-name folder candidate: exactly one checked file uses that file's name
 * without its last extension; a no-subfile resource falls back to the task
 * title (display name) as before.
 */
export function wrapFolderCandidate(args: { title: string; files: ResolveFile[]; selection: boolean[] }): string {
  if (args.files.length === 0) return String(args.title ?? '').trim();
  const selected = args.files.filter((_, index) => Boolean(args.selection[index]));
  if (selected.length !== 1) return '';
  return stripLastExtension(selected[0].fileName);
}

export function isVideoFile(fileName: string): boolean {
  return VIDEO_EXTENSIONS.includes(extensionOf(fileName));
}

/** Default selection comes strictly from the service's `selected` flags. */
export function initialSelection(files: ResolveFile[]): boolean[] {
  return files.map(file => file.selected === true);
}

export function countSelected(selection: boolean[]): number {
  return selection.filter(Boolean).length;
}

export function toggleAll(selection: boolean[], checked: boolean): boolean[] {
  return selection.map(() => checked);
}

/** Toggle only the video or non-video files, leaving the other group intact. */
export function toggleCategory(files: ResolveFile[], selection: boolean[], category: 'video' | 'other', checked: boolean): boolean[] {
  return files.map((file, index) => {
    const isVideo = isVideoFile(file.fileName);
    const matches = category === 'video' ? isVideo : !isVideo;
    return matches ? checked : Boolean(selection[index]);
  });
}

export function allState(selection: boolean[]): { checked: boolean; indeterminate: boolean } {
  if (selection.length === 0) return { checked: false, indeterminate: false };
  const selected = countSelected(selection);
  return { checked: selected === selection.length, indeterminate: selected > 0 && selected < selection.length };
}

export function categoryState(files: ResolveFile[], selection: boolean[], category: 'video' | 'other') {
  const matches: number[] = [];
  files.forEach((file, index) => {
    const isVideo = isVideoFile(file.fileName);
    if (category === 'video' ? isVideo : !isVideo) matches.push(index);
  });
  if (matches.length === 0) return { disabled: true, checked: false, indeterminate: false };
  const selected = matches.filter(index => Boolean(selection[index])).length;
  return {
    disabled: false,
    checked: selected === matches.length,
    indeterminate: selected > 0 && selected < matches.length,
  };
}

/** Same-name folder is only offered for no-subfile resources or exactly one checked file. */
export function canWrapFolder(files: ResolveFile[], selection: boolean[]): boolean {
  return files.length === 0 || countSelected(selection) === 1;
}

export function canSubmitSelection(files: ResolveFile[], selection: boolean[]): boolean {
  return files.length === 0 || countSelected(selection) > 0;
}

export function buildCreatePayload(args: {
  magnet: string;
  title: string;
  files: ResolveFile[];
  selection: boolean[];
  wrapFolder: boolean;
}): CreateJobPayload {
  const fileIndexes: number[] = [];
  args.files.forEach((file, index) => {
    if (args.selection[index]) fileIndexes.push(file.fileIndex);
  });
  const wrapFolder = canWrapFolder(args.files, args.selection) && Boolean(args.wrapFolder);
  const payload: CreateJobPayload = {
    magnet: args.magnet.trim(),
    name: args.title.trim(),
    selection: { file_indexes: fileIndexes, file_names: [] },
    wrap_folder: wrapFolder,
  };
  if (wrapFolder) {
    payload.wrap_folder_name = wrapFolderCandidate({
      title: args.title,
      files: args.files,
      selection: args.selection,
    });
  }
  return payload;
}

export function selectedCountLabel(count: number): string {
  return `已选${count}项`;
}

/** True only when a resolution result still belongs to the current input magnet. */
export function resolutionStillCurrent(snapshotMagnet: string, currentMagnet: string): boolean {
  const snapshot = String(snapshotMagnet ?? '').trim();
  return snapshot !== '' && snapshot === String(currentMagnet ?? '').trim();
}

/** Legacy direct-submit payload used when Guangyapan lacks /api/integration/resolve. */
export function buildDirectPayload(magnet: string, name: string): { magnet: string; name: string } {
  return { magnet: magnet.trim(), name: name.trim() };
}

/** True only for the backend's "older Guangyapan has no resolve route" 404. */
export function isResolveUnsupported(error: unknown): boolean {
  return typeof error === 'object' && error !== null && (error as { status?: unknown }).status === 404;
}
