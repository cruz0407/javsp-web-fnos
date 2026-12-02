"""Map verified SakuraMedia movie deliveries into the existing JavSP pipeline."""
from pathlib import Path

from .sakura_host import PluginError, configured_host


def collect(movie, assets, progress):
    from javsp.datatype import MovieInfo

    if not movie.dvdid:
        return {}, None
    host = configured_host()
    for plugin_id in host.enabled('metadata'):
        source = f'sakura.{plugin_id}'
        progress('crawler', name=source, status='running')
        try:
            payload = assets.enter_context(host.movie(plugin_id, movie.dvdid))
        except PluginError as exc:
            progress('crawler', name=source, status='not_found' if exc.code == 'empty' else 'failed', reason=str(exc))
            continue
        except OSError:
            progress('crawler', name=source, status='failed', reason=str(PluginError('io_error', plugin_id)))
            continue
        info = MovieInfo(movie)
        info.title = payload['title']
        info.plot = payload['summary']
        info.producer = payload['maker_name']
        info.director = payload['director_name']
        info.serial = payload['series_name']
        info.publish_date = payload['release_date']
        info.duration = str(payload['duration_minutes'])
        info.actress = list(dict.fromkeys(actor['name'] for actor in payload['actors']))
        info.genre = list(dict.fromkeys(tag.strip() for tag in payload['tags'] if tag.strip()))
        info.url = payload['source_url']
        info.cover = info.big_cover = payload['cover_image_path']
        info.preview_pics = payload['plot_image_paths']
        progress('crawler', name=source, status='success', dvdid=movie.dvdid, title=info.title, url=info.url)
        directory = Path(info.cover).parent
        return {source: info}, directory
    return {}, None


def public_images(values, local_stage):
    if local_stage is None:
        return values
    return [value for value in values if not Path(value).is_relative_to(local_stage)]
