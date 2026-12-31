import { useEffect } from 'react';
import { useLocation, useParams } from 'react-router-dom';
import { taskUrl } from '../api';
import { filmSummary } from '../film-summary';
import { client, useTask } from '../query';
import { FilmDetail, FilmDetailSkeleton } from '../features/film/FilmDetail';
import type { FilmLocationState, ImageSearchVersion } from '../types';
import { Failure } from '../ui';

export default function Film({ admin = false }: { admin?: boolean }) {
  const { id } = useParams();
  const location = useLocation();
  const state = location.state as FilmLocationState | null; // HashRouter state from our own links
  const query = useTask(id);
  // Fast switching/leaving must abort the previous detail fetch instead of
  // letting the server finish a full still-gallery decode for a page nobody
  // reads. React Query's queryFn already forwards this query's AbortSignal to
  // request(); cancelQueries aborts it and reverts the inactive query.
  useEffect(() => {
    if (!id) return;
    const path = taskUrl(id);
    return () => { void client.cancelQueries({ queryKey: [path], exact: true }); };
  }, [id]);
  // The library link carries its list summary: paint with it while the detail
  // request runs. A direct link has no summary and waits behind the skeleton.
  const summary = filmSummary(state, id);
  const task = query.data ?? summary;
  if (!task) {
    if (query.isError) return <Failure title="影片详情加载失败" error={query.error} retry={query.refetch} />;
    return <FilmDetailSkeleton />;
  }
  const versions: ImageSearchVersion[] | undefined = state?.imageSearchVersions;
  const otherVersions = versions?.some(version => version.film_id === id)
    ? versions.filter(version => version.film_id !== id) : [];
  return <FilmDetail key={task.id} task={task} refresh={query.refetch} versions={otherVersions}
    complete={Boolean(query.data)} detailError={query.isError ? query.error : undefined} admin={admin} />;
}
