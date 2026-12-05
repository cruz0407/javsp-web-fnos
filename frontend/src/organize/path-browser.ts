export type BrowserKind = 'any' | 'directory' | 'file';
export type HistoryKey = 'scrape' | 'schedule' | 'preset-output';
export type BrowserEntry = {
  kind: 'file' | 'directory'; path: string; name: string;
  scraped?: boolean; unscraped?: number; size?: number; mtime?: number;
};
export type PathHistory = { last?: string; recent?: string[] };
export type PathHistories = Record<string, PathHistory | undefined>;

export type Crumb = { label: string; path: string };

/** 根目录始终可见；每一级只使用容器内的绝对路径。 */
export function breadcrumbs(path: string): Crumb[] {
  const parts = String(path || '/').split('/').filter(Boolean);
  return [{ label: '根目录', path: '/' }, ...parts.map((part, index) => ({
    label: part, path: '/' + parts.slice(0, index + 1).join('/'),
  }))];
}

/** 地址栏只接受容器内绝对路径。 */
export function absolutePath(value: string): string | undefined {
  const path = String(value || '').trim();
  return path.startsWith('/') ? path : undefined;
}

/** 只看未刮削时保留仍有未刮削视频的目录；已刮削目录与视频一起隐藏。 */
export function visibleEntries(entries: BrowserEntry[], filter: string, onlyUnscraped: boolean): BrowserEntry[] {
  const query = filter.trim().toLowerCase();
  let result = entries;
  if (onlyUnscraped) result = result.filter(entry => entry.kind === 'directory'
    ? entry.unscraped === undefined || entry.unscraped > 0
    : entry.scraped !== true);
  if (!query) return result;
  return result.filter(entry => entry.name.toLowerCase().includes(query));
}

/** 选中文件夹即可直接回填，目录模式只接受文件夹。 */
export function browserChoice(kind: BrowserKind, currentPath: string | undefined, selected?: BrowserEntry): string | undefined {
  if (kind === 'file') return selected?.kind === 'file' ? selected.path : undefined;
  if (kind === 'directory') return selected?.kind === 'directory' ? selected.path : currentPath;
  return selected?.path ?? currentPath;
}

export function browserChoiceLabel(kind: BrowserKind, selected?: BrowserEntry): string {
  if (selected?.kind === 'file' && kind !== 'directory') return '选择此文件';
  if (selected?.kind === 'directory' && kind !== 'file') return '选择此文件夹';
  if (kind === 'file') return '选择视频文件';
  return '选择当前文件夹';
}

/** 空目录提示必须随模式变化：只选视频时不能引导用户选择当前文件夹。 */
export function emptyHint(kind: BrowserKind, filtered: boolean): string {
  if (filtered) return '清除筛选后重试，或打开其他目录。';
  return kind === 'file'
    ? '此文件夹没有视频文件，请返回上一级或更换目录。'
    : '可以选择当前文件夹，或返回上一级。';
}

export function entrySelectable(kind: BrowserKind, entry: BrowserEntry): boolean {
  return entry.kind === 'directory' || kind !== 'directory';
}

export function formatBytes(size?: number): string {
  const value = Number(size) || 0;
  if (value < 1024) return value + ' B';
  const units = ['KB', 'MB', 'GB', 'TB'];
  let index = -1;
  let current = value;
  do { current /= 1024; index += 1; } while (current >= 1024 && index < units.length - 1);
  return current.toFixed(current >= 100 ? 0 : 1) + ' ' + units[index];
}

export function formatMtime(seconds?: number): string {
  const value = Number(seconds) || 0;
  if (!value) return '';
  return new Date(value * 1000).toLocaleDateString();
}
