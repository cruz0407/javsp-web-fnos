import { useCallback, useEffect, useRef, useState } from 'react';
import { Copy, RefreshCw } from 'lucide-react';
import { sessionExpired } from '../../api';
import { Button, State } from '../../ui';
import {
  SYSTEM_UPDATE_COMPOSE_SNIPPET,
  SYSTEM_UPDATE_POLL_MS,
  SYSTEM_UPDATE_RUN_PATH,
  SYSTEM_UPDATE_SOCKET_HINT,
  SYSTEM_UPDATE_STATUS_PATH,
  canStartUpdate,
  clearMarker,
  createMarker,
  evaluateUpdatePhase,
  parseRunResponse,
  parseStatus,
  readMarker,
  runReaction,
  saveMarker,
  updatePhaseMessage,
  type SystemUpdateMarker,
  type SystemUpdatePhase,
  type SystemUpdateStatus,
} from './system-update';

type StatusFetch = { status: SystemUpdateStatus | null; unauthorized: boolean };

/** Same-origin GET of the fixed status endpoint; never sends credentials. */
async function fetchStatus(signal?: AbortSignal): Promise<StatusFetch> {
  try {
    const response = await fetch(SYSTEM_UPDATE_STATUS_PATH, {
      signal, credentials: 'same-origin', cache: 'no-store', headers: { Accept: 'application/json' },
    });
    if (response.status === 401) return { status: null, unauthorized: true };
    if (!response.ok) return { status: null, unauthorized: false };
    const payload: unknown = await response.json().catch(() => null);
    return { status: parseStatus(payload), unauthorized: false };
  } catch {
    return { status: null, unauthorized: false };
  }
}

function storage(): Storage | null {
  try {
    return window.localStorage;
  } catch {
    return null;
  }
}

function startedText(value?: string): string {
  if (!value) return '';
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) return '';
  return date.toLocaleString('zh-CN', { hour12: false });
}

export function SystemUpdate() {
  const [status, setStatus] = useState<SystemUpdateStatus | null>(null);
  const [loading, setLoading] = useState(true);
  const [loadError, setLoadError] = useState(false);
  const [phase, setPhase] = useState<SystemUpdatePhase>('idle');
  const [busy, setBusy] = useState(false);
  const [overrideMessage, setOverrideMessage] = useState('');
  const [copied, setCopied] = useState(false);
  const [polling, setPolling] = useState<SystemUpdateMarker | null>(null);
  const loadGeneration = useRef(0);

  const applyTerminal = useCallback((next: SystemUpdatePhase, latest: SystemUpdateStatus | null) => {
    clearMarker(storage());
    setPolling(null);
    setBusy(false);
    setPhase(next);
    setOverrideMessage(updatePhaseMessage(next, latest));
  }, []);

  const load = useCallback(async (signal?: AbortSignal) => {
    const generation = ++loadGeneration.current;
    setLoadError(false);
    const result = await fetchStatus(signal);
    if (generation !== loadGeneration.current) return;
    if (result.unauthorized) {
      sessionExpired.dispatchEvent(new Event('expired'));
      return;
    }
    if (!result.status) {
      setLoadError(true);
      setLoading(false);
      return;
    }
    setStatus(result.status);
    setLoading(false);
    const marker = readMarker(storage(), Date.now());
    if (!marker) {
      setPhase(result.status.configured ? 'idle' : 'unconfigured');
      return;
    }
    const next = evaluateUpdatePhase(result.status, marker, Date.now());
    if (next === 'running') {
      setPhase('running');
      setOverrideMessage(updatePhaseMessage('running', result.status));
      setPolling(marker);
      return;
    }
    applyTerminal(next, result.status);
  }, [applyTerminal]);

  useEffect(() => {
    const controller = new AbortController();
    void load(controller.signal);
    return () => controller.abort();
  }, [load]);

  // Poll the fixed status endpoint while an upgrade is marked in flight.
  // Transient connection failures (container restarting) are retried until the
  // restart is observed, the backend reports failure, or the timeout elapses.
  useEffect(() => {
    if (!polling) return;
    let stopped = false;
    let timer: number | undefined;
    let controller: AbortController | null = null;
    const tick = async () => {
      controller = new AbortController();
      const result = await fetchStatus(controller.signal);
      if (stopped) return;
      if (result.unauthorized) {
        // Container is back but sessions are in-memory: the app switches to
        // login. Keep the marker so returning to this page detects success.
        setPolling(null);
        setBusy(false);
        sessionExpired.dispatchEvent(new Event('expired'));
        return;
      }
      const latest = result.status;
      if (latest) setStatus(latest);
      const next = evaluateUpdatePhase(latest, polling, Date.now());
      if (next === 'running') {
        setOverrideMessage(updatePhaseMessage('running', latest));
        timer = window.setTimeout(() => { void tick(); }, SYSTEM_UPDATE_POLL_MS);
        return;
      }
      applyTerminal(next, latest);
    };
    timer = window.setTimeout(() => { void tick(); }, SYSTEM_UPDATE_POLL_MS);
    return () => {
      stopped = true;
      if (timer !== undefined) window.clearTimeout(timer);
      controller?.abort();
    };
  }, [polling, applyTerminal]);

  async function start() {
    if (!status || !canStartUpdate(status, phase, busy)) return;
    const marker = createMarker(status, Date.now());
    saveMarker(storage(), marker);
    setBusy(true);
    setOverrideMessage('');
    setPhase('running');
    let failure = '';
    try {
      const response = await fetch(SYSTEM_UPDATE_RUN_PATH, {
        method: 'POST', credentials: 'same-origin', cache: 'no-store', headers: { Accept: 'application/json' },
      });
      if (response.status === 401) {
        clearMarker(storage());
        setBusy(false);
        setPhase('idle');
        sessionExpired.dispatchEvent(new Event('expired'));
        return;
      }
      if (runReaction(response.status) === 'stop') {
        const payload: unknown = await response.json().catch(() => null);
        const detail = typeof payload === 'object' && payload !== null && 'detail' in payload
          ? (payload as { detail?: unknown }).detail : undefined;
        failure = typeof detail === 'string' && detail ? detail : `服务返回 ${response.status}，请稍后重试。`;
      } else if (response.ok) {
        const payload: unknown = await response.json().catch(() => null);
        const parsed = parseRunResponse(payload);
        if (parsed.already_latest) {
          clearMarker(storage());
          setBusy(false);
          setPhase('idle');
          setOverrideMessage(parsed.detail || '已是最新版本');
          return;
        }
      }
    } catch {
      // Connection may have been cut because the container is already being
      // recreated: keep the marker and poll for the restarted process.
    }
    if (failure) {
      clearMarker(storage());
      setBusy(false);
      setPhase('idle');
      setOverrideMessage(failure);
      return;
    }
    setOverrideMessage(updatePhaseMessage('running', status));
    setPolling(marker);
  }

  async function copySnippet() {
    try {
      await navigator.clipboard.writeText(SYSTEM_UPDATE_COMPOSE_SNIPPET);
      setCopied(true);
      window.setTimeout(() => setCopied(false), 2000);
    } catch {
      setCopied(false);
    }
  }

  const installed = status?.version ? status.version : '未知';
  const message = overrideMessage || updatePhaseMessage(phase, status);
  const alert = phase === 'failed' || phase === 'rolled_back' || phase === 'timeout';
  const started = startedText(status?.started_at);
  const target = status?.target_image || (status?.image ? `${status.image}:latest` : '');

  return <section className="panel" aria-label="系统更新">
    <h2>系统更新</h2>
    {loading ? <State mode="loading" title="正在读取当前版本" /> : loadError ? (
      <State mode="error" title="无法读取版本信息" detail="请检查 JavSP 服务状态后重试。">
        <Button onClick={() => { setLoading(true); void load(); }}>重试</Button>
      </State>
    ) : <>
      <dl className="facts">
        <div><dt>当前版本</dt><dd>{installed}</dd></div>
        {status?.revision && <div><dt>构建版本</dt><dd title={status.revision}>{status.revision.slice(0, 12)}</dd></div>}
        {started && <div><dt>本次启动</dt><dd>{started}</dd></div>}
        {target && <div><dt>目标镜像</dt><dd><code>{target}</code></dd></div>}
      </dl>
      {status?.configured ? <>
        <p>点击后通过已挂载的 Docker socket 拉取最新 GHCR 镜像，并由一次性升级助手重建 JavSP 容器，保留原有挂载、设备、端口、网络与 Compose 配置；升级期间容器会短暂重启，不做自动备份。</p>
        {status.target_note && <p className="notice">{status.target_note}</p>}
        <div className="actions">
          <Button className="primary" disabled={!canStartUpdate(status, phase, busy)} onClick={() => void start()}>
            <RefreshCw size={16} aria-hidden />{phase === 'running' ? '正在拉取/升级中…' : '一键升级到最新版'}
          </Button>
        </div>
      </> : <>
        <h3>启用一键升级（只需一次）</h3>
        <p>{SYSTEM_UPDATE_SOCKET_HINT}。容器无法自己替换自己，这是唯一需要授权的挂载；原有挂载、设备、端口、网络和 Compose 配置不会改变。</p>
        <pre style={{ whiteSpace: 'pre-wrap', margin: '8px 0' }}><code>{SYSTEM_UPDATE_COMPOSE_SNIPPET}</code></pre>
        <div className="actions">
          <Button onClick={() => void copySnippet()}><Copy size={16} aria-hidden />{copied ? '已复制' : '复制挂载片段'}</Button>
        </div>
        {status?.hint && status.hint !== SYSTEM_UPDATE_SOCKET_HINT && <p className="notice">{status.hint}</p>}
        <p>步骤与排查见 <code>docs/oneclick-update.md</code>。</p>
      </>}
      {message && <p role={alert ? 'alert' : 'status'} className={alert ? 'error-text' : 'notice'}>{message}</p>}
    </>}
  </section>;
}
