import { useEffect, useId, useRef, useState } from 'react';
import { useMutation } from '@tanstack/react-query';
import { RefreshCw, RotateCcw, ZoomIn, ZoomOut } from 'lucide-react';
import { errorMessage, post, taskUrl } from '../../api';
import { useApi } from '../../query';
import type { Task } from '../../types';
import { Button } from '../../ui';
import {
  clampPreviewPan, previewFrameCount, previewFrameValue, previewPhase, previewProgress,
  previewScaleStep, previewWheelScale, type PreviewPoint, type PreviewStatus,
} from './preview';
import './film-preview.css';

const GENERATE_LABELS = { missing: '生成预览', failed: '重新生成', ready: '重新生成' } as const;

export function FilmPreview({ task, refresh, compact = false }: {
  task: Task; refresh?: () => unknown; compact?: boolean;
}) {
  const headingId = useId();
  const stage = useRef<HTMLDivElement | null>(null);
  const drag = useRef<{ pointerId: number; x: number; y: number; pan: PreviewPoint } | null>(null);
  const lastPhase = useRef<string | undefined>(undefined);
  const [version, setVersion] = useState(0);
  const [scale, setScale] = useState(1);
  const [pan, setPan] = useState<PreviewPoint>({ x: 0, y: 0 });
  const [stageSize, setStageSize] = useState({ width: 0, height: 0 });
  const [natural, setNatural] = useState({ width: 0, height: 0 });
  const [imageLoading, setImageLoading] = useState(true);
  const [imageFailed, setImageFailed] = useState(false);
  const [dragging, setDragging] = useState(false);
  const status = useApi<PreviewStatus>(`${taskUrl(task.id)}/preview/status`,
    data => previewPhase(data?.status) === 'running' ? 1500 : false);
  const current: PreviewStatus = status.data ?? {
    status: task.preview_status, frames_done: task.frames_done, frames_total: task.frames_total,
    columns: task.preview_columns, error: task.preview_error, stage: task.preview_stage,
  };
  const phase = previewPhase(current.status);
  const zoomed = scale > 1;
  const generate = useMutation({
    mutationFn: () => post<{ status: string }>(`${taskUrl(task.id)}/preview`),
    onSuccess: () => {
      setImageFailed(false);
      setImageLoading(true);
      setVersion(value => value + 1);
      void status.refetch();
    },
  });

  // Polling is the only observable completion signal: refresh the task once,
  // then reload the image with a fresh cache key.
  useEffect(() => {
    const previous = lastPhase.current;
    if (phase === 'ready' && previous === 'running') {
      setVersion(value => value + 1);
      setImageFailed(false);
      setImageLoading(true);
      void refresh?.();
    } else if (phase === 'failed' && previous === 'running') {
      void refresh?.();
    }
    lastPhase.current = phase;
  }, [phase, refresh]);

  // Leaving the ready state must not keep stale zoom geometry for the next image.
  useEffect(() => {
    if (phase === 'ready') return;
    setScale(1);
    setPan({ x: 0, y: 0 });
    setImageFailed(false);
  }, [phase]);

  useEffect(() => {
    setPan(value => clampPreviewPan(value, scale, stageSize, natural));
  }, [scale, stageSize.width, stageSize.height, natural.width, natural.height]);

  useEffect(() => {
    if (zoomed && stage.current) stage.current.scrollTop = 0;
  }, [zoomed]);

  useEffect(() => {
    const element = stage.current;
    if (!element || phase !== 'ready' || imageFailed) return;
    const measure = () => setStageSize({ width: element.clientWidth, height: element.clientHeight });
    measure();
    if (typeof ResizeObserver === 'undefined') return;
    const observer = new ResizeObserver(measure);
    observer.observe(element);
    return () => observer.disconnect();
  }, [phase, imageFailed, version]);

  useEffect(() => {
    const element = stage.current;
    if (!element || phase !== 'ready' || imageFailed) return;
    // React's wheel listener is passive at the root; prevent page scroll here.
    function zoom(event: WheelEvent) {
      event.preventDefault();
      setScale(value => previewWheelScale(value, event.deltaY));
    }
    element.addEventListener('wheel', zoom, { passive: false });
    return () => element.removeEventListener('wheel', zoom);
  }, [phase, imageFailed, version]);

  function zoomBy(direction: -1 | 1) {
    setScale(value => previewScaleStep(value, direction));
  }

  function resetZoom() {
    setScale(1);
    setPan({ x: 0, y: 0 });
  }

  function onKeyDown(event: React.KeyboardEvent<HTMLElement>) {
    if (event.altKey || event.ctrlKey || event.metaKey) return;
    if (event.key === '+' || event.key === '=') {
      event.preventDefault();
      zoomBy(1);
    } else if (event.key === '-' || event.key === '_') {
      event.preventDefault();
      zoomBy(-1);
    } else if (event.key === '0') {
      event.preventDefault();
      resetZoom();
    }
  }

  function onPointerDown(event: React.PointerEvent<HTMLDivElement>) {
    if (scale <= 1 || event.button !== 0) return;
    drag.current = { pointerId: event.pointerId, x: event.clientX, y: event.clientY, pan };
    event.currentTarget.setPointerCapture(event.pointerId);
    setDragging(true);
  }

  function onPointerMove(event: React.PointerEvent<HTMLDivElement>) {
    const active = drag.current;
    if (!active || active.pointerId !== event.pointerId) return;
    const next = clampPreviewPan({
      x: active.pan.x + event.clientX - active.x,
      y: active.pan.y + event.clientY - active.y,
    }, scale, stageSize, natural);
    setPan(next);
  }

  function endDrag(event: React.PointerEvent<HTMLDivElement>) {
    if (drag.current?.pointerId !== event.pointerId) return;
    drag.current = null;
    setDragging(false);
    if (event.currentTarget.hasPointerCapture(event.pointerId)) {
      event.currentTarget.releasePointerCapture(event.pointerId);
    }
  }

  const total = previewFrameValue(current.frames_total) || previewFrameCount;
  const done = Math.min(previewFrameValue(current.frames_done), total);
  const imageUrl = `${taskUrl(task.id)}/preview?v=${encodeURIComponent(task.updated_at || task.finished_at || '')}-${version}`;
  const generateError = generate.isError ? errorMessage(generate.error) : '';
  return <section className={`film-preview${compact ? ' is-compact' : ''}`} aria-labelledby={headingId}
    data-preview-phase={phase} aria-keyshortcuts="+ - 0" onKeyDown={onKeyDown}>
    <div className="film-preview-head">
      <div>
        <h2 id={headingId}>影片预览</h2>
        <p>{compact ? '40 帧拼图，用于快速确认影片内容；抽帧完成后自动显示。' : '从影片按时间轴抽取 40 帧拼图。可缩放、拖动查看细节，隐私模式下同样模糊。'}</p>
      </div>
      <div className="film-preview-actions">
        {phase === 'ready' && !imageFailed && <>
          <Button onClick={() => zoomBy(-1)} disabled={scale <= 1} aria-label="缩小预览" title="缩小（-）">
            <ZoomOut size={16} aria-hidden />
          </Button>
          <span className="film-preview-zoom" aria-live="polite">{Math.round(scale * 100)}%</span>
          <Button onClick={() => zoomBy(1)} disabled={scale >= 4} aria-label="放大预览" title="放大（+）">
            <ZoomIn size={16} aria-hidden />
          </Button>
          <Button onClick={resetZoom} disabled={scale <= 1} title="重置缩放（0）">
            <RotateCcw size={15} aria-hidden />重置
          </Button>
        </>}
        {(phase === 'ready' || phase === 'failed') && <Button disabled={generate.isPending}
          onClick={() => generate.mutate()}>
          <RefreshCw size={15} aria-hidden />{generate.isPending ? '正在提交…' : GENERATE_LABELS[phase]}
        </Button>}
      </div>
    </div>
    {phase === 'running' && <div className="film-preview-progress" role="status" aria-live="polite">
      <div className="film-preview-progress-text"><span>{previewProgress(current)}</span></div>
      <div className="film-preview-bar" aria-hidden><span style={{ width: `${total ? Math.min(100, done / total * 100) : 0}%` }} /></div>
    </div>}
    {phase === 'missing' && <div className="film-preview-message">
      <div><strong>尚未生成预览</strong><p>生成后显示 40 帧拼图；不会修改影片文件。</p></div>
      <Button className="primary" disabled={generate.isPending} onClick={() => generate.mutate()}>
        {generate.isPending ? '正在提交…' : '生成预览'}
      </Button>
    </div>}
    {phase === 'failed' && <div className="film-preview-message is-error" role="alert">
      <div><strong>预览生成失败</strong><p>{current.error || '抽帧未完成，请重新生成。'}</p></div>
    </div>}
    {phase === 'ready' && (imageFailed ? <div className="film-preview-message is-error" role="alert">
      <div><strong>预览图片加载失败</strong><p>拼图已生成但读取失败，可重试加载。</p></div>
      <Button onClick={() => { setImageFailed(false); setImageLoading(true); setVersion(value => value + 1); }}>
        <RefreshCw size={15} aria-hidden />重试加载
      </Button>
    </div> : <div ref={stage}
      className={`film-preview-stage${zoomed ? ' is-zoomed' : ''}${dragging ? ' is-dragging' : ''}`}
      tabIndex={0} role="group" aria-label="影片预览拼图，可缩放和拖动"
      style={{ touchAction: zoomed ? 'none' : 'auto' }}
      onPointerDown={onPointerDown} onPointerMove={onPointerMove}
      onPointerUp={endDrag} onPointerCancel={endDrag}>
      {imageLoading && <span className="film-preview-loading" role="status">正在加载预览…</span>}
      <img src={imageUrl} alt={`${task.name || task.title || '影片'} 40 帧预览拼图`} draggable={false}
        style={{ transform: `translate3d(${pan.x}px, ${pan.y}px, 0) scale(${scale})` }}
        onLoad={event => {
          setImageLoading(false);
          setNatural({ width: event.currentTarget.naturalWidth, height: event.currentTarget.naturalHeight });
        }}
        onError={() => { setImageLoading(false); setImageFailed(true); }} />
    </div>)}
    {generateError && <p className="error-text" role="alert">{generateError}</p>}
  </section>;
}
