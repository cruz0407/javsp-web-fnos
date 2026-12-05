import { useEffect, useId, useRef, useState } from 'react';
import { useMutation } from '@tanstack/react-query';
import { ChevronDown, ChevronUp, LoaderCircle } from 'lucide-react';
import { errorMessage, post, taskUrl } from '../../api';
import type { Task } from '../../types';
import { Artwork, Button, Modal, artwork } from '../../ui';
import { stillCount, stillPreviewLimit, stillTitle, stepStill, visibleStillCount } from './stills';

function StillImage({ src, alt }: { src: string; alt: string }) {
  const [loading, setLoading] = useState(true);
  return <>
    {loading && <div className="still-lightbox-loading" role="status">
      <LoaderCircle size={24} aria-hidden />加载剧照…
    </div>}
    <Artwork src={src} alt={alt} lazy={false}
      onLoad={() => setLoading(false)} onError={() => setLoading(false)} />
  </>;
}

export function FilmStills({ task, refresh, plain = false, showAll = false, retry: allowRetry = true, previewLimit = stillPreviewLimit }: {
  task: Task; refresh?: () => unknown; plain?: boolean; showAll?: boolean; retry?: boolean; previewLimit?: number;
}) {
  const count = stillCount(task);
  const [still, setStill] = useState<number>();
  const [expanded, setExpanded] = useState(false);
  const trigger = useRef<HTMLButtonElement | null>(null);
  const wasOpen = useRef(false);
  const headingId = useId();
  const gridId = useId();
  const retry = useMutation({ mutationFn: () => post(`${taskUrl(task.id)}/images/retry`), onSuccess: () => refresh?.() });
  const limit = Math.max(0, Math.trunc(previewLimit));
  // showAll renders every still in the existing horizontal scroller: no expander, no retry entry.
  const shown = showAll ? count : visibleStillCount(count, expanded, limit);
  const canRetry = allowRetry && !showAll;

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
      <div className="stills" id={gridId}>
        {Array.from({ length: shown }, (_, index) => <button type="button" className="still" key={index}
          aria-label={`查看${stillTitle(index, count)}`} aria-haspopup="dialog"
          onClick={event => openStill(index, event.currentTarget)}>
          <Artwork src={artwork(task, 'fanart', index)} alt={stillTitle(index, count)} />
          <span className="still-number" aria-hidden>{index + 1} / {count}</span>
        </button>)}
      </div>
      {!showAll && count > limit && <Button className="stills-more" aria-expanded={expanded} aria-controls={gridId}
        onClick={() => setExpanded(value => !value)}>
        {expanded ? <><ChevronUp size={15} aria-hidden />收起剧照</> : <><ChevronDown size={15} aria-hidden />展开其余 {count - shown} 张</>}
      </Button>}
    </> : <p>暂无剧照。</p>}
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
