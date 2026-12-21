import { useLayoutEffect, useRef } from 'react';
import type { ReactNode } from 'react';
import { resolveMasonryLayout } from './masonry-layout';
import type { MasonryState } from './masonry-layout';

export function Masonry({ children, active = true }: { children: ReactNode; active?: boolean }) {
  const root = useRef<HTMLDivElement>(null);

  // Pause the observers while the library is hidden behind a film detail; the
  // inline packed layout stays on the cards so the same DOM can be shown again
  // in one frame without rebuilding cards or images.
  useLayoutEffect(() => {
    const grid = root.current!;
    if (!active || !window.ResizeObserver) return;
    grid.dataset.packed = '';
    let width = -1;
    let state: MasonryState | undefined;
    let appliedColumns = -1;
    let appliedGap = -1;

    function arrange() {
      const nextWidth = grid.getBoundingClientRect().width;
      if (!(nextWidth > 0)) return;
      state = resolveMasonryLayout(state, nextWidth);
      const { columns, gap } = state;
      if (columns !== appliedColumns) {
        appliedColumns = columns;
        grid.style.setProperty('--masonry-columns', String(columns));
      }
      if (gap !== appliedGap) {
        appliedGap = gap;
        grid.style.setProperty('--masonry-gap', `${gap}px`);
      }
      const stride = (nextWidth + gap) / columns;
      const heights = Array<number>(columns).fill(0);
      const cards = grid.children as HTMLCollectionOf<HTMLElement>;
      // Read all sizes before setting positions. Identical heights favor the leftmost column.
      const positions = Array.from(cards, card => {
        let column = 0;
        for (let next = 1; next < columns; next++) {
          if (heights[next] < heights[column]) column = next;
        }
        const top = heights[column];
        heights[column] += card.offsetHeight + gap;
        return `${column * stride}px ${top}px`;
      });
      for (let index = 0; index < cards.length; index++) cards[index].style.translate = positions[index];
      grid.style.height = `${Math.max(0, Math.max(...heights) - gap)}px`;
      width = nextWidth;
    }

    const resize = new ResizeObserver(entries => {
      if (entries.some(entry => entry.target !== grid || entry.contentRect.width !== width)) arrange();
    });
    const childrenChanged = new MutationObserver(records => {
      for (const { addedNodes, removedNodes } of records) {
        for (const card of removedNodes) if (card instanceof HTMLElement) resize.unobserve(card);
        for (const card of addedNodes) if (card instanceof HTMLElement) resize.observe(card);
      }
      arrange();
    });
    resize.observe(grid);
    for (const card of grid.children) resize.observe(card);
    childrenChanged.observe(grid, { childList: true });
    arrange();

    return () => {
      childrenChanged.disconnect();
      resize.disconnect();
    };
  }, [active]);

  useLayoutEffect(() => () => {
    const grid = root.current!;
    delete grid.dataset.packed;
    grid.style.height = '';
    grid.style.removeProperty('--masonry-columns');
    grid.style.removeProperty('--masonry-gap');
    for (const card of grid.children as HTMLCollectionOf<HTMLElement>) card.style.translate = '';
  }, []);

  return <div className="masonry" ref={root}>{children}</div>;
}