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
};

// Must stay aligned with Guangyapan's cloud-add file filter.
export const VIDEO_EXTENSIONS = ['mp4', 'mkv', 'avi', 'mov', 'wmv', 'flv', 'webm', 'ts', 'm4v', 'iso', 'rmvb'];

export const WRAP_FOLDER_HINT = '勾选后将在目标目录下创建与任务同名的文件夹，并把选中的单个文件放进去';

export const RESOLVE_UNSUPPORTED_NOTICE = '光鸭版本不支持任务解析，已按原方式提交';

export function extensionOf(fileName: string): string {
  const base = String(fileName || '').split(/[\\/]/).pop() || '';
  const dot = base.lastIndexOf('.');
  if (dot < 0 || dot === base.length - 1) return '';
  return base.slice(dot + 1).toLowerCase();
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
  return {
    magnet: args.magnet.trim(),
    name: args.title.trim(),
    selection: { file_indexes: fileIndexes, file_names: [] },
    wrap_folder: canWrapFolder(args.files, args.selection) && Boolean(args.wrapFolder),
  };
}

export function selectedCountLabel(count: number): string {
  return `已选${count}项`;
}

/** Legacy direct-submit payload used when Guangyapan lacks /api/integration/resolve. */
export function buildDirectPayload(magnet: string, name: string): { magnet: string; name: string } {
  return { magnet: magnet.trim(), name: name.trim() };
}

/** True only for the backend's "older Guangyapan has no resolve route" 404. */
export function isResolveUnsupported(error: unknown): boolean {
  return typeof error === 'object' && error !== null && (error as { status?: unknown }).status === 404;
}
