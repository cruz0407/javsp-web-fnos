import { useEffect, useRef, useState } from 'react';
import type { FormEvent, KeyboardEvent } from 'react';
import { useMutation, useQueryClient } from '@tanstack/react-query';
import { AlertTriangle, ArchiveRestore, LoaderCircle, Play, RefreshCw, RotateCcw, Settings2 } from 'lucide-react';
import { Link, useSearchParams } from 'react-router-dom';
import { errorMessage, post } from '../api';
import { bridgeHistoryPath, bridgeLogsPath, bridgeStatusPath, saveBridgeSettings } from '../features/fnos/api';
import { BridgeResults } from '../features/fnos/History';
import { DatabasePanel } from '../features/fnos/Database';
import { blockingIssues, bridgeCanRun, bridgeState, bridgeTime, fnosTabs, runKey, settingsDraft, settingsPayload } from '../features/fnos/model';
import type { BridgeIssue, BridgeSettings, BridgeStatus, FnosTab, SettingsDraft } from '../features/fnos/model';
import { BridgeSettingsForm } from '../features/fnos/SettingsForm';
import { ThumbAudit } from '../features/fnos/ThumbAudit';
import type { BridgeWithThumbAudit } from '../features/fnos/thumb-audit';
import {
  adoptRound, pendingRound, roundCountsText, roundImageText, roundImageWarning, roundLogs, roundName, roundOf, statusText,
} from '../features/fnos/status';
import type { Round } from '../features/fnos/status';
import { useApi } from '../query';
import { Button, Facts, Failure, Header, Modal, State } from '../ui';
import '../features/fnos/fnos.css';

type RunRequest = { mode: 'incremental' | 'full'; dryRun: boolean };
type ConfirmRequest = { kind: 'run'; mode: 'incremental' | 'full'; dryRun: boolean } | { kind: 'settings'; settings: BridgeSettings };

function StatusSummary({ data, fetching, refresh, onSettings }: {
  data: BridgeStatus; fetching: boolean; refresh: () => void; onSettings: () => void;
}) {
  const state = bridgeState(data);
  const blocks = blockingIssues(data);
  return <section className="panel fnos-status" aria-labelledby="fnos-status-title">
    <div className="fnos-status-head">
      <div><h2 id="fnos-status-title">同步状态</h2><p>{statusText(data)}</p></div>
      <span className={`chip fnos-state-chip ${state.tone}`}>{state.label}</span>
    </div>
    <dl className="fnos-stat-grid">
      <div><dt>上次执行</dt><dd>{data.last_run?.finished_at ? bridgeTime(data.last_run.finished_at, data.next_run_tz) : '尚未执行'}</dd></div>
      <div><dt>下次定时同步</dt><dd>{data.enabled ? data.next_run_ts ? bridgeTime(data.next_run_ts, data.next_run_tz) : '正在计算' : '未开启定时'}</dd>
        <small>{data.next_run_tz}</small></div>
      <div><dt>自动同步</dt><dd>{data.settings.auto_sync_after_scrape ? '刮削后自动同步' : '刮削后不自动同步'}</dd>
        <small>{data.enabled ? `定时 ${data.settings.cron} · ${data.settings.schedule_mode === 'full' ? '全库' : '增量'}` : '定时已关闭'}</small></div>
      <div><dt>增量队列</dt><dd>{data.incremental.pending ? `待处理 ${data.incremental.pending} 条` : '没有待处理变更'}</dd>
        <small>{data.incremental.retry ? `其中待重试 ${data.incremental.retry} 条` : data.incremental.baseline_at ? `基线 ${data.incremental.baseline_entries} 条` : '首次同步将建立基线'}</small></div>
    </dl>
    {blocks.map((issue: BridgeIssue) => <div className="fnos-blocker" role="alert" key={issue.key}>
      <AlertTriangle size={17} aria-hidden />
      <div><strong>{issue.label}</strong>{issue.path && <code>{issue.path}</code>}<p>{issue.detail}</p></div>
    </div>)}
    <div className="actions"><Button disabled={fetching} onClick={refresh}><RefreshCw size={15} aria-hidden />刷新状态</Button>
      {(blocks.length > 0 || data.last_run?.error) && <Button onClick={onSettings}><Settings2 size={15} aria-hidden />打开同步设置</Button>}</div>
  </section>;
}

function CurrentProgress({ data, round, canRetry, onRetry }: {
  data: BridgeStatus; round: Round | null; canRetry: boolean; onRetry: () => void;
}) {
  const active = Boolean(data.syncing);
  const due = data.auto_sync_due_ts;
  const pending = Boolean(round?.key.startsWith('pending:'));
  const heading = round?.running
    ? pending ? `已提交${round.dryRun ? '试运行' : '同步'} · ${roundName(round)}` : `正在${round.dryRun ? '试运行' : '同步'} · ${roundName(round)}`
    : data.resume_pending ? '等待恢复批次' : data.auto_sync_pending ? '等待合并同步'
      : round ? `本轮已结束 · ${roundName(round)}${round.noChange ? ' · 无变化' : ''}` : '当前没有同步任务';
  const text = round?.error ? `本轮未完成：${round.error}`
    : data.resume_pending ? '上次进程中断时仍有未完成批次；服务启动后会继续处理，也可以手动立即同步。'
      : data.auto_sync_pending ? `刮削变更已入队${due ? `，预计 ${bridgeTime(due, data.next_run_tz)} 合并执行` : ''}。`
        : pending ? '请求已提交，等待服务端开始本轮。'
          : round?.running ? (round.scope === 'full'
            ? '服务端正在遍历媒体目录并写入飞牛影视；下面只显示本轮日志。'
            : round.scope === 'batch' ? '服务端正在处理本批刮削路径；下面只显示本轮日志。'
              : '服务端只检查已知条目的变更与待重试队列，不遍历整个媒体库；下面只显示本轮日志。')
            : round?.noChange ? `本轮没有需要处理的变更${round.pending?.after ? `，增量队列仍有 ${round.pending.after} 条待处理` : ''}。`
              : round ? '计数、开始与结束时间均来自本次运行，不沿用上一次结果。' : '可先试运行检查匹配关系，再执行增量同步。';
  const imageWarning = round ? roundImageWarning(round) : null;
  const logs = roundLogs(data.logs_tail ?? []);
  return <section className="panel fnos-progress" aria-labelledby="fnos-progress-title" aria-live="polite">
    <div className="fnos-progress-head"><div><h2 id="fnos-progress-title">当前进度</h2>
      <p><strong className="fnos-progress-state">{heading}</strong> · {text}</p></div>
      {active && <LoaderCircle className="fnos-spin" size={22} aria-hidden />}</div>
    {round && <dl className="fnos-stat-grid" aria-label="本轮同步结果">
      <div><dt>本轮模式</dt><dd>{roundName(round)}</dd>
        <small>{pending ? '等待服务端开始' : round.dryRun ? '试运行 · 不写数据库/图片' : round.running ? '进行中' : round.error ? '未完成' : round.noChange ? '无变化' : '已结束'}</small></div>
      <div><dt>范围</dt><dd>{round.scopeLabel}</dd>
        <small>{round.autoFull ? '无基线，自动全库一次' : round.scope === 'batch' ? '本批刮削路径' : round.scope === 'full' ? '遍历全部媒体目录' : '不遍历媒体目录'}</small></div>
      <div><dt>本轮计数</dt><dd>{roundCountsText(round)}</dd>
        <small>{round.images.seen ? `${round.images.seen} 条明细` : ''}</small></div>
      <div><dt>开始</dt><dd>{round.startedAt ? bridgeTime(round.startedAt, data.next_run_tz) : pending ? '等待服务端开始' : '未记录'}</dd></div>
      <div><dt>结束</dt><dd>{round.finishedAt ? bridgeTime(round.finishedAt, data.next_run_tz) : round.running ? '进行中' : '未记录'}</dd></div>
      <div><dt>图片</dt><dd>{roundImageText(round)}</dd></div>
    </dl>}
    {imageWarning && <div className="fnos-blocker" role="status">
      <AlertTriangle size={17} aria-hidden />
      <div><strong>封面/背景未全部写入</strong><p>{imageWarning}</p>
        <div className="actions"><Button disabled={!canRetry} onClick={onRetry}><RotateCcw size={15} aria-hidden />重试同步</Button></div></div>
    </div>}
    {active && (logs.length ? <div className="fnos-progress-log-wrap">
      <small>本轮日志（服务端实际输出）</small>
      <pre className="fnos-progress-log" aria-label="当前同步日志">{logs.join('\n')}</pre>
    </div> : <p className="fnos-note">等待服务端输出本轮日志…</p>)}
    {!active && data.auto_sync_pending && <p className="fnos-note">合并窗口由服务端调度；本页不会提前写入。</p>}
  </section>;
}

export default function FnosBridge({ canManage = false }: { canManage?: boolean }) {
  const [params, setParams] = useSearchParams();
  const requested = params.get('tab');
  const tab: FnosTab = canManage && (requested === 'tools' || requested === 'database') ? 'tools' : 'settings';
  const availableTabs = fnosTabs(canManage);
  const diagnosticsRequested = requested === 'logs';
  const client = useQueryClient();
  const [draft, setDraft] = useState<SettingsDraft>();
  const [confirm, setConfirm] = useState<ConfirmRequest>();
  const [validation, setValidation] = useState('');
  const [notice, setNotice] = useState('');
  const [round, setRound] = useState<Round | null>(null);
  const [launching, setLaunching] = useState(false);
  const settingsRef = useRef<HTMLDivElement>(null);
  const launchLock = useRef(false);
  const runBefore = useRef<string | undefined>(undefined);
  const status = useApi<BridgeWithThumbAudit>(bridgeStatusPath, data => data?.syncing || data?.auto_sync_pending || data?.resume_pending || launching ? 1000 : 10000);
  const data = status.data;
  const latestKey = runKey(data?.last_run);
  useEffect(() => {
    if (!latestKey) return;
    void client.invalidateQueries({ queryKey: [bridgeHistoryPath] });
    void client.invalidateQueries({ queryKey: [bridgeLogsPath] });
  }, [client, latestKey]);
  useEffect(() => { setNotice(''); }, [latestKey]);
  // A response produced before the click, or one older than the shown round, never replaces it.
  useEffect(() => { setRound(current => adoptRound(current, data ? roundOf(data) : null)); }, [data]);
  useEffect(() => {
    if (!draft) return;
    function onLeave(event: BeforeUnloadEvent) { event.preventDefault(); }
    window.addEventListener('beforeunload', onLeave);
    return () => window.removeEventListener('beforeunload', onLeave);
  }, [Boolean(draft)]);

  async function refreshStatus() {
    await client.cancelQueries({ queryKey: [bridgeStatusPath] });
    await status.refetch();
  }

  const save = useMutation({
    mutationFn: saveBridgeSettings,
    onSuccess: async saved => {
      await client.cancelQueries({ queryKey: [bridgeStatusPath] });
      client.setQueryData<BridgeWithThumbAudit>([bridgeStatusPath], old => old && {
        ...old, settings: saved.settings, preflight: saved.preflight, enabled: saved.settings.enabled,
      });
      setDraft(undefined);
      setValidation('');
      setNotice('同步设置已保存。');
      await status.refetch();
    },
  });
  const run = useMutation({
    mutationFn: ({ mode, dryRun }: RunRequest) => post<{ started: true; dry_run: boolean; mode: string }>('/api/fnos-bridge/run', { dry_run: dryRun, mode }),
    onSuccess: async () => {
      try {
        for (let attempt = 0; attempt < 6; attempt += 1) {
          const result = await status.refetch();
          if (result.data?.syncing || runKey(result.data?.last_run) !== runBefore.current) return;
          await new Promise<void>(resolve => { window.setTimeout(resolve, 300); });
        }
      } finally {
        launchLock.current = false;
        setLaunching(false);
      }
    },
    onError: async () => {
      launchLock.current = false;
      setLaunching(false);
      setRound(current => (current?.key.startsWith('pending:') ? null : current));
      await refreshStatus();
    },
  });

  const synchronizing = Boolean(data?.syncing) || run.isPending || launching;
  const ready = Boolean(data) && !status.isError && !draft && !synchronizing && !save.isPending
    && bridgeCanRun(data, false, false);
  const blocks = data ? blockingIssues(data) : [];

  function selectTab(next: FnosTab) {
    if (next === 'tools' && !canManage) return;
    if (next === tab) return;
    setParams(current => {
      const changes = new URLSearchParams(current);
      changes.set('tab', next);
      return changes;
    });
  }
  function showSettings() {
    selectTab('settings');
    requestAnimationFrame(() => settingsRef.current?.scrollIntoView({ block: 'start' }));
  }
  function onTabKeyDown(event: KeyboardEvent<HTMLButtonElement>) {
    const values = availableTabs.map(([value]) => value);
    const index = values.indexOf(tab);
    let nextIndex: number | undefined;
    if (event.key === 'ArrowRight') nextIndex = (index + 1) % values.length;
    else if (event.key === 'ArrowLeft') nextIndex = (index - 1 + values.length) % values.length;
    else if (event.key === 'Home') nextIndex = 0;
    else if (event.key === 'End') nextIndex = values.length - 1;
    else return;
    event.preventDefault();
    const next = values[nextIndex];
    selectTab(next);
    requestAnimationFrame(() => document.getElementById(`fnos-tab-${next}`)?.focus());
  }
  function change<K extends keyof SettingsDraft>(key: K, value: SettingsDraft[K]) {
    if (!data) return;
    setDraft(previous => ({ ...previous ?? settingsDraft(data.settings), [key]: value }));
    setValidation('');
    setNotice('');
    save.reset();
  }
  function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (!draft || synchronizing || save.isPending || status.isError) return;
    try { setConfirm({ kind: 'settings', settings: settingsPayload(draft) }); setValidation(''); }
    catch (error) { setValidation(errorMessage(error)); }
  }
  function start(request: RunRequest) {
    if (!ready || launchLock.current || run.isPending) return;
    launchLock.current = true;
    runBefore.current = runKey(data?.last_run);
    const at = Date.now() / 1000;
    setRound(current => adoptRound(current, pendingRound(request.mode, request.dryRun, at, Boolean(data?.settings.sync_artwork))));
    setLaunching(true);
    setNotice('');
    run.mutate(request);
  }

  return <div className="fnos-page">
    <Header title="飞牛同步" description="手动默认增量：处理新入库、资料/图片/字幕变更、上次失败条目，以及 NFO 有简介但飞牛 overview 为空的缺失同步；首次无基线会自动全库一次。全库同步保留用于重建基线，试运行不写数据库、图片或 NFO，也不联网抓取。">
      <div className="actions fnos-title-actions" role="group" aria-label="同步操作">
        <Button className="primary" disabled={!ready} onClick={() => setConfirm({ kind: 'run', mode: 'incremental', dryRun: false })}
        title={!data ? '同步状态尚未读取' : blocks[0] ? `${blocks[0].label}，请先修复` : draft ? '请先保存或放弃未保存的设置' : synchronizing ? '同步正在进行' : '启动增量同步：只处理变更、待重试与飞牛缺失简介'}>
          <RefreshCw size={16} aria-hidden />{synchronizing ? '同步中…' : '立即同步'}<span className="fnos-button-note">增量</span>
        </Button>
        <Button disabled={!ready} onClick={() => setConfirm({ kind: 'run', mode: 'full', dryRun: false })}
          title={!data ? '同步状态尚未读取' : '遍历全部媒体目录重建资料与基线'}>
          <ArchiveRestore size={16} aria-hidden />全库同步
        </Button>
        <Button disabled={!ready} onClick={() => start({ mode: 'incremental', dryRun: true })} title={!data ? '同步状态尚未读取' : '只检查匹配关系，不写数据库或图片'}>
          <Play size={16} aria-hidden />试运行
        </Button>
      </div>
    </Header>
    {run.isError ? <p className="error-text" role="alert">启动失败 · {errorMessage(run.error)}
      <Button onClick={() => void refreshStatus()}>刷新状态</Button></p>
      : blocks.length > 0 ? <p className="fnos-blocker-text" role="status">暂不能启动 · {blocks[0].label}。请先在同步设置或容器挂载中修复。</p>
        : draft ? <p className="notice">同步设置有未保存的修改。请保存或放弃修改后再运行。</p>
          : synchronizing ? <p className="fnos-note">同步正在进行，完成前不能重复提交。</p>
            : notice ? <p className="notice" role="status">{notice}</p> : null}
    <nav className="workspace-tabs fnos-tabs" role="tablist" aria-label="飞牛同步模块" aria-orientation="horizontal">
      {availableTabs.map(([value, label]) => <Button key={value} role="tab" id={`fnos-tab-${value}`}
        aria-selected={tab === value} aria-controls={`fnos-panel-${value}`} tabIndex={tab === value ? 0 : -1}
        onKeyDown={onTabKeyDown} onClick={() => selectTab(value)}>
        {label}{value === 'settings' && draft ? ' · 未保存' : ''}
      </Button>)}
    </nav>
    {tab === 'settings' && <div className="fnos-tab-panel" id="fnos-panel-settings" role="tabpanel" aria-labelledby="fnos-tab-settings" tabIndex={0}>
      {!data && status.isError ? <Failure title="读取同步状态失败" error={status.error} retry={refreshStatus} />
        : !data ? <State mode="loading" title="正在读取同步状态" detail="读取同步设置、路径检查与最近结果。" /> : null}
      {data && status.isError && <p className="error-text fnos-banner" role="alert">状态刷新失败 · {errorMessage(status.error)}
        <Button onClick={() => void refreshStatus()}>重试</Button></p>}
      {data && <StatusSummary data={data} fetching={status.isFetching} refresh={() => void refreshStatus()} onSettings={showSettings} />}
      {data && <CurrentProgress data={data} round={round} canRetry={ready}
        onRetry={() => setConfirm({ kind: 'run', mode: 'incremental', dryRun: false })} />}
      {data && <ThumbAudit data={data} round={round} busy={synchronizing} canRetry={ready}
        onRetry={() => setConfirm({ kind: 'run', mode: 'incremental', dryRun: false })} />}
      {data && <BridgeResults latest={data.last_run} zone={data.next_run_tz} busy={synchronizing} canRetry={ready}
        diagnosticsRequested={diagnosticsRequested} onRetry={() => setConfirm({ kind: 'run', mode: 'incremental', dryRun: false })} onSettings={showSettings} />}
      {data && <div className="fnos-settings-section" ref={settingsRef}>
        <BridgeSettingsForm draft={draft ?? settingsDraft(data.settings)} dirty={Boolean(draft)} pending={save.isPending}
          syncing={synchronizing || status.isError} saved={data.settings} preflight={data.preflight}
          checking={status.isFetching} check={() => void refreshStatus()}
          change={change} submit={submit}
          discard={() => { setDraft(undefined); setValidation(''); save.reset(); }} />
        {(validation || save.isError) && <p className="error-text" role="alert">{validation || `保存失败 · ${errorMessage(save.error)}`}</p>}
      </div>}
    </div>}
    {tab === 'tools' && canManage && <div className="fnos-tab-panel" id="fnos-panel-tools" role="tabpanel" aria-labelledby="fnos-tab-tools" tabIndex={0}>
      <DatabasePanel />
    </div>}

    <div className="fnos-footer">
      <div className="actions">
        <Link className="button" to="/scrape">查看刮削任务</Link>
        {canManage && <Link className="button" to="/scrape?tab=automation">刮削定时同步</Link>}
      </div>
      <p className="fnos-note">本页负责飞牛入库；刮削任务、按目录定时扫描和预设仍由「整理与刮削」管理。</p>
    </div>

    {confirm && data && <Modal title={confirm.kind === 'settings' ? '确认保存同步设置' : confirm.mode === 'full' ? '确认全库同步' : '确认增量同步'} onClose={() => setConfirm(undefined)}>
      {confirm.kind === 'run' ? <>
        <p>{confirm.mode === 'full'
          ? '全库同步会遍历全部媒体目录，使用已保存的路径与写入规则更新飞牛影视中已扫描的条目，不会创建新影片；同时重建增量基线。'
          : '增量同步只处理已入队的新入库/资料/图片/字幕变更、上次失败条目，以及 NFO 有简介但飞牛影视 overview 为空的影片；不联网抓取文案，没有基线时会自动全库执行一次并记录。'}</p>
        <Facts values={[[ '范围', confirm.mode === 'full' ? `全库 · ${data.settings.media_dirs.length} 个媒体目录` : `增量 · 待处理 ${data.incremental.pending} 条${data.incremental.retry ? `（待重试 ${data.incremental.retry}）` : ''}` ],
          [ '缺失简介补同步', data.settings.plot_backfill_enabled ? '开启 · 只读 NFO，不联网' : '关闭' ],
          [ '飞牛影视数据库', data.settings.trim_db ],
          [ '写入规则', `${data.settings.overwrite ? '覆盖已有资料' : '保留已有资料'} · ${data.settings.backup_db ? '写入前备份' : '写入前不备份'}` ],
          [ '定时规则', data.enabled ? data.settings.cron : '已关闭' ]]} />
      </> : <>
        <p>保存后将更新同步目标和调度。已启用的自动同步将使用这些设置。</p>
        <Facts values={[[ '飞牛影视数据库', confirm.settings.trim_db ], [ '定时同步', confirm.settings.enabled ? `${confirm.settings.cron} · ${confirm.settings.schedule_mode === 'full' ? '全库' : '增量'}` : '关闭' ],
          [ '刮削后自动同步', confirm.settings.auto_sync_after_scrape ? '开启' : '关闭' ],
          [ '缺失简介补同步', confirm.settings.plot_backfill_enabled ? '开启 · 只读 NFO' : '关闭' ],
          [ '写入规则', `${confirm.settings.overwrite ? '覆盖已有资料' : '保留已有资料'} · ${confirm.settings.backup_db ? '写入前备份' : '写入前不备份'}` ]]} />
      </>}
      <div className="actions"><Button onClick={() => setConfirm(undefined)}>取消</Button>
        {confirm.kind === 'run' && confirm.mode === 'full' && <Button disabled={synchronizing || status.isError}
          onClick={() => { setConfirm(undefined); start({ mode: 'full', dryRun: true }); }}>全库试运行</Button>}
        <Button className="primary" disabled={synchronizing || status.isError || save.isPending}
          onClick={() => {
            const current = confirm;
            setConfirm(undefined);
            if (current.kind === 'run') start({ mode: current.mode, dryRun: current.dryRun });
            else save.mutate(current.settings);
          }}>{confirm.kind === 'run' ? '确认同步' : '确认保存'}</Button></div>
    </Modal>}
  </div>;
}
