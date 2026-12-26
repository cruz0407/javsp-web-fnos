import { useEffect, useLayoutEffect, useRef, useState } from 'react';
import type { ReactNode } from 'react';
import { useMutation } from '@tanstack/react-query';
import { ImageOff } from 'lucide-react';
import { Link } from 'react-router-dom';
import { errorMessage, httpLink, post, request, taskUrl } from '../api';
import { activeTask, refreshRecords, useApi, useTask } from '../query';
import type { ArtworkProgress, BatchRetryResult, Decision, Task } from '../types';
import { Artwork, Button, Facts, Failure, Modal, State, artwork, filmRoute, leaf, list, metadata, stateLabel, taskRoute, title } from '../ui';
import { FilmStills } from '../features/film/FilmStills';
import { TaskWorkflow } from './TaskWorkflow';
import { FilmPreview } from '../features/film/FilmPreview';
import { artworkCount } from '../features/film/stills';
import { isAuxiliaryTask, linkedFilmAvailable } from '../features/film/linked';
import { batchRetryMessage, gapPlanLabel, imageLabel, singleRetryMessage } from '../features/scrape/model';
import { ManualVerificationPanel } from '../features/task/ManualVerification';
import { copyAttemptLabel, copyAttemptSummaryLabel, copyProgressVisible, copyStatusLabel, copyStatusWarning } from './task-copy';
import { copySourceLabel } from '../features/film/film-copy';
import './task-detail.css';

const INCREMENTAL_LABELS: Record<string, string> = {
  new: '新影片', copy: '补简介', complete: '已完成', repair: '待补全', preview: '补预览', actors: '补演员',
  review: '待检查', deferred: '暂缓处理',
};
function DecisionBody({ item }: { item: Decision }) {
  return <>
    <div className="section-heading"><strong>{item.name || leaf(item.path)}</strong>
      <span className="decision-chips">
        <span className={`chip ${['review', 'deferred'].includes(item.state) ? 'warning' : ''}`}>{item.label || '待检查'}</span>
        {item.readonly && <span className="chip warning">只读</span>}
        {item.manual_plot && <span className="chip">人工简介保护</span>}
      </span></div>
    <p>{item.reason || '未记录原因'}</p>
    {!!item.gaps?.length && <p className="decision-gaps">缺口：{item.gaps.join(' · ')}</p>}
    {!!item.actions?.length && <p className="decision-actions">预计：{item.actions.join(' · ')}</p>}
    <code>{item.path}</code>{item.nfo && <p>已有 NFO · {item.nfo}</p>}
  </>;
}

export function Decisions({ items }: { items: Decision[] }) {
  if (!items.length) return <p>此范围没有支持的视频文件。</p>;
  return <><ul className="decisions">{items.slice(0, 100).map(item => <li key={item.path}><DecisionBody item={item} /></li>)}</ul>
    {items.length > 100 && <p>展示前 100 条，检查包含全部文件。</p>}</>;
}

const DECISION_ROW = 112;

function VirtualDecisions({ items, footer }: { items: Decision[]; footer?: ReactNode }) {
  const scroller = useRef<HTMLDivElement>(null);
  const [top, setTop] = useState(0);
  const [viewport, setViewport] = useState(240);
  useLayoutEffect(() => {
    const element = scroller.current;
    if (!element) return;
    const measure = () => setViewport(element.clientHeight || 240);
    measure();
    const observer = new ResizeObserver(measure);
    observer.observe(element);
    return () => observer.disconnect();
  }, []);
  const start = Math.max(0, Math.floor(top / DECISION_ROW) - 2);
  const end = Math.min(items.length, Math.ceil((top + viewport) / DECISION_ROW) + 2);
  return <div className="scan-decisions-scroll" ref={scroller} onScroll={event => setTop(event.currentTarget.scrollTop)}>
    <ul className="decisions scan-decisions-virtual" style={{ height: items.length * DECISION_ROW }}>
      {items.slice(start, end).map((item, index) => <li key={item.path} style={{ top: (start + index) * DECISION_ROW, height: DECISION_ROW }}>
        <DecisionBody item={item} />
      </li>)}
    </ul>
    {footer}
  </div>;
}

function MetadataEditor({ task, close, saved }: { task: Task; close: () => void; saved: () => unknown }) {
  const meta = metadata(task);
  const [form, setForm] = useState({ dvdid: meta.dvdid || '', title: meta.title || '', plot: meta.plot || '', actress: list(meta.actress).join(', '),
    director: meta.director || '', producer: meta.producer || '', publisher: meta.publisher || '', publish_date: meta.publish_date || '', apply: false });
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);
  async function save() {
    setBusy(true); setError('');
    try {
      await request(`${taskUrl(task.id)}/metadata`, { method: 'PATCH', data: {
        dvdid: form.dvdid.trim(), title: form.title.trim(), plot: form.plot.trim(), actress: form.actress.split(',').map(value => value.trim()).filter(Boolean),
        director: form.director.trim(), producer: form.producer.trim(), publisher: form.publisher.trim(), publish_date: form.publish_date.trim(), apply_to_folder: form.apply,
      } });
      await saved(); close();
    } catch (reason) { setError(errorMessage(reason)); }
    finally { setBusy(false); }
  }
  return <Modal title="编辑影片资料" onClose={() => { if (!busy) close(); }}>
    <div className="stack">
      <label>番号<input value={form.dvdid} maxLength={160} onChange={event => setForm({ ...form, dvdid: event.target.value })} /></label>
      <label>标题<input value={form.title} maxLength={1000} onChange={event => setForm({ ...form, title: event.target.value })} /></label>
      <label>简介<textarea rows={4} value={form.plot} maxLength={8000} onChange={event => setForm({ ...form, plot: event.target.value })} /></label>
      <label>女优（逗号分隔）<input value={form.actress} onChange={event => setForm({ ...form, actress: event.target.value })} /></label>
      <label>导演<input value={form.director} maxLength={300} onChange={event => setForm({ ...form, director: event.target.value })} /></label>
      <label>片商<input value={form.producer} maxLength={300} onChange={event => setForm({ ...form, producer: event.target.value })} /></label>
      <label>发行商<input value={form.publisher} maxLength={300} onChange={event => setForm({ ...form, publisher: event.target.value })} /></label>
      <label>发行日期<input value={form.publish_date} maxLength={32} onChange={event => setForm({ ...form, publish_date: event.target.value })} /></label>
      <label className="checkbox"><input type="checkbox" checked={form.apply} onChange={event => setForm({ ...form, apply: event.target.checked })} />同时写入整理目录的 NFO</label>
    </div>
    {error && <p className="error-text" role="alert">{error}</p>}
    <div className="actions"><Button disabled={busy} onClick={close}>取消</Button><Button className="primary" disabled={busy} onClick={() => void save()}>{busy ? '正在保存…' : '保存资料'}</Button></div>
  </Modal>;
}

function TaskLog({ text }: { text: string }) {
  const log = useRef<HTMLPreElement>(null);
  const follow = useRef(true);
  useLayoutEffect(() => {
    const element = log.current;
    if (!element || !follow.current) return;
    element.scrollTop = element.scrollHeight;
  }, [text]);
  return <pre ref={log} className="task-log" aria-label="当前任务日志" onScroll={event => {
    const element = event.currentTarget;
    follow.current = element.scrollHeight - element.scrollTop - element.clientHeight < 32;
  }}>{text}</pre>;
}

function TaskCover({ task, images }: { task: Task; images?: ArtworkProgress }) {
  const [failedSrc, setFailedSrc] = useState<string>();
  const linked = isAuxiliaryTask(task);
  const linkedMissing = linked && task.linked_film_status === 'missing';
  const linkedPending = linked && linkedMissing && ['queued', 'running'].includes(task.status);
  const src = artworkCount(task, 'cover')
    ? artwork(task, 'cover', 0, true, undefined, linked ? undefined : 'task') : undefined;
  const failed = src ? failedSrc === src : images?.cover_status === 'failed';
  const label = linked
    ? linkedPending ? '正在匹配关联影片'
      : linkedMissing ? task.linked_film_reason || '关联影片不可用'
        : failed ? '关联影片封面读取失败' : '关联影片暂无封面'
    : images?.cover_status === 'failed' ? '封面下载失败' : task.status === 'succeeded' ? '未获取封面' : '等待封面';
  return <div className={`task-cover${src && !failed ? '' : ' is-missing'}`} data-cover-status={linked ? (linkedMissing ? 'missing' : 'linked') : images?.cover_status || 'missing'}>
    {src && !failed
      ? <Artwork src={src} alt={`${title(task)} 封面`} lazy={false} onError={() => setFailedSrc(src)} />
      : <div className="artwork-missing" role="status"><ImageOff size={20} aria-hidden /><span>{label}</span></div>}
  </div>;
}

function failureKind(kind?: string, current?: number) {
  if (kind === 'cover') return '封面';
  if (kind === 'fanart') return current ? `剧照 ${current}` : '剧照';
  return '图片';
}

function SourceResults({ task }: { task: Task }) {
  const crawlers = task.progress?.crawlers ?? {};
  const details = task.progress?.crawler_details ?? {};
  const entries = Object.entries(crawlers);
  return <section className="task-sources-section" aria-labelledby={`task-sources-${task.id}`}>
    <div className="section-heading"><h3 id={`task-sources-${task.id}`}>刮削来源</h3><small>{entries.length ? `${entries.length} 个来源` : '无来源记录'}</small></div>
    {entries.length ? <ul className="task-sources">{entries.map(([name, status]) => {
      const detail = details[name] || details[`javsp.web.${name}`] || {};
      const reason = detail.reason || (status === '完成'
        ? '该来源已完成，历史记录未保留返回字段。'
        : status === '未找到' ? '该来源没有匹配记录。'
          : status === '失败' ? '历史记录未记录具体原因，请查看任务日志。'
            : status.startsWith('重试') ? '正在按来源顺序重试。' : '');
      const result = [detail.dvdid, detail.title].filter(Boolean).join(' · ');
      const url = httpLink(detail.url);
      return <li key={name} className={['失败', '未找到'].includes(status) || status.startsWith('重试') ? 'is-warning' : undefined}>
        <div className="task-source-head"><strong>{name.replace(/^javsp\.web\./, '')}</strong>
          <span className={`chip${['失败', '未找到'].includes(status) ? ' warning' : ''}`}>{status}</span></div>
        {result && <p className="task-source-result">{result}</p>}
        {reason && <p>{reason}</p>}
        {url && <a href={url} target="_blank" rel="noreferrer">打开来源页面</a>}
      </li>;
    })}</ul> : <p className="muted">暂无数据源明细；请查看下方任务日志。</p>}
  </section>;
}

function CopyResults({ task }: { task: Task }) {
  const copy = task.progress?.copy;
  if ((!copy || !copyProgressVisible(copy)) && task.copywriting_enabled === false && task.task_type !== 'scan') {
    return <section className="task-sources-section task-copy" aria-labelledby={`task-copy-${task.id}`}>
      <div className="section-heading"><h3 id={`task-copy-${task.id}`}>影片简介</h3>
        <span className="chip">预设未开启抓取</span></div>
      <p className="film-note">当前预设未开启简介抓取或文案爬虫列表为空，本次任务未执行简介阶段。</p>
    </section>;
  }
  if (!copy || !copyProgressVisible(copy)) return null;
  return <section className="task-sources-section task-copy" aria-labelledby={`task-copy-${task.id}`}>
    <div className="section-heading"><h3 id={`task-copy-${task.id}`}>影片简介</h3>
      <span className={`chip${copyStatusWarning(copy) ? ' warning' : ''}`}>{copyStatusLabel(copy)}</span></div>
    {copy.error && <p className="error-text" role="alert">{copy.error}</p>}
    {copyAttemptSummaryLabel(copy) && <p className="film-note" role="status">{copyAttemptSummaryLabel(copy)}</p>}
    {copy.source && <p className="muted">实际来源：{copySourceLabel(copy.source)}
      {copy.source_version?.short_sha256 ? ` · ${copy.source_version.choice === 'custom' ? '自定义' : '内置'}版本 ${copy.source_version.short_sha256}` : ''}
    </p>}
    {copy.plot && <dl className="task-copy-original">
      <div><dt>日文简介</dt><dd>{copy.plot}</dd></div>
    </dl>}
    {!!copy.attempts?.length && <details className="task-copy-attempts"><summary>来源尝试记录（{copy.attempts.length}）</summary>
      <ul>{copy.attempts.map((attempt, index) => <li key={`${attempt.source}-${index}`}>
        <strong>#{index + 1} {attempt.label || copySourceLabel(attempt.source || '')}
          {attempt.version?.short_sha256 ? <small> · {attempt.version.choice === 'custom' ? '自定义' : '内置'} {attempt.version.short_sha256}</small> : null}
        </strong>
        <span>{attempt.status === 'success' ? '已采用' : `${copyAttemptLabel(attempt)}：${attempt.reason || '未命中'}${attempt.suggestion ? ` · 建议：${attempt.suggestion}` : ''}`}</span>
      </li>)}</ul>
    </details>}
    {copy.source_url && <a href={copy.source_url} target="_blank" rel="noreferrer">打开 {copySourceLabel(copy.source || '')} 页面</a>}
  </section>;
}

function ImageFailures({ images }: { images?: ArtworkProgress }) {
  const errors = images?.errors ?? [];
  if (!errors.length) return null;
  return <section aria-labelledby="task-image-failures">
    <div className="section-heading"><h3 id="task-image-failures">图片失败原因</h3><small>{errors.length} 项</small></div>
    <ul className="task-failures">{errors.map(({ kind, current, error }, index) =>
      <li key={`${kind}-${current}-${index}`}><strong>{failureKind(kind, current)}</strong><span>{error}</span></li>)}</ul>
  </section>;
}

function PictureProgress({ images }: { images?: ArtworkProgress }) {
  return <>
    <p>封面优先 · {imageLabel(images?.cover_status)}</p>
    <p>剧照已保存 {images?.fanart_done ?? 0} / {images?.fanart_total ?? 0}</p>
    {images?.fanart_results && <ol className="picture-progress">{Object.entries(images.fanart_results).map(([index, item]) =>
      <li key={index}>第 {index} 张 · {imageLabel(item.status)}{item.error ? `（${item.error}）` : ''}</li>)}</ol>}
  </>;
}

const FANART_KIND_LABELS: Record<string, string> = {
  dmm_package: 'DMM package (pl)', dmm: 'DMM', javdb: 'JavDB', metadata_site: '刮削站', other: '其他来源', manual: '人工调整',
};

function FanartSource({ task }: { task: Task }) {
  const source = task.progress?.image_sources?.fanart_source;
  if (!source) return null;
  const dimensions = source.width && source.height ? `${source.width} × ${source.height}` : '尺寸未知';
  return <section aria-labelledby={`fanart-source-${task.id}`} className="task-fanart-source">
    <div className="section-heading"><h3 id={`fanart-source-${task.id}`}>横版主图来源</h3>
      {(source.nonstandard || source.insufficient) && <span className="chip warning">非标准</span>}
      <small>{source.manual ? '人工' : FANART_KIND_LABELS[source.kind || ''] || source.kind || '自动'}</small></div>
    <p>{dimensions}{source.ratio ? ` · 比例 ${source.ratio.toFixed(2)}` : ''}{source.sha12 ? ` · SHA ${source.sha12}` : ''}</p>
    {source.insufficient
      ? <p className="notice" role="status">源图尺寸不足，已保留实际尺寸与比例，未放大或拉伸。{source.reason ? ` ${source.reason}` : ''}</p>
      : source.nonstandard
        ? <p className="notice" role="status">非标准横版来源，已保留实际尺寸与比例，可手动调整。{source.reason ? ` ${source.reason}` : ''}</p>
        : source.reason ? <p className="muted">{source.reason}</p> : null}
    {source.url && <code>{source.url}</code>}
  </section>;
}

function ChildTasks({ id, onSelect }: { id: string; onSelect?: (id: string) => void }) {
  const query = useApi<{ items: Task[]; total: number }>(`${taskUrl(id)}/children`,
    data => data?.items?.some(item => activeTask(item)) ? 4000 : false);
  if (query.isError) return <p className="error-text" role="alert">子任务读取失败：{errorMessage(query.error)}</p>;
  if (!query.data) return <p role="status">正在读取子任务…</p>;
  if (!query.data.items.length) return <p>{query.data.total ? '子任务记录已清理。' : '本次扫描尚未创建影片任务。'}</p>;
  return <ul className="task-children">{query.data.items.map(child => <li key={child.id}>
    <div><strong>{title(child)}</strong><small>{child.id} · {child.preset_name || child.preset_id || '默认配置'}</small></div>
    <span className={`chip${child.status === 'failed' ? ' warning' : ''}`}>{stateLabel(child.status)}</span>
    {onSelect ? <Button onClick={() => onSelect(child.id)}>查看</Button> : <Link className="button" to={taskRoute(child.id)}>查看</Link>}
  </li>)}</ul>;
}


function taskTypeLabel(task: Task) {
  if (task.task_type === 'scan') return '扫描';
  if (task.task_type === 'gap') return '智能补漏';
  if (task.task_type === 'artwork_repair') return '补图';
  if (task.task_type === 'preview') return '补预览';
  if (task.task_type === 'copy') return '补简介';
  if (task.task_type === 'actor_backfill') return '补演员';
  return '刮削';
}

function GapBatchDetail({ task, onClose, onSelect, refresh, modal = false }: {
  task: Task; onClose?: () => void; onSelect?: (id: string) => void; refresh: () => unknown; modal?: boolean;
}) {
  const batch = task.gap_batch;
  const plan = task.gap_plan;
  const running = ['queued', 'running'].includes(task.status);
  const children = useApi<{ items: Task[]; total: number }>(`${taskUrl(task.id)}/children`,
    data => running ? 2500 : data?.items?.some(item => activeTask(item)) ? 4000 : false);
  const items = children.data?.items ?? [];
  const failed = items.filter(item => ['failed', 'cancelled'].includes(item.status));
  const [message, setMessage] = useState('');
  const [busy, setBusy] = useState('');
  const retry = useMutation({
    mutationFn: () => post<BatchRetryResult>('/api/tasks/retry-batch', { ids: failed.map(item => item.id) }),
    onSuccess: result => {
      setMessage(batchRetryMessage(result));
      void children.refetch(); void refresh();
      if (result.tasks?.length) refreshRecords();
    },
    onError: error => setMessage(errorMessage(error)),
  });
  const counts = Object.entries(plan?.gap_counts ?? batch?.gap_counts ?? {}).map(([gap, count]) => `${gap} ${count}`).join(' · ');
  const failures = plan?.failures ?? batch?.failures ?? [];
  const decisions = plan?.items ?? [];
  useEffect(() => {
    if (!running) void children.refetch();
  }, [running]);
  async function cancel() {
    setBusy('cancel'); setMessage('');
    try {
      await post(`${taskUrl(task.id)}/cancel`);
      setMessage('已取消计划；不会创建修复子任务。');
      await refresh();
      refreshRecords();
    } catch (error) { setMessage(errorMessage(error)); }
    finally { setBusy(''); }
  }
  return <section className={`panel task-detail gap-batch-detail${modal ? ' is-modal' : ''}`} aria-label="智能补漏批次">
    <div className="task-detail-head is-scan">
      <div className="task-detail-overview">
        <div className="section-heading"><div><h2>{task.name || task.id}</h2><small>{plan ? '智能计划 · 后台只读检查并自动创建修复任务' : '智能补漏批次 · 直接创建修复子任务'}</small></div>
          <div className="actions"><span className={`chip${task.status === 'failed' ? ' warning' : ''}`}>{gapPlanLabel(task) || stateLabel(task.status)}</span>
            {onClose && <Button onClick={onClose}>关闭</Button>}</div></div>
        <Facts values={plan ? [
          ['源路径', task.input_directory || '未记录'],
          ['预设', task.preset_name || task.preset_id],
          ['状态', gapPlanLabel(task) || stateLabel(task.status)],
          ['已检查', `${plan.checked ?? 0} / ${plan.total || '—'}`],
          ['缺口', String(plan.gap_total ?? 0)],
          ['已创建子任务', String(plan.created ?? 0)],
          ['跳过完整片', String(plan.skipped_complete ?? 0)],
          ['需人工检查', String(plan.skipped_attention ?? 0)],
          ['跳过处理中', String(plan.skipped_active ?? 0)],
          ['失败', String(plan.failed ?? 0)],
          ['失败子任务', String(failed.length)],
        ] : [
          ['源路径', task.input_directory || '未记录'],
          ['预设', task.preset_name || task.preset_id],
          ['检查影片', String(batch?.total_films ?? 0)],
          ['总缺口', String(batch?.gap_total ?? 0)],
          ['直接创建子任务', String(batch?.created_tasks ?? 0)],
          ['跳过完整片', String(batch?.skipped_complete ?? 0)],
          ['需人工检查', String(batch?.skipped_attention ?? 0)],
          ['跳过处理中', String(batch?.skipped_active ?? 0)],
          ['创建失败', String(batch?.failed ?? 0)],
          ['失败子任务', String(failed.length)],
        ]} />
        {(plan?.message || batch?.message) && <p className="scan-result-message">{plan?.message || batch?.message}</p>}
        {counts && <p className="scan-result-review" role="status">缺口分类：{counts}</p>}
        {(plan?.items_total ?? 0) > decisions.length && <p className="film-note">逐影片检查展示前 {decisions.length} 部，共 {plan?.items_total} 部。</p>}
        {!!decisions.length && <details className="scan-decisions" open={running}>
          <summary>逐影片检查（{plan?.items_total ?? decisions.length}）</summary>
          <Decisions items={decisions} />
        </details>}
        {!!failures.length && <ul className="task-failures">
          {failures.map((failure, index) => <li key={`${failure.name}-${index}`}><strong>{failure.name || '未知影片'}</strong><span>{failure.reason}</span></li>)}
        </ul>}
      </div>
    </div>
    <section className="task-children-section">
      <div className="section-heading"><h3>修复子任务</h3><small>{children.data ? `${children.data.total} 个` : '读取中'}</small></div>
      {children.isError && <p className="error-text" role="alert">子任务读取失败：{errorMessage(children.error)}</p>}
      {!children.data && !children.isError && <p role="status">正在读取修复子任务…</p>}
      {children.data && items.length === 0 && (running
        ? <p>计划仍在检查；修复子任务创建后会显示在这里。</p>
        : <p>本次批次没有创建修复子任务。</p>)}
      {items.length > 0 && <ul className="task-children">
        {items.map(child => <li key={child.id}>
          <div><strong>{title(child)}</strong><small>{taskTypeLabel(child)} · {child.id} · {child.preset_name || child.preset_id || '默认配置'}</small></div>
          <span className={`chip${child.status === 'failed' ? ' warning' : ''}`}>{stateLabel(child.status)}</span>
          {onSelect ? <Button onClick={() => onSelect(child.id)}>查看</Button> : <Link className="button" to={taskRoute(child.id)}>查看</Link>}
        </li>)}
      </ul>}
    </section>
    <div className="actions">
      {running && <Button disabled={busy !== ''} onClick={() => void cancel()}>{busy ? '正在取消…' : '取消计划'}</Button>}
      <Button disabled={failed.length === 0 || retry.isPending} onClick={() => retry.mutate()}>
        {retry.isPending ? '正在提交重试…' : `重试失败子任务（${failed.length}）`}
      </Button>
      <Button disabled={busy !== ''} onClick={() => { void children.refetch(); void refresh(); }}>刷新批次</Button>
    </div>
    {message && <p role="status" aria-live="polite">{message}</p>}
  </section>;
}

function TaskDetails({ task, refresh, onClose, onSelect, modal = false }: {
  task: Task; refresh: () => unknown; onClose?: () => void; onSelect?: (id: string) => void; modal?: boolean;
}) {
  const images = task.progress?.images;
  const scan = task.scan;
  const files = task.file_organizer?.organized_files;
  const log = task.log_entries?.length ? task.log_entries.map(item => [item.message, item.detail].filter(Boolean).join(' · ')) : task.log_tail;
  const decisions = scan?.decisions ?? [];
  const copySummary = [
    ['补简介', decisions.filter(item => item.state === 'copy').length],
    ['预设关闭', decisions.filter(item => /预设未开启简介抓取/.test(item.reason || '')).length],
    ['人工保护', decisions.filter(item => /人工简介已保护/.test(item.reason || '')).length],
    ['简介已存在', decisions.filter(item => /NFO 简介已存在/.test(item.reason || '')).length],
  ].filter(([, count]) => Number(count) > 0) as [string, number][];
  const attention = decisions.filter(item => item.state === 'review' || item.state === 'deferred');
  const attentionSummary = Object.entries(attention.reduce<Record<string, number>>((counts, item) => {
    const label = item.label || '待检查';
    counts[label] = (counts[label] ?? 0) + 1;
    return counts;
  }, {})).map(([label, count]) => `${label} ${count}`).join(' · ');
  const code = metadata(task).dvdid || leaf(task.input_directory).match(/(?:FC2[-_ ]*(?:PPV[-_ ]*)?\d{5,}|[a-z]{2,12}[-_]\d{2,8}|\d{6}[-_]\d{2,4})/i)?.[0]?.toUpperCase();
  const retry = useMutation({ mutationFn: () => post(`${taskUrl(task.id)}/images/retry`), onSuccess: refresh });
  const [edit, setEdit] = useState(false);
  const [busy, setBusy] = useState('');
  const [message, setMessage] = useState('');
  async function taskAction(action: 'cancel' | 'retry') {
    setBusy(action); setMessage('');
    try {
      if (action === 'cancel') {
        await post(`${taskUrl(task.id)}/cancel`);
        setMessage('已请求停止任务，等待后台退出。');
      } else {
        const result = await post<BatchRetryResult>('/api/tasks/retry-batch', { ids: [task.id] });
        setMessage(singleRetryMessage(result, task.id));
        if (result.tasks?.length) void refreshRecords();
      }
      await refresh();
    } catch (error) { setMessage(errorMessage(error)); }
    finally { setBusy(''); }
  }
  const terminal = !['queued', 'running'].includes(task.status);
  if (task.task_type === 'gap') {
    return <GapBatchDetail task={task} onClose={onClose} onSelect={onSelect} refresh={refresh} modal={modal} />;
  }
  if (task.task_type === 'scan' && modal) {
    return <section className="panel task-detail scan-result-detail" aria-label="扫描结果">
      <div className="task-detail-head is-scan">
        <div className="task-detail-overview">
          <div className="section-heading"><div><h2>{task.name || task.file_name || task.id}</h2><small>后台扫描</small></div>
            <div className="actions"><span className={`chip${task.status === 'failed' ? ' warning' : ''}`}>{stateLabel(task.status)}</span>
              {onClose && <Button onClick={onClose}>关闭</Button>}</div></div>
          <Facts values={[
            ['源路径', task.input_directory || '未记录'],
            ['状态', stateLabel(task.status)],
            ['发现视频', String(scan?.discovered_files ?? 0)],
            ['创建子任务', String(scan?.created_tasks ?? 0)],
            ...(scan?.skipped_active ? [['跳过已在队列', String(scan.skipped_active)] as [string, string]] : []),
          ]} />
          {scan?.message && <p className="scan-result-message">{scan.message}</p>}
          {!!copySummary.length && <p className="film-note">简介阶段：{copySummary.map(([label, count]) => `${label} ${count}`).join(' · ')}</p>}
          {task.error && task.error !== scan?.message && <p className="error-text" role="alert">{task.error}</p>}
          {scan ? <p className="scan-result-review" role="status">
            {attention.length ? `需关注 ${attention.length} 项：${attentionSummary}` : '没有待检查或暂缓项。'}
          </p> : <p className="scan-result-review" role="status">等待后台扫描结果。</p>}
          {!!scan?.gap_counts && Object.keys(scan.gap_counts).length > 0 &&
            <p className="scan-result-review" role="status">缺口分类：{Object.entries(scan.gap_counts).map(([gap, count]) => `${gap} ${count}`).join(' · ')}</p>}
          {(decisions.length > 0 || !!scan?.created_tasks) && <details className="scan-decisions">
            <summary>逐文件判断{decisions.length ? `（${scan?.decisions_total ?? decisions.length}）` : ''}{scan?.created_tasks ? ` · 子任务 ${scan.created_tasks}` : ''}</summary>
            <VirtualDecisions items={decisions} footer={scan?.created_tasks ? <section className="scan-children-inline">
              <h4>子任务（{scan.created_tasks}）</h4>
              <ChildTasks id={task.id} onSelect={onSelect} />
            </section> : undefined} />
          </details>}
          {task.incremental_reason && <p>{task.incremental_reason}</p>}
          {(task.metadata_override || task.backfill) && <p className="notice">此任务有人工提供的资料。</p>}
        </div>
      </div>
      <div className="actions">
        {!terminal && <Button disabled={busy !== ''} onClick={() => void taskAction('cancel')}>停止扫描</Button>}
        {terminal && ['failed', 'cancelled'].includes(task.status) && <Button disabled={busy !== ''} onClick={() => void taskAction('retry')}>重试任务</Button>}
        <Button disabled={busy !== ''} onClick={() => void refresh()}>刷新任务</Button>
      </div>
      {message && <p role="status" aria-live="polite">{message}</p>}
      {retry.isError && <p role="alert" className="error-text">{errorMessage(retry.error)}</p>}
    </section>;
  }
  return <section className="panel task-detail" aria-label="任务详情">
    <div className={`task-detail-head${task.task_type === 'scan' ? ' is-scan' : ''}`}>
      {task.task_type !== 'scan' && <TaskCover task={task} images={images} />}
      <div className="task-detail-overview">
        <div className="section-heading"><div><h2>{task.task_type === 'scan' ? (task.name || task.file_name || task.id) : title(task)}</h2>
          <small>{task.task_type === 'scan' ? '后台扫描' : [metadata(task).dvdid, task.preset_name || task.preset_id].filter(Boolean).join(' · ')}</small></div>
          <div className="actions"><span className={`chip${task.status === 'failed' ? ' warning' : ''}`}>{stateLabel(task.status)}</span>
            {onClose && <Button onClick={onClose}>关闭</Button>}</div></div>
        <Facts values={task.task_type === 'scan' ? [
          ['源路径', task.input_directory], ['预设', task.preset_name || task.preset_id],
          ['发现视频', String(scan?.discovered_files ?? 0)], ['创建子任务', String(scan?.created_tasks ?? 0)],
          ['跳过已在队列', String(scan?.skipped_active ?? 0)], ['当前阶段', scan?.message],
        ] : [
          ['片名', metadata(task).title], ['番号', code], ['源路径', task.input_directory], ['预设', task.preset_name || task.preset_id],
          ['当前阶段', scan?.message || (task.status === 'running' ? '正在执行' : undefined)], ['实际整理目录', task.progress?.output?.save_dir],
        ]} />
        <ManualVerificationPanel task={task} refresh={refresh} />
        {task.error && <p className="error-text" role="alert">{task.error}</p>}
        {isAuxiliaryTask(task) && task.linked_film_status === 'missing' && !['queued', 'running'].includes(task.status) &&
          <p className="notice">关联影片记录已不存在，无法显示已有海报与剧照。</p>}
        {task.incremental_reason && <p>{task.incremental_reason}</p>}
        {(task.metadata_override || task.backfill) && <p className="notice">此任务有人工提供的资料。</p>}
      </div>
    </div>
    {task.task_type !== 'scan' && <TaskWorkflow task={task}
      onRetryImages={task.image_retry_available ? () => retry.mutate() : undefined}
      retryImagesBusy={retry.isPending || Boolean(task.image_retry_running)}
      onRetryTask={['failed', 'cancelled'].includes(task.status) ? () => void taskAction('retry') : undefined}
      retryTaskBusy={busy === 'retry'} />}
    {task.task_type !== 'scan' && <FilmPreview task={task} refresh={refresh} compact liveDetail={Boolean(activeTask(task))} />}
    {task.task_type !== 'scan' && (modal ? <>
      <div className="task-stills"><FilmStills task={task} refresh={refresh} plain retry={false} previewLimit={8} /></div>
      <details className="task-fold" name="film-result">
        <summary>刮削来源详情</summary>
        <div className="task-fold-body">
          <SourceResults task={task} />
          <CopyResults task={task} />
          {Boolean(files?.length) && <details><summary>实际输出文件（{files?.length}）</summary><ul>{files?.map(file => <li key={file}><code>{file}</code></li>)}</ul></details>}
        </div>
      </details>
      <details className="task-fold" name="film-result">
        <summary>逐张图片进度</summary>
        <div className="task-fold-body">
          {task.task_type === 'copy'
            ? <p className="film-note">补简介任务不下载图片；封面与剧照读取关联影片已有文件。</p>
            : <><PictureProgress images={images} /><FanartSource task={task} /><ImageFailures images={images} /></>}
        </div>
      </details>
    </> : <>
      <SourceResults task={task} />
      <CopyResults task={task} />
      {task.task_type === 'copy'
        ? <p className="film-note">补简介任务不下载图片；封面与剧照读取关联影片已有文件。</p>
        : <ImageFailures images={images} />}
      <div className="task-stills"><FilmStills task={task} refresh={refresh} plain retry={false} /></div>
    </>)}
    {Boolean(files?.length) && !(modal && task.task_type !== 'scan') && <details><summary>实际输出文件（{files?.length}）</summary><ul>{files?.map(file => <li key={file}><code>{file}</code></li>)}</ul></details>}
    {scan ? <section><h3>扫描判断</h3><p>{scan.message}</p>
      {!!copySummary.length && <p className="film-note">简介阶段：{copySummary.map(([label, count]) => `${label} ${count}`).join(' · ')}</p>}
      <p>发现 {scan.discovered_files ?? 0} 个视频，创建 {scan.created_tasks ?? 0} 个子任务{scan.skipped_active ? `，跳过 ${scan.skipped_active} 个已在队列中的影片` : ''}</p>
      {!!scan.incremental_counts && <p>智能判断：{Object.entries(scan.incremental_counts).map(([key, value]) => `${INCREMENTAL_LABELS[key] ?? key} ${value}`).join(' · ')}</p>}
      {!!scan.gap_counts && Object.keys(scan.gap_counts).length > 0 && <p>缺口分类：{Object.entries(scan.gap_counts).map(([gap, value]) => `${gap} ${value}`).join(' · ')}</p>}
      {!!scan.decisions?.length && <Decisions items={scan.decisions} />}
      <div className="task-children-section"><div className="section-heading"><h3>子任务</h3><small>{task.status === 'running' ? '扫描完成后可进入' : '从扫描创建的影片任务'}</small></div>
        <ChildTasks id={task.id} onSelect={onSelect} /></div>
    </section> : task.task_type === 'scan' ? <section><h3>后台阶段</h3><p>等待后台扫描结果。</p>
      <ChildTasks id={task.id} onSelect={onSelect} /></section>
      : modal ? null : task.task_type === 'copy'
        ? <section><h3>图片进度</h3><p className="film-note">补简介任务不下载图片；封面与剧照读取关联影片已有文件。</p></section>
        : <section><h3>图片进度</h3><PictureProgress images={images} /><FanartSource task={task} /></section>}
    <div className="actions">
      {!terminal && <Button disabled={busy !== ''} onClick={() => void taskAction('cancel')}>停止任务</Button>}
      {terminal && ['failed', 'cancelled'].includes(task.status) && <Button disabled={busy !== ''} onClick={() => void taskAction('retry')}>重试任务</Button>}
      {task.status === 'succeeded' && task.task_type !== 'scan' && !(isAuxiliaryTask(task) && task.linked_film_status === 'missing') &&
        <Link to={filmRoute(linkedFilmAvailable(task) && task.linked_film_id ? task.linked_film_id : task.id)} className="button">查看影片详情</Link>}
      {['failed', 'cancelled'].includes(task.status) && <Link to={`/organize/${encodeURIComponent(task.id)}`} className="button">检查路径并重试</Link>}
      {(task.image_retry_available || task.image_retry_running) && <Button disabled={retry.isPending || task.image_retry_running} onClick={() => retry.mutate()}>{task.image_retry_running ? '正在重试图片…' : '重试失败图片'}</Button>}
      {task.task_type !== 'scan' && <Button onClick={() => setEdit(true)}>编辑资料</Button>}
      <Button disabled={busy !== ''} onClick={() => void refresh()}>刷新任务</Button>
    </div>
    {message && <p role="status" aria-live="polite">{message}</p>}
    {retry.isError && <p role="alert" className="error-text">{errorMessage(retry.error)}</p>}
    {modal && task.task_type !== 'scan' ? <details className="task-fold" name="film-result">
      <summary>任务日志</summary>
      <div className="task-fold-body"><TaskLog text={log?.join('\n') || '暂无日志，任务开始后会持续更新。'} /></div>
    </details> : <section className="task-log-section"><div className="section-heading"><h3>任务日志</h3><small>{terminal ? '终态日志' : '自动跟随最新日志'}</small></div>
      <TaskLog text={log?.join('\n') || '暂无日志，任务开始后会持续更新。'} /></section>}
    {edit && <MetadataEditor task={task} close={() => setEdit(false)} saved={refresh} />}
  </section>;
}

export function TaskInspector({ id, onClose, onSelect, modal = false }: {
  id: string; onClose?: () => void; onSelect?: (id: string) => void; modal?: boolean;
}) {
  const query = useTask(id);
  const task = query.data;
  const status = task?.status;
  useEffect(() => {
    if (status && !activeTask({ id, status })) void refreshRecords();
  }, [id, status]);
  if (query.isError) return <Failure title="任务加载失败" error={query.error} retry={query.refetch} />;
  if (!task) return <State mode="loading" title="正在读取任务" />;
  return <TaskDetails key={task.id} task={task} refresh={query.refetch} onClose={onClose} onSelect={onSelect} modal={modal} />;
}
