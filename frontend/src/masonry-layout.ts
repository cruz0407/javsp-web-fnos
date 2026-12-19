/** Maximum card width (CSS px) the packed masonry grid aims for. */
export const MASONRY_MAX_CARD = 260;
/** Target card width grows a little with the content area so 1280px keeps 5 columns. */
export const MASONRY_TARGET_CARD = 180;
/** A column change inside this width delta is ignored so a scrollbar toggling the
 * content width cannot make the grid flip between two column counts. */
export const MASONRY_COLUMN_DEADBAND = 24;
export const MASONRY_MIN_COLUMNS = 2;
export const MASONRY_MAX_COLUMNS = 32;

/** Gap between cards; grows slightly on wider content areas. */
export function masonryGap(contentWidth: number): number {
  if (!(contentWidth > 0)) return 12;
  if (contentWidth < 600) return 8;
  if (contentWidth < 1100) return 12;
  if (contentWidth < 1500) return 16;
  return 20;
}

/**
 * Column count for a measured content width. The card width stays within
 * roughly 180-260 CSS px: 390px phones get 2 columns, 1280 gets 5, 1920 gets 6,
 * 2560 gets 9 and 3840 gets 13.
 */
export function masonryColumns(contentWidth: number): number {
  if (!(contentWidth > 0)) return MASONRY_MIN_COLUMNS;
  const gap = masonryGap(contentWidth);
  const target = Math.min(MASONRY_MAX_CARD, Math.max(215, MASONRY_TARGET_CARD + contentWidth / 18));
  const columns = Math.ceil((contentWidth + gap) / (target + gap));
  return Math.min(MASONRY_MAX_COLUMNS, Math.max(MASONRY_MIN_COLUMNS, columns));
}

export type MasonryLayout = { columns: number; gap: number };

export function masonryLayout(contentWidth: number): MasonryLayout {
  return { columns: masonryColumns(contentWidth), gap: masonryGap(contentWidth) };
}

export type MasonryState = MasonryLayout & { width: number };

/**
 * Resolve the next masonry layout from the previous state and the measured
 * width. Width changes smaller than MASONRY_COLUMN_DEADBAND do not switch
 * columns; the previous reference width is kept so repeated small changes
 * accumulate until a real resize crosses the threshold.
 */
export function resolveMasonryLayout(current: MasonryState | undefined, width: number): MasonryState {
  if (!(Number.isFinite(width) && width > 0)) {
    return current ?? { ...masonryLayout(0), width: 0 };
  }
  const next = masonryLayout(width);
  if (!current || current.width <= 0) return { ...next, width };
  if (next.columns === current.columns && next.gap === current.gap) return { ...next, width };
  if (next.columns !== current.columns && Math.abs(width - current.width) < MASONRY_COLUMN_DEADBAND) return current;
  return { ...next, width };
}

/** Distance between two visual card rows in the packed masonry grid. */
export function masonryRowStride(cards: number, columns: number, gap: number, height: number) {
  if (!(cards > 0) || !(columns > 0) || !(height > 0)) return 0;
  const rows = Math.ceil(cards / Math.floor(columns));
  return Math.max(0, Math.round((height + (Number.isFinite(gap) ? gap : 0)) / rows));
}

/** Measured row stride of the rendered grid, used as the preload root margin. */
export function masonryRowMargin(grid: Element | null | undefined) {
  if (!grid) return 0;
  const style = getComputedStyle(grid);
  return masonryRowStride(
    grid.children.length,
    Number(style.getPropertyValue('--masonry-columns')),
    parseFloat(style.getPropertyValue('--masonry-gap')),
    grid.getBoundingClientRect().height,
  );
}