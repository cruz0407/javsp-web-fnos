import { useState } from 'react';
import { ArrowLeft, Copy, ImageOff, Play } from 'lucide-react';
import { Link, useLocation, useParams } from 'react-router-dom';
import { ApiError, errorMessage, httpLink, sessionExpired, taskUrl } from '../api';
import { actressRoutes, seriesRoute } from '../library-url';
import { useApi, useTask } from '../query';
import { FilmStills } from '../features/film/FilmStills';
import type { ImageSearchVersion, Task } from '../types';
import { Button, Facts, Failure, State, SyncPanel, artwork, filmRoute, list, metadata, stateLabel, title } from '../ui';

const playbackLabel = (link: { name: string; item?: string }) => link.item ? `${link.name} · ${link.item}` : link.name;

function FilmCover({ task, backdrop = false }: { task: Task; backdrop?: boolean }) {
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
    if (backdrop) return null;
    return <div className="artwork-missing" role="status"><ImageOff size={22} aria-hidden />暂无封面{status && <small>{status}</small>}</div>;
  }
  return <img key={src} data-artwork src={src} alt={backdrop ? '' : `${title(task)} 封面`}
    loading={backdrop ? 'lazy' : 'eager'} decoding="async" onError={() => {
      if (attempt === 1) void diagnose(src);
      setAttempt(value => value + 1);
    }} />;
}

function reportedNfo(task: Task) {
  if (task.availability?.nfo === false) return '索引报告缺少 NFO';
  const file = task.file_organizer?.generated_files?.find(value => /\.nfo$/i.test(value));
  if (file) return `任务报告已生成 · ${file}`;
  return task.availability?.nfo ? '索引报告已存在' : '无 NFO 记录';
}

function Detail({ task, refresh }: { task: Task; refresh: () => unknown }) {
  const meta = metadata(task);
  const [copy, setCopy] = useState('');
  const [managementOpen, setManagementOpen] = useState(false);
  const folder = task.progress?.output?.save_dir;
  const series = typeof meta.series === 'string' ? meta.series.trim() : '';
  const seriesLink = series ? seriesRoute(series, meta.producer) : undefined;
  const actresses = actressRoutes(meta.actress);
  const genres = [...new Set(list(meta.tags || meta.genre).map(value => value.trim()).filter(Boolean))];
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
  return <>
    <article className="film-hero">
      <div className="film-backdrop"><FilmCover task={task} backdrop /></div>
      <div className="film-artwork"><FilmCover task={task} /></div>
      <div className="film-info">
        <Link className="back-link" to="/library"><ArrowLeft size={16} aria-hidden />影片库</Link>
        {meta.dvdid && <p className="film-code">{meta.dvdid}</p>}<h1>{title(task)}</h1>
        {seriesLink && <p className="film-series"><span className="film-label">系列</span><Link to={seriesLink}>{series}</Link></p>}
        {actresses.length > 0 && <div className="film-actresses" aria-label="演员"><span className="film-label">演员</span>
          <div className="film-links">{actresses.map(actor => <Link key={actor.key} to={actor.route}>{actor.name}</Link>)}</div>
        </div>}
        <div className="chips"><span className="chip">{stateLabel(task.status)}</span>{task.metadata_override && <span className="chip">人工资料</span>}</div>
        <div className="playback-entry">
          {playback.isPending && <p role="status">正在查找播放入口…</p>}
          {playback.isError && (playback.error instanceof ApiError && playback.error.status === 404
            ? <p role="status">未匹配到播放入口：{errorMessage(playback.error)}</p>
            : <p role="alert" className="error-text">播放入口不可用：{errorMessage(playback.error)}</p>)}
          {links && (links.length
            ? <div className="actions">{links.map(link => <a key={link.url} href={link.url} target="_blank" rel="noreferrer" className="button primary">
              <Play size={15} aria-hidden /><span title={playbackLabel(link)}>{playbackLabel(link)} ↗</span></a>)}</div>
            : noLinks ? <p role="status">未找到可用的外部播放入口。</p> : null)}
        </div>
        <p className="film-line">{[meta.publish_date, meta.producer, meta.publisher, meta.director].filter(Boolean).join(' · ')}</p>
      </div>
    </article>
    <FilmStills task={task} refresh={refresh} />
    <section className="panel"><h2>影片资料</h2>{meta.plot && <p>{meta.plot}</p>}<Facts values={[
      ['题材', genres.join(' / ')], ['发行日期', meta.publish_date], ['制作商', meta.producer], ['发行商', meta.publisher], ['导演', meta.director],
    ]} /></section>
    <details className="panel film-management" onToggle={event => setManagementOpen(event.currentTarget.open)}>
      <summary>管理与诊断</summary>
      <div className="film-management-body">
        <div className="actions">
          {task.task_type !== 'media' && task.input_directory && <Link className="button" to={`/organize/${encodeURIComponent(task.id)}`}>准备重新刮削</Link>}
          {folder && <Button onClick={() => void copyPath(folder)}><Copy size={15} aria-hidden />复制文件夹路径</Button>}
        </div>
        {copy && <p role="status">{copy}</p>}
        <Facts values={[['NFO', reportedNfo(task)], ['整理目录', folder]]} />
        {playback.isError && <p className="error-text">播放诊断：{errorMessage(playback.error)}</p>}
        {managementOpen && <SyncPanel />}
      </div>
    </details>
  </>;
}

export default function Film() {
  const { id } = useParams();
  const { state } = useLocation();
  const query = useTask(id);
  if (query.isError) return <Failure title="影片详情加载失败" error={query.error} retry={query.refetch} />;
  if (!query.data) return <State title="正在加载影片" mode="loading" />;
  const versions: ImageSearchVersion[] | undefined = state?.imageSearchVersions;
  return <>
    {versions?.some(version => version.film_id === id) && <section className="panel film-versions" aria-label="匹配到的版本">
      <h2>匹配到的版本</h2>
      <div className="actions">{versions.filter(version => version.film_id !== id).map(version =>
        <Link key={version.film_id} to={filmRoute(version.film_id)} state={state} className="button">
          {version.title} · {version.file_label}
        </Link>)}
      </div>
    </section>}
    <Detail key={query.data.id} task={query.data} refresh={query.refetch} />
  </>;
}
