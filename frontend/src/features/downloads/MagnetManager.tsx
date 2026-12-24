import { useEffect, useRef, useState } from 'react';
import type { FormEvent } from 'react';
import { useQueryClient } from '@tanstack/react-query';
import { Link } from 'react-router-dom';
import { errorMessage, post, put, request } from '../../api';
import { useApi } from '../../query';
import { Button, State } from '../../ui';
import { dateTime, QueryContent, segment } from '../settings/controls';
import { canSubmitMagnet, countdownLabel, pairStatusMessage, remainingSeconds } from './pairing';
import type { DownloadManagerSettings, LinkedDir, PairSnapshot } from './pairing';

const settingsPath = '/api/download-manager/settings';
const jobsPath = '/api/download-manager/jobs';
const pairPath = '/api/download-manager/pair/status';

type Settings = DownloadManagerSettings;
type JobFile = { file_id: string; file_name: string; size: number; service_path: string; local_path: string; state: string; verified_size: number };
type Scrape = { status: string; task_id: string; external_ref: string; reused: boolean; files: string[]; error: string; submitted_at: number };
type Progress = { completed_files: number; verified_files: number; total_files: number; percent: number };
type Job = {
  id: string; name: string; magnet_hash: string; status: string; stage: string; cloud_task_id: string;
  target_dir: string; landing_dir: string; attempts: number; error: string; poll_error: string; can_retry: boolean;
  created_at: number; updated_at: number; progress: Progress; files: JobFile[]; scrape: Scrape; can_scrape: boolean;
  legacy?: boolean;
};
type JobList = { jobs: Job[] };
type Notice = { text: string; failed?: boolean };

const scrapeLabel = (scrape: Scrape) => {
  switch (scrape.status) {
    case 'submitted': return `已提交精确刮削${scrape.task_id ? `（任务 ${scrape.task_id}${scrape.reused ? '，复用已有任务' : ''}）` : ''}`;
    case 'needs_review': return `刮削待核对：${scrape.error || '存在同源任务但清单不一致，请人工核对后恢复'}`;
    case 'submitting': return '刮削待确认：重启或恢复时会先核对持久任务，不会静默漏刮或重复提交';
    case 'failed': return `刮削提交失败：${scrape.error || '未知错误'}`;
    case 'cancelled': return `未提交刮削：${scrape.error || '作业已取消'}`;
    default: return '尚未刮削';
  }
};

function ConnectionAction({ connected, pending, busy, serviceUrl, onConnect, onCancel, onDisconnect }: {
  connected: boolean; pending: boolean; busy: boolean; serviceUrl: string;
  onConnect: () => void; onCancel: () => void; onDisconnect: () => void;
}) {
  if (connected) return <Button type="button" disabled={busy} onClick={onDisconnect}>断开连接</Button>;
  if (pending) return <Button type="button" disabled={busy} onClick={onCancel}>取消等待</Button>;
  return <Button type="button" className="primary" disabled={busy || !serviceUrl.trim()} onClick={onConnect}>连接光鸭</Button>;
}

const scrapeActionLabel = (status: string) => {
  if (status === 'needs_review') return '核对并恢复刮削';
  if (status === 'failed' || status === 'submitting') return '恢复刮削';
  return '立即刮削';
};

function LinkedDirView({ linked }: { linked?: LinkedDir }) {
  if (!linked) {
    return <p>尚未推导出联动目录，请检查现有刮削根目录与路径映射（JAVSP_FNOS_MEDIA_DIRS / JAVSP_FNOS_PATH_MAP）。</p>;
  }
  return <dl className="facts">
    <div><dt>JavSP 本地路径</dt><dd>{linked.local_path}</dd></div>
    <div><dt>光鸭宿主机路径</dt><dd>{linked.service_path}</dd></div>
  </dl>;
}

function SettingsPanel({ settings, refresh, refreshAll }: {
  settings: Settings;
  refresh: () => Promise<unknown>;
  refreshAll: () => Promise<unknown>;
}) {
  const client = useQueryClient();
  const pair = useApi<PairSnapshot>(pairPath, data => data?.status === 'pending' ? 2000 : false);
  const [serviceUrl, setServiceUrl] = useState(settings.service_url);
  const [busy, setBusy] = useState(false);
  const [notice, setNotice] = useState<Notice>();
  const [now, setNow] = useState(() => Date.now());
  const lastStatus = useRef<string | undefined>(undefined);

  useEffect(() => { setServiceUrl(settings.service_url); }, [settings.service_url]);

  const livePair = pair.data ?? settings.pair;
  const connected = settings.connected || Boolean(livePair?.connected);
  const pending = !connected && livePair?.status === 'pending';
  const linkedDir = settings.linked_dir ?? livePair?.linked_dir;
  const pairError = !connected && !pending && (livePair?.status === 'rejected' || livePair?.status === 'expired');

  useEffect(() => {
    const status = pair.data?.status;
    if (!status) return;
    if (lastStatus.current && lastStatus.current !== status && status !== 'pending' && status !== 'disconnected') {
      void refreshAll();
    }
    lastStatus.current = status;
  }, [pair.data?.status, refreshAll]);

  useEffect(() => {
    if (!pending) return;
    setNow(Date.now());
    const timer = window.setInterval(() => setNow(Date.now()), 1000);
    return () => window.clearInterval(timer);
  }, [pending]);

  const remaining = pending ? remainingSeconds(livePair?.expires_at, now) : 0;

  async function save(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const form = new FormData(event.currentTarget);
    setBusy(true);
    setNotice(undefined);
    try {
      await put<Settings>(settingsPath, {
        service_url: connected ? settings.service_url : serviceUrl.trim(),
        auto_scrape: form.get('auto_scrape') === 'on',
        preset_id: String(form.get('preset_id') || '').trim(),
        poll_interval_seconds: Number(form.get('poll_interval_seconds') || settings.poll_interval_seconds),
        stability_seconds: Number(form.get('stability_seconds') || settings.stability_seconds),
      });
      await refreshAll();
      setNotice({ text: '已保存下载管理配置' });
    } catch (error) {
      setNotice({ text: errorMessage(error), failed: true });
    } finally {
      setBusy(false);
    }
  }

  async function startPair() {
    setBusy(true);
    setNotice(undefined);
    try {
      const snapshot = await post<PairSnapshot>('/api/download-manager/pair', { service_url: serviceUrl.trim() });
      client.setQueryData([pairPath], snapshot);
      await refresh();
      setNotice({ text: '已发起连接请求，等待光鸭管理员确认' });
    } catch (error) {
      setNotice({ text: errorMessage(error), failed: true });
    } finally {
      setBusy(false);
    }
  }

  async function cancelPair() {
    setBusy(true);
    setNotice(undefined);
    try {
      const snapshot = await request<PairSnapshot>('/api/download-manager/pair', { method: 'DELETE' });
      client.setQueryData([pairPath], snapshot);
      await refresh();
      setNotice({ text: '已取消等待光鸭确认' });
    } catch (error) {
      setNotice({ text: errorMessage(error), failed: true });
    } finally {
      setBusy(false);
    }
  }

  async function disconnect() {
    setBusy(true);
    setNotice(undefined);
    try {
      const snapshot = await request<PairSnapshot>('/api/download-manager/connection', { method: 'DELETE' });
      client.setQueryData([pairPath], snapshot);
      await refreshAll();
      const text = snapshot.remote_revoked === false
        ? (snapshot.message || '已断开连接；远端授权可能仍需在光鸭页面清理')
        : '已断开光鸭连接';
      setNotice({ text });
    } catch (error) {
      setNotice({ text: errorMessage(error), failed: true });
    } finally {
      setBusy(false);
    }
  }

  return <section className="panel">
    <h2>光鸭联动设置</h2>
    <p>JavSP 作为唯一入口提交磁链；光鸭负责云端离线与本地下载。连接凭据仅保存在 JavSP 服务端，不会回显到浏览器或写入日志。</p>
    <form className="migration-stack" onSubmit={save}>
      <fieldset className="migration-stack" disabled={busy}>
        <div className="migration-grid">
          <label>光鸭服务地址
            <input name="service_url" type="url" placeholder="http://127.0.0.1:8998" value={serviceUrl}
              onChange={event => setServiceUrl(event.target.value)} disabled={connected} />
          </label>
        </div>
        <div className="actions">
          <ConnectionAction connected={connected} pending={pending} busy={busy} serviceUrl={serviceUrl}
            onConnect={() => void startPair()} onCancel={() => void cancelPair()} onDisconnect={() => void disconnect()} />
        </div>
        {connected && <p role="status">{pairStatusMessage(livePair, true)}{settings.client_id ? ` · 客户端 ${settings.client_id}` : ''}</p>}
        {pending && <p role="status">等待光鸭管理员确认… 剩余 {countdownLabel(remaining)}</p>}
        {pairError && <p role="alert">{pairStatusMessage(livePair, false)}</p>}

        <div className="migration-stack">
          <strong>联动目录（只读）</strong>
          <LinkedDirView linked={linkedDir} />
          {!connected && linkedDir && <small>连接获批后生效，无需手工填写目录。</small>}
        </div>

        <label className="checkbox"><input type="checkbox" name="auto_scrape" defaultChecked={settings.auto_scrape} /> 下载本地完成且校验通过后自动精确刮削</label>

        <details className="migration-stack">
          <summary>高级设置</summary>
          <div className="migration-grid">
            <label>刮削预设 ID<input name="preset_id" defaultValue={settings.preset_id} /></label>
            <label>轮询间隔（秒）<input name="poll_interval_seconds" type="number" min={2} max={3600} defaultValue={settings.poll_interval_seconds} /></label>
            <label>写入稳定窗（秒）<input name="stability_seconds" type="number" min={0} max={3600} defaultValue={settings.stability_seconds} /></label>
          </div>
        </details>

        <div className="actions">
          <Button type="submit" className="primary">保存设置</Button>
        </div>
        {notice && <p role={notice.failed ? 'alert' : 'status'} className={notice.failed ? 'error-text' : undefined}>{notice.text}</p>}
      </fieldset>
    </form>
  </section>;
}

function JobsPanel({ canSubmit, refreshJobs }: { canSubmit: boolean; refreshJobs: () => Promise<unknown> }) {
  const [magnet, setMagnet] = useState('');
  const [name, setName] = useState('');
  const [busy, setBusy] = useState(false);
  const [feedback, setFeedback] = useState('');

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (!magnet.trim()) return;
    setBusy(true);
    setFeedback('');
    try {
      const result = await post<{ job: Job; deduplicated: boolean }>(jobsPath, { magnet: magnet.trim(), name: name.trim() });
      setMagnet('');
      setName('');
      await refreshJobs();
      setFeedback(result.deduplicated ? `已复用既有作业（${result.job.id}），未重复提交` : `已提交下载作业 ${result.job.id}`);
    } catch (error) {
      setFeedback(errorMessage(error));
    } finally {
      setBusy(false);
    }
  }

  return <section className="panel">
    <h2>粘贴磁链提交</h2>
    {canSubmit
      ? <form className="migration-stack" onSubmit={submit}>
        <label>磁力链接<textarea name="magnet" rows={3} required value={magnet} onChange={event => setMagnet(event.target.value)}
          placeholder="magnet:?xt=urn:btih:..." /></label>
        <label>显示名称（可选）<input name="name" maxLength={200} value={name} onChange={event => setName(event.target.value)} /></label>
        <div className="actions"><Button type="submit" className="primary" disabled={busy}>{busy ? '正在提交…' : '一键提交下载'}</Button></div>
        {feedback && <p role="status">{feedback}</p>}
      </form>
      : <State title="请先连接光鸭" detail="管理员在上方完成光鸭连接授权后即可提交磁链。" />}
  </section>;
}

function JobCard({ job, busy, act }: { job: Job; busy: boolean; act: (id: string, action: string) => Promise<void> }) {
  return <article className="migration-item">
    <div>
      <strong>{job.name}</strong>
      <p>
        <span>{job.stage}</span> · {job.progress.percent}% · 更新于 {dateTime(job.updated_at * 1000)}
        {job.attempts > 0 && ` · 重试 ${job.attempts} 次`}
      </p>
      {job.error && <p role="alert">光鸭：{job.error}</p>}
      {job.poll_error && <p role="alert">轮询失败：{job.poll_error}</p>}
      {job.files.length > 0 && <details><summary>文件清单（{job.files.length}）</summary>
        <ul>{job.files.map(file => <li key={`${file.file_id}-${file.file_name}`}>
          {file.file_name} · {file.state} · {file.local_path || file.service_path || '路径待确认'}
        </li>)}</ul>
      </details>}
      <p>{scrapeLabel(job.scrape)}</p>
    </div>
    <div className="actions">
      <Button disabled={busy} onClick={() => void act(job.id, 'refresh')}>刷新阶段</Button>
      {job.can_retry && <Button disabled={busy} onClick={() => void act(job.id, 'retry')}>重试失败</Button>}
      {job.scrape.task_id && <Link className="button" to={`/task/${encodeURIComponent(job.scrape.task_id)}`}>查看刮削任务</Link>}
      {job.can_scrape && <Button className="primary" disabled={busy} onClick={() => void act(job.id, 'scrape')}>
        {scrapeActionLabel(job.scrape.status)}
      </Button>}
      {job.status !== 'local_done' && job.status !== 'cancelled' && <Button disabled={busy} onClick={() => void act(job.id, 'cancel')}>取消</Button>}
    </div>
  </article>;
}

function JobList({ jobs, refreshJobs }: { jobs: Job[]; refreshJobs: () => Promise<unknown> }) {
  const [busyId, setBusyId] = useState('');
  const [feedback, setFeedback] = useState('');
  async function act(id: string, action: string) {
    setBusyId(id);
    setFeedback('');
    try {
      await post<{ job: Job }>(`${jobsPath}/${segment(id)}/${action}`);
      await refreshJobs();
      setFeedback(action === 'scrape' ? '已核对持久任务并更新刮削状态（不会盲目重复提交）' : '已更新作业状态');
    } catch (error) {
      setFeedback(errorMessage(error));
      await refreshJobs();
    } finally {
      setBusyId('');
    }
  }
  return <section className="panel">
    <div className="section-heading"><h2>本应用提交的下载作业</h2></div>
    <p>只跟踪由 JavSP 提交的作业；云完成不等于落盘，必须本地校验通过后才可能触发精确文件刮削。</p>
    {feedback && <p role="status">{feedback}</p>}
    {jobs.length === 0
      ? <State title="暂无下载作业" detail="在上方粘贴磁力链接提交，或检查光鸭连接是否已建立。" />
      : jobs.map(job => <JobCard key={job.id} job={job} busy={busyId === job.id} act={act} />)}
  </section>;
}

export function MagnetManager({ canManage }: { canManage: boolean }) {
  const client = useQueryClient();
  const settings = useApi<Settings>(settingsPath);
  const jobs = useApi<JobList>(jobsPath, data =>
    data?.jobs.some(job => !['local_done', 'failed', 'cancelled'].includes(job.status)) ? 3000 : 8000);
  const refresh = () => client.invalidateQueries({ queryKey: [settingsPath] });
  const refreshJobs = () => client.invalidateQueries({ queryKey: [jobsPath] });
  const refreshAll = () => Promise.all([refresh(), refreshJobs()]);

  if (!canManage) {
    return <State title="权限不足" detail="磁链下载管理仅管理员可用。" />;
  }
  return <>
    <QueryContent query={settings} title="下载管理配置">{data =>
      <SettingsPanel settings={data} refresh={refresh} refreshAll={refreshAll} />}
    </QueryContent>
    <QueryContent query={jobs} title="下载作业">{data =>
      <><JobsPanel canSubmit={canSubmitMagnet(settings.data)} refreshJobs={refreshJobs} />
        <JobList jobs={data.jobs} refreshJobs={refreshJobs} /></>}
    </QueryContent>
  </>;
}
