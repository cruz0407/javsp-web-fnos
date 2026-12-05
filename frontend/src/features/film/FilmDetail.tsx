import { useRef, useState } from 'react';
import {
  ArrowLeft, ChevronRight, Copy, ImageOff, Images, Play, RefreshCw, Settings2, Star, Users,
} from 'lucide-react';
import { Link, useLocation } from 'react-router-dom';
import { ApiError, errorMessage, httpLink, sessionExpired, taskUrl } from '../../api';
import { actressRoutes, seriesRoute } from '../../library-url';
import { useApi } from '../../query';
import type { ImageSearchVersion, Task } from '../../types';
import { Button, Facts, SyncPanel, artwork, filmRoute, list, metadata, stateLabel, title } from '../../ui';
import { FilmStills } from './FilmStills';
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
  return <img data-artwork src={artwork(task, 'cover', 0, true)} alt="" loading="lazy"
    decoding="async" onError={() => setFailed(true)} />;
}

function reportedNfo(task: Task) {
  if (task.availability?.nfo === false) return '索引报告缺少 NFO';
  const file = task.file_organizer?.generated_files?.find(value => /\.nfo$/i.test(value));
  if (file) return `任务报告已生成 · ${file}`;
  return task.availability?.nfo ? '索引报告已存在' : '无 NFO 记录';
}

export function FilmDetail({ task, refresh, versions = [] }: {
  task: Task; refresh: () => unknown; versions?: ImageSearchVersion[];
}) {
  const location = useLocation();
  const meta = metadata(task);
  const [copy, setCopy] = useState('');
  const [managementOpen, setManagementOpen] = useState(false);
  const management = useRef<HTMLDetailsElement | null>(null);
  const facts = useRef<HTMLElement | null>(null);
  const stills = useRef<HTMLElement | null>(null);
  const folder = task.progress?.output?.save_dir;
  const series = typeof meta.series === 'string' ? meta.series.trim() : '';
  const seriesLink = series ? seriesRoute(series, meta.producer) : undefined;
  const actresses = actressRoutes(meta.actress);
  const genres = [...new Set(list(meta.tags || meta.genre).map(value => value.trim()).filter(Boolean))];
  const score = meta.score === undefined || meta.score === null || meta.score === '' ? '' : String(meta.score);
  const duration = elapsed(meta.duration);
  const scrollBehavior = window.matchMedia('(prefers-reduced-motion: reduce)').matches ? 'auto' : 'smooth';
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
  function openManagement() {
    const element = management.current;
    if (!element) return;
    element.open = true;
    element.scrollIntoView({ block: 'center', behavior: scrollBehavior });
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
      </div>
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
          <div className="film-tools" role="group" aria-label="详情操作">
            <button type="button" aria-label="查看演员" title="查看演员" onClick={() => facts.current?.scrollIntoView({ block: 'start', behavior: scrollBehavior })}><Users size={18} aria-hidden /></button>
            <button type="button" aria-label="查看剧照" title="查看剧照" onClick={() => stills.current?.scrollIntoView({ block: 'start', behavior: scrollBehavior })}><Images size={18} aria-hidden /></button>
            <button type="button" aria-label="管理与诊断" title="管理与诊断" onClick={openManagement}><Settings2 size={18} aria-hidden /></button>
            <button type="button" aria-label="刷新详情" title="刷新详情" onClick={() => void refresh()}><RefreshCw size={18} aria-hidden /></button>
            {folder && <button type="button" aria-label="复制文件夹路径" title="复制文件夹路径" onClick={() => void copyPath(folder)}><Copy size={18} aria-hidden /></button>}
          </div>
          {copy && <p className="film-note" role="status">{copy}</p>}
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
          {seriesLink && <Link className="film-series-card" to={seriesLink} title={`系列：${series}`}>
            <span className="film-series-card-name">系列 · {series}</span><ChevronRight size={16} aria-hidden />
          </Link>}
          {genres.length > 0 && <div className="film-tags">{genres.map(genre => <span key={genre}>{genre}</span>)}</div>}
        </div>
      </div>
      <div className="film-detail-body">
        <section className="film-detail-stills" ref={stills} aria-label="剧照区">
          <FilmStills task={task} refresh={refresh} />
        </section>
        <section className="film-detail-section" aria-labelledby="film-summary">
          <h2 id="film-summary">简介</h2>
          <p>{meta.plot || '暂无简介。'}</p>
        </section>
        {versions.length > 0 && <section className="film-detail-section" aria-label="匹配到的版本">
          <h2>匹配到的版本</h2>
          <div className="film-versions">{versions.map(version => <Link key={version.film_id}
            to={filmRoute(version.film_id)} state={location.state}>{version.title} · {version.file_label}</Link>)}</div>
        </section>}
        <section className="film-detail-section" ref={facts} aria-labelledby="film-facts">
          <h2 id="film-facts">影片资料</h2>
          <dl className="film-facts">
            {meta.dvdid && <div><dt>番号</dt><dd>{meta.dvdid}</dd></div>}
            <div><dt>演员{actresses.length > 4 ? `（${actresses.length}）` : ''}</dt>
              <dd className="film-actresses" aria-label="演员">
                {actresses.length > 0 ? actresses.map(actor => <Link key={actor.key} to={actor.route}>{actor.name}</Link>) : '未记录'}
              </dd>
            </div>
            <div><dt>系列</dt><dd>{seriesLink
              ? <span className="film-series"><Link to={seriesLink}>{series}</Link></span>
              : '未记录'}</dd></div>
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
            <Facts values={[['NFO', reportedNfo(task)], ['整理目录', folder]]} />
            {playback.isError && <p className="error-text">播放诊断：{errorMessage(playback.error)}</p>}
            {managementOpen && <SyncPanel />}
          </div>
        </details>
      </div>
    </div>
  </article>;
}
