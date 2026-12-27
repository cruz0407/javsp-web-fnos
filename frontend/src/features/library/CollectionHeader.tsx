import { useCallback, useEffect, useRef, useSyncExternalStore } from 'react';
import { Link } from 'react-router-dom';
import { request } from '../../api';
import { seriesPrefix } from '../../library-url';
import { client, getRecordsVersion, subscribeRecords, useApi, useManualRefreshTarget } from '../../query';
import { manualRefreshPath } from '../../query-scope';
import type { GroupList } from '../../types';
import { Artwork } from '../../ui';

/** Lightweight header for one actress or series, reusing the library list below. */
export function CollectionHeader({ by, group, active = true }: {
  by: 'actress' | 'series'; group: string; active?: boolean;
}) {
  const params = new URLSearchParams({ by, group, limit: '1' });
  const path = `/api/tasks/overview-groups?${params}`;
  const info = useApi<GroupList>(path);
  const { refetch } = info;
  // The header has no poll: a landed record write (bumped by the workbench or
  // the library probe) reloads this one group so the count and avatar follow.
  const recordsVersion = useSyncExternalStore(subscribeRecords, getRecordsVersion, getRecordsVersion);
  const seenRecords = useRef(recordsVersion);
  useEffect(() => {
    if (!active || recordsVersion === seenRecords.current) return;
    seenRecords.current = recordsVersion;
    void refetch();
  }, [active, recordsVersion, refetch]);
  // The library refresh button bypasses the availability TTL once.
  useManualRefreshTarget(useCallback(async () => {
    if (!active) return;
    const fresh = await request<GroupList>(manualRefreshPath(path));
    client.setQueryData([path], fresh);
  }, [active, path]));
  const entry = info.data?.groups[0];
  const name = entry?.name || (by === 'series' ? seriesPrefix(group) || group : group);
  const producer = by === 'series' ? '' : entry?.producer ?? '';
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
    <Link className="button" to={by === 'actress' ? `/library?${new URLSearchParams({ by })}` : '/library'}>返回影片库</Link>
  </header>;
}
