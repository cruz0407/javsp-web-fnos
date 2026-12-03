import type { TaskList } from '../../types';

const imageLabels: Record<string, string> = {
  pending: '等待处理', downloading: '下载中', running: '处理中', completed: '已保存', done: '已保存',
  failed: '失败', duplicate: '已剔除 · 重复图片', rolled_back: '已回滚', skipped: '已跳过',
};

export const imageLabel = (status?: string) => status ? imageLabels[status] || status : '无进度记录';

export function scrapeTaskPage({ offset, limit, total }: Pick<TaskList, 'offset' | 'limit' | 'total'>) {
  return {
    previous: offset > 0 ? Math.max(0, offset - limit) : undefined,
    next: offset + limit < total ? offset + limit : undefined,
    first: total ? offset + 1 : 0,
    last: Math.min(offset + limit, total),
  };
}
