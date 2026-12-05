import { useLocation, useParams } from 'react-router-dom';
import { useTask } from '../query';
import { FilmDetail } from '../features/film/FilmDetail';
import type { ImageSearchVersion } from '../types';
import { Failure, State } from '../ui';

export default function Film() {
  const { id } = useParams();
  const { state } = useLocation();
  const query = useTask(id);
  if (query.isError) return <Failure title="影片详情加载失败" error={query.error} retry={query.refetch} />;
  if (!query.data) return <State title="正在加载影片" mode="loading" />;
  const versions: ImageSearchVersion[] | undefined = state?.imageSearchVersions;
  const otherVersions = versions?.some(version => version.film_id === id)
    ? versions.filter(version => version.film_id !== id) : [];
  return <FilmDetail key={query.data.id} task={query.data} refresh={query.refetch} versions={otherVersions} />;
}
