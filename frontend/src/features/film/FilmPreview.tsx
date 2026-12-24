import { useEffect, useId, useRef, useState } from 'react';
import { useMutation } from '@tanstack/react-query';
import { RefreshCw, RotateCcw, ZoomIn, ZoomOut } from 'lucide-react';
import { errorMessage, post, taskUrl } from '../../api';
import { artworkId, artworkVersion, previewArtwork } from '../../artwork';
import { client, useApi } from '../../query';
import type { Task } from '../../types';
import { Button } from '../../ui';
import {
  clampPreviewPan, previewCanPan, previewFitScale, previewFrameCount, previewFrameValue,
  previewPhase, previewProgress, previewScaleLabel, previewScaleMax, previewScaleMin,
  previewScaleStep, previewSheetSize, previewWheelScale, previewZoomPan,
  type PreviewPoint, type PreviewSize, type PreviewStatus,
} from './preview';
import './film-preview.css';

const GENERATE_LABELS = { missing: '生成预览', failed: '重新生成', ready: '重新生成' } as const;
const FIT_VIEW = { scale: previewScaleMin, pan: { x: 0, y: 0 } };
const EMPTY_SIZE: PreviewSize = { width: 0, height: 0 };

export function FilmPreview({ task, refresh, compact = false, complete = true, liveDetail = false }: {
  task: Task; refresh?: () => unknown; compact?: boolean; complete?: boolean; liveDetail?: boolean;
}) {
  const headingId = useId();
  // Backfill children show the associated film's preview endpoints when the
  // link is resolved (falling back to the task id otherwise).
  const previewId = artworkId(task);
  const viewport = useRef<HTMLDivElement | null>(null);
  const imageRef = useRef<HTMLImageElement | null>(null);
  const lastImage = useRef<HTMLImageElement | null>(null);
  const pointers = useRef(new Map<number, PreviewPoint>());
  const drag = useRef<{ pointerId: number; x: number; y: number; pan: PreviewPoint } | null>(null);
  const pinch = useRef<{ distance: number; mid: PreviewPoint; scale: number; pan: PreviewPoint } | null>(null);
  const lastPhase = useRef<string | undefined>(undefined);
  const lastStatus = useRef<PreviewStatus | undefined>(undefined);
  const [version, setVersion] = useState(0);
  const [view, setView] = useState(FIT_VIEW);
  const [stageSize, setStageSize] = useState<PreviewSize>({ width: 0, height: 0 });
  const [natural, setNatural] = useState<PreviewSize>({ width: 0, height: 0 });
  const [imageLoading, setImageLoading] = useState(true);
  const [imageFailed, setImageFailed] = useState(false);
  const [dragging, setDragging] = useState(false);
  const [tracking, setTracking] = useState(false);
  // The film detail payload already carries the server-validated preview state,
  // so a second status read is only needed when the payload lacks it, while the
  // preview job runs, or from the compact task inspector. While the parent task
  // detail is actively polling (2.5s) that single request is the live source:
  // the 1.5s status poll must not overlap it. A library summary has no preview
  // fields, so wait for the detail instead of asking status for the same state.
  const previewRunning = previewPhase(task.preview_status) === 'running';
  const pollsStatus = !liveDetail && (
    tracking
    || previewRunning
    || (compact && complete)
    || (complete && task.preview_status === undefined)
  );
  const statusUrl = `${taskUrl(previewId)}/preview/status`;
  const status = useApi<PreviewStatus>(pollsStatus ? statusUrl : null,
    data => previewPhase(data?.status) === 'running' ? 1500 : false);
  // Stopping the poll must not blank the section back to the task payload's
  // older snapshot: the last answered status keeps the finished job visible.
  if (status.data) lastStatus.current = status.data;
  const current: PreviewStatus = status.data ?? lastStatus.current ?? {
    status: task.preview_status, frames_done: task.frames_done, frames_total: task.frames_total,
    columns: task.preview_columns, error: task.preview_error, stage: task.preview_stage,
  };
  const phase = previewPhase(current.status);
  const total = previewFrameValue(current.frames_total) || previewFrameCount;
  // The collage layout (columns x frames) is part of the status payload, so
  // the sheet has a real layout box before its bitmap arrives. Waiting for
  // onLoad before reserving a size left the <img> at 0x0 inside a
  // visibility:hidden + loading=lazy gate: a cached bitmap could be complete
  // without ever firing a load event (SPA re-entry), and the section stayed on
  // “正在加载预览…” forever. `box` is the expected sheet size until the real
  // natural size is reported, then the bitmap's own size takes over.
  const expectedSize = previewSheetSize(current.columns, total);
  const box = natural.width > 0 && natural.height > 0 ? natural : expectedSize;
  const { scale, pan } = view;
  const canPan = previewCanPan(scale, stageSize, box);
  const fit = previewFitScale(stageSize, box);
  const generate = useMutation({
    mutationFn: () => post<{ status: string }>(`${taskUrl(previewId)}/preview`),
    onSuccess: () => {
      setImageFailed(false);
      setImageLoading(true);
      setVersion(value => value + 1);
      // Invalidate rather than refetch: it reads the queued job state now when
      // the status query is live, and the just-enabled query fetches on mount
      // instead of serving its cached "missing" answer under staleTime.
      setTracking(true);
      void client.invalidateQueries({ queryKey: [statusUrl] });
    },
  });

  // Stop polling once the tracked job settled. Only the query's own answer
  // counts: the fallback status still describes the state before the click.
  useEffect(() => {
    if (!tracking || generate.isPending || !status.dataUpdatedAt) return;
    // A cached answer from before the click still describes the old state.
    if (status.dataUpdatedAt <= generate.submittedAt) return;
    if (previewPhase(status.data?.status) !== 'running') setTracking(false);
  }, [tracking, generate.isPending, status.data, status.dataUpdatedAt, generate.submittedAt]);

  const baseVersion = artworkVersion(task);
  // Switching films (or resolving a linked film id) must not keep the previous
  // film's geometry, bitmap or job. A same-artwork response update keeps the
  // component state and URL unchanged.
  useEffect(() => {
    lastPhase.current = undefined;
    lastStatus.current = undefined;
    setView(FIT_VIEW);
    setNatural(EMPTY_SIZE);
    setStageSize(EMPTY_SIZE);
    setImageFailed(false);
    setImageLoading(true);
    setVersion(0);
    setTracking(false);
  }, [task.id, previewId, baseVersion]);

  // Leaving the film cancels an in-flight preview bitmap fetch (the original
  // preview.jpg is a full-size image); keep the last node because onError may
  // clear the current ref first.
  useEffect(() => () => {
    const node = imageRef.current ?? lastImage.current;
    if (node) node.removeAttribute('src');
  }, []);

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

  // A new sheet or a new state always starts fitted, never with another image's pan.
  useEffect(() => {
    setView(FIT_VIEW);
    setImageFailed(false);
  }, [phase, version]);

  // A cached bitmap can already be complete before the element's load
  // listener is attached (leaving the film page and entering it again in the
  // same SPA session): the browser never fires onLoad for it, so hydrate the
  // natural size from the element itself instead of waiting for the event.
  useEffect(() => {
    const image = imageRef.current;
    if (!image || phase !== 'ready' || imageFailed) return;
    if (image.complete && image.naturalWidth > 0) {
      setNatural({ width: image.naturalWidth, height: image.naturalHeight });
      setImageLoading(false);
    }
  }, [phase, version, task.id, imageFailed]);

  // Container resize keeps the fitted sheet fitted and the pan inside its bounds.
  useEffect(() => {
    setView(value => {
      const next = clampPreviewPan(value.pan, value.scale, stageSize, box);
      return next === value.pan ? value : { ...value, pan: next };
    });
  }, [stageSize.width, stageSize.height, box.width, box.height, view.scale]);

  useEffect(() => {
    const element = viewport.current;
    if (!element || phase !== 'ready' || imageFailed) return;
    const measure = () => {
      const style = getComputedStyle(element);
      setStageSize({
        width: element.clientWidth - parseFloat(style.paddingLeft) - parseFloat(style.paddingRight),
        height: element.clientHeight - parseFloat(style.paddingTop) - parseFloat(style.paddingBottom),
      });
    };
    measure();
    if (typeof ResizeObserver === 'undefined') return;
    const observer = new ResizeObserver(measure);
    observer.observe(element);
    return () => observer.disconnect();
  }, [phase, imageFailed, version]);

  useEffect(() => {
    const element = viewport.current;
    if (!element || phase !== 'ready' || imageFailed) return;
    // React's wheel listener is passive at the root; prevent page scroll here.
    function zoom(event: WheelEvent) {
      event.preventDefault();
      const bounds = element!.getBoundingClientRect();
      const point = {
        x: event.clientX - (bounds.left + bounds.width / 2),
        y: event.clientY - (bounds.top + bounds.height / 2),
      };
      setView(value => {
        const next = previewWheelScale(value.scale, event.deltaY);
        return { scale: next, pan: previewZoomPan(value.pan, value.scale, next, point, stageSize, box) };
      });
    }
    element.addEventListener('wheel', zoom, { passive: false });
    return () => element.removeEventListener('wheel', zoom);
  }, [phase, imageFailed, version, stageSize.width, stageSize.height, box.width, box.height]);

  useEffect(() => () => {
    pointers.current.clear();
    drag.current = null;
    pinch.current = null;
  }, []);

  function zoomBy(direction: -1 | 1) {
    setView(value => {
      const next = previewScaleStep(value.scale, direction);
      return { scale: next, pan: previewZoomPan(value.pan, value.scale, next, { x: 0, y: 0 }, stageSize, box) };
    });
  }

  function resetZoom() {
    setView(FIT_VIEW);
  }

  function toggleZoom() {
    setView(value => value.scale > previewScaleMin
      ? FIT_VIEW
      : { scale: 2, pan: previewZoomPan(value.pan, value.scale, 2, { x: 0, y: 0 }, stageSize, box) });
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

  function stagePoint(clientX: number, clientY: number): PreviewPoint {
    const bounds = viewport.current?.getBoundingClientRect();
    if (!bounds) return { x: 0, y: 0 };
    return { x: clientX - (bounds.left + bounds.width / 2), y: clientY - (bounds.top + bounds.height / 2) };
  }

  function onPointerDown(event: React.PointerEvent<HTMLDivElement>) {
    if (event.pointerType === 'mouse' && event.button !== 0) return;
    const element = viewport.current;
    if (!element) return;
    pointers.current.set(event.pointerId, { x: event.clientX, y: event.clientY });
    element.setPointerCapture(event.pointerId);
    if (pointers.current.size >= 2) {
      const [first, second] = [...pointers.current.values()];
      pinch.current = {
        distance: Math.hypot(first.x - second.x, first.y - second.y),
        mid: stagePoint((first.x + second.x) / 2, (first.y + second.y) / 2),
        scale, pan,
      };
      drag.current = null;
      setDragging(false);
      return;
    }
    if (!canPan) return;
    drag.current = { pointerId: event.pointerId, x: event.clientX, y: event.clientY, pan };
    setDragging(true);
  }

  function onPointerMove(event: React.PointerEvent<HTMLDivElement>) {
    if (!pointers.current.has(event.pointerId)) return;
    pointers.current.set(event.pointerId, { x: event.clientX, y: event.clientY });
    const active = pinch.current;
    if (active && pointers.current.size >= 2) {
      const [first, second] = [...pointers.current.values()];
      const distance = Math.hypot(first.x - second.x, first.y - second.y);
      if (!(active.distance > 0) || !(distance > 0)) return;
      const nextScale = Math.min(previewScaleMax,
        Math.max(previewScaleMin, active.scale * distance / active.distance));
      const mid = stagePoint((first.x + second.x) / 2, (first.y + second.y) / 2);
      const image = {
        x: (active.mid.x - active.pan.x) / active.scale,
        y: (active.mid.y - active.pan.y) / active.scale,
      };
      setView({
        scale: nextScale,
        pan: clampPreviewPan({ x: mid.x - image.x * nextScale, y: mid.y - image.y * nextScale },
          nextScale, stageSize, box),
      });
      return;
    }
    const moving = drag.current;
    if (!moving || moving.pointerId !== event.pointerId) return;
    setView(value => ({
      ...value,
      pan: clampPreviewPan({
        x: moving.pan.x + event.clientX - moving.x,
        y: moving.pan.y + event.clientY - moving.y,
      }, value.scale, stageSize, box),
    }));
  }

  function endPointer(event: React.PointerEvent<HTMLDivElement>) {
    pointers.current.delete(event.pointerId);
    if (pointers.current.size < 2) pinch.current = null;
    if (drag.current?.pointerId === event.pointerId) {
      drag.current = null;
      setDragging(false);
    }
    if (event.currentTarget.hasPointerCapture(event.pointerId)) {
      event.currentTarget.releasePointerCapture(event.pointerId);
    }
  }

  const done = Math.min(previewFrameValue(current.frames_done), total);
  const imageUrl = previewArtwork(task, version);
  const generateError = generate.isError ? errorMessage(generate.error) : '';
  const imageSize = fit > 0 ? { width: fit * box.width, height: fit * box.height } : undefined;
  return <section className={`film-preview${compact ? ' is-compact' : ''}`} aria-labelledby={headingId}
    data-preview-phase={phase} aria-keyshortcuts="+ - 0" onKeyDown={onKeyDown}>
    <div className="film-preview-head">
      <div>
        <h2 id={headingId}>影片预览</h2>
        {phase === 'ready' && <p>滚轮或双指缩放，放大后拖动；双击切换适应 / 2×。</p>}
      </div>
      <div className="film-preview-actions">
        {(phase === 'ready' || phase === 'failed') && <Button className="film-preview-regenerate"
          disabled={generate.isPending} onClick={() => generate.mutate()}>
          <RefreshCw className={generate.isPending ? 'is-spinning' : undefined} size={15} aria-hidden />
          {generate.isPending ? '正在提交…' : GENERATE_LABELS[phase]}
        </Button>}
      </div>
    </div>
    {phase === 'running' && <div className="film-preview-stage is-pending" role="status" aria-live="polite">
      <div className="film-preview-progress">
        <div className="film-preview-progress-text"><span>{previewProgress(current)}</span></div>
        <div className="film-preview-bar" aria-hidden><span style={{ width: `${total ? Math.min(100, done / total * 100) : 0}%` }} /></div>
      </div>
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
    </div> : <div className="film-preview-stage">
      <div ref={viewport} tabIndex={0} role="group" aria-label="影片预览拼图，可缩放；放大后可拖动"
        title="双击切换适应 / 2×" data-fit={canPan ? 'pannable' : 'fit'}
        className={`film-preview-viewport${canPan ? ' is-pannable' : ''}${dragging ? ' is-dragging' : ''}`}
        onPointerDown={onPointerDown} onPointerMove={onPointerMove}
        onPointerUp={endPointer} onPointerCancel={endPointer} onDoubleClick={toggleZoom}>
        {imageLoading && <span className="film-preview-loading" role="status">正在加载预览…</span>}
        <img ref={node => { imageRef.current = node; if (node) lastImage.current = node; }}
          key={`${previewId}-${baseVersion}-${version}`} src={imageUrl} draggable={false}
          loading="eager" decoding="async" fetchPriority="auto"
          alt={`${task.name || task.title || '影片'} 40 帧预览拼图`}
          style={{
            ...(imageSize ?? {}),
            transform: `translate3d(${pan.x}px, ${pan.y}px, 0) scale(${scale})`,
          }}
          onLoad={event => {
            setImageLoading(false);
            setNatural({ width: event.currentTarget.naturalWidth, height: event.currentTarget.naturalHeight });
          }}
          onError={() => { setImageLoading(false); setImageFailed(true); }} />
      </div>
      <div className="film-preview-toolbar" onPointerDown={event => event.stopPropagation()}
        onDoubleClick={event => event.stopPropagation()} role="toolbar" aria-label="预览缩放">
        <Button className="film-preview-tool" onClick={() => zoomBy(-1)} disabled={scale <= previewScaleMin}
          aria-label="缩小预览" title="缩小（-）">
          <ZoomOut size={16} aria-hidden />
        </Button>
        <span className="film-preview-zoom" aria-live="polite" aria-label={`预览倍率 ${previewScaleLabel(scale)}`}>
          {previewScaleLabel(scale)}
        </span>
        <Button className="film-preview-tool" onClick={() => zoomBy(1)} disabled={scale >= previewScaleMax}
          aria-label="放大预览" title="放大（+）">
          <ZoomIn size={16} aria-hidden />
        </Button>
        <span className="film-preview-toolbar-divider" aria-hidden />
        <Button className="film-preview-tool film-preview-reset" onClick={resetZoom} disabled={scale <= previewScaleMin}
          title="重置为适应（0）">
          <RotateCcw size={15} aria-hidden />重置
        </Button>
      </div>
    </div>)}
    {generateError && <p className="error-text" role="alert">{generateError}</p>}
  </section>;
}
