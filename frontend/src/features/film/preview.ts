/** Shared preview states and fit-container geometry for `/api/tasks/{id}/preview`. */

export const previewFrameCount = 40;
/** Collage tile geometry mirroring local_preview.COLLAGE_* (320x180 tiles under
 * a 132px header). The backend lays the sheet out from columns x frames, so the
 * frontend can reserve the exact sheet box before the bitmap arrives. */
export const previewSheetColumns = 4;
export const previewTileWidth = 320;
export const previewTileHeight = 180;
export const previewHeaderHeight = 132;
/** Relative zoom: 1 is "fit container", never the bitmap's raw pixel size. */
export const previewScaleMin = 1;
export const previewScaleMax = 4;
const previewScales = [1, 1.25, 1.5, 2, 2.5, 3, 4] as const;

export type PreviewPhase = 'missing' | 'running' | 'ready' | 'failed';
export type PreviewSize = { width: number; height: number };
export type PreviewPoint = { x: number; y: number };
export type PreviewStatus = {
  status?: string | null;
  frames_done?: number | null;
  frames_total?: number | null;
  columns?: number | null;
  error?: string | null;
  stage?: string | null;
};

const phases: Record<string, PreviewPhase> = {
  ready: 'ready', done: 'ready', completed: 'ready', succeeded: 'ready',
  queued: 'running', pending: 'running', running: 'running', generating: 'running', processing: 'running',
  failed: 'failed', error: 'failed',
};

export function previewPhase(status?: string | null): PreviewPhase {
  return phases[(status ?? '').trim().toLowerCase()] ?? 'missing';
}

export function previewFrameValue(value?: number | null): number {
  if (typeof value !== 'number' || !Number.isFinite(value)) return 0;
  return Math.max(0, Math.trunc(value));
}

/** Sheet size the backend renders for these status fields (collage_size
 * parity). Used only as the layout box before onLoad reports the real
 * naturalWidth/naturalHeight, so the image never sits at 0x0 waiting for a
 * load event that must fit a zero-size box to fire. */
export function previewSheetSize(columns?: number | null, frames?: number | null): PreviewSize {
  const rawColumns = Number.isFinite(Number(columns)) ? Math.trunc(Number(columns)) : 0;
  const rawFrames = Number.isFinite(Number(frames)) ? Math.trunc(Number(frames)) : 0;
  const cols = Math.min(previewFrameCount, Math.max(1, rawColumns || previewSheetColumns));
  const count = Math.min(previewFrameCount, Math.max(1, rawFrames || previewFrameCount));
  const rows = Math.ceil(count / cols);
  return {
    width: cols * previewTileWidth,
    height: previewHeaderHeight + rows * previewTileHeight,
  };
}

/** Status text for a running preview; empty whenever no frame polling is running. */
export function previewProgress(status: PreviewStatus): string {
  if (previewPhase(status.status) !== 'running') return '';
  const done = previewFrameValue(status.frames_done);
  const total = previewFrameValue(status.frames_total) || previewFrameCount;
  if (!done) {
    return (status.status ?? '').toLowerCase() === 'queued'
      ? '正在排队生成预览…' : `正在生成 ${total} 帧拼图…`;
  }
  return `抽帧中 ${Math.min(done, total)} / ${total}`;
}

const clampScale = (value: number) => Math.min(previewScaleMax, Math.max(previewScaleMin, value));

/** Scale that contains the whole sheet: both axes fit, smaller images may upscale. */
export function previewFitScale(stage: PreviewSize, natural: PreviewSize): number {
  if (!(stage.width > 0) || !(stage.height > 0) || !(natural.width > 0) || !(natural.height > 0)) return 0;
  return Math.min(stage.width / natural.width, stage.height / natural.height);
}

/** Keyboard/button zoom keeps the published levels instead of drifting by floating factors. */
export function previewScaleStep(scale: number, direction: -1 | 1): number {
  const value = clampScale(Number.isFinite(scale) ? scale : previewScaleMin);
  if (direction > 0) return previewScales.find(step => step > value + 0.001) ?? previewScaleMax;
  return [...previewScales].reverse().find(step => step < value - 0.001) ?? previewScaleMin;
}

/** 100% always means fit-container, so it is shown as 适应 rather than a fake pixel size. */
export function previewScaleLabel(scale: number): string {
  if (!(scale > previewScaleMin + 0.001)) return '适应';
  return `${Math.round(scale * 100)}%`;
}

export function previewWheelScale(scale: number, deltaY: number): number {
  const value = clampScale(Number.isFinite(scale) ? scale : previewScaleMin);
  if (!Number.isFinite(deltaY) || deltaY === 0) return value;
  return clampScale(Math.round(value * Math.exp(-deltaY * 0.0015) * 100) / 100);
}

/** Only the overflowing half of the contained render box is pannable. */
export function previewPanLimit(scale: number, stage: PreviewSize, natural: PreviewSize): PreviewPoint {
  const fit = previewFitScale(stage, natural);
  if (!fit) return { x: 0, y: 0 };
  const current = clampScale(Number.isFinite(scale) ? scale : previewScaleMin);
  return {
    x: Math.max(0, (natural.width * fit * current - stage.width) / 2),
    y: Math.max(0, (natural.height * fit * current - stage.height) / 2),
  };
}

export function previewCanPan(scale: number, stage: PreviewSize, natural: PreviewSize): boolean {
  if (!(scale > previewScaleMin)) return false;
  const limit = previewPanLimit(scale, stage, natural);
  return limit.x > 0.5 || limit.y > 0.5;
}

export function clampPreviewPan(pan: PreviewPoint, scale: number, stage: PreviewSize, natural: PreviewSize): PreviewPoint {
  if (!(scale > previewScaleMin)) return pan.x === 0 && pan.y === 0 ? pan : { x: 0, y: 0 };
  const limit = previewPanLimit(scale, stage, natural);
  const x = limit.x ? Math.min(limit.x, Math.max(-limit.x, pan.x)) : 0;
  const y = limit.y ? Math.min(limit.y, Math.max(-limit.y, pan.y)) : 0;
  return x === pan.x && y === pan.y ? pan : { x, y };
}

/**
 * Zoom around a stage-relative point (0,0 = center): the image pixel under the
 * pointer stays put, then the pan is clamped to the new overflow bounds.
 */
export function previewZoomPan(pan: PreviewPoint, scale: number, nextScale: number,
  point: PreviewPoint, stage: PreviewSize, natural: PreviewSize): PreviewPoint {
  const from = clampScale(Number.isFinite(scale) ? scale : previewScaleMin);
  const to = clampScale(Number.isFinite(nextScale) ? nextScale : from);
  if (to === from) return pan;
  const image = { x: (point.x - pan.x) / from, y: (point.y - pan.y) / from };
  return clampPreviewPan({
    x: point.x - image.x * to,
    y: point.y - image.y * to,
  }, to, stage, natural);
}
