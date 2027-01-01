import { useEffect, useState } from 'react';
import { artworkUrl } from './artwork';
import './film-cover.css';

/**
 * Compatibility/repair surfaces reuse the existing authenticated artwork
 * endpoint: `/api/tasks/{filmId}/cover/0` (portrait derivative, private
 * cache, ETag by file mtime/size). No new backend field is required.
 */
const FILM_COVER_VERSION = 'compat';

export const filmCoverUrl = (filmId: string, width = 320) =>
  artworkUrl(filmId, FILM_COVER_VERSION, 'cover', 0, true, width);

export const filmCoverSrcSet = (filmId: string) =>
  `${filmCoverUrl(filmId, 320)} 320w, ${filmCoverUrl(filmId, 480)} 480w`;

export const filmCoverSizes = '(min-width: 1100px) 240px, (min-width: 700px) 30vw, 46vw';

/**
 * Poster with a JavSP branded placeholder when a film has no cover or the
 * authenticated request fails (never an unrelated image).
 */
export function FilmCover({ filmId, title, className, lazy = true }: {
  filmId?: string; title: string; className?: string; lazy?: boolean;
}) {
  const [failed, setFailed] = useState(false);
  useEffect(() => { setFailed(false); }, [filmId]);
  const base = className ? `film-cover ${className}` : 'film-cover';
  if (!filmId || failed) {
    return <div className={`${base} film-cover-placeholder`} role="img" aria-label={`${title} 暂无封面`}>
      <img src="/assets/javsp-logo.png" alt="" width={34} height={34} />
      <span>暂无封面</span>
    </div>;
  }
  return <div className={base}>
    <img src={filmCoverUrl(filmId)} srcSet={filmCoverSrcSet(filmId)} sizes={filmCoverSizes}
      alt={`${title} 封面`} loading={lazy ? 'lazy' : 'eager'} decoding="async"
      onError={() => setFailed(true)} />
  </div>;
}
