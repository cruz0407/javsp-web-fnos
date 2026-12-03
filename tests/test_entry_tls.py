"""Direct-TLS listener settings stay opt-in and fail closed on partial input."""
import io
import os
import tempfile
import unittest
from pathlib import Path
from unittest.mock import MagicMock, patch

from javsp_web import app_supervisor, browser_manager, entry_tls


class EntryTlsTests(unittest.TestCase):
    def setUp(self):
        self.directory = Path(self.enterContext(tempfile.TemporaryDirectory(prefix='entry-tls-')))
        self.cert = self.directory / 'server.crt'
        self.key = self.directory / 'server.key'
        self.cert.write_text('certificate', encoding='utf8')
        self.key.write_text('private key', encoding='utf8')

    def options(self, cert: str, key: str) -> dict[str, str]:
        environ = {entry_tls.CERT_ENV: cert, entry_tls.KEY_ENV: key}
        return entry_tls.tls_options(environ)

    def test_plain_http_needs_no_tls_settings(self):
        self.assertEqual(self.options('', ' '), {})
        self.assertFalse(entry_tls.tls_enabled({}))

    def test_both_files_enable_the_tls_listener(self):
        self.assertEqual(self.options(str(self.cert), str(self.key)),
                         {'ssl_certfile': str(self.cert), 'ssl_keyfile': str(self.key)})
        self.assertTrue(entry_tls.tls_enabled({entry_tls.CERT_ENV: str(self.cert), entry_tls.KEY_ENV: str(self.key)}))
        self.assertEqual(entry_tls.internal_scheme({entry_tls.CERT_ENV: str(self.cert), entry_tls.KEY_ENV: str(self.key)}), 'https')

    def test_dual_listener_keeps_main_http_and_opens_second_tls_port(self):
        environ = {entry_tls.CERT_ENV: str(self.cert), entry_tls.KEY_ENV: str(self.key),
                   entry_tls.PORT_ENV: '8090', entry_tls.TLS_PORT_ENV: '8091'}
        plan = entry_tls.plan_listeners(environ)
        self.assertTrue(plan.dual_tls)
        self.assertEqual((plan.host, plan.http_port, plan.tls_port), ('127.0.0.1', 8090, 8091))
        self.assertEqual(plan.tls_options, {'ssl_certfile': str(self.cert), 'ssl_keyfile': str(self.key)})
        self.assertTrue(entry_tls.dual_tls_enabled(environ))
        self.assertEqual(entry_tls.internal_scheme(environ), 'http')

    def test_certificate_without_tls_port_keeps_single_tls_mode(self):
        environ = {entry_tls.CERT_ENV: str(self.cert), entry_tls.KEY_ENV: str(self.key),
                   entry_tls.PORT_ENV: '8443'}
        plan = entry_tls.plan_listeners(environ)
        self.assertFalse(plan.dual_tls)
        self.assertEqual(plan.http_port, 8443)
        self.assertIsNone(plan.tls_port)
        self.assertFalse(entry_tls.dual_tls_enabled(environ))
        self.assertEqual(entry_tls.internal_scheme(environ), 'https')

    def test_dual_listener_settings_fail_closed(self):
        cases = (
            ({entry_tls.TLS_PORT_ENV: '8091'}, '必须同时设置'),
            ({entry_tls.CERT_ENV: str(self.cert), entry_tls.KEY_ENV: str(self.key),
              entry_tls.PORT_ENV: '8090', entry_tls.TLS_PORT_ENV: '8090'}, '不能与'),
            ({entry_tls.CERT_ENV: str(self.cert), entry_tls.KEY_ENV: str(self.key),
              entry_tls.TLS_PORT_ENV: 'https'}, '1-65535'),
            ({entry_tls.CERT_ENV: str(self.cert), entry_tls.KEY_ENV: str(self.key),
              entry_tls.TLS_PORT_ENV: '70000'}, '1-65535'),
        )
        for environ, message in cases:
            with self.assertRaisesRegex(ValueError, message):
                entry_tls.plan_listeners(environ)

    def test_plain_http_plan_defaults_to_8090(self):
        plan = entry_tls.plan_listeners({})
        self.assertEqual((plan.host, plan.http_port, plan.tls_port), ('127.0.0.1', 8090, None))
        self.assertEqual(plan.tls_options, {})
        self.assertEqual(entry_tls.internal_scheme({}), 'http')

    def test_partial_settings_fail_closed(self):
        for cert, key in ((str(self.cert), ''), ('', str(self.key))):
            with self.assertRaisesRegex(ValueError, '必须同时设置'):
                self.options(cert, key)

    def test_missing_certificate_or_key_file_is_rejected(self):
        for cert, key, label in ((str(self.cert), str(self.directory / 'missing.key'), entry_tls.KEY_ENV),
                                 (str(self.directory / 'missing.crt'), str(self.key), entry_tls.CERT_ENV)):
            with self.assertRaisesRegex(ValueError, label):
                self.options(cert, key)

    def test_supervisor_health_probe_follows_listener_scheme(self):
        class Reply(io.BytesIO):
            status = 200

        child = MagicMock()
        child.poll.return_value = None
        opener = MagicMock()
        opener.open.return_value.__enter__.side_effect = lambda: Reply(b'{"version":"1.0"}')
        with patch.object(app_supervisor.urllib.request, 'build_opener', return_value=opener), \
                patch.object(app_supervisor.time, 'sleep'):
            with patch.dict(os.environ, {entry_tls.CERT_ENV: str(self.cert), entry_tls.KEY_ENV: str(self.key)}):
                self.assertTrue(app_supervisor.health_ready(child, '1.0', '8443'))
            self.assertTrue(opener.open.call_args.args[0].startswith('https://127.0.0.1:8443/'))
            with patch.dict(os.environ, {entry_tls.CERT_ENV: '', entry_tls.KEY_ENV: ''}):
                self.assertTrue(app_supervisor.health_ready(child, '1.0', '8090'))
            self.assertTrue(opener.open.call_args.args[0].startswith('http://127.0.0.1:8090/'))
            with patch.dict(os.environ, {entry_tls.CERT_ENV: str(self.cert), entry_tls.KEY_ENV: str(self.key),
                                         entry_tls.TLS_PORT_ENV: '8091'}):
                self.assertTrue(app_supervisor.health_ready(child, '1.0', '8090'))
            self.assertTrue(opener.open.call_args.args[0].startswith('http://127.0.0.1:8090/'))

    def test_manual_browser_loopback_follows_listener_scheme(self):
        manager = browser_manager.BrowserManager()
        with patch.dict(os.environ, {entry_tls.CERT_ENV: '', entry_tls.KEY_ENV: ''}):
            self.assertTrue(manager.register_scope('plain')['JAVSP_MANUAL_BROWSER_URL'].startswith('http://127.0.0.1:'))
        with patch.dict(os.environ, {entry_tls.CERT_ENV: str(self.cert), entry_tls.KEY_ENV: str(self.key)}):
            self.assertTrue(manager.register_scope('tls')['JAVSP_MANUAL_BROWSER_URL'].startswith('https://127.0.0.1:'))
        manager.shutdown()


if __name__ == '__main__':
    unittest.main()
