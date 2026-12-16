// Discovery ranking cards use a wide 3:2 frame. Owned films show the local wide
// fanart through the authenticated backdrop endpoint; unowned cards have no
// local film, so they show the feed's own wide fanart when the source poster
// has one (DMM publishes a portrait `ps.jpg` next to its wide `pl.jpg` jacket),
// then the feed image, and only then the placeholder.
import { httpLink, taskUrl } from './api.ts';
import type { CatalogFilm } from './types.ts';

// Discovery ranking's owned cards use the wide backdrop endpoint (bounded
// derivatives, private session cookie) and fall back to the ranking's own image.
const backdropTier = (base: string, width: number) => `${base}${base.includes('?') ? '&' : '?'}width=${width}`;

export const catalogPoster = (item: CatalogFilm) => item.film_id && item.cover.startsWith(`/api/tasks/${encodeURIComponent(item.film_id)}/`)
  ? item.cover : httpLink(item.cover);

// Only the discovery ranking's wide cards ask for fanart. Subscription cards
// and every other portrait context keep the owned local poster.
export function catalogArtwork(item: CatalogFilm, fanart: boolean) {
  const poster = catalogPoster(item);
  if (!fanart) return { src: poster };
  if (!item.owned || !item.film_id) {
    const wide = httpLink(item.source_fanart);
    // Ranking cards fall back to the upstream poster image; local discovery
    // cards keep their own local cover instead of turning into a placeholder.
    return wide ? { src: wide, fallbackSrc: httpLink(item.source_cover) || poster } : { src: poster };
  }
  const backdrop = item.backdrop || `${taskUrl(item.film_id)}/backdrop`;
  return {
    src: backdropTier(backdrop, 480),
    srcSet: `${backdropTier(backdrop, 480)} 480w, ${backdropTier(backdrop, 768)} 768w`,
    sizes: '(min-width: 1280px) 384px, (min-width: 720px) 45vw, 92vw',
    // Ranking cards fall back to the upstream image; local discovery cards
    // keep their own local cover instead of turning into a placeholder.
    fallbackSrc: httpLink(item.source_cover) || (item.source === 'local' ? poster : undefined),
  };
}