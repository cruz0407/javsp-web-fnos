import { useEffect, useRef, useState } from 'react';
import type { ButtonHTMLAttributes, ReactNode } from 'react';
import { AlertTriangle, BadgeCheck, Film, ImageOff, Layers, LoaderCircle } from 'lucide-react';
import { Link } from 'react-router-dom';
import { errorMessage, httpLink } from './api';
import { artwork, backdrop, posterCoverSizes, posterCoverSrcSet } from './artwork';
import { catalogArtwork } from './catalog-artwork';
import { bridgeStatusPath } from './features/fnos/api';
import type { BridgeStatus } from './features/fnos/model';
import { bridgeSummary, summaryText } from './features/fnos/status';
import type { CatalogFilm, LibraryReturnState, Task } from './types';
import { useApi } from './query';

export const metadata = (task: Task) => task.progress?.metadata ?? {};
export const title = (task: Task) => metadata(task).title || task.title || task.name || task.file_name || '未命名影片';
export function list(value?: string | string[]) {
  if (Array.isArray(value)) return value;
  return value ? [value] : [];
}
export const leaf = (value?: string) => value?.split(/[\\/]/).filter(Boolean).at(-1) ?? '';
export const filmRoute = (id: string) => `/film/${encodeURIComponent(id)}`;
export const taskRoute = (id: string) => `/task/${encodeURIComponent(id)}`;
const taskStates: Record<string, string> = { queued: '排队中', running: '处理中', succeeded: '已完成', failed: '失败', cancelled: '已取消' };
export const stateLabel = (status: string) => taskStates[status] || '未记录';
export { artwork, artworkId, artworkSrcSet, artworkUrl, artworkVersion, backdrop, coverThumbnailUrl, previewArtwork } from './artwork';

export function Header({ title, description, children }: { title: string; description?: string; children?: ReactNode }) {
  return <header className="page-heading"><div><h1>{title}</h1>{description && <p>{description}</p>}</div>{children}</header>;
}

export function Button({ className, type = 'button', ...props }: ButtonHTMLAttributes<HTMLButtonElement>) {
  return <button type={type} className={className ? `button ${className}` : 'button'} {...props} />;
}

export function State({ title, detail, mode = 'empty', children }: {
  title: string; detail?: string; mode?: 'empty' | 'loading' | 'error' | 'offline'; children?: ReactNode;
}) {
  const icons = { loading: LoaderCircle, error: AlertTriangle, offline: ImageOff, empty: Layers };
  const Icon = icons[mode];
  return <section className={`state state-${mode}`} role={mode === 'error' ? 'alert' : 'status'}>
    <div className="state-icon"><Icon size={22} aria-hidden /></div><h2>{title}</h2>
    {detail && <p>{detail}</p>}{children}
  </section>;
}

export function Failure({ title, error, retry }: { title: string; error: unknown; retry?: () => unknown }) {
  return <State mode="error" title={title} detail={errorMessage(error)}>{retry && <Button onClick={retry}>重试</Button>}</State>;
}

export function Facts({ values }: { values: [string, ReactNode][] }) {
  return <dl className="facts">{values.map(([label, value]) => <div key={label}><dt>{label}</dt><dd>{value || '未记录'}</dd></div>)}</dl>;
}

export function Artwork({ src, srcSet, sizes, fallbackSrc, alt = '', lazy = true, fetchPriority, cancelOnUnmount = false, onLoad, onError }: {
  src?: string; srcSet?: string; sizes?: string; fallbackSrc?: string;
  alt?: string; lazy?: boolean; fetchPriority?: 'high' | 'low'; cancelOnUnmount?: boolean;
  onLoad?: () => void; onError?: () => void;
}) {
  const [failedPrimary, setFailedPrimary] = useState<string>();
  const [failedFallback, setFailedFallback] = useState<string>();
  const image = useRef<HTMLImageElement | null>(null);
  const lastNode = useRef<HTMLImageElement | null>(null);
  // Dropping an <img> from the DOM does not cancel its in-flight HTTP request
  // in Chromium; removing src/srcset does (ERR_ABORTED). Still slices use this
  // when a version switch or navigation supersedes their generation, so the
  // old batch stops occupying connections while the new batch loads.
  useEffect(() => {
    if (!cancelOnUnmount) return;
    return () => {
      const node = image.current ?? lastNode.current;
      if (!node) return;
      node.removeAttribute('srcset');
      node.removeAttribute('src');
    };
  }, [cancelOnUnmount]);
  const primaryFailed = Boolean(src) && failedPrimary === src;
  const fallbackFailed = Boolean(fallbackSrc) && failedFallback === fallbackSrc;
  if (!src || (primaryFailed && (!fallbackSrc || fallbackFailed))) {
    return <div className="artwork-missing"><Film size={22} aria-hidden />{alt || '暂无封面'}</div>;
  }
  const useFallback = primaryFailed && Boolean(fallbackSrc) && !fallbackFailed;
  const active = useFallback ? fallbackSrc! : src;
  return <img data-artwork ref={cancelOnUnmount ? node => { image.current = node; if (node) lastNode.current = node; } : undefined}
    src={active} srcSet={useFallback ? undefined : srcSet} sizes={useFallback ? undefined : sizes}
    alt={alt} loading={lazy ? 'lazy' : 'eager'} decoding="async" fetchPriority={fetchPriority} onLoad={onLoad}
    onError={() => { if (useFallback) setFailedFallback(fallbackSrc); else setFailedPrimary(src); onError?.(); }} />;
}

function PosterContent({ src, srcSet, sizes, fallbackSrc, code, name, summary, rank, label, solidLabel, warning }: {
  src?: string; srcSet?: string; sizes?: string; fallbackSrc?: string;
  code?: string; name: string; summary?: string; rank?: number; label?: string; solidLabel?: boolean; warning?: string;
}) {
  return <><div className="poster-artwork"><Artwork src={src} srcSet={srcSet} sizes={sizes} fallbackSrc={fallbackSrc} /></div><div className="poster-indicators">
    {rank != null && <span className="media-badge">#{rank}</span>}
    {warning && <span className="media-badge warning-badge" title={warning} aria-label={`直放风险：${warning}`}><AlertTriangle size={13} aria-hidden />直放风险</span>}
    {label && (solidLabel ? <span className="media-badge owned-badge"><BadgeCheck size={14} strokeWidth={2.5} aria-hidden />{label}</span>
      : <span className="media-badge">{label}</span>)}
  </div><div className="poster-caption">{code && <span>{code}</span>}<h2 title={name}>{name}</h2>{summary && <small>{summary}</small>}</div></>;
}

export function PosterCard({ task, fromLibrary, warning }: { task: Task; fromLibrary?: LibraryReturnState; warning?: string }) {
  const meta = metadata(task);
  const name = title(task);
  const summary = [...list(meta.actress), ...list(meta.tags || meta.genre)].slice(0, 3).join(' · ') || meta.publish_date?.slice(0, 4);
  const collection = task.collection?.state === 'collection' ? '合集' : undefined;
  // Try the poster first even when the stored count is stale, then the wide
  // backdrop, then the stable placeholder. A failed image never leaves a blank card.
  return <article className="poster-card" data-film-id={task.id}><Link to={filmRoute(task.id)}
    state={{ film: task, ...(fromLibrary ? { libraryReturn: fromLibrary } : {}) }}
    aria-label={`${name}${meta.dvdid ? ` · ${meta.dvdid}` : ''}${collection ? ` · ${collection}` : ''}${warning ? ' · 直放风险' : ''}`}>
    <PosterContent src={artwork(task, 'cover', 0, true)} srcSet={posterCoverSrcSet(task)} sizes={posterCoverSizes}
      fallbackSrc={backdrop(task)} code={meta.dvdid} name={name} summary={summary} label={collection} warning={warning} />
  </Link></article>;
}

// Discovery ranking cards ask for wide fanart; catalog-artwork.ts owns that
// selection, and every other portrait context keeps the local poster.
export function CatalogCard({ item, organize = false, fanart = false }: { item: CatalogFilm; organize?: boolean; fanart?: boolean }) {
  const content = <PosterContent {...catalogArtwork(item, fanart)}
    code={item.code} name={item.title || item.code} summary={item.released_at} rank={item.rank}
    label={item.owned ? '已入库' : undefined} solidLabel={fanart} />;
  const source = httpLink(item.source_url);
  let target: ReactNode;
  if (item.film_id) target = <Link to={filmRoute(item.film_id)}>{content}</Link>;
  else if (organize) target = <Link to={`/organize?${new URLSearchParams({ code: item.code })}`} title="手动整理">{content}</Link>;
  else if (source) target = <a href={source} rel="noreferrer" target="_blank">{content}</a>;
  else target = <div className="poster-static">{content}</div>;
  return <article className="poster-card">{target}</article>;
}

export function Modal({ title, children, onClose, sheet = false, className }: {
  title: string; children: ReactNode; onClose: () => void; sheet?: boolean; className?: string;
}) {
  const dialog = useRef<HTMLDialogElement>(null);
  const headingId = `${sheet ? 'sheet' : 'modal'}-title`;
  useEffect(() => {
    const element = dialog.current!;
    element.showModal();
    return () => { element.close(); };
  }, []);
  return <dialog ref={dialog} className={[sheet ? 'sheet' : '', className].filter(Boolean).join(' ') || undefined} aria-labelledby={headingId}
    onCancel={event => { event.preventDefault(); onClose(); }}
    onKeyDown={event => { if (event.key === 'Escape') { event.preventDefault(); onClose(); } }}
    onClick={event => { if (event.target === event.currentTarget) onClose(); }}>
    <div className="dialog-content"><h2 id={headingId}>{title}</h2>{children}</div>
  </dialog>;
}

export function SyncPanel() {
  // Same path and query key as the workbench: one cached status, no second request.
  const query = useApi<BridgeStatus>(bridgeStatusPath);
  const summary = query.data ? bridgeSummary(query.data) : undefined;
  let message = '正在读取同步状态…';
  if (query.isError) message = errorMessage(query.error);
  else if (summary) message = `${summary.state.label} · ${summaryText(summary)}`;
  return <section className="panel sync-panel"><h2>飞牛同步</h2>
    <p role="status">{message}</p>
    {query.isError && <Button onClick={() => void query.refetch()}>重试同步状态</Button>}
    <Link className="button" to="/fnos-bridge">打开同步工作台</Link>
  </section>;
}
