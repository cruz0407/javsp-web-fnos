import { useEffect, useRef, useState } from 'react';
import type { FormEvent } from 'react';
import { Link, useNavigate } from 'react-router-dom';
import { useQueryClient } from '@tanstack/react-query';
import { RefreshCw } from 'lucide-react';
import { errorMessage, post } from '../api';
import { gapPlanLabel, imageLabel, pruneRetrySelection, retryableTask, retryLimit, scrapeTaskPage, selectRetryable, singleRetryMessage, withoutSelection } from '../features/scrape/model';
import type { WorkbenchSnapshot } from '../features/scrape/model';
import { useApi, useTask } from '../query';
import type { BatchRetryResult, ScanSubmission, Task, TaskList } from '../types';
import { Button, Failure, State, stateLabel, taskRoute } from '../ui';
import { Confirm } from '../features/settings/controls';
import '../features/scrape/scrape.css';

const statusFilters = [
  ['', '全部', 'total'], ['cancelled', '已取消', 'cancelled'], ['running', '执行中', 'executing'],
  ['queued', '排队中', 'queued'], ['failed', '失败', 'failed'], ['succeeded', '已完成', 'succeeded'],
] as const;
const sources: Record<string, string> = { manual: '手动', schedule: '定时', download: '下载联动' };

type ScrapeMetrics = {
  total: number; running: number; executing: number; queued: number; failed: number; succeeded: number;
  cancelled: number; latest_status?: string;
};
type ScrapeTasks = Omit<TaskList, 'items'> & {
  items: (TaskList['items'][number] & { source?: string })[];
  metrics: ScrapeMetrics;
};

type ScrapeTaskRowProps = {
  task: Task; focused?: boolean; pinned?: boolean;
  checked: boolean; selectedCount: number; busy: boolean;
  onOpen: (id: string) => void;
  onToggle: (id: string, checked: boolean) => void;
  onAction: (id: string, action: 'retry' | 'cancel') => void;
  onRetryImages: (id: string) => void;
};

function ScrapeTaskRow({ task, focused = false, pinned = false, checked, selectedCount, busy,
  onOpen, onToggle, onAction, onRetryImages }: ScrapeTaskRowProps) {
  const selectable = retryableTask(task);
  const images = task.progress?.images;
  const stills = Object.entries(images?.fanart_results ?? {}).sort(([left], [right]) => Number(left) - Number(right));
  const imageErrors = images?.errors ?? [];
  const fanartProgress = images?.fanart_total !== undefined || images?.fanart_done !== undefined;
  const hasImageProgress = task.task_type !== 'scan' && Boolean(images?.cover_status || fanartProgress || stills.length || imageErrors.length);
  const canRetry = ['failed', 'cancelled'].includes(task.status);
  const canCancel = ['queued', 'running'].includes(task.status);
  const canRetryImages = Boolean(task.image_retry_available || task.image_retry_running);
  const plan = task.gap_plan;
  const planStatus = gapPlanLabel(task);
  const name = task.name || task.file_name || task.id;
  return <li data-task-id={task.id} data-focus={focused ? 'true' : undefined} data-pinned={pinned ? 'true' : undefined}>
    <div className={`scrape-task-main${checked ? ' is-selected' : ''}${focused ? ' is-focus' : ''}`}>
      <Link className="scrape-task-entry" to={taskRoute(task.id)} aria-label={`查看任务 ${name} 的详情与日志`} title={name}
        onClick={event => {
          if (event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
          event.preventDefault();
          onOpen(task.id);
        }} />
      {pinned && <p className="scrape-focus-flag">当前筛选或分页未包含本次扫描，已临时置顶。</p>}
      <div className="scrape-task-body">
        <div className="scrape-task-head">
          <strong className="scrape-task-title">{name}</strong>
          <span className={`chip scrape-task-status${task.status === 'failed' ? ' warning' : ''}`}>{planStatus || stateLabel(task.status)}</span>
        </div>
        <div className="scrape-task-meta">
          {selectable && <label className="scrape-task-select">
            <input type="checkbox" checked={checked} disabled={!checked && selectedCount >= retryLimit}
              onChange={event => onToggle(task.id, event.target.checked)} aria-label={`选择重试 ${name}`} />
            <span>选择重试</span>
          </label>}
          <small className="scrape-task-source">{sources[task.source || 'manual'] ?? task.source}{task.task_type === 'scan' ? ' · 扫描' : task.task_type === 'artwork_repair' ? ' · 补图' : task.task_type === 'preview' ? ' · 补预览' : task.task_type === 'gap' ? (plan ? ' · 智能计划' : ' · 智能补漏') : ''}{task.preset_name ? ` · ${task.preset_name}` : ''}</small>
          {focused && <span className="chip focus">本次扫描</span>}
          {hasImageProgress && <>
            {images?.cover_status && <span className="scrape-task-stat">封面 {imageLabel(images.cover_status)}</span>}
            {fanartProgress && <span className="scrape-task-stat">已处理 {images?.fanart_done ?? 0}/{images?.fanart_total ?? 0} 张</span>}
            {!!stills.length && <details className="scrape-task-stills"><summary>逐张进度</summary><ol className="scrape-image-list">
              {stills.map(([index, item]) => <li key={index}>第 {index} 张 · {imageLabel(item.status)}{item.error ? `（${item.error}）` : ''}</li>)}
            </ol></details>}
          </>}
          {(canRetry || canCancel || canRetryImages) && <div className="scrape-task-actions">
            {canRetry && <Button disabled={busy} onClick={() => onAction(task.id, 'retry')}>重试</Button>}
            {canCancel && <Button disabled={busy} onClick={() => onAction(task.id, 'cancel')}>取消</Button>}
            {canRetryImages && <Button disabled={busy || task.image_retry_running} onClick={() => onRetryImages(task.id)}>
              {task.image_retry_running ? '正在重试图片…' : '重试失败图片'}</Button>}
          </div>}
        </div>
        {plan && <div className="scrape-plan-progress" role="status">
          <span>已检查 <strong>{plan.checked ?? 0}/{plan.total || '—'}</strong></span>
          <span>缺口 <strong>{plan.gap_total ?? 0}</strong></span>
          <span>已创建 <strong>{plan.created ?? 0}</strong></span>
          <span>跳过完整片 <strong>{plan.skipped_complete ?? 0}</strong></span>
          {!!plan.failed && <span className="is-warning">失败 <strong>{plan.failed}</strong></span>}
        </div>}
        {plan?.message && <p className="scrape-plan-message">{plan.message}</p>}
        {task.task_type === 'scan' && task.scan && <div className="scrape-scan-state">
          <p role="status">{task.scan.message || '等待扫描'}</p>
          <small>发现 {task.scan.discovered_files ?? 0} 个视频 · 创建 {task.scan.created_tasks ?? 0} 个影片任务{task.scan.skipped_active ? ` · 跳过 ${task.scan.skipped_active} 个已在队列中的影片` : ''}</small>
        </div>}
        {task.error && <p className="error-text">{task.error}</p>}
        {!!plan?.failures?.length && <ul className="error-text scrape-image-list">
          {plan.failures.map((failure, index) => <li key={`${failure.name}-${index}`}>{failure.name || '未知影片'}：{failure.reason}</li>)}
        </ul>}
        {!!imageErrors.length && <ul className="error-text scrape-image-list">
          {imageErrors.map(({ error, kind, current }, index) => <li key={`${kind}-${current}-${index}`}>{error}</li>)}
        </ul>}
      </div></div>
  </li>;
}

export function ScrapeQueue({ submission, restore }: { submission?: ScanSubmission; restore?: WorkbenchSnapshot }) {
  const navigate = useNavigate();
  const list = useRef<HTMLUListElement>(null);
  const restored = useRef(false);
  const [status, setStatus] = useState(restore?.status ?? '');
  const [offset, setOffset] = useState(restore?.offset ?? 0);
  const [search, setSearch] = useState(restore?.search ?? '');
  const [searchInput, setSearchInput] = useState(restore?.search ?? '');
  const [clear, setClear] = useState<'completed' | 'failed'>();
  const [actionBusy, setActionBusy] = useState('');
  const [actionMessage, setActionMessage] = useState('');
  const [selected, setSelected] = useState<Set<string>>(() => new Set());
  const [batchConfirm, setBatchConfirm] = useState(false);
  const [batchResult, setBatchResult] = useState<BatchRetryResult>();
  const cache = useQueryClient();
  const params = new URLSearchParams({ view: 'all', limit: '12', offset: String(offset) });
  if (status) params.set('status', status);
  if (search) params.set('query', search);
  const query = useApi<ScrapeTasks>(`/api/tasks?${params}`, data => data?.metrics.executing || data?.metrics.queued ? 2500 : 10000);
  const page = query.data;
  const paging = page && scrapeTaskPage(page);
  const retryable = page?.items.filter(retryableTask) ?? [];
  const stopping = Boolean(submission?.response.stopping);
  const reused = Boolean(submission?.response.reused);
  const focus = stopping ? undefined : submission?.response.tasks[0];
  const focusQuery = useTask(focus?.id);
  const focusTask = focusQuery.data ?? focus;
  const pinned = focusTask && !page?.items.some(task => task.id === focusTask.id) ? focusTask : undefined;

  useEffect(() => {
    if (!restore || restored.current || !page) return;
    restored.current = true;
    const frame = requestAnimationFrame(() => {
      window.scrollTo(0, restore.scrollY);
      if (list.current) list.current.scrollTop = restore.listTop;
    });
    return () => cancelAnimationFrame(frame);
  }, [page, restore]);

  useEffect(() => {
    if (!page) return;
    setSelected(current => pruneRetrySelection(current, page.items));
    if (page.offset !== offset) {
      setOffset(page.offset);
      // The clamped page may already exist in cache; invalidate it so it cannot
      // show the pre-deletion counts from a previously loaded page.
      void cache.invalidateQueries({ predicate: query => {
        const key = query.queryKey[0];
        return typeof key === 'string' && key.startsWith('/api/tasks?');
      } });
    }
  }, [page]);

  useEffect(() => {
    if (submission) void query.refetch();
  }, [submission?.submittedAt]);

  function openTask(id: string) {
    navigate(taskRoute(id), { state: { workbench: {
      search, status, offset, scrollY: window.scrollY, listTop: list.current?.scrollTop ?? 0,
    } } });
  }
  function toggleSelected(id: string, checked: boolean) {
    setSelected(current => {
      const next = new Set(current);
      if (checked && next.size < retryLimit) next.add(id); else next.delete(id);
      return next;
    });
  }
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
      if (action === 'retry') {
        const result = await post<BatchRetryResult>('/api/tasks/retry-batch', { ids: [id] });
        setActionMessage(singleRetryMessage(result, id));
      } else {
        await post(`/api/tasks/${encodeURIComponent(id)}/cancel`);
        setActionMessage('已请求取消任务。');
      }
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
      const result = await post<{ deleted_ids?: string[] }>(clear === 'completed' ? '/api/tasks/completed/clear' : '/api/tasks/failed/clear');
      if (result.deleted_ids?.length) setSelected(current => withoutSelection(current, result.deleted_ids!));
      await query.refetch();
      setActionMessage(clear === 'completed' ? '已清理完成记录。' : '已清理失败记录。');
    } finally { setActionBusy(''); }
  }

  return <section className="panel scrape-queue" aria-label="任务与进度">
    <div className="scrape-heading"><div><h2>任务与进度</h2><p>手动、定时和下载联动任务；点任务卡进入详情，查看实时日志、封面、来源与剧照。</p></div>
      <div className="actions"><Button disabled={actionBusy !== '' || !page?.metrics.succeeded} onClick={() => setClear('completed')}>清理已完成</Button>
        <Button disabled={actionBusy !== '' || !page?.metrics.failed} onClick={() => setClear('failed')}>清理失败</Button>
        <Button disabled={query.isFetching} onClick={() => void query.refetch()}><RefreshCw size={16} aria-hidden />刷新任务</Button></div></div>
    {actionMessage && <p role="status">{actionMessage}</p>}
    {submission && (stopping || reused) && <p className="scrape-focus-note" role="status">
      {stopping ? '原扫描正在退出，本次没有创建新任务。请稍后重新提交。'
        : submission.response.plan
          ? `同一路径与预设已有智能计划，已定位原任务 ${focus?.id ?? ''}，进度见下方高亮行。`
          : `同范围已有扫描，已定位原任务 ${focus?.id ?? ''}，进度与日志见下方高亮行。`}
    </p>}
    <div className="scrape-metrics" role="group" aria-label="全局任务状态">
      {statusFilters.map(([value, label, metric]) => <Button key={metric} aria-pressed={value === status} onClick={() => filter(value)}>
        <strong>{page?.metrics[metric] ?? '—'}</strong><span>{label}</span>
      </Button>)}
    </div>
    <form className="filter-bar" onSubmit={submitSearch}>
      <label>搜索任务<input type="search" placeholder="路径、标题、番号或演员" value={searchInput} onChange={event => setSearchInput(event.target.value)} /></label>
      <label>任务状态<select value={status} onChange={event => filter(event.target.value)}>
        {statusFilters.map(([value, label, metric]) => <option key={metric} value={value}>
          {label}{page?.metrics ? `（${page.metrics[metric]}）` : ''}
        </option>)}
      </select></label>
      <Button type="submit">搜索</Button>
    </form>
    {page && (retryable.length > 0 || selected.size > 0) && <div className="scrape-selection" role="group" aria-label="批量重试任务">
      <span>已选 <b>{selected.size}</b> / {retryLimit}</span>
      <Button disabled={!retryable.length} onClick={() => setSelected(current => selectRetryable(current, page.items))}>选择本页可重试</Button>
      <Button disabled={!selected.size} title="清除全部已勾选任务，不会取消或停止任务本身"
        onClick={() => setSelected(new Set())}>清除勾选任务</Button>
      <Button className="primary" disabled={!selected.size} onClick={() => { setBatchResult(undefined); setBatchConfirm(true); }}>重试所选任务</Button>
    </div>}
    {batchResult && <BatchRetryFeedback result={batchResult} />}
    {query.isError ? <Failure title="任务列表加载失败" error={query.error} retry={query.refetch} /> : !page ? <State mode="loading" title="正在读取任务" /> : <>
      {page.warnings?.map((warning, index) => <p key={index} className="notice">{typeof warning === 'string' ? warning : warning.error || warning.message || warning.name}</p>)}
      {!page.items.length && !pinned ? <State title={status || search ? '没有符合条件的任务' : '暂无刮削任务'}
        detail={status || search ? '更改筛选条件后再查看。' : '提交刮削后，任务会显示在这里。'} /> : <>
        <ul className="scrape-tasks" ref={list}>
          {pinned && <ScrapeTaskRow key={pinned.id} task={pinned} focused pinned
            checked={selected.has(pinned.id)} selectedCount={selected.size} busy={actionBusy !== ''} onOpen={openTask}
            onToggle={toggleSelected} onAction={(id, action) => void taskAction(id, action)} onRetryImages={id => void retryImages(id)} />}
          {page.items.map(task => {
            const focused = focusTask?.id === task.id;
            const current = focused && focusTask ? focusTask : task;
            return <ScrapeTaskRow key={task.id} task={current} focused={focused}
              checked={selected.has(current.id)} selectedCount={selected.size} busy={actionBusy !== ''} onOpen={openTask}
              onToggle={toggleSelected} onAction={(id, action) => void taskAction(id, action)} onRetryImages={id => void retryImages(id)} />;
          })}
        </ul>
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
