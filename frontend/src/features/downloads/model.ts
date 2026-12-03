export type Download = {
  hash: string; name: string; managed: boolean; state: string; progress: number; size: number;
  seeds: number; peers: number; download_speed: number; upload_speed: number; eta: number;
  ratio: number; popularity: number; category: string; tags: string; added_on: number; completed_on: number;
};
export type DownloadSnapshot = { id: string; name: string; items: Download[]; error?: string; refreshing?: boolean; updated_at?: string };
export type DownloadList = { takeover_enabled: boolean; downloaders: DownloadSnapshot[] };

export function tagList(tags: string) { return tags.split(',').map(tag => tag.trim()).filter(Boolean); }
export function bytes(value: number) {
  if (value < 1024) return `${value} B`;
  const power = Math.min(4, Math.floor(Math.log(value) / Math.log(1024)));
  return `${(value / 1024 ** power).toFixed(1)} ${['B', 'KiB', 'MiB', 'GiB', 'TiB'][power]}`;
}

const states: Record<string, string> = {
  downloading: '下载中', stalledDL: '等待下载', uploading: '做种中', stalledUP: '等待上传',
  pausedDL: '已暂停', pausedUP: '已暂停', stoppedDL: '已停止', stoppedUP: '已完成',
  queuedDL: '下载排队', queuedUP: '上传排队', checkingDL: '校验中', checkingUP: '校验中',
  checkingResumeData: '校验中', metaDL: '读取元数据', forcedMetaDL: '读取元数据',
  forcedDL: '强制下载', forcedUP: '强制做种', moving: '移动中', error: '失败', missingFiles: '缺失文件',
};
export const downloadState = (state: string) => states[state] || state || '未知';
export function eta(seconds: number) {
  if (seconds < 0 || seconds >= 8640000) return '—';
  if (seconds >= 3600) return `${Math.floor(seconds / 3600)} 小时 ${Math.floor(seconds % 3600 / 60)} 分`;
  if (seconds >= 60) return `${Math.floor(seconds / 60)} 分 ${seconds % 60} 秒`;
  return `${seconds} 秒`;
}
