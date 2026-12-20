import { useState } from 'react';
import type { FormEvent } from 'react';
import { useQueryClient } from '@tanstack/react-query';
import { Link } from 'react-router-dom';
import { errorMessage, post, put } from '../../api';
import { useApi } from '../../query';
import { Button, State } from '../../ui';
import { dateTime, QueryContent, segment } from '../settings/controls';

const settingsPath = '/api/download-manager/settings';
const jobsPath = '/api/download-manager/jobs';

type PathMapping = { service_path: string; local_path: string };
type Settings = {
  enabled: boolean; service_url: string; token_set: boolean; root_map: PathMapping[];
  allowed_roots: string[]; service_target_dir: string; auto_scrape: boolean;
  preset_id: string; poll_interval_seconds: number; stability_seconds: number;
};
type JobFile = { file_id: string; file_name: string; size: number; service_path: string; local_path: string; state: string; verified_size: number };
type Scrape = { status: string; task_id: string; external_ref: string; reused: boolean; files: string[]; error: string; submitted_at: number };
type Progress = { completed_files: number; verified_files: number; total_files: number; percent: number };
type Job = {
  id: string; name: string; magnet_hash: string; status: string; stage: string; cloud_task_id: string;
  target_dir: string; landing_dir: string; attempts: number; error: string; poll_error: string; can_retry: boolean;
  created_at: number; updated_at: number; progress: Progress; files: JobFile[]; scrape: Scrape; can_scrape: boolean;
};
type JobList = { jobs: Job[] };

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

function SettingsPanel({ settings, refresh }: { settings: Settings; refresh: () => Promise<unknown> }) {
  const first = settings.root_map[0] ?? { service_path: '', local_path: '' };
  const [feedback, setFeedback] = useState('');
  const [busy, setBusy] = useState(false);

  async function save(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const form = new FormData(event.currentTarget);
    setBusy(true);
    setFeedback('');
    try {
      await put<Settings>(settingsPath, {
        enabled: form.get('enabled') === 'on',
        service_url: String(form.get('service_url') || '').trim(),
        token: String(form.get('token') || ''),
        root_map: [{
          service_path: String(form.get('service_root') || '').trim(),
          local_path: String(form.get('local_root') || '').trim(),
        }],
        service_target_dir: String(form.get('service_target_dir') || '').trim(),
        auto_scrape: form.get('auto_scrape') === 'on',
        preset_id: String(form.get('preset_id') || '').trim(),
        poll_interval_seconds: Number(form.get('poll_interval_seconds') || settings.poll_interval_seconds),
        stability_seconds: Number(form.get('stability_seconds') || settings.stability_seconds),
      });
      await refresh();
      setFeedback('已保存下载管理配置');
    } catch (error) {
      setFeedback(errorMessage(error));
    } finally {
      setBusy(false);
    }
  }

  async function testConnection() {
    setBusy(true);
    setFeedback('');
    try {
      const result = await post<{ ok: boolean; health?: { version?: string; allowed_roots_count?: number } }>('/api/download-manager/test');
      setFeedback(`连接成功：光鸭联动接口 ${result.health?.version ?? ''}（允许根目录 ${result.health?.allowed_roots_count ?? 0} 个）`);
    } catch (error) {
      setFeedback(errorMessage(error));
    } finally {
      setBusy(false);
    }
  }

  return <section className="panel">
    <h2>光鸭联动设置</h2>
    <p>JavSP 作为唯一入口提交磁链；光鸭只负责云端离线与本地下载。凭据仅保存在 JavSP 服务端，不会回显到浏览器或写入日志。</p>
    <form className="migration-stack" onSubmit={save}>
      <fieldset className="migration-stack" disabled={busy}>
        <label className="checkbox"><input type="checkbox" name="enabled" defaultChecked={settings.enabled} /> 启用下载管理</label>
        <div className="migration-grid">
          <label>光鸭服务地址<input name="service_url" type="url" placeholder="http://127.0.0.1:8998" defaultValue={settings.service_url} /></label>
          <label>联动令牌<input name="token" type="password" autoComplete="new-password" placeholder={settings.token_set ? '已保存（留空保持不变）' : '请输入光鸭 X-Integration-Token'} /></label>
          <label>服务端下载根目录<input name="service_root" placeholder="/vol1/1000/Downloads/guangya" defaultValue={first.service_path} /></label>
          <label>JavSP 本地根目录<input name="local_root" placeholder="/video/Downloads/guangya" defaultValue={first.local_path} /></label>
          <label>服务端目标目录<input name="service_target_dir" placeholder="/vol1/1000/Downloads/guangya/magnet" defaultValue={settings.service_target_dir} /></label>
          <label>刮削预设 ID<input name="preset_id" defaultValue={settings.preset_id} /></label>
          <label>轮询间隔（秒）<input name="poll_interval_seconds" type="number" min={2} max={3600} defaultValue={settings.poll_interval_seconds} /></label>
          <label>写入稳定窗（秒）<input name="stability_seconds" type="number" min={0} max={3600} defaultValue={settings.stability_seconds} /></label>
        </div>
        <label className="checkbox"><input type="checkbox" name="auto_scrape" defaultChecked={settings.auto_scrape} /> 下载本地完成且校验通过后自动精确刮削</label>
        <div className="actions">
          <Button type="submit" className="primary">保存设置</Button>
          <Button type="button" onClick={() => void testConnection()}>测试已保存连接</Button>
        </div>
        {feedback && <p role="status">{feedback}</p>}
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
      : <State title="请先启用下载管理" detail="管理员在下方设置中启用并保存后即可提交磁链。" />}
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
        {job.scrape.status === 'needs_review' ? '核对并恢复刮削' : job.scrape.status === 'failed' || job.scrape.status === 'submitting' ? '恢复刮削' : '立即刮削'}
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
      ? <State title="暂无下载作业" detail="在上方粘贴磁力链接提交，或检查下载管理是否已启用。" />
      : jobs.map(job => <JobCard key={job.id} job={job} busy={busyId === job.id} act={act} />)}
  </section>;
}

export function MagnetManager({ canManage }: { canManage: boolean }) {
  const client = useQueryClient();
  const settings = useApi<Settings>(settingsPath);
  const jobs = useApi<JobList>(jobsPath, data =>
    data?.jobs.some(job => !['local_done', 'failed', 'cancelled'].includes(job.status)) ? 3000 : 8000);
  const refreshSettings = () => client.invalidateQueries({ queryKey: [settingsPath] });
  const refreshJobs = () => client.invalidateQueries({ queryKey: [jobsPath] });

  if (!canManage) {
    return <State title="权限不足" detail="磁链下载管理仅管理员可用。" />;
  }
  return <>
    <QueryContent query={settings} title="下载管理配置">{data =>
      <SettingsPanel key={JSON.stringify(data)} settings={data} refresh={refreshSettings} />}
    </QueryContent>
    <QueryContent query={jobs} title="下载作业">{data =>
      <><JobsPanel canSubmit={Boolean(settings.data?.enabled)} refreshJobs={refreshJobs} />
        <JobList jobs={data.jobs} refreshJobs={refreshJobs} /></>}
    </QueryContent>
  </>;
}
