import { useEffect, useRef, useState } from 'react';
import type { MouseEvent } from 'react';
import { useMutation } from '@tanstack/react-query';
import { AlertTriangle, ArrowLeft, Copy, Play, ShieldAlert, Star } from 'lucide-react';
import { Link, useLocation, useNavigate } from 'react-router-dom';
import { ApiError, errorMessage, httpLink, post, put, taskUrl } from '../../api';
import { filmLibraryReturn, filmVersionState } from '../../film-summary';
import { actressRoutes, seriesPrefix, seriesRoute } from '../../library-url';
import { client, activeTask, patchFilmCollection, useApi } from '../../query';
import type { ImageSearchVersion, Task } from '../../types';
import { Artwork, Button, Facts, SyncPanel, artwork, backdrop, filmRoute, list, metadata, stateLabel, title } from '../../ui';
import { FilmStills } from './FilmStills';
import { PosterRefresh } from '../fnos/PosterRefresh';
import { isFc2Film } from './stills';
import { linkedFilmAvailable } from './linked';
import { FilmCopy } from './FilmCopy';
import { FilmPreview } from './FilmPreview';
import { nfoLabel } from './nfo';
import { compatibilityFilmPath, compatItemReason, compatMethodLabel, compatStateLabel, compatTimeLabel, type VideoCompatSnapshot } from '../../video-compat';
import { repairsPath, type RepairsSession } from '../../video-repair';
import { RepairDialog } from '../repair/RepairDialog';
import './film-detail.css';

const playbackLabel = (link: { name: string; item?: string }) => link.item ? `${link.name} · ${link.item}` : link.name;
const collectionSourceText = (source: string) => {
  if (source === 'manual') return ' · 人工标记';
  if (source === 'auto') return ' · 自动判定';
  return ' · 证据不足';
};
const firstSentence = (value: string) => value.split(/[。！？]/)[0].trim() || value;

function elapsed(value?: string | number) {
  if (value === undefined || value === null || value === '') return '';
  return /^\d+$/.test(String(value)) ? `${value} 分钟` : String(value);
}

// The hero is the single backdrop bitmap; the blurred base reuses the selected
// URL as a CSS background so only one 1280/768 JPEG is decoded and retained.
const backdropSources = (task: Task) => ({
  src: backdrop(task, 1280),
  srcSet: `${backdrop(task, 768)} 768w, ${backdrop(task, 1280)} 1280w`,
});

function FilmBackdrop({ task, alt = '', onSrc }: { task: Task; alt?: string; onSrc?: (src?: string) => void }) {
  const [failed, setFailed] = useState(false);
  const image = useRef<HTMLImageElement | null>(null);
  const lastImage = useRef<HTMLImageElement | null>(null);
  const { src, srcSet } = backdropSources(task);
  // Leaving the film must cancel an in-flight backdrop request; removing the
  // attributes aborts the fetch in Chromium even if onError later clears the
  // element (the last node is kept for that case, like Artwork).
  useEffect(() => () => {
    const node = image.current ?? lastImage.current;
    if (!node) return;
    node.removeAttribute('srcset');
    node.removeAttribute('src');
  }, []);
  // A cached bitmap can be complete before its load event is observed.
  useEffect(() => {
    const node = image.current;
    if (node?.complete && node.naturalWidth > 0 && node.currentSrc) onSrc?.(node.currentSrc);
  }, [src, srcSet, onSrc]);
  if (failed) return null;
  // The hero is the first-screen image: keep it ahead of the below-the-fold
  // still slices, which load two at a time at low priority (FilmStills).
  return <img data-artwork ref={node => { image.current = node; if (node) lastImage.current = node; }}
    src={src} srcSet={srcSet} sizes="100vw" alt={alt} loading="eager"
    fetchPriority={alt ? 'high' : 'low'} decoding="async"
    onLoad={event => onSrc?.(event.currentTarget.currentSrc || undefined)}
    onError={() => { setFailed(true); onSrc?.(undefined); }} />;
}

/** Vertical poster stays a bounded thumbnail; the wide fanart keeps the hero. */
function FilmPoster({ task }: { task: Task }) {
  return <div className="film-poster-thumb">
    <Artwork src={artwork(task, 'cover', 0, true)} alt={`${title(task)} 海报`} lazy={false} fetchPriority="high" cancelOnUnmount />
  </div>;
}

// The series key is the leading run of Latin letters; only those characters
// link out, so SHKD-916 reads as a linked prefix plus a plain number.
function FilmCode({ code }: { code?: string }) {
  const value = (code ?? '').trim();
  const route = seriesRoute(value);
  const prefix = seriesPrefix(value);
  if (!route) return <>{value}</>;
  return <><Link className="film-code-link" to={route} title={`进入系列：${prefix}`}>{value.slice(0, prefix.length)}</Link>{value.slice(prefix.length)}</>;
}

function FilmBack() {
  const location = useLocation();
  const navigate = useNavigate();
  const source = filmLibraryReturn(location.state);
  const target = source ? `/library${source.search}` : '/library';
  function follow(event: MouseEvent<HTMLAnchorElement>) {
    if (!source || event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
    const index = (window.history.state as { idx?: unknown } | null)?.idx;
    if (typeof index === 'number' && index <= 0) return;
    event.preventDefault();
    navigate(-1);
  }
  return <Link className="film-back" to={target} onClick={follow} aria-label="返回影片库"><ArrowLeft size={18} aria-hidden /></Link>;
}

export function FilmDetailSkeleton() {
  return <article className="film-detail film-detail-skeleton" aria-busy="true" aria-label="正在加载影片详情">
    <div className="film-backdrop film-detail-backdrop" aria-hidden><span className="film-detail-veil" /></div>
    <div className="film-detail-shell">
      <FilmBack />
      <header className="film-detail-hero"><div className="film-artwork"><div className="film-skeleton-block" aria-hidden /></div></header>
      <div className="film-detail-heading">
        <p className="film-detail-loading" role="status">正在加载影片详情…</p>
        <div className="film-skeleton-line" aria-hidden />
      </div>
      <div className="film-detail-grid" aria-hidden>
        <div className="film-detail-actions"><div className="film-skeleton-button" /></div>
        <div className="film-detail-meta"><div className="film-skeleton-line" /><div className="film-skeleton-line short" /></div>
      </div>
      <div className="film-detail-body" aria-hidden>
        <div className="film-skeleton-line" /><div className="film-skeleton-line" />
      </div>
    </div>
  </article>;
}

export function FilmDetail({ task, refresh, versions = [], complete = true, detailError, admin = false }: {
  task: Task; refresh: () => unknown; versions?: ImageSearchVersion[]; complete?: boolean; detailError?: unknown; admin?: boolean;
}) {
  const location = useLocation();
  const navigate = useNavigate();
  const meta = metadata(task);
  const [copy, setCopy] = useState('');
  const [collectionMessage, setCollectionMessage] = useState('');
  const [collectionBusy, setCollectionBusy] = useState(false);
  const [stillsMessage, setStillsMessage] = useState('');
  const [managementOpen, setManagementOpen] = useState(false);
  const [backdropSrc, setBackdropSrc] = useState<string>();
  const management = useRef<HTMLDetailsElement | null>(null);
  const folder = task.progress?.output?.save_dir;
  const series = seriesPrefix(meta.dvdid);
  const actresses = actressRoutes(meta.actress);
  const genres = [...new Set(list(meta.tags || meta.genre).map(value => value.trim()).filter(Boolean))];
  const score = meta.score === undefined || meta.score === null || meta.score === '' ? '' : String(meta.score);
  const duration = elapsed(meta.duration);
  const fanartSource = task.progress?.image_sources?.fanart_source;
  const playback = useApi<{ links: { name: string; url: string; item?: string }[] }>(`${taskUrl(task.id)}/playback`);
  const localStills = useMutation({
    mutationFn: () => post<{ message: string }>(`${taskUrl(task.id)}/stills/generate`),
    onSuccess: data => { setStillsMessage(data.message); void refresh?.(); },
    onError: error => setStillsMessage(errorMessage(error)),
  });
  const canGenerateStills = isFc2Film(task) && task.task_type !== 'media' && task.status === 'succeeded';
  const links = playback.data?.links.flatMap(link => {
    const url = httpLink(link.url);
    return url ? [{ ...link, url }] : [];
  });
  const noLinks = playback.isSuccess && links?.length === 0;
  const collection = task.collection;
  const collectionLabels = { collection: '合集', not_collection: '非合集', unjudged: '未判定' } as const;
  // Overview cards carry the film record id; an auxiliary task opened directly
  // as /film/{auxId} resolves to that film through linked_film_id.
  const linkedFilmId = linkedFilmAvailable(task) ? task.linked_film_id : undefined;
  const compatFilmId = linkedFilmId ?? task.id;
  const compatibility = useApi<VideoCompatSnapshot>(compatibilityFilmPath(compatFilmId));
  const compatItems = compatibility.data?.items ?? [];
  const riskyCompat = compatItems.find(item => item.risk);
  const [repairDialog, setRepairDialog] = useState(false);
  const repairsStatus = useApi<RepairsSession>(admin ? repairsPath : null);
  const repairAvailable = admin && repairsStatus.data?.available === true;
  const repairEnabled = repairAvailable && repairsStatus.data?.policy?.enabled === true;
  const compatListPath = admin ? `/repairs?film=${encodeURIComponent(compatFilmId)}` : '/compatibility';
  const compatListLabel = admin ? '在转换与修复中查看' : '查看问题视频清单';
  const repairEnablePath = `/repairs?film=${encodeURIComponent(compatFilmId)}`;
  async function judgeCollection(action: 'collection' | 'not_collection' | null | 'recompute') {
    setCollectionBusy(true);
    setCollectionMessage('');
    try {
      const result = action === 'recompute'
        ? await post<{ collection?: NonNullable<Task['collection']> }>(`${taskUrl(task.id)}/collection/recompute`)
        : await put<{ collection?: NonNullable<Task['collection']> }>(`${taskUrl(task.id)}/collection`, { manual: action });
      // Patch the current detail and cached overview cards in place: a manual
      // judgement does not change playback, preview status or the loaded pages.
      if (result?.collection) patchFilmCollection(task.id, result.collection, linkedFilmId);
      else await client.invalidateQueries({ queryKey: [taskUrl(task.id)], exact: true });
      let message = '已恢复自动判定。';
      if (action === 'recompute') message = '已重新判定，人工标记保持不变。';
      else if (action) message = '已保存人工判定。';
      setCollectionMessage(message);
    } catch (error) {
      setCollectionMessage(errorMessage(error));
    } finally {
      setCollectionBusy(false);
    }
  }
  async function copyPath(value: string) {
    try { await navigator.clipboard.writeText(value); setCopy('已复制文件夹路径。'); }
    catch { setCopy('无法访问剪贴板，请手动复制目录。'); }
  }
  const previewLive = complete && activeTask(task);
  return <article className="film-detail">
    <div className="film-backdrop film-detail-backdrop" aria-hidden>
      <div className="film-detail-backdrop-image"
        style={backdropSrc ? { backgroundImage: `url("${backdropSrc}")` } : undefined} />
      <span className="film-detail-veil" />
    </div>
    <div className="film-detail-shell">
      <FilmBack />
      <header className="film-detail-hero">
        <div className="film-artwork"><FilmBackdrop task={task} alt={`${title(task)} 横版主图`} onSrc={setBackdropSrc} /></div>
        <FilmPoster task={task} />
      </header>
      <div className="film-detail-heading">
        {meta.dvdid && <p className="film-eyebrow">{meta.dvdid}</p>}
        <h1 data-testid="film-title" title={title(task)}>{title(task)}</h1>
        {!complete && !detailError && <p className="sr-only" role="status">正在加载完整资料</p>}
      </div>
      {riskyCompat && <div className="film-compat-alert" role="alert">
        <ShieldAlert size={18} aria-hidden />
        <div className="film-compat-alert-text">
          <strong>直放兼容性：缺 ctts + B 帧，可能抽搐</strong>
          <span>建议转码或修复 ctts 后再直连播放。</span>
        </div>
        {repairEnabled && <Button className="primary" onClick={() => setRepairDialog(true)}>无损修复</Button>}
        {repairAvailable && !repairEnabled && <Link className="button" to={repairEnablePath}>修复未启用 · 管理员去开启</Link>}
        <Link className="button" to={compatListPath}>{compatListLabel}</Link>
      </div>}
      {detailError ? <div className="film-detail-alert" role="alert">
        <span>完整资料加载失败：{errorMessage(detailError)}</span>
        <Button onClick={() => void refresh()}>重试</Button>
      </div> : null}
      <div className="film-detail-grid">
        <div className="film-detail-actions">
          {playback.isPending && <p className="film-note" role="status">正在查找播放入口…</p>}
          {playback.isError && (playback.error instanceof ApiError && playback.error.status === 404
            ? <p className="film-note" role="status">未匹配到播放入口：{firstSentence(errorMessage(playback.error))}</p>
            : <p className="film-note danger" role="alert">播放入口不可用：{errorMessage(playback.error)}</p>)}
          {links?.map(link => <a key={link.url} href={link.url} target="_blank" rel="noreferrer"
            className="film-play" aria-label={`播放：${playbackLabel(link)}`} title={playbackLabel(link)}>
            <Play size={18} fill="currentColor" aria-hidden /><span>{links.length > 1 ? link.name : '播放'}</span>
          </a>)}
          {noLinks && <p className="film-note" role="status">未找到可用的外部播放入口。</p>}
        </div>
        <div className="film-detail-meta">
          <div className="chips">
            <span className="chip">{stateLabel(task.status)}</span>
            {riskyCompat && <span className="chip compat-chip-risk" title={riskyCompat.risk_label}>
              <ShieldAlert size={13} aria-hidden />缺 ctts + B 帧</span>}
            {!riskyCompat && compatItems.some(item => item.state === 'ok' && item.missing_ctts) &&
              <span className="chip warning" title="缺少 ctts 但未检测到 B 帧，通常可正常播放">
                <AlertTriangle size={13} aria-hidden />缺 ctts（无 B 帧）</span>}
            {collection && <span className={`chip collection-chip collection-${collection.state}`}
              title={collection.reason}>{collectionLabels[collection.state]}{collection.source === 'manual' ? ' · 人工' : ''}</span>}
            {task.metadata_override && <span className="chip">人工资料</span>}
            {fanartSource && (fanartSource.nonstandard || fanartSource.insufficient) &&
              <span className="chip warning" title={`${fanartSource.width} × ${fanartSource.height} · 比例 ${fanartSource.ratio?.toFixed(2) ?? '未知'}`}>
                {fanartSource.insufficient ? '横版主图分辨率不足' : '横版主图非标准'} · {fanartSource.width}×{fanartSource.height}
              </span>}
            {score && <span className="chip film-rating"><Star size={13} fill="currentColor" aria-hidden />评分 {score}<small> / 10</small></span>}
          </div>
          <div className="film-meta-line">
            {meta.publish_date && <span>发行 {meta.publish_date}</span>}
            {duration && <span>时长 {duration}</span>}
            {meta.producer && <span>制作 {meta.producer}</span>}
            {meta.director && <span>导演 {meta.director}</span>}
          </div>
          {genres.length > 0 && <div className="film-tags">{genres.map(genre => <span key={genre}>{genre}</span>)}</div>}
        </div>
      </div>
      <div className="film-detail-body">
        <section className="film-detail-stills" aria-label="剧照区">
          <FilmStills task={task} refresh={refresh} showAll />
        </section>
        <FilmPreview task={task} refresh={refresh} complete={complete} liveDetail={previewLive} />
        <section className="film-detail-section" aria-labelledby="film-summary">
          <h2 id="film-summary">简介</h2>
          <p>{meta.plot || '暂无简介。'}</p>
        </section>
        {versions.length > 0 && <section className="film-detail-section" aria-label="匹配到的版本">
          <h2>匹配到的版本</h2>
          <div className="film-versions">{versions.map(version => <Link key={version.film_id}
            to={filmRoute(version.film_id)} state={filmVersionState(location.state)}>{version.title} · {version.file_label}</Link>)}</div>
        </section>}
        <section className="film-detail-section" aria-labelledby="film-facts">
          <h2 id="film-facts">影片资料</h2>
          <dl className="film-facts">
            {meta.dvdid && <div><dt>番号</dt><dd><FilmCode code={meta.dvdid} /></dd></div>}
            <div><dt>演员{actresses.length > 4 ? `（${actresses.length}）` : ''}</dt>
              <dd className="film-actresses">
                {actresses.length > 0 ? actresses.map(actor => <Link key={actor.key} to={actor.route}>{actor.name}</Link>) : '未记录'}
              </dd>
            </div>
            <div><dt>系列</dt><dd>{series || '未记录'}</dd></div>
            <div><dt>发行日期</dt><dd>{meta.publish_date || '未记录'}</dd></div>
            <div><dt>制作商</dt><dd>{meta.producer || '未记录'}</dd></div>
            <div><dt>发行商</dt><dd>{meta.publisher || '未记录'}</dd></div>
            <div><dt>导演</dt><dd>{meta.director || '未记录'}</dd></div>
            <div><dt>题材</dt><dd>{genres.length ? genres.join(' / ') : '未记录'}</dd></div>
          </dl>
        </section>
        <details className="film-management" ref={management}
          onToggle={event => setManagementOpen(event.currentTarget.open)}>
          <summary>管理与诊断</summary>
          <div className="film-management-body">
            <div className="film-management-actions">
              {task.task_type !== 'media' && task.input_directory && <Link className="button" to={`/organize/${encodeURIComponent(task.id)}`}>准备重新刮削</Link>}
              {folder && <Button onClick={() => void copyPath(folder)}><Copy size={15} aria-hidden />复制文件夹路径</Button>}
            </div>
            {copy && <p role="status">{copy}</p>}
            <Facts values={[['NFO', complete ? nfoLabel(task) : '正在检查…'], ['整理目录', folder]]} />
            <FilmCopy task={task} code={meta.dvdid} refresh={refresh} level={3} />
            {canGenerateStills && <section className="film-local-stills" aria-label="FC2 本地剧照">
              <h3>FC2 本地剧照</h3>
              <p>从本地视频按时长分段抽帧，生成文件与已有剧照并存；重复执行沿用已生成的本地剧照。</p>
              <div className="film-management-actions">
                <Button onClick={() => localStills.mutate()} disabled={localStills.isPending}>
                  {localStills.isPending ? '正在生成…' : '生成本地剧照'}
                </Button>
              </div>
              {stillsMessage && <p role="status" className="film-note">{stillsMessage}</p>}
            </section>}
            <section className="film-collection" aria-label="合集判定">
              <h3>合集判定</h3>
              <p role="status">
                {collection ? <><strong>{collectionLabels[collection.state]}</strong>
                  {collectionSourceText(collection.source)}
                  {collection.reason ? `：${collection.reason}` : ''}
                  {collection.confidence !== null && collection.state !== 'unjudged' ? `（置信度 ${Math.round(collection.confidence * 100)}%）` : ''}
                </> : '正在读取合集判定…'}
              </p>
              <div className="film-management-actions">
                <Button onClick={() => void judgeCollection('collection')} disabled={collectionBusy || collection?.manual === 'collection'}>标记合集</Button>
                <Button onClick={() => void judgeCollection('not_collection')} disabled={collectionBusy || collection?.manual === 'not_collection'}>标记非合集</Button>
                {collection?.manual && <Button onClick={() => void judgeCollection(null)} disabled={collectionBusy}>恢复自动</Button>}
                <Button onClick={() => void judgeCollection('recompute')} disabled={collectionBusy}>重新判定</Button>
              </div>
              {collectionMessage && <p role="status" className="film-note">{collectionMessage}</p>}
            </section>
            <section className="film-compat" aria-label="直放兼容性">
              <h3>直放兼容性</h3>
              {compatibility.isPending && <p role="status" className="film-note">正在读取直放兼容性检测结果…</p>}
              {compatibility.isError && <p role="status" className="film-note">检测结果暂不可用：{errorMessage(compatibility.error)} <Link to={compatListPath}>打开检测面板</Link></p>}
              {compatibility.isSuccess && compatItems.length === 0 && <p role="status" className="film-note">尚未检测到该影片的视频文件（可能未索引或路径未就绪）。<Link to={compatListPath}>查看已检测视频</Link></p>}
              {compatItems.map((item, index) => <div key={`${item.film_id || 'compat'}-${index}`} className={`film-compat-item${item.risk ? ' risk' : ''}`}>
                <div className="chips">
                  <span className={`chip${item.risk ? ' compat-chip-risk' : item.state === 'ok' && item.missing_ctts ? ' warning' : ''}`}>
                    {item.risk ? '高风险：缺 ctts + B 帧，可能抽搐' : item.state === 'ok' ? (item.missing_ctts ? '缺 ctts 但无 B 帧' : '未发现风险') : compatStateLabel(item)}
                  </span>
                  {item.state === 'ok' && item.has_b_frames && <span className="chip">检测到 B 帧</span>}
                  {item.state === 'ok' && item.missing_ctts && <span className="chip">缺少 ctts</span>}
                </div>
                <p className="film-note">{compatItemReason(item)} · {compatMethodLabel(item.detect_method)} · {compatTimeLabel(item.checked_at)}</p>
                {item.path && <p className="film-note">文件：{item.path}</p>}
              </div>)}
              <div className="film-management-actions">
                {repairEnabled && riskyCompat && <Button className="primary" onClick={() => setRepairDialog(true)}>无损修复</Button>}
                {repairAvailable && !repairEnabled && riskyCompat && <Link className="button" to={repairEnablePath}>修复未启用 · 管理员去开启</Link>}
                {admin && repairsStatus.isSuccess && repairsStatus.data && !repairsStatus.data.available &&
                  <span className="film-note">修复功能不可用：{repairsStatus.data.reason || repairsStatus.data.reason_code}</span>}
                <Link className="button" to={compatListPath}>{compatListLabel}</Link>
              </div>
            </section>
            {playback.isError && <p className="error-text">播放诊断：{errorMessage(playback.error)}</p>}
            {managementOpen && <SyncPanel />}
            {managementOpen && task.task_type !== 'media' && <PosterRefresh taskId={task.id} />}
          </div>
        </details>
      </div>
    </div>
    {repairDialog && compatFilmId && <RepairDialog filmIds={[compatFilmId]}
      onClose={() => setRepairDialog(false)}
      onCreated={batchId => { setRepairDialog(false); navigate(`/repairs?batch=${encodeURIComponent(batchId)}`); }} />}
  </article>;
}
