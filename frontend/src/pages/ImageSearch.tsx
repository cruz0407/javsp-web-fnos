import { useEffect, useRef, useState } from 'react';
import { useMutation } from '@tanstack/react-query';
import { ImagePlus } from 'lucide-react';
import { Link } from 'react-router-dom';
import { post } from '../api';
import { client, useApi } from '../query';
import { imageSearchPageMode, imageSearchSettingsPath, type ImageSearchSettings } from '../image-search';
import type { ImageSearchVersion } from '../types';
import { Artwork, Button, Failure, Header, State, filmRoute } from '../ui';

const base = '/api/image-search';
const statusUrl = `${base}/status`;
const formats = ['image/jpeg', 'image/png', 'image/webp'];
type IndexStatus = {
  state: 'waiting' | 'building' | 'paused' | 'ready' | 'error';
  ready: boolean; images: number; films: number; skipped: number; scanned_films: number; detail?: string;
};
type Match = ImageSearchVersion & {
  code: string; kind: 'cover' | 'fanart'; score: number; image_url: string; versions: ImageSearchVersion[];
};
const labels = { waiting: '索引尚未就绪', building: '正在建立索引', paused: '索引已暂停', ready: '索引就绪', error: '索引建立失败' };

export default function ImageSearch({ canManage }: { canManage: boolean }) {
  // The settings request only reads the persisted switch; while disabled the
  // page (including a deep link) never calls the status/query/rebuild APIs and
  // therefore never wakes the index.
  const settings = useApi<ImageSearchSettings>(imageSearchSettingsPath);
  const mode = imageSearchPageMode(settings.data, settings.error, settings.isPending);
  if (mode === 'loading') return <State mode="loading" title="正在读取图搜设置" />;
  if (mode === 'error') return <Failure title="无法读取图搜设置" error={settings.error} retry={settings.refetch} />;
  if (mode === 'disabled') return <>
    <Header title="图搜" description="用相同或近似的封面、剧照查找影片。" />
    <State title="以图搜片未启用" detail="管理员可在「系统设置 → 以图搜片」中启用；启用后服务按需建立图片索引。" />
  </>;
  return <ImageSearchPanel canManage={canManage} />;
}

function ImageSearchPanel({ canManage }: { canManage: boolean }) {
  const [file, setFile] = useState<File>();
  const [preview, setPreview] = useState<string>();
  const [invalid, setInvalid] = useState('');
  const upload = useRef<AbortController>(null);
  const status = useApi<IndexStatus>(statusUrl, data => data?.state === 'building' || data?.state === 'waiting' ? 1000 : 5000);
  const index = status.data;
  const matches = useMutation({ mutationFn: ({ file, signal }: { file: File; signal: AbortSignal }) =>
    post<{ results: Match[] }>(`${base}/query`, file, signal) });
  const manage = useMutation({ mutationFn: (action: 'pause' | 'resume' | 'rebuild') => action === 'rebuild'
    ? post<IndexStatus>(`${base}/rebuild`) : post<IndexStatus>(`${base}/pause`, { paused: action === 'pause' }),
  onSuccess: data => client.setQueryData([statusUrl], data) });
  const enabled = Boolean(index?.ready && index.images > 0 && file);

  useEffect(() => {
    const url = file ? URL.createObjectURL(file) : undefined;
    setPreview(url);
    return () => { if (url) URL.revokeObjectURL(url); };
  }, [file]);
  useEffect(() => () => upload.current?.abort(), []);

  function select(next?: File) {
    if (!next) return;
    upload.current?.abort();
    matches.reset();
    const error = !formats.includes(next.type) ? '请选择 JPEG、PNG 或 WebP 图片。'
      : !next.size || next.size > 8 * 1024 * 1024 ? '图片大小须在 1 字节至 8 MiB 之间。' : '';
    setInvalid(error);
    setFile(error ? undefined : next);
  }

  function search() {
    if (!file || !enabled || matches.isPending) return;
    upload.current = new AbortController();
    matches.mutate({ file, signal: upload.current.signal });
  }

  return <>
    <Header title="图搜" description="用相同或近似的封面、剧照查找影片。" />
    <section className="panel image-search-panel" aria-labelledby="index-title">
      <div className="section-heading"><h2 id="index-title">图片索引</h2>
        <span className="chip" role="status">{index ? labels[index.state] : '正在读取索引状态'}</span></div>
      {status.isError && <Failure title="索引状态读取失败" error={status.error} retry={status.refetch} />}
      {index?.detail && <p className="error-text" role="alert">{index.detail}</p>}
      {index?.state === 'building' && <p>本轮已检查 {index.scanned_films} 部影片。</p>}
      {index?.ready && <p>已索引 {index.films} 部影片 · {index.images} 张图片{index.skipped ? ` · 本轮跳过 ${index.skipped} 项` : ''}</p>}
      {index?.state === 'ready' && !index.images && <p>索引中没有图片</p>}
      {canManage && index && <div className="actions">
        <Button onClick={() => manage.mutate(index.state === 'paused' ? 'resume' : 'pause')} disabled={manage.isPending}>
          {index.state === 'paused' ? '继续索引' : '暂停索引'}</Button>
        <Button onClick={() => manage.mutate('rebuild')} disabled={manage.isPending}>重建索引</Button>
      </div>}
      {manage.isError && <Failure title="索引操作失败" error={manage.error} />}
    </section>
    <form className="panel image-search-panel" onSubmit={event => { event.preventDefault(); search(); }}>
      <div className="image-drop" onDragOver={event => { if (event.dataTransfer.types.includes('Files')) event.preventDefault(); }}
        onDrop={event => { event.preventDefault(); select(event.dataTransfer.files[0]); }}
        onPaste={event => { const pasted = event.clipboardData.files[0]; if (pasted) { event.preventDefault(); select(pasted); } }}>
        <label className="file-input"><ImagePlus size={20} aria-hidden />选择图片
          <input type="file" accept={formats.join(',')} aria-describedby="image-formats"
            onChange={event => { select(event.target.files?.[0]); event.target.value = ''; }} />
        </label>
        <p id="image-formats">支持拖入图片，或聚焦文件输入后粘贴。JPEG、PNG、WebP，最大 8 MiB。</p>
      </div>
      {invalid && <p role="alert" className="error-text">{invalid}</p>}
      {file && <div className="image-preview">
        {preview && <img src={preview} alt="待查询图片" />}<span>{file.name}</span>
      </div>}
      <Button className="primary" type="submit" disabled={!enabled || matches.isPending}>开始图搜</Button>
    </form>
    {matches.isPending && <State title="正在查找匹配图片" mode="loading" />}
    {matches.isError && <Failure title="图搜失败" error={matches.error} retry={enabled ? search : undefined} />}
    {matches.data && (matches.data.results.length > 0
      ? <section aria-label="匹配影片" className="image-search-results"><h2>匹配影片</h2><div className="poster-grid">
        {matches.data.results.map(item => <article key={item.film_id} className="poster-card">
          <Link to={filmRoute(item.film_id)} aria-label={item.title}
            state={item.versions.length ? { imageSearchVersions: [item, ...item.versions] } : undefined}>
            <Artwork src={item.image_url} alt={item.kind === 'cover' ? '匹配封面' : '匹配剧照'} />
            <div className="poster-caption"><h3 title={item.title}>{item.title}</h3>
              {item.code && <span>{item.code}</span>}<small>{item.kind === 'cover' ? '封面' : '剧照'} · 相似度 {Math.round(item.score * 100)}%</small>
            </div>
          </Link>
        </article>)}
      </div></section>
      : <State title="没有找到匹配图片" detail="可以换一张封面或剧照再试。" />)}
  </>;
}
