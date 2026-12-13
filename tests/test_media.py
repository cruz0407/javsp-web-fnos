import unittest
from unittest.mock import Mock, patch

import requests

from javsp_web import media


class MediaTests(unittest.TestCase):
    def setUp(self):
        self.server = {'id': 'local-config-id', 'name': 'Cinema', 'type': 'jellyfin',
                       'url': 'http://media.test:8096', 'external_url': 'https://play.test/jellyfin',
                       'api_key': 'test-secret', 'libraries': ['movies']}
        media.clear_catalog_cache()
        self.addCleanup(media.clear_catalog_cache)

    def response(self, data, status=200):
        response = Mock(status_code=status)
        response.json.return_value = data
        if status >= 400:
            response.raise_for_status.side_effect = requests.HTTPError('secret in upstream URL', response=response)
        return response

    def test_jellyfin_uses_standard_auth_and_no_query_key(self):
        with patch.object(media.requests, 'get', return_value=self.response([{'ItemId': 'movies', 'Name': 'Movies', 'Locations': ['/media/movies']}])) as get:
            libraries = media.list_media_libraries(self.server)
        headers = get.call_args.kwargs['headers']
        self.assertIn('Token="test-secret"', headers['Authorization'])
        self.assertEqual(headers['X-Emby-Token'], 'test-secret')
        self.assertNotIn('api_key', get.call_args.kwargs['params'])
        self.assertEqual(libraries[0]['locations'], ['/media/movies'])

    def test_jellyfin_media_folders_fallback(self):
        with patch.object(media.requests, 'get', side_effect=[self.response({}, 403), self.response({'Items': [{'Id': 'movies', 'Name': 'Movies', 'Path': '/media/movies'}]})]) as get:
            libraries = media.list_media_libraries(self.server)
        self.assertTrue(get.call_args.args[0].endswith('/Library/MediaFolders'))
        self.assertEqual(libraries[0]['id'], 'movies')

    def test_movie_summary_maps_series_and_preserves_raw_actor_values(self):
        libraries = [{'id': 'movies', 'name': 'Movies', 'locations': ['/media/movies']}]
        item = {'Id': 'movie-1', 'Name': '标题', 'Overview': '媒体库简介', 'Path': '/media/movies/ABC-123/video.mkv',
                'SeriesName': '系列 / 第一弹', 'People': [
                    {'Type': 'Actor', 'Name': ' Alice '}, {'Type': 'Actor', 'Name': 'Bea & 花子'}]}
        with patch.object(media, 'list_media_servers', return_value=[self.server]), \
             patch.object(media, 'list_media_libraries', return_value=libraries), \
             patch.object(media.requests, 'get', return_value=self.response({'Items': [item], 'TotalRecordCount': 1})):
            movies, errors = media.catalog_movies()
        self.assertEqual(errors, [])
        metadata = movies[0]['progress']['metadata']
        self.assertEqual(metadata['series'], '系列 / 第一弹')
        self.assertEqual(metadata['plot'], '媒体库简介')
        self.assertEqual(metadata['actress'], [' Alice ', 'Bea & 花子'])

    def test_media_summary_without_series_keeps_it_empty(self):
        libraries = [{'id': 'movies', 'name': 'Movies', 'locations': ['/media/movies']}]
        item = {'Id': 'movie-2', 'Name': '标题', 'Path': '/media/movies/ABC-124/video.mkv', 'People': []}
        with patch.object(media, 'list_media_servers', return_value=[self.server]), \
             patch.object(media, 'list_media_libraries', return_value=libraries), \
             patch.object(media.requests, 'get', return_value=self.response({'Items': [item], 'TotalRecordCount': 1})):
            movies, _ = media.catalog_movies()
        self.assertEqual(movies[0]['progress']['metadata']['series'], '')

    def test_catalog_copy_only_updates_confirmed_fields(self):
        item = {'Id': 'movie-1', 'Name': 'Old title', 'Overview': 'Old plot',
                'People': [{'Type': 'Actor', 'Name': 'Alice'}], 'Studios': [{'Name': 'Studio'}],
                'ProviderIds': {'JavSPDVDID': 'ABC-123', 'JavSPPublisher': 'Publisher'}}
        target = ({'media_reference': {'item_id': 'movie-1'}}, self.server, 'http://media.test/Items/movie-1')
        with patch.object(media, '_catalog_target', return_value=target), \
             patch.object(media, 'clear_catalog_cache'), \
             patch.object(media.requests, 'get', return_value=self.response({'Items': [item]})), \
             patch.object(media.requests, 'post', return_value=self.response({})) as post:
            result = media.update_catalog_copy('media-x', {'title': 'New title'})
        sent = post.call_args.kwargs['json']
        self.assertEqual((sent['Name'], sent['Overview']), ('New title', 'Old plot'))
        self.assertEqual((sent['People'], sent['Studios'], sent['ProviderIds']),
                         (item['People'], item['Studios'], item['ProviderIds']))
        self.assertEqual(result['metadata'], {'title': 'New title'})

    def test_playback_uses_bound_library_external_url_and_real_server_id(self):
        task = {'progress': {'output': {'save_dir': 'F:/organized/ABC-123'}, 'metadata': {'dvdid': 'ABC-123'}}}
        libraries = [{'id': 'movies', 'name': 'Movies', 'locations': ['/media/movies']}]
        mappings = [{'source_path': '/media/movies', 'target_path': 'F:/organized'}]
        with patch.object(media, 'list_media_servers', return_value=[self.server]), patch.object(media, 'list_path_mappings', return_value=mappings), \
             patch.object(media, 'list_media_libraries', return_value=libraries), \
             patch.object(media.requests, 'get', side_effect=[self.response({'Items': [{'Id': 'movie-123', 'Path': '/media/movies/ABC-123/video.mkv'}]}), self.response({'Id': 'real-server-id'})]) as get:
            links = media.playback_links(task)
        self.assertEqual(links[0]['url'], 'https://play.test/jellyfin/web/#/details?id=movie-123&serverId=real-server-id')
        self.assertEqual(get.call_args_list[0].kwargs['params']['ParentId'], 'movies')
        self.assertNotIn('test-secret', links[0]['url'])

    def test_playback_does_not_use_unbound_libraries_or_partial_path_prefix(self):
        for folder, selected in [('/media/movies-other/ABC-123', ['movies']), ('/media/movies/ABC-123', ['other'])]:
            with patch.object(media, 'list_media_servers', return_value=[self.server | {'libraries': selected}]), \
                 patch.object(media, 'list_path_mappings', return_value=[]), \
                 patch.object(media, 'list_media_libraries', return_value=[{'id': 'movies', 'name': 'Movies', 'locations': ['/media/movies']}]), \
                 patch.object(media.requests, 'get') as get:
                self.assertEqual(media.playback_links({'input_directory': folder}), [])
                get.assert_not_called()

    def test_playback_accepts_external_web_page_urls(self):
        for kind, route in [('jellyfin', '/web/#/details?'), ('emby', '/web/index.html#!/item?')]:
            for suffix in ('', '/web/', '/web/index.html#!/home'):
                with self.subTest(kind=kind, suffix=suffix), \
                     patch.object(media, 'list_media_servers', return_value=[self.server | {'type': kind, 'external_url': 'https://play.test/proxy' + suffix}]), \
                     patch.object(media, 'list_path_mappings', return_value=[]), \
                     patch.object(media, 'list_media_libraries', return_value=[{'id': 'movies', 'name': 'Movies', 'locations': ['/movies']}]), \
                     patch.object(media.requests, 'get', side_effect=[self.response({'Items': [{'Id': '1', 'Path': '/movies/ABC-123/video.mkv'}]}), self.response({'Id': 'server'})]):
                    links = media.playback_links({'input_directory': '/movies/ABC-123'})
                self.assertEqual(links[0]['url'], 'https://play.test/proxy' + route + 'id=1&serverId=server')

    def test_overview_libraries_map_paths_and_cache_lookups(self):
        media._LIBRARY_CACHE.clear()
        self.addCleanup(media._LIBRARY_CACHE.clear)
        libraries = [{'id': 'movies', 'name': 'Movies', 'locations': ['/media/movies']}, {'id': 'tv', 'name': 'TV', 'locations': ['/media/tv']}]
        mappings = [{'source_path': '/media', 'target_path': 'F:\\organized'}]
        with patch.object(media, 'list_media_servers', return_value=[self.server]), patch.object(media, 'list_path_mappings', return_value=mappings), \
                patch.object(media, 'list_media_libraries', return_value=libraries) as lookup:
            first = media.overview_libraries()
            second = media.overview_libraries()
        lookup.assert_called_once()
        self.assertEqual(first, second)
        self.assertEqual(first, [{'key': 'local-config-id:movies', 'name': 'Movies', 'server': 'Cinema', 'roots': ['/media/movies', 'F:/organized/movies']}])
        media._LIBRARY_CACHE.clear()
        with patch.object(media, 'list_media_servers', return_value=[self.server]), patch.object(media, 'list_path_mappings', return_value=[]), \
                patch.object(media, 'list_media_libraries', side_effect=requests.ConnectionError('down')):
            self.assertEqual(media.overview_libraries(), [])

    def test_unreachable_server_keeps_last_good_snapshot_and_reports_error(self):
        libraries = [{'id': 'movies', 'name': 'Movies', 'locations': ['/media/movies']}]
        item = {'Id': 'movie-1', 'Name': '标题', 'Path': '/media/movies/ABC-123/video.mkv'}
        with patch.object(media, 'list_media_servers', return_value=[self.server]), \
             patch.object(media, 'list_media_libraries', return_value=libraries), \
             patch.object(media.requests, 'get', return_value=self.response({'Items': [item], 'TotalRecordCount': 1})):
            first, first_errors = media.catalog_movies()
        self.assertEqual(first_errors, [])
        media._FILM_CACHE[media._film_key(self.server)] = (0, first, [])
        with patch.object(media, 'list_media_servers', return_value=[self.server]), \
             patch.object(media, 'list_media_libraries', side_effect=requests.ConnectionError('down')):
            during, during_errors = media.catalog_movies()
        self.assertEqual([movie['id'] for movie in during], [movie['id'] for movie in first])
        self.assertEqual(len(during_errors), 1)
        self.assertIn('Cinema', during_errors[0])
        self.assertEqual(media._FILM_CACHE[media._film_key(self.server)][1][0]['id'], first[0]['id'])

        media.clear_catalog_cache()
        with patch.object(media, 'list_media_servers', return_value=[self.server]), \
             patch.object(media, 'list_media_libraries', return_value=libraries), \
             patch.object(media.requests, 'get', return_value=self.response({'Items': [item], 'TotalRecordCount': 1})):
            restored, restored_errors = media.catalog_movies()
        self.assertEqual(restored_errors, [])
        self.assertEqual(restored[0]['id'], first[0]['id'])

    def test_connection_errors_do_not_leak_credentials(self):
        error = requests.HTTPError('secret URL', response=Mock(status_code=401))
        self.assertIn('401', media.connection_error(error))
        self.assertNotIn('secret', media.connection_error(error))
        self.assertNotIn('secret', media.connection_error(requests.ConnectionError('secret URL')))

    def test_catalog_cover_thumbnail_requests_a_decodable_small_image(self):
        image = Mock(status_code=200, content=b'image', headers={'Content-Type': 'image/jpeg'})
        with patch.object(media, '_catalog_target', return_value=({}, self.server, 'https://media.test/Items/movie')), \
             patch.object(media.requests, 'get', return_value=image) as get:
            media.catalog_image('media-example', 'cover', 0, thumbnail=True)
            self.assertEqual(get.call_args.kwargs['params'], {'MaxWidth': 360, 'MaxHeight': 540})
            media.catalog_image('media-example', 'cover', 0)
            self.assertEqual(get.call_args.kwargs['params'], {'MaxWidth': 1200})

    def test_media_sessions_filters_non_controllable_clients(self):
        libraries = [{'id': 'movies', 'name': 'Movies', 'locations': ['/media/movies']}]
        items = {'Items': [{'Id': 'movie-123', 'Path': '/media/movies/ABC-123/video.mkv'}]}
        info = {'Id': 'server-id'}
        sessions = [
            {'Id': 'web-1', 'Client': 'Jellyfin Web', 'DeviceName': 'Browser', 'SupportsRemoteControl': True,
             'Capabilities': {'SupportsMediaControl': True, 'PlayableMediaTypes': ['Video']}},
            {'Id': 'music-1', 'Client': 'Music', 'SupportsRemoteControl': True,
             'Capabilities': {'SupportsMediaControl': True, 'PlayableMediaTypes': ['Audio']}},
            {'Id': 'no-control', 'Client': 'Other', 'SupportsRemoteControl': False,
             'Capabilities': {'SupportsMediaControl': False, 'PlayableMediaTypes': ['Video']}},
        ]
        with patch.object(media, 'list_media_servers', return_value=[self.server]), patch.object(media, 'list_path_mappings', return_value=[]), \
             patch.object(media, 'list_media_libraries', return_value=libraries), patch.object(media.requests, 'get', side_effect=[self.response(items), self.response(info), self.response(sessions)]):
            result = media.media_sessions({'progress': {'output': {'save_dir': '/media/movies/ABC-123'}, 'metadata': {'dvdid': 'ABC-123'}}})
        self.assertEqual([item['session_id'] for item in result], ['web-1'])

    def playback_task(self, folder='/media/movies/ABC-123'):
        return {'progress': {'output': {'save_dir': folder}, 'metadata': {'dvdid': 'ABC-123'}}}

    def test_repeat_playback_reads_reuse_the_cached_library_list(self):
        libraries = [{'id': 'movies', 'name': 'Movies', 'locations': ['/media/movies']}]
        items = self.response({'Items': [{'Id': 'movie-123', 'Path': '/media/movies/ABC-123/video.mkv'}]})
        info = self.response({'Id': 'server-id'})
        with patch.object(media, 'list_media_servers', return_value=[self.server]), \
             patch.object(media, 'list_path_mappings', return_value=[]), \
             patch.object(media, 'list_media_libraries', return_value=libraries) as lookup, \
             patch.object(media.requests, 'get', side_effect=[items, info]) as get:
            first = media.playback_links(self.playback_task())
            second = media.playback_links(self.playback_task())
        self.assertEqual(first, second)
        lookup.assert_called_once()
        # One item search plus one server identity read for both opens.
        self.assertEqual(get.call_count, 2)

    def test_playback_cache_clears_with_the_catalog_cache(self):
        libraries = [{'id': 'movies', 'name': 'Movies', 'locations': ['/media/movies']}]
        item = self.response({'Items': [{'Id': 'movie-123', 'Path': '/media/movies/ABC-123/video.mkv'}]})
        info = self.response({'Id': 'server-id'})
        with patch.object(media, 'list_media_servers', return_value=[self.server]), \
             patch.object(media, 'list_path_mappings', return_value=[]), \
             patch.object(media, 'list_media_libraries', return_value=libraries), \
             patch.object(media.requests, 'get', side_effect=[item, info, item, info]) as get:
            media.playback_links(self.playback_task())
            media.clear_catalog_cache()
            media.playback_links(self.playback_task())
        self.assertEqual(get.call_count, 4)

    def test_playback_cache_is_scoped_to_one_folder(self):
        libraries = [{'id': 'movies', 'name': 'Movies', 'locations': ['/media/movies']}]
        first = self.response({'Items': [{'Id': 'movie-123', 'Path': '/media/movies/ABC-123/video.mkv'}]})
        second = self.response({'Items': [{'Id': 'movie-456', 'Path': '/media/movies/ABC-456/video.mkv'}]})
        info = self.response({'Id': 'server-id'})
        with patch.object(media, 'list_media_servers', return_value=[self.server]), \
             patch.object(media, 'list_path_mappings', return_value=[]), \
             patch.object(media, 'list_media_libraries', return_value=libraries), \
             patch.object(media.requests, 'get', side_effect=[first, info, second]) as get:
            links = [media.playback_links(self.playback_task(f'/media/movies/{code}'))[0]['url']
                     for code in ('ABC-123', 'ABC-456')]
        self.assertIn('id=movie-123', links[0])
        self.assertIn('id=movie-456', links[1])
        # The second film still searches the library instead of reusing the first match.
        self.assertEqual(get.call_count, 3)

    def test_unreachable_server_keeps_the_last_good_playback_link(self):
        libraries = [{'id': 'movies', 'name': 'Movies', 'locations': ['/media/movies']}]
        item = self.response({'Items': [{'Id': 'movie-123', 'Path': '/media/movies/ABC-123/video.mkv'}]})
        info = self.response({'Id': 'server-id'})
        with patch.object(media, 'list_media_servers', return_value=[self.server]), \
             patch.object(media, 'list_path_mappings', return_value=[]), \
             patch.object(media, 'list_media_libraries', return_value=libraries), \
             patch.object(media.requests, 'get', side_effect=[item, info]):
            first = media.playback_links(self.playback_task())
        with patch.object(media, 'list_media_servers', return_value=[self.server]), \
             patch.object(media, 'list_path_mappings', return_value=[]), \
             patch.object(media, 'list_media_libraries', side_effect=requests.ConnectionError('down')) as lookup:
            second = media.playback_links(self.playback_task())
        self.assertEqual(first, second)
        lookup.assert_not_called()

    def test_failed_library_read_is_not_retried_inside_the_failure_window(self):
        with patch.object(media, 'list_media_servers', return_value=[self.server]), \
             patch.object(media, 'list_path_mappings', return_value=[]), \
             patch.object(media, 'list_media_libraries', side_effect=requests.ConnectionError('down')) as lookup:
            for _ in range(2):
                with self.assertRaises(requests.ConnectionError):
                    media.playback_links(self.playback_task())
        # The second open reports the same failure without waiting on the server again.
        lookup.assert_called_once()

    def test_seek_media_uses_jellyfin_start_position_ticks_and_session_guard(self):
        libraries = [{'id': 'movies', 'name': 'Movies', 'locations': ['/media/movies']}]
        item_response = self.response({'Items': [{'Id': 'movie-123', 'Path': '/media/movies/ABC-123/video.mkv'}]})
        info_response = self.response({'Id': 'server-id'})
        sessions_response = self.response([{'Id': 'web-1', 'SupportsRemoteControl': True,
                                             'Capabilities': {'SupportsMediaControl': True, 'PlayableMediaTypes': ['Video']}}])
        post = self.response({}, 204)
        with patch.object(media, 'list_media_servers', return_value=[self.server]), patch.object(media, 'list_path_mappings', return_value=[]), \
             patch.object(media, 'list_media_libraries', return_value=libraries), \
             patch.object(media.requests, 'get', side_effect=[item_response, info_response, sessions_response]) as get, \
             patch.object(media.requests, 'post', return_value=post) as send:
            media.seek_media({'progress': {'output': {'save_dir': '/media/movies/ABC-123'}, 'metadata': {'dvdid': 'ABC-123'}}}, 'local-config-id', 'web-1', 1815)
        # Seek resolves the item once, then reads the sessions of that same item.
        self.assertEqual(get.call_count, 3)
        self.assertEqual(send.call_args.kwargs['params']['startPositionTicks'], 1815 * 10_000_000)
        self.assertEqual(send.call_args.kwargs['params']['playCommand'], 'PlayNow')


if __name__ == '__main__':
    unittest.main()
