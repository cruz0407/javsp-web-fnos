import type { Task } from '../../types';

const NFO_SUFFIX = /\.nfo$/i;

/** Describe the NFO shown on the film detail. Disk evidence wins over task records. */
export function nfoLabel(task: Task): string {
  const generated = task.file_organizer?.generated_files?.find(value => NFO_SUFFIX.test(value));
  if (task.nfo_file) return `已存在 · ${task.nfo_file}`;
  if (task.nfo_status === 'unknown') {
    return generated
      ? `任务报告已生成 · ${generated}（目录不可读，未核对）`
      : '无法确认 · 目录不可读、未映射或 NFO 无法对应本片';
  }
  if (task.nfo_status === 'missing') {
    return generated ? '任务报告曾生成 NFO，但目录中已找不到' : '目录中没有 NFO';
  }
  if (task.availability?.nfo === false) return '索引报告缺少 NFO';
  if (generated) return `任务报告已生成 · ${generated}`;
  if (task.availability?.nfo) return '索引报告已存在';
  return task.task_type === 'media' ? '媒体库条目，未核对本地 NFO' : '尚未检查';
}
