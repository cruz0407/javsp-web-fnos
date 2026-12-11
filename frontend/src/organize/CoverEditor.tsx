import { useEffect, useId, useLayoutEffect, useMemo, useRef, useState } from 'react';
import type { PointerEvent as ReactPointerEvent } from 'react';
import { ImageOff, LoaderCircle, RotateCcw, RotateCw } from 'lucide-react';
import { errorMessage, post, taskUrl } from '../api';
import { client, useApi } from '../query';
import type { CoverCrop, CoverEditInfo } from '../types';
import { Button } from '../ui';
import { usePrivacyMode } from '../privacy';
import './cover-editor.css';

const STAGE_MAX_HEIGHT = 300;
const RESULT_WIDTH = 96;
const RESULT_HEIGHT = 144;
const MIN_CROP = 0.08;

function clamp(value: number, minimum: number, maximum: number) {
  return Math.min(Math.max(value, minimum), maximum);
}

function normalizeRotation(value: number) {
  return ((value % 360) + 360) % 360;
}

function defaultCrop(width: number, height: number): CoverCrop {
  const targetWidth = Math.min(width, height * 2 / 3);
  const targetHeight = targetWidth * 3 / 2;
  return {
    x: (width - targetWidth) / 2 / Math.max(1, width),
    y: (height - targetHeight) / 2 / Math.max(1, height),
    width: targetWidth / Math.max(1, width),
    height: targetHeight / Math.max(1, height),
  };
}

function fittedBox(width: number, height: number, stageWidth: number) {
  if (!width || !height) return { width: 0, height: 0 };
  const availableWidth = Math.max(140, stageWidth || 320);
  const scale = Math.min(1, availableWidth / width, STAGE_MAX_HEIGHT / height);
  return { width: Math.round(width * scale), height: Math.round(height * scale) };
}

function drawRotated(source: HTMLImageElement, rotation: number) {
  const width = source.naturalWidth;
  const height = source.naturalHeight;
  const swapped = rotation % 180 !== 0;
  const canvas = document.createElement('canvas');
  canvas.width = swapped ? height : width;
  canvas.height = swapped ? width : height;
  const context = canvas.getContext('2d');
  if (!context) return canvas;
  context.save();
  if (rotation === 90) {
    context.translate(canvas.width, 0);
    context.rotate(Math.PI / 2);
  } else if (rotation === 180) {
    context.translate(canvas.width, canvas.height);
    context.rotate(Math.PI);
  } else if (rotation === 270) {
    context.translate(0, canvas.height);
    context.rotate(-Math.PI / 2);
  }
  context.drawImage(source, 0, 0);
  context.restore();
  return canvas;
}

export function CoverEditor({ taskId }: { taskId: string }) {
  const headingId = useId();
  const path = `${taskUrl(taskId)}/cover/edit`;
  const query = useApi<CoverEditInfo>(path);
  const info = query.data;
  const [privacy] = usePrivacyMode();
  const [editing, setEditing] = useState(false);
  const [rotation, setRotation] = useState(0);
  const [crop, setCrop] = useState<CoverCrop | null>(null);
  const [busy, setBusy] = useState<'' | 'save' | 'restore'>('');
  const [message, setMessage] = useState('');
  const [error, setError] = useState('');
  const [source, setSource] = useState<HTMLImageElement | null>(null);
  const [natural, setNatural] = useState<{ width: number; height: number } | null>(null);
  const [imageFailed, setImageFailed] = useState(false);
  const [stageWidth, setStageWidth] = useState(0);
  const stage = useRef<HTMLDivElement | null>(null);
  const canvas = useRef<HTMLCanvasElement | null>(null);
  const resultCanvas = useRef<HTMLCanvasElement | null>(null);
  const rotatedCanvas = useRef<HTMLCanvasElement | null>(null);
  const loadToken = useRef(0);
  const drag = useRef<{ mode: 'move' | 'resize'; x: number; y: number; crop: CoverCrop } | null>(null);
  const sourceUrl = info?.urls.cover;

  useEffect(() => {
    setEditing(false);
    setRotation(0);
    setCrop(null);
  }, [sourceUrl]);

  useEffect(() => {
    if (!sourceUrl) {
      setSource(null);
      setNatural(null);
      return;
    }
    const token = ++loadToken.current;
    const image = new Image();
    image.decoding = 'async';
    setImageFailed(false);
    image.onload = () => {
      if (token !== loadToken.current) return;
      setSource(image);
      setNatural({ width: image.naturalWidth, height: image.naturalHeight });
      setCrop(null);
    };
    image.onerror = () => {
      if (token !== loadToken.current) return;
      setSource(null);
      setNatural(null);
      setImageFailed(true);
    };
    image.src = sourceUrl;
    return () => {
      image.onload = null;
      image.onerror = null;
    };
  }, [sourceUrl]);

  useEffect(() => {
    const element = stage.current;
    if (!element || !editing) return;
    const measure = () => setStageWidth(element.clientWidth || 0);
    measure();
    if (typeof ResizeObserver === 'undefined') return;
    const observer = new ResizeObserver(measure);
    observer.observe(element);
    return () => observer.disconnect();
  }, [editing, sourceUrl]);

  const rotated = useMemo(() => natural
    ? (rotation % 180 === 0 ? natural : { width: natural.height, height: natural.width })
    : { width: 0, height: 0 }, [natural, rotation]);
  const maximumCrop = useMemo(() => rotated.width && rotated.height
    ? defaultCrop(rotated.width, rotated.height) : null, [rotated.width, rotated.height]);
  const activeCrop = crop ?? maximumCrop;
  const box = useMemo(() => fittedBox(rotated.width, rotated.height, stageWidth),
    [rotated.width, rotated.height, stageWidth]);

  useLayoutEffect(() => {
    if (!editing || !source || !rotated.width || !rotated.height || !box.width || !box.height) return;
    const rotatedImage = drawRotated(source, rotation);
    rotatedCanvas.current = rotatedImage;
    const target = canvas.current;
    if (target) {
      const dpr = window.devicePixelRatio || 1;
      target.width = Math.round(box.width * dpr);
      target.height = Math.round(box.height * dpr);
      const context = target.getContext('2d');
      if (context) {
        context.setTransform(dpr, 0, 0, dpr, 0, 0);
        context.drawImage(rotatedImage, 0, 0, box.width, box.height);
      }
    }
    const result = resultCanvas.current;
    if (result && activeCrop) {
      const dpr = window.devicePixelRatio || 1;
      result.width = Math.round(RESULT_WIDTH * dpr);
      result.height = Math.round(RESULT_HEIGHT * dpr);
      const context = result.getContext('2d');
      if (context) {
        context.setTransform(dpr, 0, 0, dpr, 0, 0);
        context.drawImage(rotatedImage,
          activeCrop.x * rotatedImage.width, activeCrop.y * rotatedImage.height,
          activeCrop.width * rotatedImage.width, activeCrop.height * rotatedImage.height,
          0, 0, RESULT_WIDTH, RESULT_HEIGHT);
      }
    }
  }, [editing, source, rotation, activeCrop, box.width, box.height]);

  function resetDraft() {
    setRotation(0);
    setCrop(null);
    setError('');
    setMessage('');
  }

  function rotateBy(degrees: number) {
    setEditing(true);
    setRotation(value => normalizeRotation(value + degrees));
    setCrop(null);
    setError('');
    setMessage('');
  }

  function resetDirection() {
    setEditing(true);
    setRotation(0);
    setCrop(null);
    setError('');
    setMessage('');
  }

  function startDrag(event: ReactPointerEvent<HTMLElement>, mode: 'move' | 'resize') {
    if (!activeCrop || !box.width || !box.height) return;
    event.preventDefault();
    event.stopPropagation();
    event.currentTarget.setPointerCapture?.(event.pointerId);
    drag.current = { mode, x: event.clientX, y: event.clientY, crop: activeCrop };
  }

  function moveDrag(event: ReactPointerEvent<HTMLElement>) {
    const current = drag.current;
    if (!current || !box.width || !box.height || !rotated.width || !rotated.height) return;
    const dx = (event.clientX - current.x) / box.width;
    const dy = (event.clientY - current.y) / box.height;
    if (current.mode === 'move') {
      setCrop({
        ...current.crop,
        x: clamp(current.crop.x + dx, 0, 1 - current.crop.width),
        y: clamp(current.crop.y + dy, 0, 1 - current.crop.height),
      });
      return;
    }
    const aspect = rotated.width / rotated.height;
    const maximumWidth = Math.min(1 - current.crop.x, (1 - current.crop.y) / (aspect * 1.5));
    const width = clamp(current.crop.width + dx, Math.min(MIN_CROP, maximumWidth), maximumWidth);
    setCrop({ x: current.crop.x, y: current.crop.y, width, height: width * aspect * 1.5 });
  }

  function endDrag(event: ReactPointerEvent<HTMLElement>) {
    drag.current = null;
    try { event.currentTarget.releasePointerCapture(event.pointerId); } catch { /* already released */ }
  }

  function sizeCrop(percent: number) {
    if (!maximumCrop || !activeCrop) return;
    const scale = clamp(percent, 20, 100) / 100;
    const width = maximumCrop.width * scale;
    const height = maximumCrop.height * scale;
    const centreX = activeCrop.x + activeCrop.width / 2;
    const centreY = activeCrop.y + activeCrop.height / 2;
    setCrop({
      x: clamp(centreX - width / 2, 0, 1 - width),
      y: clamp(centreY - height / 2, 0, 1 - height),
      width,
      height,
    });
  }

  function refreshRecords(filmId?: string) {
    void client.invalidateQueries({ queryKey: [taskUrl(taskId)] });
    if (filmId) void client.invalidateQueries({ queryKey: [taskUrl(filmId)] });
    void client.invalidateQueries({
      predicate: value => typeof value.queryKey[0] === 'string' && /^\/api\/tasks\?/.test(value.queryKey[0]),
    });
  }

  async function save() {
    if (!activeCrop || busy) return;
    setBusy('save');
    setError('');
    setMessage('');
    try {
      const updated = await post<CoverEditInfo & { ok: boolean }>(`${path}/save`, { rotation, crop: activeCrop });
      client.setQueryData([path], updated);
      setEditing(false);
      setRotation(0);
      setCrop(null);
      setMessage(`已保存为新封面：${updated.width} × ${updated.height}，已开启人工保护。`);
      refreshRecords(updated.film_id);
    } catch (reason) {
      setError(errorMessage(reason));
    } finally {
      setBusy('');
    }
  }

  async function restore() {
    if (busy) return;
    if (!window.confirm('恢复原图会替换当前封面并清除人工保护标记，继续吗？')) return;
    setBusy('restore');
    setError('');
    setMessage('');
    try {
      const updated = await post<CoverEditInfo & { ok: boolean }>(`${path}/restore`);
      client.setQueryData([path], updated);
      setEditing(false);
      setRotation(0);
      setCrop(null);
      setMessage('已恢复原图，人工保护标记已清除。');
      refreshRecords(updated.film_id);
    } catch (reason) {
      setError(errorMessage(reason));
    } finally {
      setBusy('');
    }
  }

  function cancel() {
    setEditing(false);
    resetDraft();
  }

  if (query.isLoading) {
    return <section className="panel cover-edit" aria-labelledby={headingId}>
      <div className="section-heading"><h2 id={headingId}>封面调整</h2></div>
      <p role="status" className="cover-edit-loading"><LoaderCircle size={15} aria-hidden />正在读取封面信息…</p>
    </section>;
  }
  if (query.isError || !info) {
    return <section className="panel cover-edit" aria-labelledby={headingId}>
      <div className="section-heading"><h2 id={headingId}>封面调整</h2></div>
      <p className="error-text" role="alert">封面信息读取失败：{query.isError ? errorMessage(query.error) : '未返回数据'}</p>
      <Button onClick={() => void query.refetch()}>重新读取</Button>
    </section>;
  }

  const dimensions = info.width && info.height ? `${info.width} × ${info.height}` : '尺寸未知';
  const originalDimensions = info.original_width && info.original_height
    ? `${info.original_width} × ${info.original_height}` : '';
  const cropPercent = activeCrop && maximumCrop
    ? Math.round(clamp(activeCrop.width / Math.max(0.0001, maximumCrop.width), 0, 1) * 100) : 100;

  return <section className="panel cover-edit" aria-labelledby={headingId} data-cover-editable={info.editable ? 'true' : 'false'}>
    <div className="section-heading"><h2 id={headingId}>封面调整</h2>
      <span className={`chip${info.manual ? ' warning' : ''}`}>{info.manual ? '人工封面' : info.source === 'media' ? '媒体库' : '自动封面'}</span>
    </div>
    <div className="cover-edit-meta" role="status">
      <span>{dimensions}</span>
      <span>{info.source_label || (info.source === 'media' ? '媒体服务器' : '本地文件')}</span>
      {info.backup && originalDimensions && <span>原图 {originalDimensions}</span>}
    </div>
    {error && <p className="error-text" role="alert">{error}</p>}
    {message && <p className="notice" role="status">{message}</p>}

    {!info.editable ? <div className="cover-edit-blocked">
      {info.width > 0 && <div className="cover-edit-current">
        <img src={info.urls.thumbnail} alt="当前封面" />
      </div>}
      <p>{info.reason || '当前任务封面不可调整。'}</p>
      {info.source === 'media' && <p className="cover-edit-hint">可执行方案：在媒体服务器中为影片上传海报，或使用有写权限的本地刮削记录调整封面。</p>}
    </div> : editing ? <>
      <div className="cover-edit-stage" ref={stage}>
        {source && box.width > 0
          ? <div className="cover-edit-canvas-wrap" style={{ width: box.width, height: box.height }}>
            <canvas ref={canvas} className="cover-edit-canvas" style={{ width: box.width, height: box.height }}
              aria-label="旋转后的封面预览与裁剪区域" />
            {activeCrop && <div className="cover-crop-frame" role="application"
              aria-label="固定 2:3 裁剪框：拖动移动，右下角手柄缩放"
              style={{
                left: `${activeCrop.x * 100}%`, top: `${activeCrop.y * 100}%`,
                width: `${activeCrop.width * 100}%`, height: `${activeCrop.height * 100}%`,
              }}
              onPointerDown={event => startDrag(event, 'move')}
              onPointerMove={moveDrag}
              onPointerUp={endDrag}
              onPointerCancel={endDrag}>
              <span className="cover-crop-handle" aria-hidden
                onPointerDown={event => startDrag(event, 'resize')}
                onPointerMove={moveDrag}
                onPointerUp={endDrag}
                onPointerCancel={endDrag} />
            </div>}
          </div>
          : <div className="cover-edit-image-state" role="status">
            {imageFailed ? <><ImageOff size={20} aria-hidden />封面图片读取失败，请刷新或恢复原图。</>
              : <><LoaderCircle size={18} aria-hidden />正在加载封面预览…</>}
          </div>}
      </div>
      <label className="cover-edit-range">裁剪范围
        <input type="range" min={20} max={100} step={1} value={cropPercent}
          onChange={event => sizeCrop(Number(event.target.value))}
          aria-label="调整裁剪框大小" />
        <span>{cropPercent}%</span>
      </label>
      <div className="cover-edit-preview-row">
        <div className="cover-edit-result">
          <span>最终效果</span>
          <canvas ref={resultCanvas} style={{ width: RESULT_WIDTH, height: RESULT_HEIGHT }} aria-label="裁剪后的最终效果预览" />
        </div>
        <p className="cover-edit-hint">拖动裁剪框移动，拖右下角手柄或使用滑杆缩放；比例固定 2:3。
          {privacy && ' 隐私模式已开启，预览按现有规则模糊，保存不受影响。'}</p>
      </div>
      <div className="cover-edit-actions">
        <Button onClick={() => rotateBy(-90)} disabled={busy !== ''}><RotateCcw size={14} aria-hidden />左旋 90°</Button>
        <Button onClick={() => rotateBy(90)} disabled={busy !== ''}><RotateCw size={14} aria-hidden />右旋 90°</Button>
        <Button onClick={resetDirection} disabled={busy !== ''}>重置方向</Button>
      </div>
      <div className="cover-edit-actions">
        <Button className="primary" onClick={() => void save()} disabled={busy !== '' || !activeCrop}>
          {busy === 'save' ? '正在保存…' : '保存为新封面'}</Button>
        <Button onClick={cancel} disabled={busy !== ''}>取消</Button>
        <Button onClick={() => void restore()} disabled={busy !== '' || !info.backup}>恢复原图</Button>
      </div>
    </> : <>
      <div className="cover-edit-current">
        {info.width > 0 ? <img src={info.urls.thumbnail} alt="当前封面" />
          : <div className="cover-edit-image-state"><ImageOff size={20} aria-hidden />暂无封面</div>}
      </div>
      <div className="cover-edit-actions">
        <Button onClick={() => rotateBy(-90)}><RotateCcw size={14} aria-hidden />左旋 90°</Button>
        <Button onClick={() => rotateBy(90)}><RotateCw size={14} aria-hidden />右旋 90°</Button>
        <Button onClick={resetDirection}>重置方向</Button>
        <Button className="primary" onClick={() => setEditing(true)}>调整封面</Button>
      </div>
      {info.backup && <div className="cover-edit-actions">
        <Button onClick={() => void restore()} disabled={busy !== ''}>
          {busy === 'restore' ? '正在恢复…' : '恢复原图'}</Button>
      </div>}
    </>}
    {!info.editable && info.manual && <p className="cover-edit-hint">此封面已有人工调整标记；恢复原图需先获得该影片目录的写权限。</p>}
  </section>;
}
