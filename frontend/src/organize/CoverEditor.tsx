import { useEffect, useId, useLayoutEffect, useMemo, useRef, useState } from 'react';
import type { PointerEvent as ReactPointerEvent } from 'react';
import { ImageOff, LoaderCircle, RotateCcw, RotateCw } from 'lucide-react';
import { errorMessage, post, request, taskUrl } from '../api';
import { client, refreshOverviews, useApi } from '../query';
import type { CoverCrop, CoverEditInfo, FanartCandidate } from '../types';
import { Button } from '../ui';
import { usePrivacyMode } from '../privacy';
import './cover-editor.css';

type EditorMode = 'poster' | 'fanart';
const STAGE_MAX_HEIGHT = 300;
const MIN_CROP = 0.08;
const FANART_RATIOS = [{ value: 3 / 2, label: '3:2' }, { value: 16 / 9, label: '16:9' }];

function clamp(value: number, minimum: number, maximum: number) {
  return Math.min(Math.max(value, minimum), maximum);
}

function normalizeRotation(value: number) {
  return ((value % 360) + 360) % 360;
}

function defaultCrop(width: number, height: number, ratio?: number,
                     targetMode?: 'fixed_width' | 'ratio', targetValue?: number): CoverCrop {
  if (ratio) {
    const targetWidth = Math.min(width, height * ratio);
    const targetHeight = targetWidth / ratio;
    return {
      x: (width - targetWidth) / 2 / Math.max(1, width),
      y: (height - targetHeight) / 2 / Math.max(1, height),
      width: targetWidth / Math.max(1, width),
      height: targetHeight / Math.max(1, height),
    };
  }
  let targetWidth = width;
  let targetHeight = height;
  if (targetMode === 'fixed_width') {
    targetWidth = Math.min(width, Math.max(1, Math.round(targetValue || 378)));
  } else {
    const targetRatio = Math.max(0.1, targetValue || 1.42);
    if (height / width < targetRatio) {
      targetWidth = Math.min(width, Math.max(1, Math.round(height / targetRatio)));
    } else {
      targetHeight = Math.min(height, Math.max(1, Math.round(width * targetRatio)));
    }
  }
  return {
    x: (width - targetWidth) / Math.max(1, width),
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
  const posterPath = `${taskUrl(taskId)}/cover/edit`;
  const fanartPath = `${posterPath}/fanart`;
  const [mode, setMode] = useState<EditorMode>('poster');
  const [posterSource, setPosterSource] = useState<'poster' | 'fanart'>('poster');
  const posterUrl = mode === 'poster' && posterSource === 'fanart' ? `${posterPath}?source=fanart` : posterPath;
  const actionPath = mode === 'poster' ? posterPath : fanartPath;
  const queryPath = mode === 'poster' ? posterUrl : fanartPath;
  const posterQuery = useApi<CoverEditInfo>(posterUrl);
  const fanartQuery = useApi<CoverEditInfo>(mode === 'fanart' ? fanartPath : null);
  const query = mode === 'poster' ? posterQuery : fanartQuery;
  const info = query.data;
  const [privacy] = usePrivacyMode();
  const [editing, setEditing] = useState(false);
  const [rotation, setRotation] = useState(0);
  const [crop, setCrop] = useState<CoverCrop | null>(null);
  const [ratio, setRatio] = useState(1.5);
  const [busy, setBusy] = useState<'' | 'save' | 'restore'>('');
  const [message, setMessage] = useState('');
  const [error, setError] = useState('');
  const [source, setSource] = useState<HTMLImageElement | null>(null);
  const [natural, setNatural] = useState<{ width: number; height: number } | null>(null);
  const [imageFailed, setImageFailed] = useState(false);
  const [stageWidth, setStageWidth] = useState(0);
  const [candidates, setCandidates] = useState<FanartCandidate[]>([]);
  const [candidatesBusy, setCandidatesBusy] = useState(false);
  const [candidatesError, setCandidatesError] = useState('');
  const [selectBusy, setSelectBusy] = useState('');
  const stage = useRef<HTMLDivElement | null>(null);
  const canvas = useRef<HTMLCanvasElement | null>(null);
  const resultCanvas = useRef<HTMLCanvasElement | null>(null);
  const rotatedCanvas = useRef<HTMLCanvasElement | null>(null);
  const loadToken = useRef(0);
  const drag = useRef<{ mode: 'move' | 'resize'; x: number; y: number; crop: CoverCrop } | null>(null);
  const sourceUrl = info?.urls.edit || info?.urls.cover;
  const targetRatio = ratio;

  useEffect(() => {
    setEditing(false);
    setRotation(0);
    setCrop(null);
    setCandidates([]);
    setCandidatesError('');
    setSelectBusy('');
  }, [mode, sourceUrl, posterSource]);

  useEffect(() => {
    if (mode === 'poster') {
      setRatio(info?.suggested_ratio || 1.5);
    } else if (info?.suggested_ratio) {
      setRatio(info.suggested_ratio);
    }
  }, [mode, info?.suggested_ratio]);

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
    ? defaultCrop(rotated.width, rotated.height, mode === 'poster' ? undefined : targetRatio,
        info?.target_mode, info?.target_value) : null,
    [rotated.width, rotated.height, targetRatio, mode, info?.target_mode, info?.target_value]);
  const activeCrop = crop ?? maximumCrop;
  const box = useMemo(() => fittedBox(rotated.width, rotated.height, stageWidth),
    [rotated.width, rotated.height, stageWidth]);
  const resultSize = useMemo(() => {
    const cropAspect = activeCrop && rotated.width && rotated.height
      ? (activeCrop.width * rotated.width) / Math.max(1, activeCrop.height * rotated.height)
      : 1;
    const height = mode === 'poster' ? 144 : 160;
    const width = Math.min(240, Math.max(32, Math.round(height * cropAspect)));
    return { width, height };
  }, [activeCrop, rotated.width, rotated.height, mode]);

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
      result.width = Math.round(resultSize.width * dpr);
      result.height = Math.round(resultSize.height * dpr);
      const context = result.getContext('2d');
      if (context) {
        context.setTransform(dpr, 0, 0, dpr, 0, 0);
        context.drawImage(rotatedImage,
          activeCrop.x * rotatedImage.width, activeCrop.y * rotatedImage.height,
          activeCrop.width * rotatedImage.width, activeCrop.height * rotatedImage.height,
          0, 0, resultSize.width, resultSize.height);
      }
    }
  }, [editing, source, rotation, activeCrop, box.width, box.height, resultSize.width, resultSize.height]);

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

  function changeRatio(value: number) {
    setEditing(true);
    setRatio(value);
    setCrop(null);
    setError('');
    setMessage('');
  }

  function startDrag(event: ReactPointerEvent<HTMLElement>, kind: 'move' | 'resize') {
    if (!activeCrop || !box.width || !box.height) return;
    event.preventDefault();
    event.stopPropagation();
    event.currentTarget.setPointerCapture?.(event.pointerId);
    drag.current = { mode: kind, x: event.clientX, y: event.clientY, crop: activeCrop };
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
    if (mode === 'poster') {
      const width = clamp(current.crop.width + dx, MIN_CROP, 1 - current.crop.x);
      const height = clamp(current.crop.height + dy, MIN_CROP, 1 - current.crop.y);
      setCrop({ x: current.crop.x, y: current.crop.y, width, height });
      return;
    }
    const aspect = rotated.width / rotated.height;
    const maximumWidth = Math.min(1 - current.crop.x, (1 - current.crop.y) * targetRatio / aspect);
    const width = clamp(current.crop.width + dx, Math.min(MIN_CROP, maximumWidth), maximumWidth);
    setCrop({ x: current.crop.x, y: current.crop.y, width, height: width * aspect / targetRatio });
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
    void client.invalidateQueries({ queryKey: [taskUrl(taskId)], exact: true });
    if (filmId && filmId !== taskId) void client.invalidateQueries({ queryKey: [taskUrl(filmId)], exact: true });
    // Only the overview list reports the new cover; the visible task records
    // list and the 1-item probe are not reloaded by a cover edit.
    void refreshOverviews();
  }

  async function save() {
    if (!activeCrop || busy) return;
    setBusy('save');
    setError('');
    setMessage('');
    try {
      const body = mode === 'fanart'
        ? { rotation, crop: activeCrop, ratio }
        : { rotation, crop: activeCrop, source: posterSource };
      const updated = await post<CoverEditInfo & { ok: boolean }>(`${actionPath}/save`, body);
      client.setQueryData([queryPath], updated);
      setEditing(false);
      setRotation(0);
      setCrop(null);
      if (mode === 'poster' && posterSource === 'fanart') {
        setPosterSource('poster');
        void client.invalidateQueries({ queryKey: [posterPath] });
      }
      setMessage(mode === 'fanart'
        ? `已保存为新的横版主图：${updated.width} × ${updated.height}，已开启人工保护。`
        : posterSource === 'fanart'
          ? `已从横版主图生成新封面：${updated.width} × ${updated.height}，已开启人工保护。`
          : `已保存为新封面：${updated.width} × ${updated.height}，已开启人工保护。`);
      refreshRecords(updated.film_id);
    } catch (reason) {
      setError(errorMessage(reason));
    } finally {
      setBusy('');
    }
  }

  async function restore() {
    if (busy) return;
    const label = mode === 'fanart' ? '横版主图' : '封面';
    if (!window.confirm(`恢复原图会替换当前${label}并清除人工保护标记，继续吗？`)) return;
    setBusy('restore');
    setError('');
    setMessage('');
    try {
      const updated = await post<CoverEditInfo & { ok: boolean }>(`${actionPath}/restore`);
      client.setQueryData([queryPath], updated);
      setEditing(false);
      setRotation(0);
      setCrop(null);
      setCandidates([]);
      if (mode === 'poster') {
        setPosterSource('poster');
        void client.invalidateQueries({ queryKey: [posterPath] });
      }
      setMessage(`已恢复原图，人工保护标记已清除。`);
      refreshRecords(updated.film_id);
    } catch (reason) {
      setError(errorMessage(reason));
    } finally {
      setBusy('');
    }
  }

  async function loadCandidates() {
    setCandidatesBusy(true);
    setCandidatesError('');
    try {
      const result = await request<{ items: FanartCandidate[] }>(`${actionPath}/candidates`);
      setCandidates(result.items || []);
      if (!(result.items || []).length) setCandidatesError('任务没有可安全获取的候选横版来源。');
    } catch (reason) {
      setCandidatesError(errorMessage(reason));
    } finally {
      setCandidatesBusy(false);
    }
  }

  async function selectCandidate(candidate: FanartCandidate) {
    if (!candidate.token || selectBusy) return;
    setSelectBusy(candidate.token);
    setCandidatesError('');
    setError('');
    try {
      const updated = await post<CoverEditInfo>(`${actionPath}/select`, { token: candidate.token });
      client.setQueryData([queryPath], updated);
      setEditing(false);
      setRotation(0);
      setCrop(null);
      setMessage(`已选择候选来源 ${candidate.width} × ${candidate.height}，保存后生效。`);
      setCandidates([]);
    } catch (reason) {
      setCandidatesError(errorMessage(reason));
    } finally {
      setSelectBusy('');
    }
  }

  async function deselectCandidate() {
    if (selectBusy) return;
    setSelectBusy('deselect');
    setError('');
    try {
      const updated = await post<CoverEditInfo>(`${actionPath}/deselect`);
      client.setQueryData([queryPath], updated);
      setEditing(false);
      setRotation(0);
      setCrop(null);
      setMessage('已返回当前横版主图。');
    } catch (reason) {
      setError(errorMessage(reason));
    } finally {
      setSelectBusy('');
    }
  }

  function cancel() {
    setEditing(false);
    resetDraft();
  }

  const title = mode === 'poster'
    ? (posterSource === 'fanart' ? '从横版主图裁剪海报' : '封面调整')
    : '横版主图调整';
  const tabs = <div className="cover-edit-tabs" role="tablist" aria-label="图片类型">
    <button type="button" role="tab" aria-selected={mode === 'poster'} onClick={() => setMode('poster')}>海报</button>
    <button type="button" role="tab" aria-selected={mode === 'fanart'} onClick={() => setMode('fanart')}>横版主图</button>
  </div>;
  const posterSources = mode === 'poster' ? <div className="cover-edit-source-switch" role="group" aria-label="海报编辑来源">
    <button type="button" aria-pressed={posterSource === 'poster'} onClick={() => { setPosterSource('poster'); setMessage(''); }}>
      当前海报</button>
    <button type="button" aria-pressed={posterSource === 'fanart'}
      disabled={!info?.fanart_available}
      title={info?.fanart_available ? '使用横版主图作为裁剪来源' : '当前没有可用的横版主图'}
      onClick={() => { setPosterSource('fanart'); setMessage(''); }}>
      横版主图</button>
  </div> : null;

  if (query.isLoading) {
    return <section className="panel cover-edit" aria-labelledby={headingId}>
      <div className="section-heading"><h2 id={headingId}>{title}</h2></div>
      {tabs}
      <p role="status" className="cover-edit-loading"><LoaderCircle size={15} aria-hidden />正在读取图片信息…</p>
    </section>;
  }
  if (query.isError || !info) {
    return <section className="panel cover-edit" aria-labelledby={headingId}>
      <div className="section-heading"><h2 id={headingId}>{title}</h2></div>
      {tabs}
      <p className="error-text" role="alert">图片信息读取失败：{query.isError ? errorMessage(query.error) : '未返回数据'}</p>
      <Button onClick={() => void query.refetch()}>重新读取</Button>
    </section>;
  }

  const dimensions = info.width && info.height ? `${info.width} × ${info.height}` : '尺寸未知';
  const ratioLabel = info.width && info.height ? (info.width / info.height).toFixed(2) : '';
  const originalDimensions = info.original_width && info.original_height
    ? `${info.original_width} × ${info.original_height}` : '';
  const cropPercent = activeCrop && maximumCrop
    ? Math.round(clamp(activeCrop.width / Math.max(0.0001, maximumCrop.width), 0, 1) * 100) : 100;
  const currentClass = `cover-edit-current${mode === 'fanart' || posterSource === 'fanart' ? ' is-wide' : ''}`;
  const manual = mode === 'fanart' ? info.manual_fanart : info.manual_cover;
  const label = mode === 'fanart' ? '横版主图' : '封面';

  return <section className="panel cover-edit" aria-labelledby={headingId} data-cover-editable={info.editable ? 'true' : 'false'} data-cover-kind={mode}>
    <div className="section-heading"><h2 id={headingId}>{title}</h2>
      {mode === 'fanart' && info.nonstandard && <span className="chip warning">非标准</span>}
      <span className={`chip${info.manual ? ' warning' : ''}`}>{info.manual ? `人工${label}` : info.source === 'media' ? '媒体库' : `自动${label}`}</span>
    </div>
    {tabs}
    {posterSources}
    {mode === 'poster' && posterSource === 'fanart' && <p className="cover-edit-hint cover-edit-source-note">
      当前显示横版主图 {dimensions}。拖动裁剪框选择要保留的区域，保存后写入实际裁剪尺寸的海报并开启人工保护；横版主图本身不会改变。
    </p>}
    <div className="cover-edit-meta" role="status">
      <span>{dimensions}{ratioLabel && ` · 比例 ${ratioLabel}`}</span>
      <span>{info.source_label || (info.source === 'media' ? '媒体服务器' : '本地文件')}</span>
      {info.backup && originalDimensions && <span>原图 {originalDimensions}</span>}
    </div>
    {info.warning && <p className="notice cover-edit-warning" role="status">{info.warning}</p>}
    {info.backup_missing && <p className="notice cover-edit-warning" role="status">
      原图备份已丢失。保存时会用当前海报重建备份，恢复原图将回到当前海报。
    </p>}
    {mode === 'fanart' && info.selected && <p className="notice" role="status">
      正在使用候选来源 {info.selected.width} × {info.selected.height}（比例 {info.selected.ratio?.toFixed(2)}），保存后生效。
      <Button onClick={() => void deselectCandidate()} disabled={selectBusy !== ''}>返回当前横版主图</Button>
    </p>}
    {error && <p className="error-text" role="alert">{error}</p>}
    {message && <p className="notice" role="status">{message}</p>}

    {!info.editable ? <div className="cover-edit-blocked">
      {info.width > 0 && <div className={currentClass}>
        <img src={info.urls.thumbnail} alt={`当前${label}`} />
      </div>}
      <p>{info.reason || `当前任务${label}不可调整。`}</p>
      {info.source === 'media' && <p className="cover-edit-hint">可执行方案：在媒体服务器中为影片上传{label}，或使用有写权限的本地刮削记录调整。</p>}
    </div> : editing ? <>
      <div className="cover-edit-stage" ref={stage}>
        {source && box.width > 0
          ? <div className="cover-edit-canvas-wrap" style={{ width: box.width, height: box.height }}>
            <canvas ref={canvas} className="cover-edit-canvas" style={{ width: box.width, height: box.height }}
              aria-label={`旋转后的${label}预览与裁剪区域`} />
            {activeCrop && <div className="cover-crop-frame" role="application"
              aria-label={`${mode === 'poster' ? '自由' : `固定 ${FANART_RATIOS.find(item => Math.abs(item.value - ratio) < 0.01)?.label || '3:2'}`}裁剪框：拖动移动，右下角手柄缩放`}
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
            {imageFailed ? <><ImageOff size={20} aria-hidden />{label}图片读取失败，请刷新或恢复原图。</>
              : <><LoaderCircle size={18} aria-hidden />正在加载{label}预览…</>}
          </div>}
      </div>
      {mode === 'fanart' && <div className="cover-edit-ratios" role="group" aria-label="横版裁剪比例">
        {FANART_RATIOS.map(item => <Button key={item.label} className={Math.abs(ratio - item.value) < 0.01 ? 'primary' : ''}
          onClick={() => changeRatio(item.value)} disabled={busy !== ''}>{item.label}</Button>)}
      </div>}
      <label className="cover-edit-range">裁剪范围
        <input type="range" min={20} max={100} step={1} value={cropPercent}
          onChange={event => sizeCrop(Number(event.target.value))}
          aria-label="调整裁剪框大小" />
        <span>{cropPercent}%</span>
      </label>
      <div className="cover-edit-preview-row">
        <div className="cover-edit-result">
          <span>最终效果</span>
          <canvas ref={resultCanvas} style={{ width: resultSize.width, height: resultSize.height }}
            aria-label="裁剪后的最终效果预览" />
        </div>
        <p className="cover-edit-hint">拖动裁剪框移动，拖右下角手柄或使用滑杆缩放；
          {mode === 'poster' ? '宽高可自由调整，保存实际裁剪尺寸。' : `比例固定 ${FANART_RATIOS.find(item => Math.abs(item.value - ratio) < 0.01)?.label || '3:2'}。`}
          保存不会放大原图像素。
          {privacy && ' 隐私模式已开启，预览按现有规则模糊，保存不受影响。'}
        </p>
      </div>
      <div className="cover-edit-actions">
        <Button onClick={() => rotateBy(-90)} disabled={busy !== ''}><RotateCcw size={14} aria-hidden />左旋 90°</Button>
        <Button onClick={() => rotateBy(90)} disabled={busy !== ''}><RotateCw size={14} aria-hidden />右旋 90°</Button>
        <Button onClick={resetDirection} disabled={busy !== ''}>重置方向</Button>
      </div>
      <div className="cover-edit-actions">
        <Button className="primary" onClick={() => void save()} disabled={busy !== '' || !activeCrop}>
          {busy === 'save' ? '正在保存…' : mode === 'fanart' ? '保存为横版主图' : '保存为新封面'}</Button>
        <Button onClick={cancel} disabled={busy !== ''}>取消</Button>
        <Button onClick={() => void restore()} disabled={busy !== '' || !info.backup}>恢复原图</Button>
      </div>
    </> : <>
      <div className={currentClass}>
        {info.width > 0 ? <img src={info.urls.thumbnail} alt={`当前${label}`} />
          : <div className="cover-edit-image-state"><ImageOff size={20} aria-hidden />暂无{label}</div>}
      </div>
      <div className="cover-edit-actions">
        <Button onClick={() => rotateBy(-90)}><RotateCcw size={14} aria-hidden />左旋 90°</Button>
        <Button onClick={() => rotateBy(90)}><RotateCw size={14} aria-hidden />右旋 90°</Button>
        <Button onClick={resetDirection}>重置方向</Button>
        <Button className="primary" onClick={() => setEditing(true)}>调整{label}</Button>
      </div>
      {info.backup && <div className="cover-edit-actions">
        <Button onClick={() => void restore()} disabled={busy !== ''}>
          {busy === 'restore' ? '正在恢复…' : '恢复原图'}</Button>
      </div>}
      {mode === 'fanart' && <div className="cover-edit-candidates">
        <div className="section-heading"><h3>候选来源</h3>
          <Button onClick={() => void loadCandidates()} disabled={candidatesBusy}>{candidatesBusy ? '正在获取…' : '获取候选来源'}</Button>
        </div>
        {candidatesError && <p className="error-text" role="alert">{candidatesError}</p>}
        {!!candidates.length && <ul className="cover-candidate-list">{candidates.map(candidate => <li key={candidate.token || candidate.url}
          className={candidate.recommended ? 'is-recommended' : undefined}>
          <div><strong>{candidate.width && candidate.height ? `${candidate.width} × ${candidate.height}` : '无法读取'}</strong>
            <span>{candidate.ratio ? `比例 ${candidate.ratio.toFixed(2)}` : candidate.kind}
              {candidate.recommended ? ' · 推荐' : ''}{candidate.insufficient ? ' · 尺寸不足' : candidate.nonstandard ? ' · 非标准' : ''}</span></div>
          <small title={candidate.url}>{candidate.url}</small>
          {candidate.reason && <span className="cover-candidate-reason">{candidate.reason}</span>}
          <Button disabled={!candidate.token || selectBusy !== ''}
            onClick={() => void selectCandidate(candidate)}>
            {selectBusy === candidate.token ? '正在选择…' : '使用此图'}</Button>
        </li>)}</ul>}
      </div>}
    </>}
    {!info.editable && info.manual && <p className="cover-edit-hint">此{label}已有人工调整标记；恢复原图需先获得该影片目录的写权限。</p>}
    {manual && <p className="cover-edit-hint">人工标记时间：{manual.edited_at || '未记录'}{manual.backup ? ` · 原图备份 ${manual.backup}` : ''}</p>}
  </section>;
}
