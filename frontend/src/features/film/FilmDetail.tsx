import { useRef, useState } from 'react';
import { ArrowLeft, Copy, ImageOff, Play, Star } from 'lucide-react';
import { Link, useLocation } from 'react-router-dom';
import { ApiError, errorMessage, httpLink, sessionExpired, taskUrl } from '../../api';
import { filmVersionState } from '../../film-summary';
import { actressRoutes, seriesPrefix, seriesRoute } from '../../library-url';
import { useApi } from '../../query';
import type { ImageSearchVersion, Task } from '../../types';
import { Button, Facts, SyncPanel, artwork, filmRoute, list, metadata, stateLabel, title } from '../../ui';
import { FilmStills } from './FilmStills';
import { nfoLabel } from './nfo';
import './film-detail.css';

const playbackLabel = (link: { name: string; item?: string }) => link.item ? `${link.name} · ${link.item}` : link.name;
const firstSentence = (value: string) => value.split(/[。！？]/)[0].trim() || value;

function elapsed(value?: string | number) {
  if (value === undefined || value === null || value === '') return '';
  return /^\d+$/.test(String(value)) ? `${value} 分钟` : String(value);
}

function FilmCover({ task }: { task: Task }) {
  const [attempt, setAttempt] = useState(0);
  const [status, setStatus] = useState('');
  const src = attempt < 2 ? artwork(task, 'cover', 0, attempt === 0) : undefined;
  async function diagnose(value: string) {
    try {
      const response = await fetch(value, { credentials: 'same-origin', headers: { Range: 'bytes=0-0' } });
      if (response.status === 401) {
        setStatus('登录已过期，请重新登录。');
        sessionExpired.dispatchEvent(new Event('expired'));
      } else if (response.status === 403) setStatus('没有读取封面的权限。');
      else if (response.status === 404) setStatus('封面文件不存在。');
      else if (response.ok) setStatus('封面无法解码。');
      else setStatus(`封面加载失败（HTTP ${response.status}）。`);
    } catch { setStatus('封面加载失败，请检查网络。'); }
  }
  if (!src) {
    return <div className="artwork-missing" role="status"><ImageOff size={22} aria-hidden />暂无封面{status && <small>{status}</small>}</div>;
  }
  return <img key={src} data-artwork src={src} alt={`${title(task)} 封面`}
    loading="eager" decoding="async" onError={() => {
      if (attempt === 1) void diagnose(src);
      setAttempt(value => value + 1);
    }} />;
}

function FilmBackdrop({ task }: { task: Task }) {
  const [failed, setFailed] = useState(false);
  if (failed) return null;
  const params = new URLSearchParams({ v: task.updated_at || task.finished_at || '' });
  return <img data-artwork src={`${taskUrl(task.id)}/backdrop?${params}`} alt="" loading="eager"
    decoding="async" onError={() => setFailed(true)} />;
}

export function FilmDetailSkeleton() {
  return <article className="film-detail film-detail-skeleton" aria-busy="true" aria-label="正在加载影片详情">
    <div className="film-backdrop film-detail-backdrop" aria-hidden><span className="film-detail-veil" /></div>
    <div className="film-detail-shell">
      <Link className="film-back" to="/library" aria-label="返回影片库"><ArrowLeft size={18} aria-hidden /></Link>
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

export function FilmDetail({ task, refresh, versions = [], complete = true, detailError }: {
  task: Task; refresh: () => unknown; versions?: ImageSearchVersion[]; complete?: boolean; detailError?: unknown;
}) {
  const location = useLocation();
  const meta = metadata(task);
  const [copy, setCopy] = useState('');
  const [managementOpen, setManagementOpen] = useState(false);
  const management = useRef<HTMLDetailsElement | null>(null);
  const folder = task.progress?.output?.save_dir;
  const series = seriesPrefix(meta.dvdid);
  const seriesLink = seriesRoute(meta.dvdid);
  const actresses = actressRoutes(meta.actress);
  const genres = [...new Set(list(meta.tags || meta.genre).map(value => value.trim()).filter(Boolean))];
  const score = meta.score === undefined || meta.score === null || meta.score === '' ? '' : String(meta.score);
  const duration = elapsed(meta.duration);
  const playback = useApi<{ links: { name: string; url: string; item?: string }[] }>(`${taskUrl(task.id)}/playback`);
  const links = playback.data?.links.flatMap(link => {
    const url = httpLink(link.url);
    return url ? [{ ...link, url }] : [];
  });
  const noLinks = playback.isSuccess && links?.length === 0;
  async function copyPath(value: string) {
    try { await navigator.clipboard.writeText(value); setCopy('已复制文件夹路径。'); }
    catch { setCopy('无法访问剪贴板，请手动复制目录。'); }
  }
  return <article className="film-detail">
    <div className="film-backdrop film-detail-backdrop" aria-hidden>
      <FilmBackdrop task={task} />
      <span className="film-detail-veil" />
    </div>
    <div className="film-detail-shell">
      <Link className="film-back" to="/library" aria-label="返回影片库"><ArrowLeft size={18} aria-hidden /></Link>
      <header className="film-detail-hero">
        <div className="film-artwork"><FilmCover task={task} /></div>
      </header>
      <div className="film-detail-heading">
        {meta.dvdid && <p className="film-eyebrow">{meta.dvdid}</p>}
        <h1 data-testid="film-title" title={title(task)}>{title(task)}</h1>
        {!complete && !detailError && <p className="sr-only" role="status">正在加载完整资料</p>}
      </div>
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
            {task.metadata_override && <span className="chip">人工资料</span>}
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
            {meta.dvdid && <div><dt>番号</dt><dd>{seriesLink
              ? <Link className="film-code-link" to={seriesLink} title={`进入系列：${series}`}>{meta.dvdid}</Link>
              : meta.dvdid}</dd></div>}
            <div><dt>演员{actresses.length > 4 ? `（${actresses.length}）` : ''}</dt>
              <dd className="film-actresses" aria-label="演员">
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
            {playback.isError && <p className="error-text">播放诊断：{errorMessage(playback.error)}</p>}
            {managementOpen && <SyncPanel />}
          </div>
        </details>
      </div>
    </div>
  </article>;
}
