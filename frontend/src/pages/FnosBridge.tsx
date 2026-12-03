import { useEffect, useState } from 'react';
import type { FormEvent } from 'react';
import { useMutation, useQueryClient } from '@tanstack/react-query';
import { Play, RefreshCw } from 'lucide-react';
import { Link, useSearchParams } from 'react-router-dom';
import { errorMessage, post } from '../api';
import { bridgeHistoryPath, bridgeLogsPath, bridgeStatusPath, saveBridgeSettings } from '../features/fnos/api';
import { BridgeHistory, BridgeLogs } from '../features/fnos/History';
import { DatabasePanel } from '../features/fnos/Database';
import { bridgeTime, settingsDraft, settingsPayload } from '../features/fnos/model';
import type { BridgeSettings, BridgeStatus, SettingsDraft } from '../features/fnos/model';
import { BridgeSettingsForm } from '../features/fnos/SettingsForm';
import { useApi } from '../query';
import { Button, Facts, Failure, Header, Modal, State } from '../ui';
import '../features/fnos/fnos.css';

const tabs = [['status', '状态与结果'], ['settings', '同步设置'], ['logs', '运行日志'], ['database', '影视数据库']] as const;

function BridgeOverview({ data, edit }: { data: BridgeStatus; edit: () => void }) {
  const { preflight, settings, next_run_tz: zone } = data;
  const paths = [
    ...preflight.media_dirs.map(item => ({ ...item, label: '媒体目录' })),
    { ...preflight.trim_db, label: '影视数据库' },
    { ...preflight.trim_img_dir, label: '图片目录' },
  ];
  const maps = Object.entries(settings.path_map);
  return <div className="fnos-overview">
    <div className="fnos-metrics" aria-label="同步概况">
      <div className="panel"><small>当前状态</small><strong>{data.syncing ? '同步中' : data.auto_sync_pending ? '等待合并同步' : data.last_run?.error ? '上次同步异常' : '空闲'}</strong></div>
      <div className="panel"><small>上次执行</small><strong>{data.last_run?.finished_at ? bridgeTime(data.last_run.finished_at, zone) : '尚未执行'}</strong></div>
      <div className="panel"><small>下次定时同步</small><strong>{data.enabled ? data.next_run_ts ? bridgeTime(data.next_run_ts, zone) : '正在计算' : '未开启定时'}</strong><small>{zone}</small></div>
    </div>
    <div className="fnos-columns">
      <section className="panel" aria-labelledby="fnos-preflight-title">
        <div className="fnos-heading"><h2 id="fnos-preflight-title">路径检查</h2><Button onClick={edit}>修改设置</Button></div>
        {!preflight.media_dirs.length && <p>尚未配置媒体目录。</p>}
        <ul className="fnos-list">{paths.map(({ label, path, exists }, index) => <li key={`${label}-${index}`}>
          <div className="fnos-heading"><strong>{label}</strong><span className={`chip${exists ? '' : ' warning'}`}>{exists ? '已找到' : '未找到'}</span></div>
          <code>{path || '尚未配置'}</code>
        </li>)}</ul>
        <details><summary>容器路径 → 飞牛影视 NAS 路径</summary>
          {maps.length ? maps.map(([from, to]) => <p key={from}><code>{from}</code> → <code>{to}</code></p>) : <p>尚未配置路径映射。</p>}
        </details>
      </section>
      <section className="panel"><h2>自动同步</h2>
        <Facts values={[[ '刮削成功后', settings.auto_sync_after_scrape ? '已开启' : '已关闭' ], [ '定时同步', data.enabled ? settings.cron : '已关闭' ]]} />
        <p>刮削成功后可等待 30 秒合并同步。请先在飞牛影视扫描视频，再查看同步记录确认入库。</p>
      </section>
    </div>
    <BridgeHistory latest={data.last_run} zone={zone} />
  </div>;
}

export default function FnosBridge({ canManage = false }: { canManage?: boolean }) {
  const [params, setParams] = useSearchParams();
  const tab = params.get('tab');
  const availableTabs = canManage ? tabs : tabs.filter(([name]) => name !== 'database');
  const currentTab = availableTabs.find(([name]) => name === tab)?.[0] ?? 'status';
  const client = useQueryClient();
  const [draft, setDraft] = useState<SettingsDraft>();
  const [confirm, setConfirm] = useState<'run' | BridgeSettings>();
  const [validation, setValidation] = useState('');
  const [notice, setNotice] = useState('');
  const status = useApi<BridgeStatus>(bridgeStatusPath, data => data?.syncing || data?.auto_sync_pending ? 1000 : 10000);
  const data = status.data;
  const lastRun = data?.last_run;
  useEffect(() => {
    void client.invalidateQueries({ queryKey: [bridgeHistoryPath] });
    void client.invalidateQueries({ queryKey: [bridgeLogsPath] });
  }, [client, lastRun]);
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
      client.setQueryData<BridgeStatus>([bridgeStatusPath], old => old && { ...old, ...saved, enabled: saved.settings.enabled });
      setDraft(undefined);
      setNotice('同步设置已保存。');
      await status.refetch();
    },
  });
  const run = useMutation({
    mutationFn: (dryRun: boolean) => post<{ started: true; dry_run: boolean }>('/api/fnos-bridge/run', { dry_run: dryRun }),
    onSuccess: async (_, dryRun) => {
      await refreshStatus();
      setNotice(dryRun ? '试运行已启动，可在同步记录查看结果。' : '同步已启动，可在同步记录查看结果。');
    },
    onError: () => { void refreshStatus(); },
  });

  const syncing = Boolean(data?.syncing) || run.isPending;
  const ready = Boolean(data) && !status.isError && !draft && !syncing && !save.isPending;
  function switchTab(value: typeof currentTab) {
    setParams(value === 'status' ? {} : { tab: value });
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
    if (!draft || syncing || save.isPending || status.isError) return;
    try { setConfirm(settingsPayload(draft)); }
    catch (error) { setValidation(errorMessage(error)); }
  }
  function start(dryRun: boolean) {
    if (!ready) return;
    setNotice('');
    switchTab('status');
    run.mutate(dryRun);
  }

  return <div className="fnos-page">
    <Header title="飞牛同步" description="将 NFO 资料与图片同步到飞牛影视已扫描的影片。">
      <div className="actions">
        <Button disabled={!ready} onClick={() => start(true)}><Play size={16} aria-hidden />试运行</Button>
        <Button className="primary" disabled={!ready} onClick={() => setConfirm('run')}><RefreshCw size={16} aria-hidden />立即同步</Button>
      </div>
    </Header>
    <div className="segments fnos-tabs" role="group" aria-label="飞牛同步页面">
      {availableTabs.map(([value, name]) => <Button key={value} aria-pressed={value === currentTab} onClick={() => switchTab(value)}>{name}{value === 'settings' && draft ? ' · 未保存' : ''}</Button>)}
    </div>
    {syncing ? <p className="notice fnos-banner" role="status">{run.isPending && run.variables ? '正在试运行…' : '正在同步…'}</p> : notice && <p className="notice fnos-banner" role="status">{notice}</p>}
    {draft && currentTab !== 'settings' && <p className="notice fnos-banner">同步设置有未保存的修改。请保存或放弃修改后再运行。</p>}
    {run.isError && <p className="error-text fnos-banner" role="alert">启动失败 · {errorMessage(run.error)}</p>}
    {status.isError ? <Failure title="读取同步状态失败" error={status.error} retry={refreshStatus} /> : !data ? <State mode="loading" title="正在读取同步状态" /> : null}
    {currentTab === 'logs' && <BridgeLogs busy={syncing} />}
    {currentTab === 'database' && canManage && <DatabasePanel />}
    {data && currentTab === 'status' && <BridgeOverview data={data} edit={() => switchTab('settings')} />}
    {data && currentTab === 'settings' && <>
      <BridgeSettingsForm draft={draft ?? settingsDraft(data.settings)} dirty={Boolean(draft)} pending={save.isPending} syncing={syncing || status.isError}
        change={change} submit={submit} discard={() => { setDraft(undefined); setValidation(''); save.reset(); }} />
      {(validation || save.isError) && <p className="error-text fnos-actions" role="alert">{validation || `保存失败 · ${errorMessage(save.error)}`}</p>}
    </>}
    <div className="actions fnos-actions">
      <Link className="button" to="/scrape">查看刮削任务</Link>
      {currentTab === 'status' && data && !status.isError && <Button disabled={status.isFetching} onClick={() => { void refreshStatus(); void client.invalidateQueries({ queryKey: [bridgeHistoryPath] }); }}>刷新状态</Button>}
    </div>
    {confirm && data && <Modal title={confirm === 'run' ? '确认正式同步' : '确认保存同步设置'} onClose={() => setConfirm(undefined)}>
      {confirm === 'run' ? <>
        <p>正式同步会使用已保存的路径与写入规则更新飞牛影视。</p>
        <Facts values={[[ '飞牛影视数据库', data.settings.trim_db ], [ '写入规则', `${data.settings.overwrite ? '覆盖已有资料' : '保留已有资料'} · ${data.settings.backup_db ? '写入前备份' : '写入前不备份'}` ]]} />
      </> : <>
        <p>保存后将更新同步目标和调度。已启用的自动同步将使用这些设置。</p>
        <Facts values={[[ '飞牛影视数据库', confirm.trim_db ], [ '定时同步', confirm.enabled ? confirm.cron : '关闭' ], [ '刮削后自动同步', confirm.auto_sync_after_scrape ? '开启' : '关闭' ], [ '写入规则', `${confirm.overwrite ? '覆盖已有资料' : '保留已有资料'} · ${confirm.backup_db ? '写入前备份' : '写入前不备份'}` ]]} />
      </>}
      <div className="actions"><Button onClick={() => setConfirm(undefined)}>取消</Button><Button className="primary"
        disabled={syncing || status.isError || save.isPending}
        onClick={() => { setConfirm(undefined); if (confirm === 'run') start(false); else save.mutate(confirm); }}>
        {confirm === 'run' ? '确认同步' : '确认保存'}</Button></div>
    </Modal>}
  </div>;
}
