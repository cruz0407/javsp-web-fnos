import { useEffect, useId, useRef, useState } from 'react';
import { useMutation } from '@tanstack/react-query';
import { ChevronDown, ChevronUp, LoaderCircle } from 'lucide-react';
import { errorMessage, post, taskUrl } from '../../api';
import type { Task } from '../../types';
import { Artwork, Button, Modal, artwork, artworkSrcSet } from '../../ui';
import { admitStillSlices, stillCount, stillPreviewLimit, stillSliceConcurrency, stillSliceKey, stillTitle, stepStill, visibleStillCount } from './stills';
import { isAuxiliaryTask, linkedFilmMissing } from './linked';

const stillWidths = [320, 480] as const;
const filmStillSizes = '(max-width: 700px) 144px, 160px';
const gridStillSizes = '(max-width: 700px) calc(50vw - 16px), 260px';

function StillImage({ src, alt }: { src: string; alt: string }) {
  const [loading, setLoading] = useState(true);
  return <>
    {loading && <div className="still-lightbox-loading" role="status">
      <LoaderCircle size={24} aria-hidden />加载剧照…
    </div>}
    <Artwork src={src} alt={alt} lazy={false} cancelOnUnmount
      onLoad={() => setLoading(false)} onError={() => setLoading(false)} />
  </>;
}

export function FilmStills({ task, refresh, plain = false, showAll = false, retry: allowRetry = true, previewLimit = stillPreviewLimit }: {
  task: Task; refresh?: () => unknown; plain?: boolean; showAll?: boolean; retry?: boolean; previewLimit?: number;
}) {
  const count = stillCount(task);
  const [still, setStill] = useState<number>();
  const [expanded, setExpanded] = useState(false);
  // `wanted` = slices the scroller has scrolled into view, `requested` = slices
  // whose <img> was admitted at least once (kept mounted), `inflight` = admitted
  // and still loading. Only `stillSliceConcurrency` slices load at a time so the
  // detail request, the hero backdrop and the poster keep connection slots.
  const [wanted, setWanted] = useState<Set<number>>(() => new Set());
  const [requested, setRequested] = useState<Set<number>>(() => new Set());
  const [inflight, setInflight] = useState<Set<number>>(() => new Set());
  // Only admit slices while the strip itself is in the vertical viewport:
  // the card observer uses the horizontal scroller as its root so a strip
  // below the fold would otherwise fetch its first visible cards before the
  // reader scrolls to it. When the strip enters the viewport, the admission
  // effect below fills the visible cards (two at a time) immediately.
  const [stripVisible, setStripVisible] = useState(false);
  const scroller = useRef<HTMLDivElement | null>(null);
  const trigger = useRef<HTMLButtonElement | null>(null);
  const wasOpen = useRef(false);
  const headingId = useId();
  const gridId = useId();
  const retry = useMutation({ mutationFn: () => post(`${taskUrl(task.id)}/images/retry`), onSuccess: () => refresh?.() });
  const limit = Math.max(0, Math.trunc(previewLimit));
  // showAll renders every still in the existing horizontal scroller: no expander, no retry entry.
  const shown = showAll ? count : visibleStillCount(count, expanded, limit);
  const linkedMissing = linkedFilmMissing(task);
  // Backfill tasks read the associated film's stills; retrying would re-download images they never own.
  const canRetry = allowRetry && !showAll && !isAuxiliaryTask(task);

  // A new record (or a new artwork version) drops the previous slices so their
  // pending image requests are cancelled instead of loading under a stale URL.
  // The reset happens during render (React's "adjust state on a prop change"
  // path), so the previous slices unmount in the same commit instead of briefly
  // mounting new-version images for every previously requested index.
  // Every reset bumps the generation, and every observer / <img> load / error
  // callback captures the generation it was created in: a stale callback from
  // the previous generation is ignored and can neither fill nor free a slot of
  // the new generation.
  const sliceKey = stillSliceKey(task);
  const generation = useRef(0);
  const generationKey = useRef(sliceKey);
  if (generationKey.current !== sliceKey) {
    generationKey.current = sliceKey;
    generation.current += 1;
    setWanted(new Set());
    setRequested(new Set());
    setInflight(new Set());
  }
  const activeGeneration = generation.current;
  const release = (index: number) => {
    if (generation.current !== activeGeneration) return;
    setInflight(previous => {
      if (!previous.has(index)) return previous;
      const next = new Set(previous);
      next.delete(index);
      return next;
    });
  };

  // Vertical gate for the horizontal strip: nothing is admitted while the
  // strip is below the fold. Root is the viewport so entering/leaving the page
  // viewport flips it; the horizontal card observer below still uses the
  // scroller as its root.
  useEffect(() => {
    if (!showAll) return;
    const root = scroller.current;
    if (!root) return;
    if (typeof IntersectionObserver === 'undefined') {
      setStripVisible(true);
      return;
    }
    const observer = new IntersectionObserver(entries => {
      setStripVisible(entries.some(entry => entry.isIntersecting));
    }, { root: null, rootMargin: '0px', threshold: 0 });
    observer.observe(root);
    return () => observer.disconnect();
    // Re-observe after a version reset too: the cards are re-mounted then and
    // the strip must start filling on the next frame (same-ID rebuild path).
  }, [showAll, shown, sliceKey, task.id]);

  // Load thumbnails only for cards actually intersecting the scroller (no
  // extra screen of off-screen slices); the observer re-runs after every
  // version/record reset and horizontal scrolling admits newly visible cards.
  useEffect(() => {
    // Only the film-detail horizontal scroller gets a window; task-detail grids
    // keep their existing eager batch of at most eight stills.
    if (!showAll) return;
    const root = scroller.current;
    if (!root) return;
    if (typeof IntersectionObserver === 'undefined') {
      setWanted(new Set(Array.from({ length: shown }, (_, index) => index)));
      return;
    }
    const observerGeneration = generation.current;
    let live = true;
    const observer = new IntersectionObserver(entries => {
      if (!live || observerGeneration !== generation.current) return;
      const arrived = entries.flatMap(entry => entry.isIntersecting
        ? [Number((entry.target as HTMLElement).dataset.stillIndex)] : []).filter(Number.isFinite);
      if (!arrived.length) return;
      setWanted(previous => {
        if (arrived.every(index => previous.has(index))) return previous;
        return new Set([...previous, ...arrived]);
      });
    }, { root, rootMargin: '0px', threshold: 0 });
    root.querySelectorAll<HTMLElement>('[data-still-index]').forEach(card => observer.observe(card));
    return () => {
      live = false;
      observer.disconnect();
    };
    // sliceKey re-creates the observer after a reset: the old observer already
    // reported these cards as intersecting, so without a fresh observe() the
    // reset (which empties `wanted`) is never refilled and every cell stays a
    // placeholder.
  }, [count, showAll, shown, sliceKey, task.id]);

  // Admission queue: visible slices enter the bounded batch as slots free up.
  // Gated by stripVisible so a below-the-fold strip makes no image requests
  // until the reader scrolls it into view; horizontal scroll then refills as
  // new cards intersect the scroller.
  useEffect(() => {
    if (!showAll) return;
    if (!stripVisible) return;
    const batch = admitStillSlices(wanted, requested, inflight, stillSliceConcurrency, shown);
    if (!batch.length) return;
    setRequested(previous => new Set([...previous, ...batch]));
    setInflight(previous => new Set([...previous, ...batch]));
  }, [inflight, requested, showAll, shown, wanted, stripVisible]);

  useEffect(() => {
    if (still === undefined) {
      if (!wasOpen.current) return;
      wasOpen.current = false;
      trigger.current?.focus();
      return;
    }
    wasOpen.current = true;
    function onKeyDown(event: KeyboardEvent) {
      if (event.altKey || event.ctrlKey || event.metaKey) return;
      if (event.key === 'ArrowLeft') {
        event.preventDefault();
        setStill(value => value === undefined ? value : stepStill(value, count, -1));
      } else if (event.key === 'ArrowRight') {
        event.preventDefault();
        setStill(value => value === undefined ? value : stepStill(value, count, 1));
      }
    }
    window.addEventListener('keydown', onKeyDown);
    return () => { window.removeEventListener('keydown', onKeyDown); };
  }, [count, still]);

  useEffect(() => {
    if (still !== undefined && still >= count) setStill(count ? count - 1 : undefined);
  }, [count, still]);

  function openStill(index: number, element: HTMLButtonElement) {
    trigger.current = element;
    setStill(index);
  }

  return <section className={plain ? 'gallery' : 'panel gallery'} aria-labelledby={headingId}>
    <div className="section-heading"><h2 id={headingId}>剧照</h2><span>{count} 张</span></div>
    {count ? <>
      <div className="stills" id={gridId} ref={scroller}>
        {Array.from({ length: shown }, (_, index) => <button type="button" className="still" key={index}
          data-still-index={index} aria-label={`查看${stillTitle(index, count)}`} aria-haspopup="dialog"
          onClick={event => openStill(index, event.currentTarget)}>
          {(!showAll || requested.has(index)) ? <Artwork src={artwork(task, 'fanart', index, false, stillWidths[0])}
            srcSet={artworkSrcSet(task, 'fanart', index, stillWidths)} sizes={showAll ? filmStillSizes : gridStillSizes}
            alt={stillTitle(index, count)} fetchPriority={showAll ? 'low' : undefined} cancelOnUnmount
            onLoad={() => release(index)} onError={() => release(index)} /> : <span className="still-pending" aria-hidden />}
          <span className="still-number" aria-hidden>{index + 1} / {count}</span>
        </button>)}
      </div>
      {!showAll && count > limit && <Button className="stills-more" aria-expanded={expanded} aria-controls={gridId}
        onClick={() => setExpanded(value => !value)}>
        {expanded ? <><ChevronUp size={15} aria-hidden />收起剧照</> : <><ChevronDown size={15} aria-hidden />展开其余 {count - shown} 张</>}
      </Button>}
    </> : <p>{!isAuxiliaryTask(task) ? '暂无剧照。'
      : linkedMissing ? `关联影片不可用：${task.linked_film_reason || '记录不存在'}`
        : task.linked_film_status === 'missing' ? '正在读取关联影片…' : '关联影片暂无剧照。'}</p>}
    {canRetry && (task.image_retry_available || task.image_retry_running) && <Button disabled={retry.isPending || task.image_retry_running}
      onClick={() => retry.mutate()}>{task.image_retry_running ? '正在重试图片…' : '重试失败图片'}</Button>}
    {canRetry && retry.isError && <p className="error-text" role="alert">{errorMessage(retry.error)}</p>}
    {still !== undefined && <Modal title={stillTitle(still, count)} className="still-modal" onClose={() => setStill(undefined)}>
      <div className="lightbox still-lightbox-stage" data-still={still + 1}>
        <StillImage key={still} src={artwork(task, 'fanart', still)} alt={stillTitle(still, count)} />
      </div>
      <p className="sr-only" role="status">正在查看{stillTitle(still, count)}</p>
      <div className="actions still-lightbox-actions">
        <Button disabled={still === 0} aria-keyshortcuts="ArrowLeft" onClick={() => setStill(stepStill(still, count, -1))}>上一张</Button>
        <Button disabled={still + 1 >= count} aria-keyshortcuts="ArrowRight" onClick={() => setStill(stepStill(still, count, 1))}>下一张</Button>
        <Button onClick={() => setStill(undefined)}>关闭</Button>
      </div>
    </Modal>}
  </section>;
}
