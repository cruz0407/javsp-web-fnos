import { useLayoutEffect, useRef } from 'react';
import type { ReactNode } from 'react';

export function Masonry({ children }: { children: ReactNode }) {
  const root = useRef<HTMLDivElement>(null);

  useLayoutEffect(() => {
    const grid = root.current!;
    if (!window.ResizeObserver) return;
    grid.dataset.packed = '';
    let width = -1;

    function arrange() {
      const style = getComputedStyle(grid);
      const columns = Number(style.getPropertyValue('--masonry-columns'));
      const gap = parseFloat(style.getPropertyValue('--masonry-gap'));
      const nextWidth = grid.getBoundingClientRect().width;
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
      delete grid.dataset.packed;
      grid.style.height = '';
      for (const card of grid.children as HTMLCollectionOf<HTMLElement>) card.style.translate = '';
    };
  }, []);

  return <div className="masonry" ref={root}>{children}</div>;
}
