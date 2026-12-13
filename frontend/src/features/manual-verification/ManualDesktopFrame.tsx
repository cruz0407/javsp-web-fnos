import { useEffect, useRef, useState } from 'react';
import { Maximize2, RefreshCw } from 'lucide-react';
import { desktopUrl, manualDesktopDocument } from './model';

type DesktopState = 'checking' | 'ready' | 'missing';

/**
 * The container owns noVNC; this frame only points at its static page and the
 * same-origin desktop socket. It is mounted only while a waiting session is
 * selected, so an empty queue never opens a socket.
 */
export function ManualDesktopFrame({ sessionId, active, reconnectToken = 0, timeoutMs = 8_000, onReconnect }: {
  sessionId: string;
  active: boolean;
  reconnectToken?: number;
  timeoutMs?: number;
  onReconnect?: () => void;
}) {
  const frame = useRef<HTMLIFrameElement>(null);
  const [state, setState] = useState<DesktopState>('checking');
  const [loaded, setLoaded] = useState(false);
  const [slow, setSlow] = useState(false);
  const url = desktopUrl(sessionId);

  useEffect(() => {
    if (!active) return;
    setState('checking');
    setLoaded(false);
    setSlow(false);
    const controller = new AbortController();
    fetch(manualDesktopDocument, { method: 'HEAD', credentials: 'same-origin', cache: 'no-store', signal: controller.signal })
      .then(response => setState(response.ok ? 'ready' : 'missing'))
      .catch(error => { if ((error as Error).name !== 'AbortError') setState('missing'); });
    return () => controller.abort();
  }, [active, sessionId, reconnectToken]);

  useEffect(() => {
    if (!active || state !== 'ready' || loaded) return;
    const timer = setTimeout(() => setSlow(true), timeoutMs);
    return () => clearTimeout(timer);
  }, [active, state, loaded, timeoutMs]);

  if (!active || !url) return null;
  if (state === 'missing') {
    return <div className="manual-verification-desktop-failure" role="alert">
      <p>远程浏览器组件不可用：容器缺少 noVNC 静态资源，或反向代理未转发 /google-browser。</p>
      {onReconnect && <button type="button" className="button" onClick={onReconnect}><RefreshCw size={15} aria-hidden />重试</button>}
    </div>;
  }
  return <div className="manual-verification-screen">
    {(!loaded || state === 'checking') && <p className="manual-verification-screen-status" role="status">
      {state === 'checking' ? '正在检查远程浏览器…' : '正在连接远程桌面…'}
    </p>}
    <iframe
      key={reconnectToken}
      ref={frame}
      src={url}
      title="远程浏览器桌面"
      allow="clipboard-read; clipboard-write; fullscreen"
      allowFullScreen
      onLoad={() => { setLoaded(true); setSlow(false); }}
    />
    {slow && <div className="manual-verification-screen-slow" role="alert">
      <p>远程桌面加载较慢。验证仍在后台等待，可重连或减少并发会话。</p>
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