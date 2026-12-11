/** Shared preview states for the 40-frame collage endpoint (`/api/tasks/{id}/preview`). */

export const previewFrameCount = 40;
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

/** Keyboard/button zoom keeps the published levels instead of drifting by floating factors. */
export function previewScaleStep(scale: number, direction: -1 | 1): number {
  const value = clampScale(Number.isFinite(scale) ? scale : previewScaleMin);
  if (direction > 0) return previewScales.find(step => step > value + 0.001) ?? previewScaleMax;
  return [...previewScales].reverse().find(step => step < value - 0.001) ?? previewScaleMin;
}

export function previewWheelScale(scale: number, deltaY: number): number {
  const value = clampScale(Number.isFinite(scale) ? scale : previewScaleMin);
  if (!Number.isFinite(deltaY) || deltaY === 0) return value;
  return clampScale(Math.round(value * Math.exp(-deltaY * 0.0015) * 100) / 100);
}

/** The stage fits the wide collage JPEG to the available width, so only the
 *  overflowing geometry beyond that rendered box can be panned. */
export function previewPanLimit(scale: number, stage: PreviewSize, natural: PreviewSize): PreviewPoint {
  if (!stage.width || !stage.height || !natural.width || !natural.height) return { x: 0, y: 0 };
  const current = clampScale(Number.isFinite(scale) ? scale : previewScaleMin);
  const renderedHeight = stage.width * natural.height / natural.width;
  return {
    x: Math.max(0, (stage.width * current - stage.width) / 2),
    y: Math.max(0, (renderedHeight * current - stage.height) / 2),
  };
}

export function clampPreviewPan(pan: PreviewPoint, scale: number, stage: PreviewSize, natural: PreviewSize): PreviewPoint {
  if (!(scale > previewScaleMin)) return pan.x === 0 && pan.y === 0 ? pan : { x: 0, y: 0 };
  const limit = previewPanLimit(scale, stage, natural);
  const x = limit.x ? Math.min(limit.x, Math.max(-limit.x, pan.x)) : 0;
  const y = limit.y ? Math.min(limit.y, Math.max(-limit.y, pan.y)) : 0;
  return x === pan.x && y === pan.y ? pan : { x, y };
}
