import { useEffect, useRef, useState } from 'react';
import { Maximize2, RefreshCw } from 'lucide-react';
import { desktopUrl, manualDesktopDocument } from './model';
import { useViewerSlot } from './viewer';

type DesktopState = 'checking' | 'connecting' | 'waiting-frame' | 'ready' | 'missing' | 'failed';

function frameInstanceId() {
  return `viewer-${Math.random().toString(36).slice(2)}`;
}

/** Reads real canvas pixels from the same-origin noVNC document. */
function canvasPainted(canvas: HTMLCanvasElement): boolean {
  if (!canvas.width || !canvas.height) return false;
  try {
    const probe = document.createElement('canvas');
    probe.width = Math.min(canvas.width, 64);
    probe.height = Math.min(canvas.height, 48);
    const context = probe.getContext('2d', { willReadFrequently: true });
    if (!context) return false;
    context.drawImage(canvas, 0, 0, probe.width, probe.height);
    const pixels = context.getImageData(0, 0, probe.width, probe.height).data;
    for (let index = 0; index < pixels.length; index += 4) {
      if (pixels[index] || pixels[index + 1] || pixels[index + 2] || pixels[index + 3]) return true;
    }
  } catch { return false; }
  return false;
}

function noVNCStatusText(document: Document): string {
  const elements = document.querySelectorAll(
    '#noVNC_status, .noVNC_status, [data-novnc-status], #noVNC_fallback_errormsg');
  return [...elements].map(element => element.textContent?.trim() || '').filter(Boolean).join(' ');
}

/**
 * The container owns noVNC; this frame only points at its static page and the
 * same-origin desktop socket. It is mounted only while a viewable session is
 * selected, and every mounted frame shares one active connection per window
 * and across tabs.
 */
export function ManualDesktopFrame({ sessionId, active, reconnectToken = 0, timeoutMs = 20_000, onReconnect }: {
  sessionId: string;
  active: boolean;
  reconnectToken?: number;
  timeoutMs?: number;
  onReconnect?: () => void;
}) {
  const frame = useRef<HTMLIFrameElement>(null);
  const instance = useRef(frameInstanceId()).current;
  const slot = useViewerSlot(instance, sessionId, active);
  const [state, setState] = useState<DesktopState>('checking');
  const [loaded, setLoaded] = useState(false);
  const [failure, setFailure] = useState('');
  const [slow, setSlow] = useState(false);
  const url = desktopUrl(sessionId);

  useEffect(() => {
    if (!active || !slot.owner) return;
    setState('checking');
    setFailure('');
    setLoaded(false);
    setSlow(false);
    const controller = new AbortController();
    fetch(manualDesktopDocument, { method: 'HEAD', credentials: 'same-origin', cache: 'no-store', signal: controller.signal })
      .then(response => setState(response.ok ? 'connecting' : 'missing'))
      .catch(error => { if ((error as Error).name !== 'AbortError') setState('missing'); });
    return () => controller.abort();
  }, [active, sessionId, reconnectToken, slot.owner]);

  useEffect(() => {
    if (!active || !slot.owner || state === 'ready' || state === 'missing' || state === 'failed') return;
    const timer = window.setTimeout(() => setSlow(true), timeoutMs);
    return () => window.clearTimeout(timer);
  }, [active, slot.owner, state, timeoutMs]);

  useEffect(() => {
    if (!active || !slot.owner || !loaded) return;
    if (state === 'missing' || state === 'failed') return;
    const timer = window.setInterval(() => {
      const document = frame.current?.contentDocument;
      if (!document) return;
      const status = noVNCStatusText(document);
      if (/failed|error|disconnect|connection closed|connection lost|not connected|unable to connect|unavailable|refused|失败|断开|连接已关闭/i.test(status)) {
        setFailure(status);
        setState('failed');
        return;
      }
      if (state === 'ready') return;
      const canvas = document.querySelector('canvas') as HTMLCanvasElement | null;
      if (canvas && canvas.tagName === 'CANVAS' && canvas.width > 0 && canvas.height > 0 && canvasPainted(canvas)) {
        setState('ready');
        return;
      }
      if (/connected|已连接/i.test(status)) {
        setState('waiting-frame');
        return;
      }
      if (/connecting|正在连接/i.test(status)) {
        setState('connecting');
        return;
      }
      if (canvas && canvas.tagName === 'CANVAS' && canvas.width > 0 && canvas.height > 0) {
        setState('waiting-frame');
      }
    }, 120);
    return () => window.clearInterval(timer);
  }, [active, slot.owner, loaded, state, reconnectToken]);

  if (!active || !url) return null;
  if (slot.supersededTab) {
    return <div className="manual-verification-screen manual-verification-screen-superseded" data-desktop-state="superseded" role="status">
      <p>远程桌面已在其他标签页打开，本页已断开连接。</p>
      <button type="button" className="button" onClick={slot.reclaim}><RefreshCw size={15} aria-hidden />在此标签页接管</button>
    </div>;
  }
  if (slot.supersededLocal) {
    return <div className="manual-verification-screen manual-verification-screen-superseded" data-desktop-state="superseded" role="status">
      <p>远程桌面已在其他窗口打开，本窗口未连接。</p>
      <button type="button" className="button" onClick={slot.reclaim}><RefreshCw size={15} aria-hidden />在此窗口打开</button>
    </div>;
  }
  if (!slot.owner) {
    return <div className="manual-verification-screen" data-desktop-state="connecting">
      <p className="manual-verification-screen-status" role="status">
        {slot.pending ? '正在接管远程桌面连接…' : '远程桌面未连接，可在此处打开。'}
      </p>
      <div className="manual-verification-screen-tools">
        {slot.pending
          ? <button type="button" className="button" disabled><RefreshCw size={15} aria-hidden />连接中…</button>
          : <button type="button" className="button" onClick={slot.reclaim}><RefreshCw size={15} aria-hidden />在此处打开</button>}
      </div>
    </div>;
  }
  if (state === 'missing') {
    return <div className="manual-verification-desktop-failure" data-desktop-state="missing" role="alert">
      <p>远程浏览器组件不可用：容器缺少 noVNC 静态资源，或反向代理未转发 /google-browser。</p>
      {onReconnect && <button type="button" className="button" onClick={onReconnect}><RefreshCw size={15} aria-hidden />重试</button>}
    </div>;
  }
  if (state === 'failed') {
    return <div className="manual-verification-desktop-failure" data-desktop-state="failed" role="alert">
      <p>远程桌面连接失败：{failure || 'noVNC 未建立连接'}。可重连查看器；会话不会被取消。</p>
      {onReconnect && <button type="button" className="button" onClick={onReconnect}><RefreshCw size={15} aria-hidden />重连桌面</button>}
    </div>;
  }
  const statusText = state === 'checking' ? '正在检查远程浏览器…'
    : state === 'connecting' ? '正在连接远程桌面…'
      : state === 'waiting-frame' ? '已连接，等待首帧…' : '';
  return <div className="manual-verification-screen" data-desktop-state={state}>
    {state !== 'ready' && <p className="manual-verification-screen-status" role="status">{statusText}</p>}
    {state === 'ready' && <p className="manual-verification-screen-status sr-only" role="status">远程桌面首帧已就绪</p>}
    <iframe
      key={reconnectToken}
      ref={frame}
      src={url}
      title="远程浏览器桌面"
      allow="clipboard-read; clipboard-write; fullscreen"
      allowFullScreen
      onLoad={() => { setLoaded(true); setState(previous => previous === 'checking' ? 'connecting' : previous); }}
      onError={() => { setFailure('iframe 页面加载失败'); setState('failed'); }}
    />
    {slow && state !== 'ready' && <div className="manual-verification-screen-slow" role="alert">
      <p>远程桌面仍在等待连接或首帧。验证仍在后台等待，可重连或减少并发会话。</p>
      {onReconnect && <button type="button" className="button" onClick={onReconnect}><RefreshCw size={15} aria-hidden />重连桌面</button>}
    </div>}
    <div className="manual-verification-screen-tools">
      <button type="button" className="button" onClick={() => { const request = frame.current?.requestFullscreen?.(); void request?.catch(() => undefined); }}>
        <Maximize2 size={15} aria-hidden />全屏
      </button>
      {onReconnect && <button type="button" className="button" onClick={onReconnect}><RefreshCw size={15} aria-hidden />重连</button>}
    </div>
  </div>;
}
