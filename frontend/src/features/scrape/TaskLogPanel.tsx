import { useLayoutEffect, useRef } from 'react';
import { RefreshCw } from 'lucide-react';
import { errorMessage, taskUrl } from '../../api';
import { activeTask, useTask } from '../../query';
import { Button, Failure, State, stateLabel } from '../../ui';
import type { Task } from '../../types';

function logLines(task: Task) {
  return task.log_entries?.length
    ? task.log_entries.map(item => [item.message, item.detail].filter(Boolean).join(' · '))
    : task.log_tail;
}

export function TaskLogPanel({ id, onClose, onDetail }: {
  id: string; onClose: () => void; onDetail: (id: string, scan?: boolean) => void;
}) {
  const query = useTask(id);
  const task = query.data;
  const log = useRef<HTMLPreElement>(null);
  const follow = useRef(true);
  const text = task ? (logLines(task)?.join('\n') || '暂无日志，任务开始后会持续更新。') : '正在读取任务日志…';
  useLayoutEffect(() => {
    const element = log.current;
    if (!element || !follow.current) return;
    element.scrollTop = element.scrollHeight;
  }, [text]);
  return <section className="panel scrape-log-panel" id="workbench-task-detail" aria-label="任务详情">
    <div className="section-heading"><div><h2>{task?.name || task?.file_name || '任务日志'}</h2>
      <small>{task ? (task.scan?.message || task.error || (activeTask(task) ? '实时刷新中' : '任务已结束')) : '正在读取任务'}</small></div>
      <div className="actions">{task && <span className={`chip${task.status === 'failed' ? ' warning' : ''}`}>{stateLabel(task.status)}</span>}
        <Button onClick={() => onDetail(id, task?.task_type === 'scan')}>{task?.task_type === 'scan' ? '详细结果' : '影片详情'}</Button>
        <Button onClick={() => void query.refetch()} disabled={query.isFetching}><RefreshCw size={15} aria-hidden />刷新</Button>
        <Button onClick={onClose}>关闭</Button></div></div>
    {query.isError ? <Failure title="任务加载失败" error={errorMessage(query.error)} retry={query.refetch} />
      : !task ? <State mode="loading" title="正在读取任务" /> : <>
        <dl className="facts scrape-log-facts">
          <div><dt>源路径</dt><dd>{task.input_directory || '未记录'}</dd></div>
          <div><dt>当前阶段</dt><dd>{task.scan?.message || (activeTask(task) ? '正在执行' : stateLabel(task.status))}</dd></div>
          {task.task_type === 'scan' && <div><dt>扫描进度</dt><dd>发现 {task.scan?.discovered_files ?? 0} 个视频 · 创建 {task.scan?.created_tasks ?? 0} 个子任务</dd></div>}
          {task.progress?.images && <div><dt>图片进度</dt><dd>封面 {task.cover_count ? '已下载' : '未完成'} · 剧照 {task.fanart_count ?? 0} 张</dd></div>}
        </dl>
        <pre ref={log} className="task-log" aria-label="当前任务日志" onScroll={event => {
          const element = event.currentTarget;
          follow.current = element.scrollHeight - element.scrollTop - element.clientHeight < 32;
        }}>{text}</pre>
        <p className="scrape-log-note">预览地址：<a href={taskUrl(task.id)}>独立任务页</a></p>
      </>}
  </section>;
}
