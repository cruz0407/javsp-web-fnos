import { useEffect, useRef, useState } from 'react';
import type { FormEvent } from 'react';
import { useMutation, useQueryClient } from '@tanstack/react-query';
import { AlertTriangle, ChevronDown, Database, FileText, LoaderCircle, Play, RefreshCw, Settings2 } from 'lucide-react';
import { Link, useSearchParams } from 'react-router-dom';
import { errorMessage, post } from '../api';
import { bridgeHistoryPath, bridgeLogsPath, bridgeStatusPath, saveBridgeSettings } from '../features/fnos/api';
import { BridgeLogs, BridgeResults } from '../features/fnos/History';
import { DatabasePanel } from '../features/fnos/Database';
import { blockingIssues, bridgeCanRun, bridgeIssues, bridgeState, bridgeTime, runKey, settingsDraft, settingsPayload } from '../features/fnos/model';
import type { BridgeIssue, BridgeSettings, BridgeStatus, SettingsDraft } from '../features/fnos/model';
import { BridgeSettingsForm } from '../features/fnos/SettingsForm';
import { useApi } from '../query';
import { Button, Facts, Failure, Header, Modal, State } from '../ui';
import '../features/fnos/fnos.css';

type Tool = 'settings' | 'logs' | 'database';

function statusText(data: BridgeStatus) {
  if (data.syncing) return '正在扫描已保存的媒体目录，并将匹配结果写入飞牛影视。';
  const blocks = blockingIssues(data);
  if (blocks.length) return `有阻断项：${blocks[0].label}。修复后才能启动全库同步。`;
  if (data.auto_sync_pending) return '刮削结果已合并，等待自动同步执行。';
  if (data.last_run?.error) return '上次同步未完成。请按检查点修复后重试。';
  return '使用已保存的同步设置。飞牛影视需先扫描视频，本工具只更新已有条目。';
}

function StatusSummary({ data, fetching, refresh }: { data: BridgeStatus; fetching: boolean; refresh: () => void }) {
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
        <small>{data.enabled ? `定时 ${data.settings.cron}` : '定时已关闭'}</small></div>
    </dl>
    {blocks.map((issue: BridgeIssue) => <div className="fnos-blocker" role="alert" key={issue.key}>
      <AlertTriangle size={17} aria-hidden />
      <div><strong>{issue.label}</strong>{issue.path && <code>{issue.path}</code>}<p>{issue.detail}</p></div>
    </div>)}
    <div className="actions"><Button disabled={fetching} onClick={refresh}><RefreshCw size={15} aria-hidden />刷新状态</Button></div>
  </section>;
}

function PathChecks({ data, edit }: { data: BridgeStatus; edit: () => void }) {
  const paths = [
    ...data.preflight.media_dirs.map((item, index) => ({ ...item, label: `媒体目录 ${index + 1}` })),
    { ...data.preflight.trim_db, label: '影视数据库' },
    { ...data.preflight.trim_img_dir, label: '图片目录' },
  ];
  const maps = Object.entries(data.settings.path_map);
  const warnings = bridgeIssues(data).filter(issue => issue.level === 'warn');
  return <section className="panel fnos-paths" aria-labelledby="fnos-paths-title">
    <div className="section-heading"><div><h2 id="fnos-paths-title">路径检查</h2><p>开始前核对容器挂载与飞牛影视路径映射。</p></div>
      <Button onClick={edit}>修改设置</Button></div>
    {!data.preflight.media_dirs.length && <p>尚未配置媒体目录。</p>}
    <ul className="fnos-check-list">{paths.map(({ label, path, exists }, index) => <li key={`${label}-${index}`}>
      <div className="fnos-check-head"><strong>{label}</strong><span className={`chip${exists ? '' : ' warning'}`}>{exists ? '已找到' : '未找到'}</span></div>
      <code className="fnos-check-path">{path || '尚未配置'}</code>
    </li>)}</ul>
    {warnings.map(issue => <p className="fnos-warning" key={issue.key}><AlertTriangle size={14} aria-hidden />
      <span><strong>{issue.label}</strong> · {issue.detail}</span></p>)}
    <details><summary>容器路径 → 飞牛影视 NAS 路径</summary>
      <div className="fnos-path-map">{maps.length ? maps.map(([from, to]) => <p key={from}><code>{from}</code><span aria-hidden="true">→</span><code>{to}</code></p>) : <p>尚未配置路径映射。</p>}</div>
    </details>
  </section>;
}

function CurrentProgress({ data, activeKind, onLogs }: { data: BridgeStatus; activeKind?: 'dry' | 'run'; onLogs: () => void }) {
  const active = data.syncing;
  const due = data.auto_sync_due_ts;
  const heading = active ? activeKind === 'dry' ? '正在试运行' : '正在全库同步'
    : data.auto_sync_pending ? '等待合并同步' : '当前没有同步任务';
  const text = active ? '服务端正在扫描 NFO 并写入飞牛影视。这里不预估百分比，下面显示最近的运行日志。'
    : data.auto_sync_pending ? `刮削结果已排队${due ? `，预计 ${bridgeTime(due, data.next_run_tz)} 合并执行` : ''}。`
      : data.last_run?.error ? '上次同步失败，详情见“最近结果”。' : data.last_run?.finished_at ? `上次同步于 ${bridgeTime(data.last_run.finished_at, data.next_run_tz)} 结束。` : '可先试运行检查匹配关系，再执行全库同步。';
  return <section className="panel fnos-progress" aria-labelledby="fnos-progress-title" aria-live="polite">
    <div className="fnos-progress-head"><div><h2 id="fnos-progress-title">当前进度</h2>
      <p><strong className="fnos-progress-state">{heading}</strong> · {text}</p></div>
      {active && <LoaderCircle className="fnos-spin" size={22} aria-hidden />}</div>
    {active && (data.logs_tail?.length ? <div className="fnos-progress-log-wrap">
      <small>最近日志（服务端实际输出）</small>
      <pre className="fnos-progress-log" aria-label="当前同步日志">{data.logs_tail.join('\n')}</pre>
    </div> : <p className="fnos-note">等待服务端输出日志…</p>)}
    {!active && data.auto_sync_pending && <p className="fnos-note">合并窗口由服务端调度；本页不会提前写入。</p>}
    {active && <div className="actions"><Button onClick={onLogs}><FileText size={15} aria-hidden />查看完整日志</Button></div>}
  </section>;
}

export default function FnosBridge({ canManage = false }: { canManage?: boolean }) {
  const [params, setParams] = useSearchParams();
  const requested = params.get('tab');
  const tool: Tool | undefined = requested === 'settings' || requested === 'logs' || (requested === 'database' && canManage)
    ? requested : undefined;
  const client = useQueryClient();
  const [draft, setDraft] = useState<SettingsDraft>();
  const [confirm, setConfirm] = useState<'run' | BridgeSettings>();
  const [validation, setValidation] = useState('');
  const [notice, setNotice] = useState('');
  const [activeKind, setActiveKind] = useState<'dry' | 'run'>();
  const [launching, setLaunching] = useState(false);
  const toolsRef = useRef<HTMLElement>(null);
  const launchLock = useRef(false);
  const runBefore = useRef<string | undefined>(undefined);
  const status = useApi<BridgeStatus>(bridgeStatusPath, data => data?.syncing || data?.auto_sync_pending || launching ? 1000 : 10000);
  const data = status.data;
  const latestKey = runKey(data?.last_run);
  useEffect(() => {
    if (!latestKey) return;
    void client.invalidateQueries({ queryKey: [bridgeHistoryPath] });
    void client.invalidateQueries({ queryKey: [bridgeLogsPath] });
  }, [client, latestKey]);
  useEffect(() => { setNotice(''); }, [latestKey]);
  useEffect(() => {
    if (!data?.syncing && !launching) setActiveKind(undefined);
  }, [data?.syncing, launching]);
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
      client.setQueryData<BridgeStatus>([bridgeStatusPath], old => old && {
        ...old, settings: saved.settings, preflight: saved.preflight, enabled: saved.settings.enabled,
      });
      setDraft(undefined);
      setValidation('');
      setNotice('同步设置已保存。');
      await status.refetch();
    },
  });
  const run = useMutation({
    mutationFn: (dryRun: boolean) => post<{ started: true; dry_run: boolean }>('/api/fnos-bridge/run', { dry_run: dryRun }),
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
      setActiveKind(undefined);
      await refreshStatus();
    },
  });

  const synchronizing = Boolean(data?.syncing) || run.isPending || launching;
  const ready = Boolean(data) && !status.isError && !draft && !synchronizing && !save.isPending
    && bridgeCanRun(data, false, false);
  const blocks = data ? blockingIssues(data) : [];

  function openTool(next: Tool) {
    if (next === 'database' && !canManage) return;
    if (tool !== next) setParams({ tab: next });
    requestAnimationFrame(() => toolsRef.current?.scrollIntoView({ block: 'nearest' }));
  }
  function toggleTool(next: Tool) {
    if (tool === next) { setParams({}); return; }
    openTool(next);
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
    try { setConfirm(settingsPayload(draft)); setValidation(''); }
    catch (error) { setValidation(errorMessage(error)); }
  }
  function start(dryRun: boolean) {
    if (!ready || launchLock.current) return;
    launchLock.current = true;
    runBefore.current = runKey(data?.last_run);
    setActiveKind(dryRun ? 'dry' : 'run');
    setLaunching(true);
    setNotice('');
    run.mutate(dryRun);
  }

  return <div className="fnos-page">
    <Header title="飞牛同步" description="全库扫描已整理影片的 NFO 与图片，更新飞牛影视已扫描的条目；不会创建新影片。" />
    {!data && status.isError ? <Failure title="读取同步状态失败" error={status.error} retry={refreshStatus} />
      : !data ? <State mode="loading" title="正在读取同步状态" detail="读取同步设置、路径检查与最近结果。" /> : null}
    {data && status.isError && <p className="error-text fnos-banner" role="alert">状态刷新失败 · {errorMessage(status.error)}
      <Button onClick={() => void refreshStatus()}>重试</Button></p>}
    {data && <div className="fnos-status-layout">
      <StatusSummary data={data} fetching={status.isFetching} refresh={() => void refreshStatus()} />
      <PathChecks data={data} edit={() => openTool('settings')} />
    </div>}

    <section className="panel fnos-command" aria-labelledby="fnos-command-title">
      <div className="fnos-command-copy">
        <h2 id="fnos-command-title">同步操作</h2>
        <p>全库同步扫描设置中的全部媒体目录；只更新飞牛影视已扫描的条目，不创建新影片。试运行只检查匹配关系，不写数据库或图片。</p>
        {!data && <p className="fnos-note">{status.isError ? '同步状态读取失败，修复后重试。' : '读取同步状态后才能启动。'}</p>}
        {data && blocks.length > 0 && <p className="fnos-blocker-text" role="status">暂不能启动 · {blocks[0].label}。请先在同步设置或容器挂载中修复。</p>}
        {data && !blocks.length && draft && <p className="notice">同步设置有未保存的修改。请保存或放弃修改后再运行。</p>}
        {data && !blocks.length && !draft && synchronizing && <p className="fnos-note">同步正在进行，完成前不能重复提交。</p>}
        {notice && <p className="notice" role="status">{notice}</p>}
        {run.isError && <p className="error-text" role="alert">启动失败 · {errorMessage(run.error)}
          <Button onClick={() => void refreshStatus()}>刷新状态</Button></p>}
      </div>
      <div className="fnos-command-buttons" role="group" aria-label="同步操作">
        <Button className="primary" disabled={!ready} onClick={() => setConfirm('run')}
        title={!data ? '同步状态尚未读取' : blocks[0] ? `${blocks[0].label}，请先修复` : draft ? '请先保存或放弃未保存的设置' : synchronizing ? '同步正在进行' : '启动全库同步'}>
          <RefreshCw size={16} aria-hidden />{synchronizing ? '同步中…' : '立即同步'}<span className="fnos-button-note">全库</span>
        </Button>
        <Button disabled={!ready} onClick={() => start(true)} title={!data ? '同步状态尚未读取' : '只检查匹配关系，不写数据库或图片'}>
          <Play size={16} aria-hidden />试运行
        </Button>
      </div>
    </section>

    {data && <CurrentProgress data={data} activeKind={activeKind} onLogs={() => openTool('logs')} />}
    {data && <BridgeResults latest={data.last_run} zone={data.next_run_tz} canRetry={ready}
      onRetry={() => setConfirm('run')} onSettings={() => openTool('settings')} onLogs={() => openTool('logs')} />}

    <section className="panel fnos-tools" aria-labelledby="fnos-tools-title" ref={toolsRef}>
      <div className="section-heading"><div><h2 id="fnos-tools-title">设置与工具</h2>
        <p>设置按需展开。本页的定时规则只触发飞牛同步；按目录自动刮削请在「整理与刮削 → 定时同步」设置。</p></div></div>
      <div className="fnos-tool-list">
        <Button className="fnos-tool-toggle" aria-expanded={tool === 'settings'} aria-controls="fnos-tool-settings"
          disabled={!data} onClick={() => toggleTool('settings')}>
          <span><Settings2 size={16} aria-hidden />同步设置{draft ? ' · 未保存' : ''}</span><ChevronDown size={16} aria-hidden />
        </Button>
        <Button className="fnos-tool-toggle" aria-expanded={tool === 'logs'} aria-controls="fnos-tool-logs"
          onClick={() => toggleTool('logs')}>
          <span><FileText size={16} aria-hidden />运行日志</span><ChevronDown size={16} aria-hidden />
        </Button>
        {canManage && <Button className="fnos-tool-toggle" aria-expanded={tool === 'database'} aria-controls="fnos-tool-database"
          onClick={() => toggleTool('database')}>
          <span><Database size={16} aria-hidden />影视数据库</span><ChevronDown size={16} aria-hidden />
        </Button>}
      </div>
      {tool === 'settings' && (data ? <div id="fnos-tool-settings" className="fnos-tool-panel">
        <BridgeSettingsForm draft={draft ?? settingsDraft(data.settings)} dirty={Boolean(draft)} pending={save.isPending}
          syncing={synchronizing || status.isError} change={change} submit={submit}
          discard={() => { setDraft(undefined); setValidation(''); save.reset(); }} />
        {(validation || save.isError) && <p className="error-text" role="alert">{validation || `保存失败 · ${errorMessage(save.error)}`}</p>}
      </div> : <p className="fnos-tool-panel fnos-note">读取同步状态后才能修改设置。</p>)}
      {tool === 'logs' && <div id="fnos-tool-logs" className="fnos-tool-panel"><BridgeLogs busy={synchronizing} /></div>}
      {tool === 'database' && canManage && <div id="fnos-tool-database" className="fnos-tool-panel"><DatabasePanel /></div>}
    </section>

    <div className="fnos-footer">
      <div className="actions">
        <Link className="button" to="/scrape">查看刮削任务</Link>
        {canManage && <Link className="button" to="/scrape?tab=automation">刮削定时同步</Link>}
      </div>
      <p className="fnos-note">本页负责飞牛入库；刮削任务、按目录定时扫描和预设仍由「整理与刮削」管理。</p>
    </div>

    {confirm && data && <Modal title={confirm === 'run' ? '确认全库同步' : '确认保存同步设置'} onClose={() => setConfirm(undefined)}>
      {confirm === 'run' ? <>
        <p>全库同步会使用已保存的路径与写入规则更新飞牛影视中已扫描的条目，不会创建新影片。</p>
        <Facts values={[[ '范围', `全库 · ${data.settings.media_dirs.length} 个媒体目录` ],
          [ '飞牛影视数据库', data.settings.trim_db ],
          [ '写入规则', `${data.settings.overwrite ? '覆盖已有资料' : '保留已有资料'} · ${data.settings.backup_db ? '写入前备份' : '写入前不备份'}` ],
          [ '定时规则', data.enabled ? data.settings.cron : '已关闭' ]]} />
      </> : <>
        <p>保存后将更新同步目标和调度。已启用的自动同步将使用这些设置。</p>
        <Facts values={[[ '飞牛影视数据库', confirm.trim_db ], [ '定时同步', confirm.enabled ? confirm.cron : '关闭' ],
          [ '刮削后自动同步', confirm.auto_sync_after_scrape ? '开启' : '关闭' ],
          [ '写入规则', `${confirm.overwrite ? '覆盖已有资料' : '保留已有资料'} · ${confirm.backup_db ? '写入前备份' : '写入前不备份'}` ]]} />
      </>}
      <div className="actions"><Button onClick={() => setConfirm(undefined)}>取消</Button><Button className="primary"
        disabled={synchronizing || status.isError || save.isPending}
        onClick={() => { setConfirm(undefined); if (confirm === 'run') start(false); else save.mutate(confirm); }}>
        {confirm === 'run' ? '确认同步' : '确认保存'}</Button></div>
    </Modal>}
  </div>;
}
