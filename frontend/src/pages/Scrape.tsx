import { useEffect, useState } from 'react';
import type { FormEvent } from 'react';
import { Link } from 'react-router-dom';
import { RefreshCw } from 'lucide-react';
import { errorMessage, post } from '../api';
import { imageLabel, pruneRetrySelection, retryableTask, retryLimit, scrapeTaskPage, selectRetryable } from '../features/scrape/model';
import { useApi } from '../query';
import type { BatchRetryResult, TaskList } from '../types';
import { Button, Failure, State, stateLabel, taskRoute } from '../ui';
import { Confirm } from '../features/settings/controls';
import '../features/scrape/scrape.css';

const statusFilters = [
  ['running', '执行中', 'executing'], ['queued', '排队中', 'queued'], ['failed', '失败', 'failed'], ['succeeded', '已完成', 'succeeded'],
] as const;
const sources: Record<string, string> = { manual: '手动', schedule: '定时', download: '下载联动' };

type ScrapeTasks = Omit<TaskList, 'items'> & {
  items: (TaskList['items'][number] & { source?: string })[];
  metrics: Record<typeof statusFilters[number][2] | 'total', number>;
};

export function ScrapeQueue({ inspected, onSelect, onDetail }: { inspected?: string; onSelect: (id: string) => void; onDetail?: (id: string) => void }) {
  const [status, setStatus] = useState('');
  const [offset, setOffset] = useState(0);
  const [search, setSearch] = useState('');
  const [searchInput, setSearchInput] = useState('');
  const [clear, setClear] = useState<'completed' | 'failed'>();
  const [actionBusy, setActionBusy] = useState('');
  const [actionMessage, setActionMessage] = useState('');
  const [selected, setSelected] = useState<Set<string>>(() => new Set());
  const [batchConfirm, setBatchConfirm] = useState(false);
  const [batchResult, setBatchResult] = useState<BatchRetryResult>();
  const params = new URLSearchParams({ view: 'all', limit: '12', offset: String(offset) });
  if (status) params.set('status', status);
  if (search) params.set('query', search);
  const query = useApi<ScrapeTasks>(`/api/tasks?${params}`, data => data?.metrics.executing || data?.metrics.queued ? 2500 : 10000);
  const page = query.data;
  const paging = page && scrapeTaskPage(page);
  const retryable = page?.items.filter(retryableTask) ?? [];

  useEffect(() => {
    if (page) setSelected(current => pruneRetrySelection(current, page.items));
  }, [page]);

  function filter(value: string) {
    setStatus(value);
    setOffset(0);
  }
  function submitSearch(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    setSearch(searchInput.trim());
    setOffset(0);
  }
  async function taskAction(id: string, action: 'retry' | 'cancel') {
    setActionBusy(`${action}-${id}`); setActionMessage('');
    try {
      await (action === 'retry' ? post('/api/tasks/retry-batch', { ids: [id] }) : post(`/api/tasks/${encodeURIComponent(id)}/cancel`));
      setActionMessage(action === 'retry' ? '已提交重试，新的扫描任务会出现在列表中。' : '已请求取消任务。');
      await query.refetch();
    } catch (error) { setActionMessage(errorMessage(error)); }
    finally { setActionBusy(''); }
  }
  async function retrySelected() {
    const ids = [...selected];
    if (!ids.length) throw new Error('没有已选择的可重试任务，请关闭后重新选择。');
    const result = await post<BatchRetryResult>('/api/tasks/retry-batch', { ids });
    setSelected(new Set());
    setBatchResult(result);
    await query.refetch();
  }
  async function retryImages(id: string) {
    setActionBusy(`images-${id}`); setActionMessage('');
    try {
      await post(`/api/tasks/${encodeURIComponent(id)}/images/retry`);
      setActionMessage('已提交图片重试，进度会随任务刷新。');
      await query.refetch();
    } catch (error) { setActionMessage(errorMessage(error)); }
    finally { setActionBusy(''); }
  }
  async function clearTasks() {
    if (!clear) return;
    setActionBusy(clear); setActionMessage('');
    try {
      await post(clear === 'completed' ? '/api/tasks/completed/clear' : '/api/tasks/failed/clear');
      setClear(undefined); await query.refetch(); setActionMessage(clear === 'completed' ? '已清理完成记录。' : '已清理失败记录。');
    } catch (error) { setActionMessage(errorMessage(error)); }
    finally { setActionBusy(''); }
  }

  return <section className="panel scrape-queue" aria-label="任务与进度">
    <div className="scrape-heading"><div><h2>任务与进度</h2><p>手动、定时和下载联动任务；点「日志」查看实时进度，点「影片详情」查看封面、来源与剧照。</p></div>
      <div className="actions"><Button disabled={actionBusy !== ''} onClick={() => setClear('completed')}>清理已完成</Button>
        <Button disabled={actionBusy !== ''} onClick={() => setClear('failed')}>清理失败</Button>
        <Button disabled={query.isFetching} onClick={() => void query.refetch()}><RefreshCw size={16} aria-hidden />刷新任务</Button></div></div>
    {actionMessage && <p role="status">{actionMessage}</p>}
    <div className="scrape-metrics" role="group" aria-label="全局任务状态">
      {statusFilters.map(([value, label, metric]) => <Button key={value} aria-pressed={value === status} onClick={() => filter(value)}>
        <strong>{page?.metrics[metric] ?? '—'}</strong><span>{label}</span>
      </Button>)}
    </div>
    <form className="filter-bar" onSubmit={submitSearch}>
      <label>搜索任务<input type="search" placeholder="路径、标题、番号或演员" value={searchInput} onChange={event => setSearchInput(event.target.value)} /></label>
      <label>任务状态<select value={status} onChange={event => filter(event.target.value)}>
        <option value="">全部</option>{statusFilters.map(([value, label]) => <option key={value} value={value}>{label}</option>)}
        <option value="cancelled">已取消</option>
      </select></label>
      <Button type="submit">搜索</Button>
    </form>
    {page && (page.items.length > 0 || selected.size > 0) && <div className="scrape-selection" role="group" aria-label="批量重试任务">
      <span>已选 <b>{selected.size}</b> / {retryLimit}</span>
      <Button disabled={!retryable.length} onClick={() => setSelected(current => selectRetryable(current, page.items))}>选择本页可重试</Button>
      <Button disabled={!selected.size} onClick={() => setSelected(new Set())}>取消选择</Button>
      <Button className="primary" disabled={!selected.size} onClick={() => { setBatchResult(undefined); setBatchConfirm(true); }}>重试所选任务</Button>
    </div>}
    {batchResult && <BatchRetryFeedback result={batchResult} />}
    {query.isError ? <Failure title="任务列表加载失败" error={query.error} retry={query.refetch} /> : !page ? <State mode="loading" title="正在读取任务" /> : <>
      {page.warnings?.map((warning, index) => <p key={index} className="notice">{typeof warning === 'string' ? warning : warning.error || warning.message || warning.name}</p>)}
      {!page.items.length ? <State title={status || search ? '没有符合条件的任务' : '暂无刮削任务'}
        detail={status || search ? '更改筛选条件后再查看。' : '提交扫描后，任务会显示在这里。'} /> : <>
        <ul className="scrape-tasks">{page.items.map(task => {
          const selectable = retryableTask(task);
          const checked = selected.has(task.id);
          const images = task.progress?.images;
          const stills = Object.entries(images?.fanart_results ?? {}).sort(([left], [right]) => Number(left) - Number(right));
          const imageErrors = images?.errors ?? [];
          const hasImageProgress = task.task_type !== 'scan' && Boolean(images?.cover_status || images?.fanart_total || stills.length || imageErrors.length);
          return <li key={task.id}>
            <div className={`scrape-task-main${checked ? ' is-selected' : ''}${task.id === inspected ? ' is-inspected' : ''}`} data-selected={task.id === inspected ? 'true' : undefined}>
              {selectable && <label className="scrape-task-select">
                <input type="checkbox" checked={checked} disabled={!checked && selected.size >= retryLimit}
                  onChange={event => setSelected(current => {
                    const next = new Set(current);
                    if (event.target.checked && next.size < retryLimit) next.add(task.id); else next.delete(task.id);
                    return next;
                  })} aria-label={`选择重试 ${task.name || task.file_name || task.id}`} />
                <span>选择重试</span>
              </label>}
              <Link to={taskRoute(task.id)}>
                <div className="scrape-heading"><strong>{task.name || task.file_name || task.id}</strong>
                  <span className={`chip${task.status === 'failed' ? ' warning' : ''}`}>{stateLabel(task.status)}</span></div>
                <small>{sources[task.source || 'manual'] ?? task.source}{task.task_type === 'scan' ? ' · 扫描' : task.task_type === 'artwork_repair' ? ' · 补图' : ''}{task.preset_name ? ` · ${task.preset_name}` : ''}</small>
                {task.task_type === 'scan' && task.scan && <div className="scrape-scan-state">
                  <p role="status">{task.scan.message || '等待扫描'}</p>
                  <small>发现 {task.scan.discovered_files ?? 0} 个视频 · 创建 {task.scan.created_tasks ?? 0} 个影片任务{task.scan.skipped_active ? ` · 跳过 ${task.scan.skipped_active} 个已在队列中的影片` : ''}</small>
                </div>}
                {task.error && <p className="error-text">{task.error}</p>}
              </Link>
            {hasImageProgress && <div className="scrape-progress">
              {images?.cover_status && <span>封面 {imageLabel(images.cover_status)} · 剧照 {images.fanart_done ?? 0}/{images.fanart_total ?? 0}</span>}
              {!!stills.length && <details><summary>逐张进度</summary><ol className="scrape-image-list">
                {stills.map(([index, item]) => <li key={index}>第 {index} 张 · {imageLabel(item.status)}{item.error ? `（${item.error}）` : ''}</li>)}
              </ol></details>}
              {!!imageErrors.length && <ul className="error-text scrape-image-list">
                {imageErrors.map(({ error, kind, current }, index) => <li key={`${kind}-${current}-${index}`}>{error}</li>)}
              </ul>}
            </div>}
            <div className="actions">
              <Button aria-pressed={task.id === inspected} onClick={() => onSelect(task.id)}>{task.id === inspected ? '正在查看日志' : '日志'}</Button>
              {onDetail && <Button onClick={() => onDetail(task.id)}>{task.task_type === 'scan' ? '详细结果' : '影片详情'}</Button>}
              {['failed', 'cancelled'].includes(task.status) && <Button disabled={actionBusy !== ''} onClick={() => void taskAction(task.id, 'retry')}>重试</Button>}
              {['queued', 'running'].includes(task.status) && <Button disabled={actionBusy !== ''} onClick={() => void taskAction(task.id, 'cancel')}>取消</Button>}
              {(task.image_retry_available || task.image_retry_running) && <Button disabled={actionBusy !== '' || task.image_retry_running} onClick={() => void retryImages(task.id)}>
                {task.image_retry_running ? '正在重试图片…' : '重试失败图片'}</Button>}
            </div></div>
          </li>;
        })}</ul>
        {paging && <div className="scrape-heading scrape-pagination">
          <small>第 {paging.first}–{paging.last} 条，共 {page.total} 条</small>
          <div className="actions"><Button disabled={paging.previous === undefined} onClick={() => setOffset(paging.previous!)}>上一页</Button>
            <Button disabled={paging.next === undefined} onClick={() => setOffset(paging.next!)}>下一页</Button></div>
        </div>}
      </>}
    </>}
    {clear && <Confirm title={clear === 'completed' ? '清理已完成任务' : '清理失败任务'} label="确认清理" onClose={() => setClear(undefined)} action={clearTasks}
      detail={clear === 'completed' ? '将删除已完成的扫描与图片修复记录，不会删除已整理文件。' : '将删除失败任务记录，不会删除源文件或已生成资料。'} />}
    {batchConfirm && <Confirm title="批量重试失败任务" label="确认批量重试" onClose={() => setBatchConfirm(false)} action={retrySelected}
      detail={`按原文件清单和原预设重新刮削这 ${selected.size} 条失败/停止任务。已有 NFO 也会重新获取资料，原记录会保留；状态变化、正在补图或正在搜索封面的任务会被跳过并逐项说明。`} />}
  </section>;
}

function BatchRetryFeedback({ result }: { result: BatchRetryResult }) {
  const count = Number(result.count) || 0;
  const skipped = result.skipped ?? [];
  return <div className={`scrape-batch-result${count ? '' : ' is-warning'}`} role="status" aria-live="polite">
    <p>{count ? `已提交 ${count} 条重试扫描。` : '没有任务符合重试条件，未提交重试。'}
      {skipped.length ? `跳过 ${skipped.length} 条：` : ''}</p>
    {skipped.length > 0 && <ul>{skipped.map((item, index) => <li key={`${item.id}-${index}`}>
      <strong>{item.name || item.id}</strong>：{item.reason}
    </li>)}</ul>}
  </div>;
}
