import { useEffect } from 'react';
import { useMutation } from '@tanstack/react-query';
import { Link } from 'react-router-dom';
import { errorMessage, post, taskUrl } from '../api';
import { activeTask, client, useTask } from '../query';
import type { Decision, Task } from '../types';
import { Button, Facts, Failure, State, filmRoute, leaf, metadata, stateLabel } from '../ui';

const imageLabels: Record<string, string> = {
  pending: '等待处理', downloading: '下载中', running: '处理中', completed: '已保存', done: '已保存',
  failed: '失败', duplicate: '已剔除 · 重复图片', rolled_back: '已回滚', skipped: '已跳过',
};
const imageLabel = (status?: string) => status ? imageLabels[status] || status : '无进度记录';
export function refreshRecords() {
  return client.invalidateQueries({ predicate: query => typeof query.queryKey[0] === 'string' && /^\/api\/tasks\?view=(manual|overview)&/.test(query.queryKey[0]) });
}

export function Decisions({ items }: { items: Decision[] }) {
  if (!items.length) return <p>此范围没有支持的视频文件。</p>;
  return <><ul className="decisions">{items.slice(0, 100).map(item => <li key={item.path}>
    <div className="section-heading"><strong>{item.name || leaf(item.path)}</strong><span className={`chip ${['review', 'deferred'].includes(item.state) ? 'warning' : ''}`}>{item.label || '待检查'}</span></div>
    <p>{item.reason || '未记录原因'}</p><code>{item.path}</code>{item.nfo && <p>已有 NFO · {item.nfo}</p>}
  </li>)}</ul>{items.length > 100 && <p>展示前 100 条，检查包含全部文件。</p>}</>;
}

function TaskDetails({ task, refresh }: { task: Task; refresh: () => unknown }) {
  const images = task.progress?.images;
  const scan = task.scan;
  const files = task.file_organizer?.organized_files;
  const log = task.log_entries?.length ? task.log_entries.map(item => [item.message, item.detail].filter(Boolean).join(' · ')) : task.log_tail;
  const code = metadata(task).dvdid || leaf(task.input_directory).match(/(?:FC2[-_ ]*(?:PPV[-_ ]*)?\d{5,}|[a-z]{2,12}[-_]\d{2,8}|\d{6}[-_]\d{2,4})/i)?.[0]?.toUpperCase();
  const retry = useMutation({ mutationFn: () => post(`${taskUrl(task.id)}/images/retry`), onSuccess: refresh });
  const imageErrors = images?.errors?.filter(item => item.kind === 'cover' || !images.fanart_results?.[String(item.current)]);
  return <section className="panel task-detail">
    <div className="section-heading"><h2>{task.file_name || task.name || '任务详情'}</h2><span className="chip">{stateLabel(task.status)}</span></div>
    <Facts values={[
      ['番号', code], ['源路径', task.input_directory], ['预设', task.preset_name || task.preset_id], ['实际整理目录', task.progress?.output?.save_dir],
    ]} />
    {task.error && <p className="error-text" role="alert">{task.error}</p>}
    {task.incremental_reason && <p>{task.incremental_reason}</p>}
    {(task.metadata_override || task.backfill) && <p className="notice">此任务有人工提供的资料。</p>}
    {Boolean(files?.length) && <details><summary>实际输出文件（{files?.length}）</summary><ul>{files?.map(file => <li key={file}><code>{file}</code></li>)}</ul></details>}
    {scan ? <section><h3>扫描判断</h3><p>{scan.message}</p><p>创建 {scan.created_tasks ?? 0} 个子任务</p>
      {!!scan.decisions?.length && <Decisions items={scan.decisions} />}
    </section> : <section><h3>图片进度</h3><p>封面优先 · {imageLabel(images?.cover_status)}</p><p>剧照已保存 {images?.fanart_done ?? 0} / {images?.fanart_total ?? 0}</p>
      {images?.fanart_results && <ol className="picture-progress">{Object.entries(images.fanart_results).map(([index, item]) =>
        <li key={index}>第 {index} 张 · {imageLabel(item.status)}{item.error ? `（${item.error}）` : ''}</li>)}</ol>}
      {!!imageErrors?.length && <ul className="error-text">{imageErrors.map(({ error, kind, current }, index) => <li key={`${kind}-${current}-${index}`}>{error}</li>)}</ul>}
    </section>}
    <div className="actions">
      {task.status === 'succeeded' && task.task_type !== 'scan' && <Link to={filmRoute(task.id)} className="button">查看影片详情</Link>}
      {['failed', 'cancelled'].includes(task.status) && <Link to={`/organize/${encodeURIComponent(task.id)}`} className="button">检查路径并重试</Link>}
      {(task.image_retry_available || task.image_retry_running) && <Button disabled={retry.isPending || task.image_retry_running} onClick={() => retry.mutate()}>{task.image_retry_running ? '正在重试图片…' : '重试失败图片'}</Button>}
      <Button onClick={refresh}>刷新任务</Button>
    </div>
    {retry.isError && <p role="alert" className="error-text">{errorMessage(retry.error)}</p>}
    {Boolean(log?.length) && <details><summary>任务日志</summary><pre>{log?.join('\n')}</pre></details>}
  </section>;
}

export function TaskInspector({ id }: { id: string }) {
  const query = useTask(id);
  const task = query.data;
  const status = task?.status;
  useEffect(() => {
    if (status && !activeTask({ id, status })) void refreshRecords();
  }, [id, status]);
  if (query.isError) return <Failure title="任务加载失败" error={query.error} retry={query.refetch} />;
  if (!task) return <State mode="loading" title="正在读取任务" />;
  return <TaskDetails task={task} refresh={query.refetch} />;
}
