import { useEffect, useRef, useState } from 'react';
import type { FormEvent } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { Link } from 'react-router-dom';
import { errorMessage, post, put, request } from '../../api';
import { useApi } from '../../query';
import { Button, State } from '../../ui';
import { Confirm, dateTime, QueryContent, segment } from '../settings/controls';
import { bytes } from './model';
import { countdownLabel, magnetEntryState, pairStatusMessage, remainingSeconds } from './pairing';
import type { DownloadManagerSettings, LinkedDir, MagnetEntryState, PairSnapshot } from './pairing';
import {
  allState, buildCreatePayload, buildDirectPayload, canSubmitSelection, canWrapFolder, categoryState,
  countSelected, extensionOf, initialSelection, isResolveUnsupported, isVideoFile,
  RESOLVE_UNSUPPORTED_NOTICE, resolutionStillCurrent, selectedCountLabel, toggleAll, toggleCategory, validateWrapFolderName,
  wrapFolderCandidate, WRAP_FOLDER_HINT,
} from './resolve';
import { activeJobCount, chunkIds, clearableJobs, isJobClearable, isRecoveryProtected, isTerminalStatus, jobListPath, jobsPollDelay, JOBS_PATH } from './jobs';
import type { ResolveFile, ResolveResult } from './resolve';

const settingsPath = '/api/download-manager/settings';
const jobsPath = JOBS_PATH;
const pairPath = '/api/download-manager/pair/status';

type Settings = DownloadManagerSettings;
type JobFile = { file_id: string; file_name: string; size: number; service_path: string; local_path: string; state: string; verified_size: number };
type Scrape = { status: string; manual_pending?: boolean; task_id: string; external_ref: string; reused: boolean; files: string[]; error: string; submitted_at: number };
type Progress = { completed_files: number; verified_files: number; total_files: number; percent: number };
type Job = {
  id: string; name: string; magnet_hash: string; status: string; stage: string; cloud_task_id: string;
  target_dir: string; landing_dir: string; attempts: number; error: string; poll_error: string; can_retry: boolean;
  created_at: number; updated_at: number; progress: Progress; files: JobFile[]; scrape: Scrape; can_scrape: boolean;
  legacy?: boolean; service_mismatch?: boolean; unowned?: boolean;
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
    default:
      if (scrape.manual_pending || scrape.error) return scrape.error || '尚未提交刮削：文件尚在写入稳定窗，请稍后重试';
      return '尚未刮削';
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
  // Connected settings start collapsed to save space; disconnected, pending
  // and rejected/expired states stay expanded. A manual toggle is remembered
  // while the connection state is unchanged.
  const connectionKey = connected ? 'connected' : pending ? 'pending' : pairError ? 'error' : 'disconnected';
  const [toggle, setToggle] = useState<{ key: string; expanded: boolean } | null>(null);
  const expanded = toggle && toggle.key === connectionKey ? toggle.expanded : connectionKey !== 'connected';
  const setExpanded = (value: boolean) => setToggle({ key: connectionKey, expanded: value });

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
        enabled: form.get('enabled') === 'on',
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
    <div className="section-heading">
      <h2>光鸭联动设置</h2>
      <Button type="button" aria-expanded={expanded} onClick={() => setExpanded(!expanded)}>{expanded ? '收起设置' : '展开设置'}</Button>
    </div>
    <p>JavSP 作为唯一入口提交磁链；光鸭负责云端离线与本地下载。连接凭据仅保存在 JavSP 服务端，不会回显到浏览器或写入日志。</p>
    {connected && <p role="status">{pairStatusMessage(livePair, true)}{settings.enabled ? '' : ' · 下载管理已停用'}{settings.client_id ? ` · 客户端 ${settings.client_id}` : ''}</p>}
    {settings.ledger_error && <p role="alert" className="error-text">{settings.ledger_error}</p>}
    {pending && <p role="status">等待光鸭管理员确认… 剩余 {countdownLabel(remaining)}</p>}
    {pairError && <p role="alert">{pairStatusMessage(livePair, false)}</p>}
    {notice && <p role={notice.failed ? 'alert' : 'status'} className={notice.failed ? 'error-text' : undefined}>{notice.text}</p>}

    {!expanded && connected && <div className="migration-stack">
      <dl className="facts">
        <div><dt>连接状态</dt><dd>已连接光鸭</dd></div>
        <div><dt>服务地址</dt><dd>{settings.service_url}</dd></div>
        <div><dt>客户端</dt><dd>{settings.client_id || '—'}</dd></div>
        <div><dt>联动目录（只读）</dt><dd>{linkedDir ? `${linkedDir.local_path} → ${linkedDir.service_path}` : '尚未推导'}</dd></div>
      </dl>
      <small>已连接时默认收起以节省空间；展开后可修改自动刮削/高级设置或断开连接。</small>
    </div>}

    {expanded && <form className="migration-stack" onSubmit={save}>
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

        <div className="migration-stack">
          <strong>联动目录（只读）</strong>
          <LinkedDirView linked={linkedDir} />
          {!connected && linkedDir && <small>连接获批后生效，无需手工填写目录。</small>}
        </div>

        <label className="checkbox"><input type="checkbox" name="enabled" defaultChecked={settings.enabled} /> 启用磁链下载管理（关闭后不再接受解析与提交）</label>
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
      </fieldset>
    </form>}
  </section>;
}

function TriCheckbox({ checked, indeterminate, disabled, onChange, label }: {
  checked: boolean; indeterminate: boolean; disabled?: boolean;
  onChange: (checked: boolean) => void; label: string;
}) {
  const ref = useRef<HTMLInputElement>(null);
  useEffect(() => {
    if (ref.current) ref.current.indeterminate = Boolean(indeterminate);
  }, [indeterminate]);
  return <input ref={ref} type="checkbox" checked={checked} disabled={disabled}
    aria-label={label} onChange={event => onChange(event.target.checked)} />;
}

function JobsPanel({ entryState, refreshJobs }: { entryState: MagnetEntryState; refreshJobs: () => Promise<unknown> }) {
  const [magnet, setMagnet] = useState('');
  const [name, setName] = useState('');
  const magnetRef = useRef(magnet);
  magnetRef.current = magnet;
  const resolveSeq = useRef(0);
  const [busy, setBusy] = useState(false);
  const [resolving, setResolving] = useState(false);
  const [feedback, setFeedback] = useState('');
  const [error, setError] = useState('');
  const [step, setStep] = useState<'input' | 'select'>('input');
  const [resolved, setResolved] = useState<ResolveResult | null>(null);
  const [resolvedMagnet, setResolvedMagnet] = useState('');
  const [title, setTitle] = useState('');
  const [files, setFiles] = useState<ResolveFile[]>([]);
  const [selection, setSelection] = useState<boolean[]>([]);
  const [wrapFolder, setWrapFolder] = useState(false);

  const selectedCount = countSelected(selection);
  const all = allState(selection);
  const videoState = categoryState(files, selection, 'video');
  const otherState = categoryState(files, selection, 'other');
  const wrapVisible = canWrapFolder(files, selection);
  const submitReady = canSubmitSelection(files, selection);
  const wrapping = wrapVisible && wrapFolder;
  const wrapCheck = validateWrapFolderName(wrapping
    ? wrapFolderCandidate({ title: title.trim() || resolved?.title || '', files, selection })
    : '');
  const wrapReady = !wrapping || wrapCheck.ok;
  const submitDisabled = busy || resolving || !submitReady || !wrapReady;

  useEffect(() => {
    if (!wrapVisible) setWrapFolder(false);
  }, [wrapVisible]);

  function resetToInput() {
    resolveSeq.current += 1;
    setStep('input');
    setResolved(null);
    setResolvedMagnet('');
    setTitle('');
    setFiles([]);
    setSelection([]);
    setWrapFolder(false);
    setError('');
    setMagnet('');
    setName('');
  }

  function openSelection(result: ResolveResult, sourceMagnet: string, sourceName: string) {
    const list = Array.isArray(result.files) ? result.files : [];
    setResolved(result);
    setResolvedMagnet(sourceMagnet.trim());
    setFiles(list);
    // Never invent a default: the checked state mirrors the service's selected flags.
    setSelection(initialSelection(list));
    setTitle(sourceName.trim() || result.title || '');
    setWrapFolder(false);
    setError('');
    setStep('select');
  }

  async function directSubmit(prefix: string, sourceMagnet: string, sourceName: string) {
    setBusy(true);
    setError('');
    setFeedback('');
    try {
      const result = await post<{ job: Job; deduplicated: boolean }>(jobsPath, buildDirectPayload(sourceMagnet, sourceName));
      const id = result.job.id;
      resetToInput();
      await refreshJobs();
      setFeedback(result.deduplicated
        ? `${prefix}（复用既有作业 ${id}）`
        : `${prefix}（已提交下载作业 ${id}）`);
    } catch (submitError) {
      setError(errorMessage(submitError));
    } finally {
      setBusy(false);
    }
  }

  async function resolveMagnet() {
    const raw = magnetRef.current.trim();
    const sourceName = name.trim();
    if (!raw) {
      setError('请输入磁力链接');
      return;
    }
    const seq = ++resolveSeq.current;
    setResolving(true);
    setError('');
    setFeedback('');
    try {
      const result = await post<ResolveResult>('/api/download-manager/resolve', { magnet: raw });
      if (seq !== resolveSeq.current) return;
      if (!resolutionStillCurrent(raw, magnetRef.current)) {
        setError('磁力链接已修改，请重新解析');
        return;
      }
      if (!result?.success) throw new Error(result?.error || '解析任务失败');
      openSelection(result, raw, sourceName);
    } catch (resolveError) {
      if (seq !== resolveSeq.current) return;
      if (isResolveUnsupported(resolveError) && resolutionStillCurrent(raw, magnetRef.current)) {
        await directSubmit(RESOLVE_UNSUPPORTED_NOTICE, raw, sourceName);
        return;
      }
      setError(errorMessage(resolveError));
    } finally {
      if (seq === resolveSeq.current) setResolving(false);
    }
  }

  async function submitSelection(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (!resolved) return;
    if (!resolutionStillCurrent(resolvedMagnet, magnetRef.current)) {
      setError('磁力链接已修改，当前选择已失效，请返回重新解析');
      return;
    }
    if (!submitReady) {
      setError('请至少勾选 1 个要下载的文件');
      return;
    }
    if (wrapping && !wrapCheck.ok) {
      setError(wrapCheck.error || '同名文件夹名称无效');
      return;
    }
    setBusy(true);
    setError('');
    setFeedback('');
    const payload = buildCreatePayload({
      magnet: resolvedMagnet,
      title: title.trim() || resolved.title || '',
      files,
      selection,
      wrapFolder,
    });
    try {
      const result = await post<{ job: Job; deduplicated: boolean }>(jobsPath, payload);
      const id = result.job.id;
      resetToInput();
      await refreshJobs();
      setFeedback(result.deduplicated ? `已复用既有作业（${id}），未重复提交` : `已提交下载作业 ${id}`);
    } catch (submitError) {
      setError(errorMessage(submitError));
    } finally {
      setBusy(false);
    }
  }

  function backToInput() {
    resolveSeq.current += 1;
    setStep('input');
    setResolved(null);
    setResolvedMagnet('');
    setTitle('');
    setFiles([]);
    setSelection([]);
    setWrapFolder(false);
    setError('');
  }

  function setRow(index: number, checked: boolean) {
    setSelection(current => current.map((value, idx) => idx === index ? checked : value));
  }

  return <section className="panel">
    <h2>粘贴磁链提交</h2>
    {entryState === 'ready'
      ? step === 'input'
        ? <form className="migration-stack" onSubmit={event => { event.preventDefault(); void resolveMagnet(); }}>
          <label>磁力链接<textarea name="magnet" rows={3} required value={magnet}
            disabled={resolving}
            onChange={event => {
              const next = event.target.value;
              setMagnet(next);
              if (resolving) {
                resolveSeq.current += 1;
                setResolving(false);
              }
            }}
            placeholder="magnet:?xt=urn:btih:..." /></label>
          <label>显示名称（可选）<input name="name" maxLength={200} value={name} disabled={resolving}
            onChange={event => setName(event.target.value)} /></label>
          {resolving && <p role="status">正在解析并锁定输入，修改链接会废弃本次解析。</p>}
          <div className="actions">
            <Button type="submit" className="primary" disabled={busy || resolving || !magnet.trim()}>
              {resolving ? '⏳ 正在解析资源信息，请稍候…' : '下一步：解析任务'}
            </Button>
          </div>
          {error && <div className="migration-stack">
            <p role="alert" className="error-text">{error}</p>
            <div className="actions">
              <Button type="button" disabled={busy || resolving || !magnet.trim()} onClick={() => void resolveMagnet()}>重试</Button>
            </div>
          </div>}
          {feedback && <p role="status">{feedback}</p>}
        </form>
        : <form className="migration-stack" onSubmit={submitSelection}>
          <div className="migration-item">
            <div className="migration-stack">
              <div className="actions">
                <strong>{resolved?.type === 'url' ? 'URL' : 'BT'}</strong>
                <label>任务名称<input aria-label="任务名称" maxLength={200} value={title}
                  onChange={event => setTitle(event.target.value)} /></label>
              </div>
              <p>共 {files.length} 个文件 · {resolved?.formattedTotalSize || bytes(resolved?.totalSize || 0)}</p>
            </div>
          </div>

          <div className="actions">
            <label className="checkbox">
              <TriCheckbox label="全选" checked={all.checked} indeterminate={all.indeterminate}
                onChange={checked => setSelection(toggleAll(selection, checked))} />
              <span>全选</span>
            </label>
            <span>{selectedCountLabel(selectedCount)}</span>
            <label className="checkbox">
              <TriCheckbox label="视频" checked={videoState.checked} indeterminate={videoState.indeterminate}
                disabled={videoState.disabled}
                onChange={checked => setSelection(toggleCategory(files, selection, 'video', checked))} />
              <span>视频</span>
            </label>
            <label className="checkbox">
              <TriCheckbox label="其他" checked={otherState.checked} indeterminate={otherState.indeterminate}
                disabled={otherState.disabled}
                onChange={checked => setSelection(toggleCategory(files, selection, 'other', checked))} />
              <span>其他</span>
            </label>
          </div>

          {files.length === 0
            ? <p>⚠️ 该资源为单文件或未返回具体子文件列表，将直接整体下载。</p>
            : <div className="migration-stack" role="group" aria-label="任务文件列表">
              {files.map((file, index) => {
                const ext = extensionOf(file.fileName);
                const checked = Boolean(selection[index]);
                return <label key={`${file.fileIndex}-${file.fileName}`} className="checkbox">
                  <input type="checkbox" aria-label={`选择 ${file.fileName}`} checked={checked}
                    onChange={event => setRow(index, event.target.checked)} />
                  <span>{isVideoFile(file.fileName) ? '▶' : '≡'}</span>
                  <span>{file.fileName}</span>
                  <span>{ext || '-'}</span>
                  <span>{file.formattedSize || bytes(file.fileSize || 0)}</span>
                </label>;
              })}
            </div>}

          <div className="actions">
            {wrapVisible && <label className="checkbox" title={WRAP_FOLDER_HINT}>
              <input type="checkbox" checked={wrapFolder} onChange={event => setWrapFolder(event.target.checked)} />
              <span>📁 同名文件夹</span>
            </label>}
            <Button type="button" disabled={busy || resolving} onClick={backToInput}>返回修改</Button>
            <Button type="submit" className="primary" disabled={submitDisabled}>
              {busy ? '⏳ 正在提交离线任务…' : !submitReady ? '请至少勾选 1 项' : !wrapReady ? '文件夹名称无效' : '立即添加'}
            </Button>
          </div>
          {wrapping && (wrapCheck.ok
            ? <p role="status">将创建同名文件夹：<strong>{wrapCheck.name}</strong>{files.length > 0 ? '（取所选文件名去掉最后扩展名）' : '（无子文件时使用任务名称）'}</p>
            : <p role="alert" className="error-text">{wrapCheck.error}</p>)}
          {error && <p role="alert" className="error-text">{error}</p>}
        </form>
      : <State
        title={entryState === 'disabled' ? '下载管理已关闭' : '请先连接光鸭'}
        detail={entryState === 'disabled'
          ? '光鸭已连接但下载管理处于停用状态；请在“光鸭联动设置”中启用磁链下载管理并保存。'
          : '管理员在上方完成光鸭连接授权后即可提交磁链。'} />}
  </section>;
}

type ClearResponse = { cleared: string[]; skipped: { id: string; reason: string }[]; jobs: Job[] };
type ClearTarget = { mode: 'one'; job: Job } | { mode: 'bulk'; ids: string[] };

function JobCard({ job, busy, act, clear }: {
  job: Job; busy: boolean; act: (id: string, action: string) => Promise<void>; clear?: () => void;
}) {
  return <article className="migration-item">
    <div>
      <strong>{job.name}</strong>
      <p>
        <span>{job.stage}</span> · {job.progress.percent}% · 更新于 {dateTime(job.updated_at * 1000)}
        {job.attempts > 0 && ` · 重试 ${job.attempts} 次`}
        {job.legacy && ' · 历史记录'}
        {(job.service_mismatch || job.unowned) && ' · 归属未确认/其他光鸭服务，可清除归档'}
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
      {job.status !== 'local_done' && job.status !== 'cancelled' && job.status !== 'creating' && <Button disabled={busy} onClick={() => void act(job.id, 'cancel')}>取消</Button>}
      {clear && <Button disabled={busy} onClick={clear}>清除记录</Button>}
    </div>
  </article>;
}

function JobList({ jobs, refreshJobs }: { jobs: Job[]; refreshJobs: () => Promise<unknown> }) {
  const busyRef = useRef<Set<string>>(new Set());
  const [busyIds, setBusyIds] = useState<string[]>([]);
  const [clearing, setClearing] = useState(false);
  const [feedback, setFeedback] = useState('');
  const [confirmClear, setConfirmClear] = useState<ClearTarget | null>(null);
  const clearable = clearableJobs(jobs);
  const clearableIds = clearable.map(job => job.id);
  const protectedCount = jobs.filter(job => isTerminalStatus(job.status) && isRecoveryProtected(job)).length;

  async function act(id: string, action: string) {
    if (busyRef.current.has(id)) return;
    busyRef.current.add(id);
    setBusyIds([...busyRef.current]);
    setFeedback('');
    try {
      const result = await post<{ job?: Job }>(`${jobsPath}/${segment(id)}/${action}`);
      await refreshJobs();
      if (action === 'scrape') {
        const scrape = result?.job?.scrape;
        if (scrape?.manual_pending || (scrape && scrape.status === 'none' && scrape.error)) {
          setFeedback(scrape.error || '尚未提交刮削：文件尚在写入稳定窗，请稍后重试');
        } else if (scrape && scrape.status !== 'submitted' && scrape.error) {
          setFeedback(scrape.error);
        } else {
          setFeedback('已核对持久任务并更新刮削状态（不会盲目重复提交）');
        }
      } else {
        setFeedback('已更新作业状态');
      }
    } catch (error) {
      setFeedback(errorMessage(error));
      await refreshJobs();
    } finally {
      busyRef.current.delete(id);
      setBusyIds([...busyRef.current]);
    }
  }

  async function clearRecords(target: ClearTarget) {
    setClearing(true);
    setFeedback('');
    let cleared = 0;
    let skipped = 0;
    let failed = 0;
    const reasons: string[] = [];
    try {
      if (target.mode === 'one') {
        try {
          const result = await request<ClearResponse>(`${jobsPath}/${segment(target.job.id)}`, { method: 'DELETE' });
          cleared += result.cleared.length;
          skipped += result.skipped.length;
          reasons.push(...result.skipped.map(item => item.reason).filter(Boolean));
        } catch (error) {
          failed += 1;
          reasons.push(errorMessage(error));
        }
      } else {
        // Use the exact id snapshot captured at confirmation time and split it
        // into backend-safe batches of at most 1000 ids.
        for (const batch of chunkIds([...target.ids])) {
          try {
            const result = await post<ClearResponse>(`${jobsPath}/clear`, { ids: batch });
            cleared += result.cleared.length;
            skipped += result.skipped.length;
            reasons.push(...result.skipped.map(item => item.reason).filter(Boolean));
          } catch (error) {
            failed += batch.length;
            reasons.push(errorMessage(error));
          }
        }
      }
      await refreshJobs();
      const detail = reasons.filter(Boolean).slice(0, 2).join('；');
      if (failed > 0) {
        setFeedback(`已清除 ${cleared} 条本地记录，跳过 ${skipped} 条，失败 ${failed} 条${detail ? `（${detail}）` : ''}`);
      } else if (skipped > 0) {
        setFeedback(`已清除 ${cleared} 条本地记录，跳过 ${skipped} 条${detail ? `（${detail}）` : ''}`);
      } else {
        setFeedback(`已清除 ${cleared} 条本地任务记录（只清本地记录，不删文件、不取消光鸭作业、不影响刮削任务）`);
      }
    } finally {
      setClearing(false);
    }
  }

  const clearDetail = confirmClear?.mode === 'one'
    ? `清除“${confirmClear.job.name}”的本地任务记录。只从 JavSP 本地任务列表移除这条已结束记录，不会删除已下载文件、不会取消光鸭远端作业，也不会删除已提交的刮削任务或历史证据。`
    : confirmClear
      ? `将清除 ${confirmClear.ids.length} 条已结束的本地任务记录。只从 JavSP 本地任务列表移除这些记录，不会删除已下载文件、不会取消光鸭远端作业，也不会删除已提交的刮削任务或历史证据；活动任务和刮削待核对记录不受影响。`
      : '';

  return <section className="panel">
    <div className="section-heading">
      <h2>本应用提交的下载作业</h2>
      {clearableIds.length > 0 && <Button disabled={clearing || busyIds.length > 0}
        onClick={() => setConfirmClear({ mode: 'bulk', ids: [...clearableIds] })}>清除已结束记录（{clearableIds.length}）</Button>}
    </div>
    <p>只跟踪由 JavSP 提交的作业；云完成不等于落盘，必须本地校验通过后才可能触发精确文件刮削。</p>
    {feedback && <p role="status">{feedback}</p>}
    {protectedCount > 0 && <p><small>有 {protectedCount} 条已结束任务处于刮削待核对/待确认状态，受保护不可清除；请先完成刮削核对。</small></p>}
    {jobs.length === 0
      ? <State title="暂无下载作业" detail="在上方粘贴磁力链接提交，或检查光鸭连接是否已建立。" />
      : jobs.map(job => <JobCard key={job.id} job={job} busy={busyIds.includes(job.id) || clearing} act={act}
        clear={isJobClearable(job) ? () => setConfirmClear({ mode: 'one', job }) : undefined} />)}
    {confirmClear && <Confirm
      title={confirmClear.mode === 'one' ? '清除任务记录' : '清除已结束记录'}
      detail={clearDetail}
      label="确认清除记录"
      onClose={() => { if (!clearing) setConfirmClear(null); }}
      action={() => clearRecords(confirmClear)}
    />}
  </section>;
}

export function MagnetManager({ canManage }: { canManage: boolean }) {
  const client = useQueryClient();
  const settings = useApi<Settings>(settingsPath);
  // Timely sync: while any active job exists the list refreshes ~2s through
  // the active-only refresh path; hidden tabs pause and focus refetches once;
  // consecutive errors back off. Terminal-only lists use plain local reads.
  const jobs = useQuery({
    queryKey: [jobsPath],
    enabled: canManage,
    queryFn: ({ signal }) => {
      const cached = client.getQueryData<JobList>([jobsPath]);
      const active = cached ? activeJobCount(cached.jobs) : 0;
      return request<JobList>(jobListPath(active), { signal });
    },
    refetchInterval: query => jobsPollDelay(
      activeJobCount(query.state.data?.jobs ?? []),
      query.state.fetchFailureCount,
    ),
    refetchIntervalInBackground: false,
    refetchOnWindowFocus: true,
    staleTime: 0,
  });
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
      <><JobsPanel entryState={magnetEntryState(settings.data)} refreshJobs={refreshJobs} />
        <JobList jobs={data.jobs} refreshJobs={refreshJobs} /></>}
    </QueryContent>
  </>;
}
