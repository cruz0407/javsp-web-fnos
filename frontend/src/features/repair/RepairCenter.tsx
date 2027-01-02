import { useEffect, useMemo, useRef, useState } from 'react';
import type { ReactNode } from 'react';
import { Link, useSearchParams } from 'react-router-dom';
import { AlertTriangle, ChevronDown, ChevronRight, RefreshCw, Trash2 } from 'lucide-react';
import { ApiError, errorMessage, post } from '../../api';
import { FilmCover } from '../../film-cover';
import { bumpRecords, client, useApi } from '../../query';
import { Button, Failure, State } from '../../ui';
import { compatibilityPath, type VideoCompatSnapshot } from '../../video-compat';
import {
  actionLabel, activeJobs, backupJobs, batchSummaryLabel,
  checksSummary, clearableJobs, formatBytes, formatDuration, formatTime,
  historyJobs, isActiveJob, isUnmeasuredStage, jobIsRefreshing, newRequestId, progressLabel, queueJobs, repairActionsPath, repairClearConfirmText, repairClearPath,
  repairClearSummary, repairJobPath, repairSettingsPath, repairsPath,
  requiresConfirm, stageLabel, statusLabel, statusTone, type RepairClearResult, type RepairJob, type RepairJobDetail,
  type RepairBatch, type RepairsSession, yieldDetail, yieldLabel,
} from '../../video-repair';
import { RepairPolicyPanel } from './RepairPolicy';
import './repair.css';

type FilmMeta = { title: string; dvdid?: string };
type FilmMetaMap = Map<string, FilmMeta>;

function invalidateAffected() {
  bumpRecords();
  void client.invalidateQueries();
}

function scrollToCompat() {
  document.getElementById('compatibility-list')?.scrollIntoView({ block: 'start' });
}

const confirmationPrompts: Record<string, string> = {
  retry: '重试会生成新任务并重新走授权预检；确认重试？',
  restore: '恢复会把当前文件原子换回原片，并重新扫描兼容性；确认恢复？',
  cleanup: '核对影片与备份身份和摘要，已替换的成品还会全片复核。通过后只永久删除本次临时原片备份，不改动当前影片文件。确认清理？',
  confirm_playback: '确认已在飞牛实测直放通过且已停播；确认后才会继续处理备份？',
};

function JobRow({ job, filmMeta, onRefresh, current }: {
  job: RepairJob; filmMeta?: FilmMetaMap; onRefresh: () => void; current?: boolean;
}) {
  const [expanded, setExpanded] = useState(false);
  const [confirming, setConfirming] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<unknown>(null);
  const detail = useApi<RepairJobDetail>(expanded ? repairJobPath(job.id) : null);
  const showProgress = (current && job.status !== 'awaiting_playback') || job.status === 'paused';
  const meta = filmMeta?.get(job.film_id);
  const filmTitle = meta?.title || job.film_id;

  async function runAction(action: string, confirm = false) {
    if (busy) return;
    setBusy(true);
    setError(null);
    try {
      await post(repairActionsPath, {
        request_id: newRequestId(), scope: 'job', id: job.id, action, version: job.version,
        ...(confirm ? { confirm: true } : {}),
      });
      setConfirming(null);
      invalidateAffected();
      onRefresh();
      if (expanded) void detail.refetch();
    } catch (failure) {
      setError(failure);
    } finally {
      setBusy(false);
    }
  }

  function requestAction(action: string) {
    if (requiresConfirm(action) || action === 'retry') {
      setConfirming(action);
      return;
    }
    void runAction(action);
  }

  if (!current && activeJobs([job]).length) {
    return <li className="repair-job" data-job-status={job.status}>
      <Button onClick={() => document.getElementById(`current-${job.id}`)?.focus()}>{filmTitle} · {statusLabel(job.status)} · 查看当前任务</Button>
    </li>;
  }
  const lines = checksSummary(detail.data?.checks);
  const backupLabels: Record<string, string> = { deleted: '已删除', ready: `保留 ${formatBytes(job.backup_bytes)}`, cleanup_failed: '删除失败保留' };
  const speedUnits: Record<string, string> = { frame: '帧/秒', bytes: '字节/秒', step: '步/秒' };
  return <li className="repair-job" id={current ? `current-${job.id}` : undefined} tabIndex={current ? -1 : undefined} data-job-id={job.id} data-job-status={job.status}>
    <div className="repair-job-main">
      <div className="repair-job-thumb">
        <FilmCover filmId={job.film_id} title={filmTitle} />
      </div>
      <div className="repair-job-body">
        <div className="repair-job-head">
          <div className="repair-job-title">
            <Link to={`/film/${encodeURIComponent(job.film_id)}`} className="repair-job-film">{filmTitle}</Link>
            {meta?.dvdid && meta.dvdid !== filmTitle && <span className="repair-job-id">{meta.dvdid}</span>}
            <span className={`repair-chip repair-chip-${statusTone(job.status)}`}>{statusLabel(job.status)}</span>
          </div>
          <button type="button" className="button repair-job-expand" aria-expanded={expanded} onClick={() => setExpanded(value => !value)}>
            {expanded ? <ChevronDown size={14} aria-hidden /> : <ChevronRight size={14} aria-hidden />} 详情
          </button>
        </div>
        {job.backup_state !== 'none' && <p className="repair-note">备份：{backupLabels[job.backup_state] ?? '待核'}</p>}
        {(job.detail || job.code) && <p className={job.status === 'failed' || job.status === 'cleanup_failed' || job.status === 'needs_attention' ? 'repair-error-text' : 'repair-note'} role={job.status === 'failed' ? 'alert' : undefined}>
          {job.detail || job.code}
        </p>}
        {jobIsRefreshing(job) && <p className="repair-banner">文件已替换，标记更新中；兼容性缓存将在后台重试，原片备份仍在。</p>}
        {job.status === 'awaiting_playback' && <p className="repair-banner">已替换并校验；请在飞牛影视确认该片实际直放（首中尾拖动、音画同步）后点击“确认实际直放通过”，备份会在确认后按策略处理。</p>}
        {showProgress && <div className="repair-progress">
          <div className="repair-progress-labels"><span>{progressLabel(job)}</span>
            {!isUnmeasuredStage(job.stage) && <span>{job.speed && job.speed.value > 0 && `${job.speed.value.toFixed(1)} ${speedUnits[job.speed.unit] ?? '%'} · `}{job.status !== 'paused' && `预计剩余 ${formatDuration(job.eta_seconds)}`}</span>}</div>
          {isUnmeasuredStage(job.stage)
            ? <progress aria-label="清理备份中" />
            : <progress value={Math.min(100, Math.max(0, job.overall_pct))} max={100} aria-label="估计总进度" />}
        </div>}
        {confirming && job.allowed_actions.includes(confirming) && <div className="repair-confirm-inline" role="alertdialog" aria-label="二次确认">
          <AlertTriangle size={14} aria-hidden />
          <span>{confirmationPrompts[confirming] ?? `确认执行“${actionLabel(confirming)}”？`}</span>
          <Button className="primary" onClick={() => void runAction(confirming, confirming !== 'retry')} disabled={busy}>{busy ? '处理中…' : `确认${actionLabel(confirming)}`}</Button>
          <Button autoFocus onClick={() => setConfirming(null)} disabled={busy}>取消</Button>
        </div>}
        {error != null && <p className="repair-error-text" role="alert">操作失败：{errorMessage(error)}</p>}
        {job.allowed_actions.length > 0 && <div className="repair-actions">
          {job.allowed_actions.map(action => <Button key={action} className={action === 'restore' || action === 'cleanup' || action === 'cancel' ? 'repair-danger-button' : ''}
            disabled={busy} onClick={() => requestAction(action)}>{actionLabel(action)}</Button>)}
        </div>}
        {expanded && <div className="repair-details">
          <p className="repair-note">{[job.film_id, job.rate, `第 ${job.attempt} 次尝试`, job.code].filter(Boolean).join(' · ')}</p>
          {detail.isPending && <p className="repair-note" role="status">正在读取任务详情…</p>}
          {detail.isError && <p className="repair-error-text">任务详情读取失败：{errorMessage(detail.error)}</p>}
          {detail.data && <>
            <dl className="repair-kv">
              <div><dt>任务 ID</dt><dd><code>{detail.data.job.id}</code></dd></div>
              <div><dt>创建时间</dt><dd>{formatTime(detail.data.job.created_at)}</dd></div>
              <div><dt>结束时间</dt><dd>{formatTime(detail.data.job.finished_at)}</dd></div>
              <div><dt>备份状态</dt><dd>{detail.data.backup.state} · {formatBytes(detail.data.backup.bytes)}</dd></div>
              <div><dt>清理时间</dt><dd>{formatTime(detail.data.backup.deleted_at)}</dd></div>
              <div><dt>清理码</dt><dd>{detail.data.backup.cleanup_code || '无'}</dd></div>
            </dl>
            {detail.data.backup.state === 'deleted' && <p className="repair-note">本次临时原片备份已于 {formatTime(detail.data.backup.deleted_at)} 删除（逻辑 {formatBytes(detail.data.backup.bytes)}）；已删除项不提供恢复/清理，实际可用空间以文件系统为准。</p>}
            {detail.data.backup.state === 'cleanup_unknown' && <p className="repair-banner repair-banner-danger">删除结果待核，暂不可恢复；请人工检查备份目录与正式文件。</p>}
            {lines.length > 0 && <ul className="repair-job-list repair-checks">{lines.map(line => <li key={line} className="repair-note">· {line}</li>)}</ul>}
            {detail.data.events.length > 0 && <p className="repair-note">最近事件：{detail.data.events.slice(-8).map(event => `${stageLabel(event.stage)}${event.code ? `(${event.code})` : ''}`).join(' → ')}</p>}
          </>}
        </div>}
      </div>
    </div>
  </li>;
}

function BatchCard({ batch, jobs, session, filmMeta, onRefresh }: {
  batch: RepairBatch; jobs: RepairJob[]; session: RepairsSession; filmMeta?: FilmMetaMap; onRefresh: () => void;
}) {
  const [confirming, setConfirming] = useState<string | null>(null);
  const [error, setError] = useState<unknown>(null);
  const [busy, setBusy] = useState(false);
  const [open, setOpen] = useState(true);

  async function act(action: string) {
    if (busy) return;
    setBusy(true);
    setError(null);
    try {
      await post(repairActionsPath, { request_id: newRequestId(), scope: 'batch', id: batch.id, action, version: batch.version });
      setConfirming(null);
      invalidateAffected();
      onRefresh();
    } catch (failure) { setError(failure); } finally { setBusy(false); }
  }

  const counts = Object.entries(batch.counts).filter(([, value]) => value > 0).map(([key, value]) => `${statusLabel(key)} ${value}`);
  return <article className="repair-batch" data-batch-id={batch.id}>
    <div className="repair-card-head">
      <div className="repair-card-title">
        <strong>{formatTime(batch.created_at)} · {batchSummaryLabel(batch.summary)}</strong>
        <small>批次 {batch.id} · {counts.join(' / ')}</small>
      </div>
      <div className="repair-actions">
        <Button onClick={() => void act(batch.paused ? 'resume' : 'pause')} disabled={busy || !session.available}>{batch.paused ? '恢复批次' : '暂停批次'}</Button>
        <Button className="repair-danger-button" onClick={() => setConfirming('cancel')} disabled={busy || !session.available}>取消批次</Button>
        <button type="button" className="button" aria-expanded={open} onClick={() => setOpen(value => !value)}>{open ? <ChevronDown size={14} aria-hidden /> : <ChevronRight size={14} aria-hidden />} 任务</button>
      </div>
    </div>
    {batch.paused && <p className="repair-note" role="status">批次已暂停：不会领取新任务；当前片完成当前阶段后暂停。</p>}
    {confirming === 'cancel' && <div className="repair-confirm-inline" role="alertdialog" aria-label="二次确认取消批次">
      <AlertTriangle size={14} aria-hidden /><span>取消批次只影响未完成项，已成功项不回滚；确认取消？</span>
      <Button className="primary" onClick={() => void act('cancel')} disabled={busy}>确认取消批次</Button>
      <Button onClick={() => setConfirming(null)} disabled={busy}>返回</Button>
    </div>}
    {error != null && <p className="repair-error-text" role="alert">批次操作失败：{errorMessage(error)}</p>}
    {open && (jobs.length > 0 ? <ul className="repair-job-list">
      {jobs.map(job => <JobRow key={job.id} job={job} filmMeta={filmMeta} onRefresh={onRefresh} />)}
    </ul> : <p className="repair-empty">该批次下没有任务。</p>)}
  </article>;
}

export function RepairCenter({ admin, compatSlot }: { admin: boolean; compatSlot?: ReactNode }) {
  const [params, setParams] = useSearchParams();
  const batchFilter = params.get('batch') || '';
  const requestedTab = params.get('tab');
  const tab = requestedTab === 'history' || requestedTab === 'backups' ? requestedTab : 'queue';
  const [actionError, setActionError] = useState<unknown>(null);
  const [busy, setBusy] = useState(false);
  const [clearOpen, setClearOpen] = useState(false);
  const [clearBusy, setClearBusy] = useState(false);
  const [clearError, setClearError] = useState<unknown>(null);
  const [clearResult, setClearResult] = useState<RepairClearResult | null>(null);
  const lastTerminal = useRef<string>('');
  const queueRef = useRef<HTMLElement>(null);
  const scrolledBatch = useRef('');
  const session = useApi<RepairsSession>(admin ? repairsPath : null, data => {
    if (!data) return false;
    const hasActive = data.jobs.some(job => (isActiveJob(job) && job.status !== 'paused') || job.status === 'refresh_pending');
    return hasActive ? 2000 : false;
  }, 15);
  const compatibility = useApi<VideoCompatSnapshot>(admin ? compatibilityPath : null);
  const filmMeta = useMemo<FilmMetaMap>(() => {
    const map: FilmMetaMap = new Map();
    for (const item of compatibility.data?.items ?? []) {
      const title = item.title || item.dvdid || '';
      if (!title) continue;
      for (const id of [item.film_id, ...(item.film_ids ?? [])]) {
        if (id) map.set(id, { title, dvdid: item.dvdid });
      }
    }
    return map;
  }, [compatibility.data]);
  const refetchSession = session.refetch;
  useEffect(() => { if (admin) void refetchSession(); }, [admin, batchFilter, tab]);

  const jobs = session.data?.jobs || [];
  const terminalSignature = jobs.map(job => `${job.id}:${job.status}`).join('|');
  useEffect(() => {
    const terminalish = jobs.filter(job => ['success', 'success_retained', 'rolled_back', 'cleanup_failed', 'refresh_pending'].includes(job.status)).map(job => `${job.id}:${job.status}`).join(',');
    if (terminalish && terminalish !== lastTerminal.current) {
      lastTerminal.current = terminalish;
      invalidateAffected();
    }
  }, [terminalSignature]);

  useEffect(() => {
    if (!batchFilter || !session.data || scrolledBatch.current === batchFilter) return;
    scrolledBatch.current = batchFilter;
    const timer = requestAnimationFrame(() => queueRef.current?.scrollIntoView({ block: 'start' }));
    return () => cancelAnimationFrame(timer);
  }, [batchFilter, session.data]);

  function setTab(next: string) {
    const nextParams = new URLSearchParams(params);
    if (next === 'queue') nextParams.delete('tab'); else nextParams.set('tab', next);
    if (batchFilter) nextParams.set('batch', batchFilter);
    setParams(nextParams, { replace: true });
  }

  async function queueSwitch() {
    if (!session.data || busy) return;
    setBusy(true);
    setError(null);
    try {
      await post(repairSettingsPath, {
        request_id: newRequestId(), version: session.data.policy.version, enabled: !session.data.policy.enabled,
      });
      invalidateAffected();
      await refetchSession();
    } catch (failure) { setActionError(failure); } finally { setBusy(false); }
  }

  async function pauseClaim(action: 'pause' | 'resume') {
    if (!session.data || busy) return;
    setBusy(true);
    setError(null);
    try {
      await post(repairActionsPath, { request_id: newRequestId(), scope: 'queue', id: '', action, version: session.data.policy.version });
      invalidateAffected();
      await refetchSession();
    } catch (failure) { setActionError(failure); } finally { setBusy(false); }
  }

  async function clearList() {
    if (!session.data || clearBusy) return;
    setClearBusy(true);
    setClearError(null);
    setClearResult(null);
    try {
      const result = await post<RepairClearResult>(repairClearPath, { request_id: newRequestId(), confirm: true });
      setClearResult(result);
      setClearOpen(false);
      invalidateAffected();
      const fresh = await refetchSession();
      if (batchFilter && fresh.data) {
        const stillPresent = fresh.data.jobs.some(job => job.batch_id === batchFilter)
          || fresh.data.batches.some(batch => batch.id === batchFilter && Object.keys(batch.counts || {}).length > 0);
        if (!stillPresent) {
          const nextParams = new URLSearchParams(params);
          nextParams.delete('batch');
          setParams(nextParams, { replace: true });
        }
      }
    } catch (failure) {
      setClearError(failure);
    } finally {
      setClearBusy(false);
    }
  }

  const setError = setActionError;

  if (!admin) {
    return <State mode="error" title="需要管理员权限" detail="转换与修复中心仅管理员可用；普通用户不会请求修复任务数据。">
      <Link className="button" to="/library">返回影片库</Link>
    </State>;
  }
  if (session.isPending) {
    return <div className="repair-center">
      {compatSlot}
      <State mode="loading" title="正在读取转换与修复中心" />
    </div>;
  }
  if (session.isError) {
    const status = session.error instanceof ApiError ? session.error.status : 0;
    if (status === 404 || status === 403 || status === 405) {
      return <div className="repair-center">
        {compatSlot}
        <section className="repair-card repair-unsupported">
          <State mode="empty" title="当前后端不支持转换与修复" detail="服务版本较旧（无 /api/library/video-repairs 接口）；播放兼容性检测不受影响，仍可查看高风险清单。">
            <Button onClick={scrollToCompat}>查看播放兼容性清单</Button>
          </State>
        </section>
      </div>;
    }
    return <div className="repair-center">
      {compatSlot}
      <Failure title="转换与修复中心加载失败" error={session.error} retry={() => void refetchSession()} />
    </div>;
  }
  const data = session.data;
  if (!data) {
    return <div className="repair-center">
      {compatSlot}
      <Failure title="转换与修复中心加载失败" error={new Error('服务返回数据为空')} retry={() => void refetchSession()} />
    </div>;
  }

  const active = activeJobs(jobs);
  const scoped = batchFilter ? jobs.filter(job => job.batch_id === batchFilter) : jobs;
  const queue = queueJobs(scoped);
  const historyList = historyJobs(scoped);
  const backupList = backupJobs(scoped, {});
  const clearable = clearableJobs(jobs);
  const problems = historyList.filter(job => statusTone(job.status) === 'danger' || job.status === 'interrupted' || job.status === 'refresh_pending');
  const visibleJobs = tab === 'history' ? historyList : tab === 'backups' ? backupList : queue;
  const jobsForBatch = (id: string) => visibleJobs.filter(job => job.batch_id === id);
  const batches = data.batches.filter(batch => jobsForBatch(batch.id).length > 0);
  const emptyTitles: Record<string, string> = { history: '暂无历史任务', backups: '暂无保留的备份' };
  const orphanJobs = visibleJobs.filter(job => !batches.some(batch => batch.id === job.batch_id));
  const resources = data.resources;
  const setParamsSafe = (batch: string) => {
    const nextParams = new URLSearchParams(params);
    if (batch) nextParams.set('batch', batch); else nextParams.delete('batch');
    setParams(nextParams, { replace: true });
  };

  return <div className="repair-center">
    {actionError != null && <div className="repair-banner repair-banner-danger" role="alert">操作失败：{errorMessage(actionError)}
      <div className="repair-actions"><Button onClick={() => setError(null)}>关闭提示</Button></div></div>}
    {!data.available && data.reason_code === 'DEPLOYMENT_DISABLED' && <div className="repair-banner repair-banner-danger" role="alert" data-repair-state="deployment-disabled">
      <strong>修复功能已被部署端强制禁用（DEPLOYMENT_DISABLED）</strong>
      <span>{data.reason || '部署端设置了 JAVSP_REPAIR_ENABLED=0；移除该强制禁用设置后，可由管理员在此开启，无需修改镜像或重新部署。'}</span>
    </div>}
    {!data.available && data.reason_code !== 'DEPLOYMENT_DISABLED' && <div className="repair-banner repair-banner-danger" role="alert" data-repair-state="unavailable">
      <strong>修复功能当前不可用（{data.reason_code || 'UNAVAILABLE'}）</strong>
      <span>{data.reason || '运行环境未就绪；历史、恢复告警仍保留，禁止开启新任务。'}</span>
    </div>}
    {data.queue.recovery_notices?.map(notice => <div key={notice} className="repair-banner" role="status">{notice}</div>)}

    <section className="repair-console repair-card" id="repair-queue-controls" aria-label="修复队列控制与资源摘要">
      <div className="repair-toolbar">
        <label className="repair-toggle" data-repair-state={data.available ? data.policy.enabled ? 'enabled' : 'disabled' : undefined}>
          <input type="checkbox" checked={data.policy.enabled} onChange={() => void queueSwitch()} disabled={busy || !data.available}
            aria-label="修复队列总开关" />
          修复队列 · {!data.available ? '不可用' : !data.policy.enabled ? '未启用' : data.policy.max_active === 0 ? '已暂停领取' : '已启用'}
        </label>
        <div className="repair-toolbar-group">
          <Button onClick={() => void pauseClaim(data.policy.max_active === 0 ? 'resume' : 'pause')} disabled={busy || !data.available}>
            {data.policy.max_active === 0 ? '恢复领取' : '暂停领取'}
          </Button>
          <Button onClick={() => void refetchSession()}><RefreshCw size={14} aria-hidden /> 刷新</Button>
        </div>
      </div>
      {data.available && !data.policy.enabled && <p className="repair-note">开启后可选择高风险影片，预检并确认后才会修复。</p>}
      <div className="repair-toolbar">
        {data.available && data.policy.enabled && data.queue.wait_reason && <span className="repair-note" role="status">{data.queue.wait_reason}</span>}
        {scoped.length > 0 && <Button className="repair-jump" onClick={() => {
          setTab(problems.length ? 'history' : 'queue');
          queueRef.current?.focus();
        }}>{problems.length ? `${problems.length} 项异常 · 查看历史` : '查看任务与备份'} <ChevronDown size={14} aria-hidden /></Button>}
      </div>
      {resources?.yielding && <p className="repair-banner" role="status" title={yieldDetail(resources)}>{yieldLabel(resources)}</p>}
      {active.length > 0 && <ul className="repair-job-list" aria-label="当前运行与等待">
        {active.map(job => <JobRow key={job.id} job={job} current filmMeta={filmMeta} onRefresh={() => void refetchSession()} />)}
      </ul>}
      <RepairPolicyPanel session={data} onSaved={() => { invalidateAffected(); void refetchSession(); }} />
    </section>

    {compatSlot}

    <section className="repair-queue-section repair-card" id="repair-queue" ref={queueRef} tabIndex={-1} aria-label="修复队列与备份">
      <div className="repair-queue-tools">
        <div className="repair-tabs segments" role="tablist" aria-label="转换与修复视图" onKeyDown={event => {
          if (event.key !== 'ArrowLeft' && event.key !== 'ArrowRight') return;
          event.preventDefault();
          const buttons = Array.from(event.currentTarget.querySelectorAll('button'));
          const index = buttons.indexOf(event.target as HTMLButtonElement);
          const next = buttons[(index + (event.key === 'ArrowRight' ? 1 : -1) + buttons.length) % buttons.length];
          next.focus();
          next.click();
        }}>
          {Object.entries({ queue: `队列 (${queue.length})`, history: `历史 (${historyList.length})`, backups: `备份 (${backupList.length})` }).map(([key, label]) =>
            <Button key={key} role="tab" tabIndex={tab === key ? 0 : -1} aria-selected={tab === key} aria-pressed={tab === key} onClick={() => setTab(key)}>{label}</Button>)}
        </div>
          {batchFilter && <Button onClick={() => setParamsSafe('')}>显示全部批次</Button>}
          <Button className="repair-danger-button repair-clear-button" data-repair-clear
            onClick={() => { setClearError(null); setClearResult(null); setClearOpen(true); }}
            disabled={clearBusy || clearable.length === 0}
            title={clearable.length === 0 ? '没有可清除的终态列表记录' : '清除列表中的终态记录，不删除原片与备份'}
            aria-label={clearable.length === 0 ? '清除列表（无可清除的终态记录）' : `清除列表（${clearable.length} 条终态记录）`}>
            <Trash2 size={14} aria-hidden /> {clearBusy ? '处理中…' : '清除列表'}
          </Button>
      </div>

      {clearOpen && <div className="repair-confirm-inline repair-clear-confirm" role="alertdialog" aria-label="二次确认清除列表">
        <AlertTriangle size={14} aria-hidden />
        <span>{repairClearConfirmText}{clearable.length > 0 ? ` 所有批次共将清除 ${clearable.length} 条列表记录。` : ''}</span>
        <Button className="primary" onClick={() => void clearList()} disabled={clearBusy}>{clearBusy ? '处理中…' : '确认清除列表'}</Button>
        <Button onClick={() => setClearOpen(false)} disabled={clearBusy}>取消</Button>
      </div>}
      {clearError != null && <p className="repair-error-text" role="alert" data-repair-clear-error>清除列表失败：{errorMessage(clearError)}</p>}
      {clearResult && <p className="repair-banner repair-banner-info" role="status" data-repair-clear-result>{repairClearSummary(clearResult)}</p>}

      {tab === 'backups' && <p className="repair-note">清理只删除核验通过的临时备份，不改动影片；恢复会把当前文件换回原片。两项都需再次确认。</p>}

      {visibleJobs.length === 0 ? <p className="repair-empty" role="status">{emptyTitles[tab] ?? '暂无修复任务'}
        {tab === 'queue' && historyList.length > 0 && <Button onClick={() => setTab('history')}>查看历史任务</Button>}
      </p> : <>
        {batches.map(batch => <BatchCard key={batch.id} batch={batch} session={data} filmMeta={filmMeta}
          jobs={jobsForBatch(batch.id)} onRefresh={() => void refetchSession()} />)}
        {orphanJobs.length > 0 && <article className="repair-batch">
          <strong>其他任务</strong>
          <ul className="repair-job-list">{orphanJobs.map(job => <JobRow key={job.id} job={job} filmMeta={filmMeta} onRefresh={() => void refetchSession()} />)}</ul>
        </article>}
      </>}
    </section>
  </div>;
}
