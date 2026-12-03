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
