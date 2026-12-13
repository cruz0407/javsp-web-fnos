import { useMutation } from '@tanstack/react-query';
import { RefreshCw } from 'lucide-react';
import { errorMessage, post } from '../../api';
import { useApi } from '../../query';
import { Button, Facts } from '../../ui';

type PosterStatus = {
  task_id: string;
  film: string;
  guid: string;
  source: string;
  manual: boolean;
  poster: { rel: string; version: number; bytes: number };
  pin: { rel: string; version: number; file_exists: boolean };
  reverted: boolean;
  cache: { mounted: boolean; invalidated: number; supported: boolean; note: string };
  can_refresh: boolean;
};

type RefreshResult = {
  ok: boolean;
  film: string;
  mechanism: string;
  poster: { rel: string; version: number; width: number; height: number; bytes: number; sha256: string; url_changed: boolean };
  previous: { rel?: string; bytes?: number };
  references: string[];
  skipped: Record<string, string>;
  manual: boolean;
  old_file_removed: boolean;
  cache: { mounted: boolean; invalidated: number; supported: boolean; note: string };
  boundary: string[];
};

const short = (value?: string) => {
  const name = (value ?? '').split('/').filter(Boolean).pop() ?? '';
  return name || '未记录';
};
const sha = (value?: string) => (value ? `${value.slice(0, 16)}…` : '未记录');

/** One film, one button: point its fnOS poster at a new versioned file. */
export function PosterRefresh({ taskId }: { taskId: string }) {
  const path = `/api/fnos-bridge/poster/status?task_id=${encodeURIComponent(taskId)}`;
  const status = useApi<PosterStatus>(path);
  const refresh = useMutation({
    mutationFn: () => post<RefreshResult>('/api/fnos-bridge/poster/refresh', { task_id: taskId }),
  });
  const data = status.data;
  const result = refresh.data;
  const busy = refresh.isPending;
  return <section className="fnos-poster-refresh" aria-label="飞牛海报强刷">
    <h3>飞牛海报强刷</h3>
    <p className="film-note">
      只改这部影片在飞牛影视里的封面引用：写出一份新的版本化图片文件名，让飞牛重新取图；
      本地海报、人工封面标记和其它影片引用不会被改写。
    </p>
    {status.isError && <p className="error-text" role="alert">读取飞牛封面状态失败 · {errorMessage(status.error)}</p>}
    {!data && status.isPending && <p className="film-note" role="status">正在读取飞牛封面状态…</p>}
    {data && <Facts values={[
      ['飞牛条目', data.film || data.guid],
      ['当前封面', `${short(data.poster.rel)}${data.poster.version ? ` · v${data.poster.version}` : ''}`],
      ['人工封面', data.manual ? '已保护 · 使用当前海报' : '未标记'],
      ['缩略图缓存', data.cache.mounted ? '已挂载 · 可定向清理' : '未挂载 · 未读取缓存'],
    ]} />}
    {data?.cache.note && <p className="film-note" role="status">缓存检测：{data.cache.note}</p>}
    {data?.reverted && <p className="film-note danger" role="alert">
      全库同步已把飞牛封面改回固定路径（{short(data.pin.rel)}）；再次强刷即可换回新地址。
    </p>}
    <div className="film-management-actions">
      <Button onClick={() => refresh.mutate()} disabled={busy || !data?.can_refresh}>
        <RefreshCw size={15} aria-hidden />{busy ? '正在强刷…' : '强刷飞牛海报'}
      </Button>
    </div>
    {refresh.isError && <p className="error-text" role="alert">强刷失败 · {errorMessage(refresh.error)}</p>}
    {result && <div role="status" aria-live="polite">
      <p className="film-note">强刷完成：飞牛封面地址已更换。</p>
      <Facts values={[
        ['新地址', short(result.poster.rel)],
        ['版本', `v${result.poster.version}${result.poster.url_changed ? ' · URL 已更换' : ''}`],
        ['图片', `${result.poster.width}×${result.poster.height} · ${result.poster.bytes} 字节`],
        ['内容校验', sha(result.poster.sha256)],
        ['引用条目', `${result.references.length} 条`],
        ['缓存', result.cache.mounted
          ? `清理 ${result.cache.invalidated} 个缓存文件`
          : '未挂载 · 本次未读取缓存'],
      ]} />
      {result.boundary.map(line => <p className="film-note" key={line}>{line}</p>)}
    </div>}
  </section>;
}