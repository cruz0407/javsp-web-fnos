import { Link } from 'react-router-dom';
import { useTask } from '../query';
import type { ScanSubmission } from '../types';
import { errorMessage } from '../api';
import { Button, Facts, stateLabel, taskRoute } from '../ui';
import { Decisions } from './TaskInspector';

export function ScanFeedback({ submission, selected, onSelect }: {
  submission: ScanSubmission; selected?: string; onSelect?: (id: string) => void;
}) {
  const task = submission.response.tasks[0];
  const query = useTask(task?.id);
  const current = query.data ?? task;
  const stopping = Boolean(submission.response.stopping);
  const reused = Boolean(submission.response.reused);
  const scan = current?.scan;
  const finished = current?.finished_at ? new Date(current.finished_at).toLocaleString('zh-CN', { hour12: false }) : undefined;
  const status = current?.task_type === 'scan' ? ({ queued: '排队中', running: '扫描中' } as Record<string, string>)[current.status] || stateLabel(current.status) : stateLabel(current?.status ?? '');
  const message = stopping ? '原扫描正在退出，本次没有创建新任务。请稍后重新提交。'
    : query.isError ? `扫描状态读取失败：${errorMessage(query.error)}`
      : current?.error || scan?.message || (current ? '已提交，等待后台读取路径。' : '正在读取扫描任务。');
  return <section className="panel scan-feedback" aria-label="本次扫描" data-task-id={current?.id}>
    <div className="section-heading"><div><h2>本次扫描</h2>
      <small>{reused ? '同范围已有扫描，跟踪原任务' : stopping ? '未创建任务' : '后台扫描，进度原地更新'}</small></div>
      {current && <span className={`chip${current.status === 'failed' ? ' warning' : ''}`}>{status}</span>}</div>
    {reused && !stopping && <p className="notice">同范围已有扫描，已跟踪原任务 {current?.id}。</p>}
    {stopping && <p className="notice">{message}</p>}
    {!stopping && <p className="scan-feedback-message" role="status" aria-live="polite">{message}</p>}
    {!stopping && current && <Facts values={[
      ['任务', current.id], ['源路径', current.input_directory], ['预设', current.preset_name || current.preset_id],
      ['发现视频', String(scan?.discovered_files ?? 0)], ['创建子任务', String(scan?.created_tasks ?? 0)], ['跳过', String(scan?.skipped_active ?? 0)],
      ...(scan?.incremental_counts ? [['智能判断', Object.entries(scan.incremental_counts).map(([key, value]) => `${key} ${value}`).join(' · ')] as [string, string]] : []),
      ...(finished ? [['完成时间', finished] as [string, string]] : []),
    ]} />}
    {!stopping && !!scan?.decisions?.length && <details><summary>智能判断与跳过原因（{scan.decisions_total ?? scan.decisions.length}）</summary>
      <Decisions items={scan.decisions} /></details>}
    {!stopping && current && <div className="actions">
      {onSelect && <Button onClick={() => onSelect(current.id)}>{selected === current.id ? '正在查看详情' : '在工作台查看详情'}</Button>}
      <Link className="button" to={taskRoute(current.id)}>打开独立详情页</Link>
    </div>}
  </section>;
}
