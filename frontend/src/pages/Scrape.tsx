import { useEffect, useRef, useState } from 'react';
import type { FormEvent } from 'react';
import { Link, useNavigate } from 'react-router-dom';
import { useQueryClient } from '@tanstack/react-query';
import { RefreshCw } from 'lucide-react';
import { errorMessage, post, request } from '../api';
import { chunkIds, gapPlanLabel, imageLabel, scrapeTaskPage, selectionFlags, singleRetryMessage, trackSucceededTasks, withoutSelection } from '../features/scrape/model';
import type { SelectionFlags, WorkbenchSnapshot } from '../features/scrape/model';
import { refreshRecords, useApi, useTask } from '../query';
import type { BatchClearResult, BatchRetryResult, BatchRetrySkipped, ScanSubmission, Task, TaskList, TaskSelection, TaskSelectionItem } from '../types';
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
  checked: boolean; busy: boolean;
  onOpen: (id: string) => void;
  onToggle: (task: Task, checked: boolean) => void;
  onAction: (id: string, action: 'retry' | 'cancel') => void;
  onRetryImages: (id: string) => void;
};

function ScrapeTaskRow({ task, focused = false, pinned = false, checked, busy,
  onOpen, onToggle, onAction, onRetryImages }: ScrapeTaskRowProps) {
  const images = task.progress?.images;
  const stills = Object.entries(images?.fanart_results ?? {}).sort(([left], [right]) => Number(left) - Number(right));
  const imageErrors = images?.errors ?? [];
  const fanartProgress = images?.fanart_total !== undefined || images?.fanart_done !== undefined;
  const hasImageProgress = task.task_type !== 'scan' && Boolean(images?.cover_status || fanartProgress || stills.length || imageErrors.length);
  const canRetry = ['failed', 'cancelled'].includes(task.status);
  const canCancel = ['queued', 'running'].includes(task.status);
  const canRetryImages = Boolean(task.image_retry_available || task.image_retry_running);
  const selectable = task.task_type !== 'media';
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
            <input type="checkbox" checked={checked}
              onChange={event => onToggle(task, event.target.checked)} aria-label={`选择任务 ${name}`} />
            <span>选择任务</span>
          </label>}
          <small className="scrape-task-source">{sources[task.source || 'manual'] ?? task.source}{task.task_type === 'scan' ? ' · 扫描' : task.task_type === 'artwork_repair' ? ' · 补图' : task.task_type === 'preview' ? ' · 补预览' : task.task_type === 'actor_backfill' ? ' · 补演员' : task.task_type === 'gap' ? (plan ? ' · 智能计划' : ' · 智能补漏') : ''}{task.preset_name ? ` · ${task.preset_name}` : ''}</small>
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

type BatchFeedback = {
  kind: 'retry' | 'clear'; ok: number; skipped: BatchRetrySkipped[]; failed: string[]; reason?: string;
};

export function ScrapeQueue({ submission, restore }: { submission?: ScanSubmission; restore?: WorkbenchSnapshot }) {
  const navigate = useNavigate();
  const list = useRef<HTMLUListElement>(null);
  const restored = useRef(false);
  const selectionToken = useRef(0);
  const [status, setStatus] = useState(restore?.status ?? '');
  const [offset, setOffset] = useState(restore?.offset ?? 0);
  const [search, setSearch] = useState(restore?.search ?? '');
  const [searchInput, setSearchInput] = useState(restore?.search ?? '');
  const [actionBusy, setActionBusy] = useState('');
  const [actionMessage, setActionMessage] = useState('');
  const [selecting, setSelecting] = useState(false);
  const [selected, setSelected] = useState<Set<string>>(() => new Set());
  const [snapshot, setSnapshot] = useState<Map<string, SelectionFlags>>(() => new Map());
  const [retryConfirm, setRetryConfirm] = useState(false);
  const [clearConfirm, setClearConfirm] = useState(false);
  const [batchFeedback, setBatchFeedback] = useState<BatchFeedback>();
  const cache = useQueryClient();
  const params = new URLSearchParams({ view: 'all', limit: '12', offset: String(offset) });
  if (status) params.set('status', status);
  if (search) params.set('query', search);
  const listPath = `/api/tasks?${params}`;
  // Poll fast while work runs, 10s when idle; an idle response that did not
  // change backs off to 30s (useApi resets it as soon as anything moves).
  const query = useApi<ScrapeTasks>(listPath, data => data?.metrics.executing || data?.metrics.queued ? 2500 : 10000, 3);
  const page = query.data;
  // A single task landing in 影片库 must surface immediately: invalidate the
  // library/overview queries the moment its status flips to succeeded, never
  // waiting for the rest of the batch or a manual reload.
  const taskStatuses = useRef<Map<string, string>>(new Map());
  useEffect(() => {
    if (!page?.items.length) return;
    const tracked = trackSucceededTasks(taskStatuses.current, page.items);
    taskStatuses.current = tracked.next;
    if (tracked.landed) void refreshRecords();
  }, [page]);
  const paging = page && scrapeTaskPage(page);
  const stopping = Boolean(submission?.response.stopping);
  const reused = Boolean(submission?.response.reused);
  const focus = stopping ? undefined : submission?.response.tasks[0];
  // The submitted task is polled on its own only while it is pinned outside the
  // current page; once the list contains it, that page poll already covers it.
  const focusInPage = Boolean(focus && page?.items.some(task => task.id === focus.id));
  const focusQuery = useTask(focusInPage ? undefined : focus?.id);
  const focusTask = focusInPage ? undefined : focusQuery.data ?? focus;
  const pinned = focusTask && !page?.items.some(task => task.id === focusTask.id) ? focusTask : undefined;
  const rows = page?.items.map(task => focusTask?.id === task.id ? focusTask : task) ?? [];
  const taskMap = new Map<string, Task>([...(pinned ? [pinned] : []), ...rows].map(task => [task.id, task]));
  const flagsFor = (id: string): SelectionFlags => {
    const task = taskMap.get(id);
    return task ? selectionFlags(task) : snapshot.get(id) ?? { retryable: false, clearable: false };
  };
  const selectedIds = [...selected];
  const retryIds = selectedIds.filter(id => flagsFor(id).retryable);
  const clearIds = selectedIds.filter(id => flagsFor(id).clearable);
  const clearBreakdown = clearIds.reduce<Record<string, number>>((counts, id) => {
    const value = flagsFor(id).status;
    if (value) counts[value] = (counts[value] ?? 0) + 1;
    return counts;
  }, {});
  const clearSkipped = selected.size - clearIds.length;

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
  function resetSelection() {
    selectionToken.current += 1;
    setSelected(new Set());
    setSnapshot(new Map());
    setSelecting(false);
    setRetryConfirm(false);
    setClearConfirm(false);
  }
  function toggleSelected(task: Task, checked: boolean) {
    setSelected(current => {
      const next = new Set(current);
      if (checked) next.add(task.id); else next.delete(task.id);
      return next;
    });
    setSnapshot(current => {
      const next = new Map(current);
      if (checked) next.set(task.id, selectionFlags(task)); else next.delete(task.id);
      return next;
    });
  }
  function filter(value: string) {
    setStatus(value);
    setOffset(0);
    resetSelection();
    setActionMessage('');
    setBatchFeedback(undefined);
  }
  function submitSearch(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    setSearch(searchInput.trim());
    setOffset(0);
    resetSelection();
    setActionMessage('');
    setBatchFeedback(undefined);
  }
  async function selectAllMatching() {
    if (!page?.total || selecting || actionBusy) return;
    const token = ++selectionToken.current;
    const params = new URLSearchParams({ view: 'all' });
    if (status) params.set('status', status);
    if (search) params.set('query', search);
    setSelecting(true); setActionMessage(''); setBatchFeedback(undefined);
    try {
      const result = await request<TaskSelection>(`/api/tasks/selection?${params}`);
      if (token !== selectionToken.current) return;
      const items = result.items ?? [];
      setSelected(new Set(items.map(item => item.id)));
      setSnapshot(new Map(items.map((item: TaskSelectionItem) => [item.id, {
        status: item.status, retryable: item.retryable, clearable: item.clearable,
      }])));
      setActionMessage(`已选择当前筛选结果中的 ${items.length} 条任务。`);
    } catch (error) {
      if (token === selectionToken.current) setActionMessage(errorMessage(error));
    } finally {
      if (token === selectionToken.current) setSelecting(false);
    }
  }
  function removeSelection(ids: string[]) {
    setSelected(current => {
      const next = withoutSelection(current, ids);
      return next === current ? current : next;
    });
    setSnapshot(current => {
      const next = new Map(current);
      for (const id of ids) next.delete(id);
      return next;
    });
  }
  function invalidateOtherPages() {
    void cache.invalidateQueries({ predicate: cached => {
      const key = cached.queryKey[0];
      return typeof key === 'string' && key.startsWith('/api/tasks?') && key !== listPath;
    } });
  }
  async function taskAction(id: string, action: 'retry' | 'cancel') {
    setActionBusy(`${action}-${id}`); setActionMessage('');
    try {
      if (action === 'retry') {
        const result = await post<BatchRetryResult>('/api/tasks/retry-batch', { ids: [id] });
        setActionMessage(singleRetryMessage(result, id));
        if (result.tasks?.length) removeSelection([id]);
      } else {
        await post(`/api/tasks/${encodeURIComponent(id)}/cancel`);
        setActionMessage('已请求取消任务。');
      }
      await query.refetch();
    } catch (error) { setActionMessage(errorMessage(error)); }
    finally { setActionBusy(''); }
  }
  async function retrySelected() {
    const ids = retryIds;
    if (!ids.length) throw new Error('没有已选择的可重试任务，请关闭后重新选择。');
    setActionBusy('retry'); setBatchFeedback(undefined); setActionMessage('');
    const tasks: Task[] = [];
    const skipped: BatchRetrySkipped[] = [];
    const failed: string[] = [];
    let reason = '';
    try {
      for (const chunk of chunkIds(ids)) {
        try {
          const result = await post<BatchRetryResult>('/api/tasks/retry-batch', { ids: chunk });
          tasks.push(...(result.tasks ?? []));
          skipped.push(...(result.skipped ?? []));
        } catch (error) {
          failed.push(...chunk);
          if (!reason) reason = errorMessage(error);
        }
      }
      const skippedIds = new Set(skipped.map(item => item.id));
      removeSelection(ids.filter(id => !skippedIds.has(id) && !failed.includes(id)));
      setBatchFeedback({ kind: 'retry', ok: tasks.length, skipped, failed, reason });
      await query.refetch();
      invalidateOtherPages();
      if (!tasks.length && !skipped.length && failed.length) throw new Error(reason || '批量重试失败，请重试。');
    } finally { setActionBusy(''); }
  }
  async function clearSelected() {
    const ids = clearIds;
    if (!ids.length) throw new Error('没有已选择的可清除任务，请关闭后重新选择。');
    setActionBusy('clear'); setBatchFeedback(undefined); setActionMessage('');
    const deleted: string[] = [];
    const skipped: BatchRetrySkipped[] = [];
    const failed: string[] = [];
    let reason = '';
    try {
      for (const chunk of chunkIds(ids)) {
        try {
          const result = await post<BatchClearResult>('/api/tasks/clear-batch', { ids: chunk });
          deleted.push(...(result.deleted_ids ?? []));
          skipped.push(...(result.skipped ?? []));
        } catch (error) {
          failed.push(...chunk);
          if (!reason) reason = errorMessage(error);
        }
      }
      removeSelection(deleted);
      setBatchFeedback({ kind: 'clear', ok: deleted.length, skipped, failed, reason });
      await query.refetch();
      invalidateOtherPages();
      if (!deleted.length && !skipped.length && failed.length) throw new Error(reason || '批量清除失败，请重试。');
    } finally { setActionBusy(''); }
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

  return <section className="panel scrape-queue" aria-label="任务与进度">
    <div className="scrape-heading"><div>
      <div className="scrape-title-row"><h2>任务与进度</h2>
        <Button disabled={query.isFetching} onClick={() => void query.refetch({ cancelRefetch: false })} aria-label="刷新任务"><RefreshCw size={16} aria-hidden />刷新</Button>
      </div>
      <p>手动、定时和下载联动任务；点任务卡进入详情，查看实时日志、封面、来源与剧照。</p>
    </div></div>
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
    <form className="filter-bar scrape-filter-row" onSubmit={submitSearch}>
      <label>搜索任务<input type="search" placeholder="路径、标题、番号或演员" value={searchInput} onChange={event => setSearchInput(event.target.value)} /></label>
      <Button type="submit">搜索</Button>
      <Button type="button" disabled={!page?.total || selecting || actionBusy !== ''} onClick={() => void selectAllMatching()}>
        {selecting ? '正在全选…' : `全选筛选结果（${page?.total ?? 0}）`}
      </Button>
    </form>
    {selected.size > 0 && <div className="scrape-selection" role="group" aria-label="批量操作">
      <span>已选 <b>{selected.size}</b></span>
      <Button disabled={!retryIds.length || actionBusy !== ''} title={retryIds.length ? '按原文件清单和原预设批量重试' : '已选任务中没有失败或已取消且空闲的任务'}
        onClick={() => setRetryConfirm(true)}>批量重试（{retryIds.length}）</Button>
      <Button disabled={!clearIds.length || actionBusy !== ''} title={clearIds.length ? '只清除选中的终态工作台记录' : '已选任务中没有可清除的终态记录'}
        onClick={() => setClearConfirm(true)}>批量清除（{clearIds.length}）</Button>
      <Button disabled={actionBusy !== ''} onClick={resetSelection}>取消选择</Button>
    </div>}
    {selected.size > 0 && (!retryIds.length || !clearIds.length) && <p className="scrape-selection-hint">
      {!retryIds.length && '批量重试不可用：已选任务中没有失败或已取消且空闲的任务。'}
      {!retryIds.length && !clearIds.length && ' '}
      {!clearIds.length && '批量清除不可用：已选任务中没有可清除的终态记录；执行中、排队中、正在补图或影片库记录不可清除。'}
    </p>}
    {batchFeedback && <BatchFeedbackView result={batchFeedback} nameFor={id => taskMap.get(id)?.name || taskMap.get(id)?.file_name || id} />}
    {query.isError ? <Failure title="任务列表加载失败" error={query.error} retry={query.refetch} /> : !page ? <State mode="loading" title="正在读取任务" /> : <>
      {page.warnings?.map((warning, index) => <p key={index} className="notice">{typeof warning === 'string' ? warning : warning.error || warning.message || warning.name}</p>)}
      {!page.items.length && !pinned ? <State title={status || search ? '没有符合条件的任务' : '暂无刮削任务'}
        detail={status || search ? '更改筛选条件后再查看。' : '提交刮削后，任务会显示在这里。'} /> : <>
        <ul className="scrape-tasks" ref={list}>
          {pinned && <ScrapeTaskRow key={pinned.id} task={pinned} focused={focus?.id === pinned.id} pinned
            checked={selected.has(pinned.id)} busy={actionBusy !== ''} onOpen={openTask}
            onToggle={toggleSelected} onAction={(id, action) => void taskAction(id, action)} onRetryImages={id => void retryImages(id)} />}
          {rows.map(task => <ScrapeTaskRow key={task.id} task={task} focused={focus?.id === task.id}
            checked={selected.has(task.id)} busy={actionBusy !== ''} onOpen={openTask}
            onToggle={toggleSelected} onAction={(id, action) => void taskAction(id, action)} onRetryImages={id => void retryImages(id)} />)}
        </ul>
        {paging && <div className="scrape-heading scrape-pagination">
          <small>第 {paging.first}–{paging.last} 条，共 {page.total} 条</small>
          <div className="actions"><Button disabled={paging.previous === undefined} onClick={() => setOffset(paging.previous!)}>上一页</Button>
            <Button disabled={paging.next === undefined} onClick={() => setOffset(paging.next!)}>下一页</Button></div>
        </div>}
      </>}
    </>}
    {retryConfirm && <Confirm title="批量重试失败任务" label="确认批量重试" onClose={() => setRetryConfirm(false)} action={retrySelected}
      detail={`按原文件清单和原预设重新刮削选中的 ${retryIds.length} 条失败/已取消任务，超过 50 条会分批提交。已有 NFO 也会重新获取资料，原记录会保留；状态变化、正在补图或正在搜索封面的任务会被跳过并逐项说明。`} />}
    {clearConfirm && <Confirm title="批量清除工作台记录" label="确认清除" onClose={() => setClearConfirm(false)} action={clearSelected}
      detail={`将清除选中的 ${clearIds.length} 条终态工作台记录（已取消 ${clearBreakdown.cancelled ?? 0} 条、失败 ${clearBreakdown.failed ?? 0} 条、已完成 ${clearBreakdown.succeeded ?? 0} 条）${clearSkipped ? `，另有 ${clearSkipped} 条执行中、排队中、正在补图或影片库记录会跳过` : ''}。只删除工作台记录，保留影片、入库身份、文件、预设和人工修改。`} />}
  </section>;
}

function BatchFeedbackView({ result, nameFor }: { result: BatchFeedback; nameFor: (id: string) => string }) {
  const label = result.kind === 'clear' ? '清除' : '重试';
  return <div className={`scrape-batch-result${result.failed.length || (!result.ok && !result.skipped.length) ? ' is-warning' : ''}`} role="status" aria-live="polite">
    <p>批量{label}完成：成功 {result.ok} 条、跳过 {result.skipped.length} 条、失败 {result.failed.length} 条。</p>
    {result.reason && <p className="error-text">{result.reason}</p>}
    {result.skipped.length > 0 && <ul>{result.skipped.map((item, index) => <li key={`${item.id}-${index}`}>
      <strong>{item.name || nameFor(item.id)}</strong>：{item.reason}
    </li>)}</ul>}
    {result.failed.length > 0 && <ul>{result.failed.map(id => <li key={id}>
      <strong>{nameFor(id)}</strong>：请求未完成，已保留勾选
    </li>)}</ul>}
  </div>;
}