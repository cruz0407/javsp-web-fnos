import { Link } from 'react-router-dom';
import { seriesParts } from '../../library-url';
import { useApi } from '../../query';
import type { GroupList } from '../../types';
import { Artwork } from '../../ui';

/** Lightweight header for one actress or series, reusing the library list below. */
export function CollectionHeader({ by, group }: { by: 'actress' | 'series'; group: string }) {
  const parts = by === 'series' ? seriesParts(group) : { name: group, producer: '' };
  const params = new URLSearchParams({ by, group, limit: '1' });
  const info = useApi<GroupList>(`/api/tasks/overview-groups?${params}`);
  const entry = info.data?.groups[0];
  const name = entry?.name || parts.name;
  const producer = entry?.producer ?? parts.producer;
  const count = entry?.count;
  const avatar = by === 'actress' ? entry?.avatar_id : undefined;
  const countText = count != null ? `${count} 部影片`
    : info.isError ? '影片数量读取失败'
      : info.isSuccess ? '0 部影片' : '正在统计影片数量…';
  return <header className="collection-header">
    {avatar && <div className="collection-avatar" aria-hidden="true">
      <Artwork src={`/api/avatars/${encodeURIComponent(avatar)}`} lazy={false} />
    </div>}
    <div className="collection-heading">
      <p className="collection-kind">{by === 'actress' ? '女优' : '系列'}</p>
      <h1>{name}</h1>
      <p className="collection-meta"><span>{countText}</span>{producer && <span className="collection-producer">制作商 · {producer}</span>}</p>
    </div>
    <Link className="button" to="/library">返回影片库</Link>
  </header>;
}
