"""Offline checks for bounded requests and atomic artwork downloads."""
import io
from pathlib import Path
import sys
import tempfile
from datetime import timedelta
from types import SimpleNamespace
import unittest
from unittest.mock import Mock, patch

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / 'vendor/JavSP'))
from PIL import Image
from javsp.web import base
from javsp import network_budget as budget
import requests
import importlib
translation = importlib.import_module('javsp.web.translate')


def response(body=b'', status=200, headers=None):
    from requests import Response
    result = Response()
    result.status_code = status
    result.reason = 'Too Many Requests' if status == 429 else 'Error'
    result.headers.update(headers or {})
    result.raw = io.BytesIO(body)
    result.url = 'https://example.test/file'
    return result


class DownloadTests(unittest.TestCase):
    def setUp(self):
        self.temp = self.enterContext(tempfile.TemporaryDirectory())
        self.target = Path(self.temp) / 'cover.jpg'
        self.target.write_bytes(b'previous image')
        self.enterContext(patch.object(base, 'read_proxy', return_value={}))
        self.enterContext(patch.object(base, 'progress_enabled', return_value=True))
        self.enterContext(patch.object(base, 'Cfg', return_value=SimpleNamespace(network=SimpleNamespace(timeout=timedelta(seconds=5)))))

    def test_http_error_or_invalid_image_preserves_existing_destination(self):
        for data, status in ((b'not found', 404), (b'<html>login</html>', 200)):
            with self.subTest(status=status), patch.object(base.requests, 'get', return_value=response(data, status)):
                with self.assertRaises(Exception):
                    base.download('https://example.test/cover.jpg', str(self.target))
                self.assertEqual(self.target.read_bytes(), b'previous image')
                self.assertEqual(list(Path(self.temp).iterdir()), [self.target])

    def test_partial_response_preserves_destination(self):
        with patch.object(base.requests, 'get', return_value=response(b'partial', headers={'Content-Length': '100'})):
            with self.assertRaises(Exception):
                base.urlretrieve('https://example.test/asset.zip', str(self.target))
        self.assertEqual(self.target.read_bytes(), b'previous image')

    def test_direct_http_download_keeps_previous_file_and_cleans_its_partial_on_short_body(self):
        from javsp.organization import OrganizationTransaction

        incomplete = response(b'ignored', headers={'Content-Length': '100'})
        target_dir = self.target.parent

        def chunks(*_):
            part, = target_dir.glob('.javsp-image-*.part')
            self.assertEqual(part.parent, target_dir)
            yield b'partial image bytes'
            self.assertEqual(self.target.read_bytes(), b'previous image')

        with OrganizationTransaction(target_dir, 'always') as transaction:
            with patch.object(base.requests, 'get', return_value=incomplete), patch.object(base, 'response_chunks', side_effect=chunks):
                with self.assertRaisesRegex(ValueError, 'Incomplete download'):
                    base.download('https://example.test/cover.jpg', str(self.target), transaction=transaction)
            self.assertEqual(self.target.read_bytes(), b'previous image')
            self.assertFalse(list(target_dir.glob('*.part')))
            transaction.commit()

    def test_oversized_remote_and_local_downloads_preserve_destination(self):
        source = Path(self.temp) / 'local.jpg'
        source.write_bytes(b'12345')
        with patch.object(base, 'MAX_IMAGE_BYTES', 4):
            for value in (str(source), 'https://example.test/cover.jpg'):
                with self.subTest(value=value), patch.object(base.requests, 'get', return_value=response(b'12345')):
                    with self.assertRaisesRegex(ValueError, 'maximum allowed size'):
                        base.download(value, str(self.target))
                    self.assertEqual(self.target.read_bytes(), b'previous image')

    def test_local_invalid_image_preserves_destination(self):
        source = Path(self.temp) / 'source.jpg'
        source.write_bytes(b'invalid')
        with self.assertRaises(Exception):
            base.download(str(source), str(self.target))
        self.assertEqual(self.target.read_bytes(), b'previous image')

    def test_valid_remote_and_local_images_replace_atomically(self):
        image = io.BytesIO()
        Image.new('RGB', (8, 8), 'red').save(image, format='PNG')
        with patch.object(base.requests, 'get', return_value=response(image.getvalue())) as get:
            base.download('https://example.test/image', str(self.target))
        self.assertEqual(self.target.read_bytes(), image.getvalue())
        self.assertTrue(all(value > 0 for value in get.call_args.kwargs['timeout']))
        source = Path(self.temp) / 'local.png'
        source.write_bytes(image.getvalue())
        base.download(str(source), str(self.target))
        self.assertEqual(self.target.read_bytes(), image.getvalue())


class BudgetTests(unittest.TestCase):
    def test_request_timeout_respects_configured_read_timeout(self):
        clock = [0]
        with patch.object(budget.time, 'monotonic', side_effect=lambda: clock[0]):
            self.assertEqual(budget.request_timeout(60), (10.0, 60.0))
            with budget.network_deadline(40):
                self.assertEqual(budget.request_timeout(60), (10.0, 40.0))

    def test_streaming_deadline_expires_and_response_is_closed(self):
        class SlowBody(io.BytesIO):
            def read1(self, amount):
                clock[0] += 2
                return super().read1(amount)
        clock = [0]
        remote = response(b'body')
        remote.raw = SlowBody(b'body')
        with patch.object(budget.time, 'monotonic', side_effect=lambda: clock[0]):
            with self.assertRaises(requests.Timeout):
                budget.bounded_request(lambda *args, **kwargs: remote, 'url', timeout=1)
        self.assertTrue(remote.raw.closed)

    def test_nested_deadlines_prevent_followup_requests_and_restore_context(self):
        clock = [0]
        get = Mock(return_value=response(b'ok'))
        with patch.object(budget.time, 'monotonic', side_effect=lambda: clock[0]):
            with budget.network_deadline(3):
                with budget.network_deadline(50):
                    clock[0] = 4
                    with self.assertRaises(requests.Timeout):
                        budget.bounded_request(get, 'url')
                with self.assertRaises(requests.Timeout):
                    budget.check_deadline()
            budget.check_deadline()
        get.assert_not_called()

    def test_scraper_failure_does_not_retry_after_deadline(self):
        clock = [0]
        def scraper_get(*args, **kwargs):
            clock[0] = 5
            raise RuntimeError('challenge failed')
        client = object.__new__(base.Request)
        client.scraper = SimpleNamespace(get=scraper_get)
        monitored = client._scraper_monitor(scraper_get)
        with patch.object(budget.time, 'monotonic', side_effect=lambda: clock[0]), patch.object(base.requests, 'get') as fallback:
            with budget.network_deadline(3), self.assertRaises(requests.Timeout):
                monitored('url', timeout=(1, 1))
        fallback.assert_not_called()

    def test_response_size_limit_closes_response(self):
        remote = response(b'12345')
        with self.assertRaisesRegex(ValueError, 'maximum allowed size'):
            budget.bounded_request(lambda *args, **kwargs: remote, 'url', max_bytes=4)
        self.assertTrue(remote.raw.closed)


class TranslationTests(unittest.TestCase):
    def test_google_rate_limit_has_finite_retry_count(self):
        attempts = []
        def get(*args, **kwargs):
            attempts.append(kwargs)
            if len(attempts) > 4:
                raise AssertionError('unbounded Google retry loop')
            return response(b'{}', status=429)
        with patch.object(translation.requests, 'get', side_effect=get), patch.object(translation, 'read_proxy', return_value={}), patch.object(translation.time, 'sleep'):
            result = translation.google_trans('text')
        self.assertEqual(result['error_code'], 429)
        self.assertLessEqual(len(attempts), 3)
        self.assertTrue(all('timeout' in call for call in attempts))

    def test_google_failure_uses_anonymous_mymemory_with_utf8_chunks(self):
        source = '日' * 200
        calls = []

        def get(url, **kwargs):
            params = kwargs['params']
            self.assertEqual(url, 'https://api.mymemory.translated.net/get')
            self.assertEqual(params['langpair'], 'ja|zh-CN')
            self.assertNotIn('key', params)
            self.assertLessEqual(len(params['q'].encode()), 500)
            calls.append(params['q'])
            return response(b'{"responseStatus":200,"responseData":{"translatedText":"ok"}}')

        engines = [translation.GoogleTranslateEngine(name='google'), SimpleNamespace(name='mymemory')]
        with patch.object(translation, 'google_trans', return_value={'error_code': 429, 'error_msg': 'limited'}), \
             patch.object(translation.requests, 'get', side_effect=get):
            result, attempts = translation.translate_with_engines(source, engines)
        self.assertEqual(result['trans'], 'okok')
        self.assertEqual(result['engine'], 'mymemory')
        self.assertEqual([item['engine'] for item in attempts], ['google'])
        self.assertEqual(''.join(calls), source)

    def test_every_translation_backend_sets_timeout(self):
        functions = [(translation.baidu_translate, ('text', 'id', 'key')),
                     (translation.bing_translate, ('text', 'key')),
                     (translation.claude_translate, ('text', 'key')),
                     (translation.openai_translate, ('text', 'https://example.test', 'key', 'model'))]
        for function, args in functions:
            with self.subTest(function=function.__name__), patch.object(translation.requests, 'post', return_value=response(b'{}')) as post:
                function(*args)
                self.assertIn('timeout', post.call_args.kwargs)


if __name__ == '__main__':
    unittest.main()
