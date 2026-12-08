import { useEffect, useRef, useState } from 'react';
import type { ButtonHTMLAttributes, ReactNode } from 'react';
import { AlertTriangle, BadgeCheck, Film, ImageOff, Layers, LoaderCircle } from 'lucide-react';
import { Link } from 'react-router-dom';
import { errorMessage, httpLink, taskUrl } from './api';
import type { CatalogFilm, Sync, Task } from './types';
import { useApi } from './query';

export const metadata = (task: Task) => task.progress?.metadata ?? {};
export const title = (task: Task) => metadata(task).title || task.title || task.name || task.file_name || '未命名影片';
export const list = (value?: string | string[]) => Array.isArray(value) ? value : value ? [value] : [];
export const leaf = (value?: string) => value?.split(/[\\/]/).filter(Boolean).at(-1) ?? '';
export const filmRoute = (id: string) => `/film/${encodeURIComponent(id)}`;
export const taskRoute = (id: string) => `/task/${encodeURIComponent(id)}`;
const taskStates: Record<string, string> = { queued: '排队中', running: '处理中', succeeded: '已完成', failed: '失败', cancelled: '已取消' };
export const stateLabel = (status: string) => taskStates[status] || '未记录';
export const artworkId = (task: Pick<Task, 'id' | 'task_type' | 'linked_film_id'>) =>
  // Plot-only copy tasks have no artwork of their own; the stable association ID
  // serves the film record's existing poster/stills instead.
  task.task_type === 'copy' && task.linked_film_id ? task.linked_film_id : task.id;
export const artwork = (task: Task, kind: 'cover' | 'fanart', index = 0, thumbnail = false, width?: number, scope?: 'task') => {
  const params = new URLSearchParams({ v: task.updated_at || task.finished_at || '' });
  if (thumbnail) params.set('thumbnail', 'true');
  if (width) params.set('width', String(width));
  if (scope) params.set('scope', scope);
  return `${taskUrl(artworkId(task))}/${kind}/${index}?${params}`;
};

/** Wide fanart/backdrop; library cards crop it into their portrait frame. */
export const backdrop = (task: Task, width = 480) => {
  const params = new URLSearchParams({ v: task.updated_at || task.finished_at || '' });
  params.set('width', String(width));
  return `${taskUrl(artworkId(task))}/backdrop?${params}`;
};

/** Source-set for the server's bounded derivative widths; never upscales the source. */
export const artworkSrcSet = (task: Task, kind: 'cover' | 'fanart', index: number, widths: readonly number[]) =>
  widths.map(width => `${artwork(task, kind, index, false, width)} ${width}w`).join(', ');

export function Header({ title, description, children }: { title: string; description?: string; children?: ReactNode }) {
  return <header className="page-heading"><div><h1>{title}</h1>{description && <p>{description}</p>}</div>{children}</header>;
}

export function Button({ className, type = 'button', ...props }: ButtonHTMLAttributes<HTMLButtonElement>) {
  return <button type={type} className={className ? `button ${className}` : 'button'} {...props} />;
}

export function State({ title, detail, mode = 'empty', children }: {
  title: string; detail?: string; mode?: 'empty' | 'loading' | 'error' | 'offline'; children?: ReactNode;
}) {
  const Icon = mode === 'loading' ? LoaderCircle : mode === 'error' ? AlertTriangle : mode === 'offline' ? ImageOff : Layers;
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

export function Artwork({ src, srcSet, sizes, fallbackSrc, alt = '', lazy = true, onLoad, onError }: {
  src?: string; srcSet?: string; sizes?: string; fallbackSrc?: string;
  alt?: string; lazy?: boolean; onLoad?: () => void; onError?: () => void;
}) {
  const [failedPrimary, setFailedPrimary] = useState<string>();
  const [failedFallback, setFailedFallback] = useState<string>();
  const primaryFailed = Boolean(src) && failedPrimary === src;
  const fallbackFailed = Boolean(fallbackSrc) && failedFallback === fallbackSrc;
  if (!src || (primaryFailed && (!fallbackSrc || fallbackFailed))) {
    return <div className="artwork-missing"><Film size={22} aria-hidden />{alt || '暂无封面'}</div>;
  }
  const useFallback = primaryFailed && Boolean(fallbackSrc) && !fallbackFailed;
  const active = useFallback ? fallbackSrc! : src;
  return <img data-artwork src={active} srcSet={useFallback ? undefined : srcSet} sizes={useFallback ? undefined : sizes}
    alt={alt} loading={lazy ? 'lazy' : 'eager'} decoding="async" onLoad={onLoad}
    onError={() => { if (useFallback) setFailedFallback(fallbackSrc); else setFailedPrimary(src); onError?.(); }} />;
}

function PosterContent({ src, srcSet, sizes, fallbackSrc, code, name, summary, rank, label, solidLabel }: {
  src?: string; srcSet?: string; sizes?: string; fallbackSrc?: string;
  code?: string; name: string; summary?: string; rank?: number; label?: string; solidLabel?: boolean;
}) {
  return <><div className="poster-artwork"><Artwork src={src} srcSet={srcSet} sizes={sizes} fallbackSrc={fallbackSrc} /></div><div className="poster-indicators">
    {rank != null && <span className="media-badge">#{rank}</span>}
    {label && (solidLabel ? <span className="media-badge owned-badge"><BadgeCheck size={14} strokeWidth={2.5} aria-hidden />{label}</span>
      : <span className="media-badge">{label}</span>)}
  </div><div className="poster-caption">{code && <span>{code}</span>}<h2 title={name}>{name}</h2>{summary && <small>{summary}</small>}</div></>;
}

export function PosterCard({ task }: { task: Task }) {
  const meta = metadata(task);
  const name = title(task);
  const summary = [...list(meta.actress), ...list(meta.tags || meta.genre)].slice(0, 3).join(' · ') || meta.publish_date?.slice(0, 4);
  const collection = task.collection?.state === 'collection' ? '合集' : undefined;
  // Try the poster first even when the stored count is stale, then the wide
  // backdrop, then the stable placeholder. A failed image never leaves a blank card.
  return <article className="poster-card"><Link to={filmRoute(task.id)} state={{ film: task }} aria-label={`${name}${meta.dvdid ? ` · ${meta.dvdid}` : ''}${collection ? ` · ${collection}` : ''}`}>
    <PosterContent src={artwork(task, 'cover', 0, true)} fallbackSrc={backdrop(task)} code={meta.dvdid} name={name} summary={summary} label={collection} />
  </Link></article>;
}

// Discovery ranking's owned cards use the wide backdrop endpoint (bounded
// derivatives, private session cookie) and fall back to the ranking's own image.
const backdropTier = (base: string, width: number) => `${base}${base.includes('?') ? '&' : '?'}width=${width}`;

const catalogPoster = (item: CatalogFilm) => item.film_id && item.cover.startsWith(`/api/tasks/${encodeURIComponent(item.film_id)}/`)
  ? item.cover : httpLink(item.cover);

// Only the discovery ranking's wide cards ask for fanart. Subscription cards
// and every other portrait context keep the owned local poster.
function catalogArtwork(item: CatalogFilm, fanart: boolean) {
  if (!fanart || !item.owned || !item.film_id) return { src: catalogPoster(item) };
  const backdrop = item.backdrop || `${taskUrl(item.film_id)}/backdrop`;
  return {
    src: backdropTier(backdrop, 480),
    srcSet: `${backdropTier(backdrop, 480)} 480w, ${backdropTier(backdrop, 768)} 768w`,
    sizes: '(min-width: 1280px) 384px, (min-width: 720px) 45vw, 92vw',
    // Ranking cards fall back to the upstream image; local discovery cards
    // keep their own local cover instead of turning into a placeholder.
    fallbackSrc: httpLink(item.source_cover) || (item.source === 'local' ? catalogPoster(item) : undefined),
  };
}

export function CatalogCard({ item, organize = false, fanart = false }: { item: CatalogFilm; organize?: boolean; fanart?: boolean }) {
  const content = <PosterContent {...catalogArtwork(item, fanart)}
    code={item.code} name={item.title || item.code} summary={item.released_at} rank={item.rank}
    label={item.owned ? '已入库' : undefined} solidLabel={fanart} />;
  const source = httpLink(item.source_url);
  return <article className="poster-card">{item.film_id ? <Link to={filmRoute(item.film_id)}>{content}</Link>
    : organize ? <Link to={`/organize?${new URLSearchParams({ code: item.code })}`} title="手动整理">{content}</Link>
    : source ? <a href={source} rel="noreferrer" target="_blank">{content}</a> : <div className="poster-static">{content}</div>}</article>;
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
    onCancel={event => { event.preventDefault(); onClose(); }} onClick={event => { if (event.target === event.currentTarget) onClose(); }}>
    <div className="dialog-content"><h2 id={headingId}>{title}</h2>{children}</div>
  </dialog>;
}

export function SyncPanel() {
  const query = useApi<Sync>('/api/fnos-bridge/status');
  const value = query.data;
  const run = value?.last_run;
  const modeLabel = run?.mode === 'full' || run?.scope === 'full' || run?.auto_full ? '全库'
    : run?.mode === 'scrape-batch' ? '刮削批次' : run?.mode === 'scheduled' ? '定时' : run?.mode ? '增量' : '未标记';
  let text = '正在读取同步状态…';
  if (value) {
    if (value.syncing) text = `${value.current_mode === 'full' ? '全库' : '增量'}同步正在执行。`;
    else if (value.resume_pending) text = '上次未完成的同步批次等待恢复。';
    else if (value.auto_sync_pending) text = '新刮削结果等待合并同步。';
    else if (!run) text = '暂无同步记录。';
    else if (run.error) text = `上次${modeLabel}同步失败：${run.error}`;
    else text = `${run.dry_run ? '上次试运行' : '上次同步'} · ${modeLabel} · 更新 ${run.updated ?? 0} · 跳过 ${run.skipped ?? 0} · 失败 ${run.failed ?? 0}`;
  }
  return <section className="panel sync-panel"><h2>飞牛同步</h2>
    <p role="status">{query.isError ? errorMessage(query.error) : text}</p>
    {query.isError && <Button onClick={() => void query.refetch()}>重试同步状态</Button>}
    <Link className="button" to="/fnos-bridge">打开同步工作台</Link>
  </section>;
}
