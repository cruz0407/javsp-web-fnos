import { useState } from 'react';
import { useMutation } from '@tanstack/react-query';
import { ArrowLeft, Copy, ImageOff, Play } from 'lucide-react';
import { Link, useLocation, useParams } from 'react-router-dom';
import { ApiError, errorMessage, httpLink, post, sessionExpired, taskUrl } from '../api';
import { useApi, useTask } from '../query';
import type { ImageSearchVersion, Task } from '../types';
import { Artwork, Button, Facts, Failure, Modal, State, SyncPanel, artwork, filmRoute, list, metadata, stateLabel, title } from '../ui';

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
  const [still, setStill] = useState<number>();
  const [copy, setCopy] = useState('');
  const folder = task.progress?.output?.save_dir;
  const count = task.fanart_count || 0;
  const tags = [...new Set([...list(meta.actress), ...list(meta.tags || meta.genre)])];
  const playback = useApi<{ links: { name: string; url: string; item?: string }[] }>(`${taskUrl(task.id)}/playback`);
  const retry = useMutation({ mutationFn: () => post(`${taskUrl(task.id)}/images/retry`), onSuccess: refresh });
  const links = playback.data?.links.flatMap(link => {
    const url = httpLink(link.url);
    return url ? [{ ...link, url }] : [];
  });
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
        <div className="chips"><span className="chip">{stateLabel(task.status)}</span>{task.metadata_override && <span className="chip">人工资料</span>}
          {tags.map(tag => <span className="chip" key={tag}>{tag}</span>)}
        </div>
        <p className="film-line">{[meta.publish_date, meta.producer, meta.publisher, meta.director].filter(Boolean).join(' · ')}</p>
        <div className="actions">
          {task.task_type !== 'media' && task.input_directory && <Link className="button" to={`/organize/${encodeURIComponent(task.id)}`}>准备重新刮削</Link>}
          {folder && <Button onClick={() => void copyPath(folder)}><Copy size={15} aria-hidden />复制文件夹路径</Button>}
        </div>
        <p>播放入口优先使用已绑定的媒体服务，其次为飞牛影视。</p>
        {copy && <p role="status">{copy}</p>}
        <div className="playback-entry">
          {playback.isPending && <p role="status">正在查找播放入口…</p>}
          {playback.isError && (playback.error instanceof ApiError && playback.error.status === 404
            ? <p role="status">未匹配到播放入口：{playback.error.message}</p>
            : <p role="alert" className="error-text">播放入口不可用：{errorMessage(playback.error)}</p>)}
          {links && (links.length
            ? <div className="actions">{links.map(link => <a key={link.url} href={link.url} target="_blank" rel="noreferrer" className="button primary">
              <Play size={15} aria-hidden /><span title={playbackLabel(link)}>{playbackLabel(link)} ↗</span></a>)}</div>
            : <p role="status">未找到可用的外部播放入口。</p>)}
        </div>
      </div>
    </article>
    <section className="panel gallery"><div className="section-heading"><h2>剧照</h2><span>{count} 张</span></div>
      {count ? <div className="stills">{Array.from({ length: count }, (_, index) => <button type="button" className="still" key={index} aria-label={`查看剧照 ${index + 1}`} onClick={() => setStill(index)}>
        <Artwork src={artwork(task, 'fanart', index)} />
      </button>)}</div> : <p>暂无剧照。</p>}
      {(task.image_retry_available || task.image_retry_running) && <Button disabled={retry.isPending || task.image_retry_running} onClick={() => retry.mutate()}>{task.image_retry_running ? '正在重试图片…' : '重试失败图片'}</Button>}
      {retry.isError && <p className="error-text" role="alert">{errorMessage(retry.error)}</p>}
      {still !== undefined && <Modal title={`剧照 ${still + 1}`} onClose={() => setStill(undefined)}>
        <div className="lightbox"><Artwork src={artwork(task, 'fanart', still)} alt={`剧照 ${still + 1}`} lazy={false} /></div>
        <div className="actions"><Button disabled={still === 0} onClick={() => setStill(still - 1)}>上一张</Button>
          <Button disabled={still + 1 >= count} onClick={() => setStill(still + 1)}>下一张</Button><Button onClick={() => setStill(undefined)}>关闭</Button></div>
      </Modal>}
    </section>
    <section className="panel"><h2>影片资料</h2>{meta.plot && <p>{meta.plot}</p>}<Facts values={[
      ['发行日期', meta.publish_date], ['制作商', meta.producer], ['发行商', meta.publisher], ['导演', meta.director], ['NFO', reportedNfo(task)], ['整理目录', folder],
    ]} /></section>
    <SyncPanel />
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
