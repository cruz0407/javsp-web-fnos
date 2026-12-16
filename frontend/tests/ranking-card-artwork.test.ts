import assert from 'node:assert/strict';
import { test } from 'node:test';
import { catalogArtwork, catalogPoster } from '../src/catalog-artwork.ts';

const poster = 'https://pics.dmm.co.jp/mono/movie/adult/h_068mxgs1459/h_068mxgs1459ps.jpg';
const wide = 'https://pics.dmm.co.jp/mono/movie/adult/h_068mxgs1459/h_068mxgs1459pl.jpg';
const ranking = {
  code: 'MXGS-1459', title: 'Top', cover: poster, source: 'javlibrary_top',
  owned: false, film_id: null, source_cover: poster, source_fanart: wide, backdrop: '',
};

void test('unowned ranking cards show the derived wide fanart and fall back to the source poster', () => {
  assert.equal(catalogPoster(ranking), poster);
  assert.deepEqual(catalogArtwork(ranking, true), { src: wide, fallbackSrc: poster });
  assert.deepEqual(catalogArtwork({ ...ranking, source_fanart: '' }, true), { src: poster });
  assert.deepEqual(catalogArtwork({ ...ranking, source_fanart: undefined }, true), { src: poster });
  assert.deepEqual(catalogArtwork({ ...ranking, source_fanart: 'javascript:alert(1)' }, true), { src: poster });
  assert.deepEqual(catalogArtwork({ ...ranking, source_cover: '' }, true), { src: wide, fallbackSrc: poster });
});

void test('portrait and subscription contexts never switch to the wide ranking fanart', () => {
  assert.deepEqual(catalogArtwork(ranking, false), { src: poster });
});

void test('owned ranking cards keep the local backdrop fanart first', () => {
  const owned = {
    ...ranking, owned: true, film_id: 'film-1',
    cover: '/api/tasks/film-1/cover/0?thumbnail=true', backdrop: '/api/tasks/film-1/backdrop',
  };
  assert.equal(catalogPoster(owned), '/api/tasks/film-1/cover/0?thumbnail=true');
  assert.deepEqual(catalogArtwork(owned, true), {
    src: '/api/tasks/film-1/backdrop?width=480',
    srcSet: '/api/tasks/film-1/backdrop?width=480 480w, /api/tasks/film-1/backdrop?width=768 768w',
    sizes: '(min-width: 1280px) 384px, (min-width: 720px) 45vw, 92vw',
    fallbackSrc: poster,
  });
  assert.deepEqual(catalogArtwork(owned, false), { src: '/api/tasks/film-1/cover/0?thumbnail=true' });
  assert.deepEqual(catalogArtwork({ ...owned, backdrop: '', source_cover: '' }, true), {
    src: '/api/tasks/film-1/backdrop?width=480',
    srcSet: '/api/tasks/film-1/backdrop?width=480 480w, /api/tasks/film-1/backdrop?width=768 768w',
    sizes: '(min-width: 1280px) 384px, (min-width: 720px) 45vw, 92vw',
    fallbackSrc: undefined,
  });
});