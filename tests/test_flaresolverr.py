"""Offline browser-service integration: synthetic HTML, no real site credentials."""
import io
import json
import os
import sys
import unittest
import threading
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from types import SimpleNamespace as NS
from unittest.mock import Mock, patch
from datetime import timedelta

import requests

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / 'vendor/JavSP'))
from javsp.web import base


def response(body='<html><title>Movie</title></html>', status=200, headers=None):
    item = requests.Response()
    item.url = 'https://site.test/search?q=TEST-001'
    item.status_code = status
    item.headers.update(headers or {})
    item._content = body.encode('utf-8')
    item._content_consumed = True
    item.raw = io.BytesIO(item._content)
    return item


def network(**values):
    settings = {'timeout': timedelta(seconds=10), 'proxy_server': None,
                'flaresolverr_enabled': True,
                'flaresolverr_url': 'http://flaresolverr:8191/v1',
                'flaresolverr_timeout': 20, 'flaresolverr_proxy': ''}
    settings.update(values)
    return NS(**settings)


class SolverTests(unittest.TestCase):
    def setUp(self):
        from javsp import flaresolverr
        self.solver = flaresolverr
        self.challenge = response('<html><title>Just a moment...</title></html>', 403,
                                  {'cf-mitigated': 'challenge'})

    def test_both_get_entrypoints_replace_challenge_with_solver_html(self):
        config = NS(network=network())
        solved = response('<html><title>actual movie</title></html>')
        with patch.object(base, 'Cfg', return_value=config), patch.object(base, 'bounded_request', return_value=self.challenge), patch.object(self.solver, 'solve', return_value=solved) as solve:
            self.assertIs(base.Request().get(self.challenge.url), solved)
            self.assertIs(base.request_get(self.challenge.url), solved)
        self.assertEqual(solve.call_count, 2)

    def test_normal_login_forbidden_and_429_do_not_call_browser(self):
        with patch.object(self.solver, 'solve') as solve:
            for item in [response(), response('login', 403), response('rate limit', 429)]:
                self.assertIs(self.solver.fallback(item, item.url, network(), {}), item)
            disabled = network(); disabled.flaresolverr_enabled = False
            self.assertIs(self.solver.fallback(self.challenge, self.challenge.url, disabled, {}), self.challenge)
        solve.assert_not_called()

    def test_payload_filters_cf_cookie_and_keeps_matching_login_cookie(self):
        import os
        payload = {'status': 'ok', 'solution': {'status': 200, 'url': self.challenge.url,
                   'response': '<html><title>Film</title></html>'}}
        metadata = lambda value, domain='site.test', path='/': {
            'value': value, 'domain': domain, 'path': path, 'expires': 1893456000,
            'secure': True, 'httpOnly': True, 'sameSite': 'no_restriction'}
        cookiecloud = {
            'session': metadata('fake-login'),
            'cf_clearance': metadata('old-clearance', '.site.test'),
            '__cf_bm': metadata('old-bm', '.site.test'),
            '_cfuvid': metadata('tracking', '.site.test'),
            '__cf_chl_2': metadata('state', '.site.test'),
        }
        with patch.object(self.solver, 'bounded_request', return_value=response(json.dumps(payload))) as post:
            result = self.solver.solve(self.challenge.url, 'http://flaresolverr:8191', 20, '', cookiecloud)
        self.assertEqual(result.status_code, 200)
        self.assertIn('Film', result.text)
        sent = post.call_args.kwargs['json']['cookies']
        self.assertEqual([item['name'] for item in sent],
                         ['session', 'cf_clearance', '__cf_bm'])
        self.assertEqual(sent[1], {'name': 'cf_clearance', 'value': 'old-clearance',
                                   'domain': '.site.test', 'path': '/'})
        self.assertEqual(sent[2]['domain'], '.site.test')
        self.assertEqual(post.call_args.args[1], 'http://flaresolverr:8191/v1')
        self.assertFalse(post.call_args.args[0].__self__.trust_env)
        self.assertFalse(post.call_args.kwargs['allow_redirects'])

        # Plain caller cookies are not CookieCloud clearance and stay filtered.
        with patch.object(self.solver, 'bounded_request', return_value=response(json.dumps(payload))) as post:
            self.solver.solve('https://site.test/other', 'http://flaresolverr:8191', 20, '',
                              {'session': 'plain', 'cf_clearance': 'plain', '__cf_bm': 'plain'})
        self.assertEqual(post.call_args.kwargs['json']['cookies'],
                         [{'name': 'session', 'value': 'plain', 'domain': 'site.test', 'path': '/'}])

        # The passthrough switch disables CookieCloud clearance too.
        with patch.dict(os.environ, {'JAVSP_CF_COOKIE_PASSTHROUGH': '0'}), \
                patch.object(self.solver, 'bounded_request', return_value=response(json.dumps(payload))) as post:
            self.solver.solve(self.challenge.url, 'http://flaresolverr:8191', 20, '', cookiecloud)
        self.assertEqual(post.call_args.kwargs['json']['cookies'],
                         [{'name': 'session', 'value': 'fake-login', 'domain': 'site.test', 'path': '/'}])

    def test_unsolved_challenge_and_invalid_service_results_are_rejected(self):
        for payload in [{'status': 'error', 'message': 'SECRET'}, {'status': 'ok'},
                        {'status': 'ok', 'solution': {'status': 200, 'url': self.challenge.url, 'response': ''}},
                        {'status': 'ok', 'solution': {'status': 403, 'url': self.challenge.url, 'response': 'SECRET'}}]:
            with self.subTest(payload=payload), patch.object(self.solver, 'bounded_request', return_value=response(json.dumps(payload))):
                with self.assertRaises(Exception) as caught:
                    self.solver.solve(self.challenge.url, 'http://flaresolverr:8191/v1', 20, '', {})
                self.assertNotIn('SECRET', str(caught.exception))

    def test_configured_browser_wait_is_sent_to_service(self):
        payload = {'status': 'ok', 'solution': {'status': 200, 'url': self.challenge.url, 'response': '<html>ok</html>'}}
        with patch.object(self.solver, 'bounded_request', return_value=response(json.dumps(payload))) as post:
            self.solver.solve(self.challenge.url, 'http://flaresolverr:8191/v1', 60, '', {})
        self.assertEqual(post.call_args.kwargs['json']['maxTimeout'], 60000)
        self.assertEqual(post.call_args.kwargs['timeout'], 75)

    def test_service_challenge_timeout_is_reported_as_site_blocked(self):
        from javsp.web.exceptions import SiteBlocked
        body = json.dumps({'status': 'error', 'message': 'Error: Error solving the challenge. Timeout after 60.0 seconds.',
                           'version': '3.5.2'})
        with patch.object(self.solver, 'bounded_request', return_value=response(body, 500)):
            with self.assertRaisesRegex(SiteBlocked, '浏览器等待时间') as caught:
                self.solver.solve(self.challenge.url, 'http://flaresolverr:8191/v1', 60, '', {})
        self.assertNotIn('Timeout after', str(caught.exception))

    def test_service_500_without_challenge_keeps_generic_error(self):
        from javsp.web.exceptions import WebsiteError
        body = json.dumps({'status': 'error', 'message': 'SECRET internal failure'})
        with patch.object(self.solver, 'bounded_request', return_value=response(body, 500)):
            with self.assertRaisesRegex(WebsiteError, 'HTTP 500') as caught:
                self.solver.solve(self.challenge.url, 'http://flaresolverr:8191/v1', 60, '', {})
        self.assertNotIn('SECRET', str(caught.exception))

    def test_service_timeout_has_actionable_redacted_error(self):
        with patch.object(self.solver, 'bounded_request', side_effect=requests.Timeout('secret-cookie')):
            with self.assertRaisesRegex(Exception, 'FlareSolverr') as caught:
                self.solver.solve(self.challenge.url, 'http://flaresolverr:8191/v1', 20, '', {})
        self.assertNotIn('secret-cookie', str(caught.exception))

    def test_budget_is_not_restarted_for_browser(self):
        from javsp.network_budget import network_deadline
        payload = {'status': 'ok', 'solution': {'status': 200, 'url': self.challenge.url, 'response': '<html>ok</html>'}}
        with network_deadline(6), patch.object(self.solver, 'bounded_request', return_value=response(json.dumps(payload))) as post:
            self.solver.solve(self.challenge.url, 'http://flaresolverr:8191/v1', 20, '', {})
        self.assertLess(post.call_args.kwargs['json']['maxTimeout'], 6000)

    def test_endpoint_and_browser_proxy_reject_credentials(self):
        for endpoint in ['ftp://server', 'http://user:secret@server/v1', 'http://server/v1?secret=x']:
            with self.assertRaises(ValueError): self.solver.service_url(endpoint)
        with self.assertRaises(ValueError): self.solver.browser_proxy_url('http://user:secret@proxy:8080')

    def test_health_check_only_reports_service_readiness(self):
        with patch.object(self.solver, 'bounded_request', return_value=response(json.dumps({'msg':'FlareSolverr is ready!','version':'3.test'}))):
            self.assertEqual(self.solver.health('http://flaresolverr:8191/v1'), {'ok': True, 'version':'3.test'})

    def test_real_http_challenge_to_browser_service_roundtrip(self):
        payloads = []
        class Handler(BaseHTTPRequestHandler):
            def log_message(self, *args): pass
            def do_GET(self):
                self.send_response(403); self.send_header('cf-mitigated','challenge'); self.end_headers()
                self.wfile.write(b'<html><title>Just a moment...</title></html>')
            def do_POST(self):
                payloads.append(json.loads(self.rfile.read(int(self.headers['Content-Length']))))
                result={'status':'ok','solution':{'status':200,'url':payloads[-1]['url'],
                        'response':'<html><title>Actual film metadata</title></html>'}}
                self.send_response(200);self.send_header('Content-Type','application/json');self.end_headers()
                self.wfile.write(json.dumps(result).encode())
        httpd=ThreadingHTTPServer(('127.0.0.1',0), Handler)
        worker=threading.Thread(target=httpd.serve_forever,daemon=True);worker.start()
        endpoint=f'http://127.0.0.1:{httpd.server_port}'
        settings=network();settings.flaresolverr_url=endpoint+'/v1'
        try:
            with patch.object(base,'Cfg',return_value=NS(network=settings)):
                html=base.resp2html(base.request_get(endpoint+'/film'))
            self.assertEqual(html.xpath('//title/text()'),['Actual film metadata'])
            self.assertEqual(len(payloads),1)
            self.assertEqual(payloads[0]['cmd'],'request.get')
        finally:
            httpd.shutdown();httpd.server_close();worker.join(timeout=2)

    def test_old_network_configuration_keeps_fallback_disabled(self):
        from javsp.config import Network
        values={'proxy_server':None,'timeout':'PT10S','proxy_free':{}}
        parsed=Network.model_validate(values)
        self.assertIs(parsed.flaresolverr_enabled, False)
        self.assertIs(parsed.manual_browser_enabled, False)
        self.assertIs(Network.model_validate(values|{'flaresolverr_enabled': 'false'}).flaresolverr_enabled, False)
        self.assertIs(self.solver.fallback(self.challenge, self.challenge.url, parsed, {}), self.challenge)
        self.assertEqual(Network.model_validate(values|{'flaresolverr_timeout':60}).flaresolverr_timeout,60)
        with self.assertRaises(ValueError): Network.model_validate(values|{'flaresolverr_timeout':61})
        with self.assertRaises(ValueError): Network.model_validate(values|{'flaresolverr_proxy':'http://u:secret@proxy:8080'})

    def test_explicit_crawler_cookies_are_preserved_in_browser_fallback(self):
        with patch.object(base,'Cfg',return_value=NS(network=network())), patch.object(base,'bounded_request',return_value=self.challenge), patch.object(base,'cookies_for_url',return_value={'login':'cookiecloud'}), patch.object(self.solver,'solve',return_value=response()) as solve:
            request=base.Request();request.cookies={'age_check_done':'1'}
            request.get(self.challenge.url)
            self.assertEqual(solve.call_args.args[4],{'login':'cookiecloud','age_check_done':'1'})
            base.request_get(self.challenge.url,cookies={'adc':'1'})
            self.assertEqual(solve.call_args.args[4],{'login':'cookiecloud','adc':'1'})

    def test_login_and_subscription_redirects_have_explicit_errors(self):
        from javsp.web.exceptions import CredentialError, SitePermissionError
        for path, error in [('/login',CredentialError),('/pay',SitePermissionError)]:
            payload={'status':'ok','solution':{'status':200,'url':'https://site.test'+path,'response':'<html>gate</html>'}}
            with patch.object(self.solver,'bounded_request',return_value=response(json.dumps(payload))):
                with self.assertRaises(error):
                    self.solver.solve(self.challenge.url,'http://flaresolverr:8191/v1',20,'',{})

    def test_disabled_solver_get_entries_never_call_flaresolverr(self):
        config = NS(network=network(flaresolverr_enabled=False, manual_browser_enabled=True,
                                    manual_browser_timeout=180, flaresolverr_url='ftp://invalid'))
        solved = response('<html><title>manual movie</title></html>')
        with patch.object(base, 'Cfg', return_value=config), \
                patch.object(base, 'bounded_request', return_value=self.challenge), \
                patch.object(self.solver, 'solve', side_effect=AssertionError('solver called')) as solve, \
                patch.object(self.solver, 'service_url', side_effect=AssertionError('url read')) as service_url, \
                patch.object(self.solver, 'manual_solve', return_value=solved) as manual:
            self.assertIs(base.Request().get(self.challenge.url), solved)
            self.assertIs(base.request_get(self.challenge.url), solved)
        solve.assert_not_called()
        service_url.assert_not_called()
        self.assertEqual(manual.call_count, 2)

    def test_manual_fallback_runs_after_automatic_failure_or_without_solver(self):
        settings=network();settings.manual_browser_enabled=True;settings.manual_browser_timeout=180
        solved=response('<html>manually verified</html>')
        with patch.object(self.solver,'solve',side_effect=ValueError('auto failed')), patch.object(self.solver,'manual_solve',return_value=solved) as manual:
            self.assertIs(self.solver.fallback(self.challenge,self.challenge.url,settings,{}),solved)
            self.assertEqual(manual.call_count,1)
            settings.flaresolverr_enabled=False
            self.assertIs(self.solver.fallback(self.challenge,self.challenge.url,settings,{}),solved)

    def test_disabled_solver_never_reads_url_or_calls_service_for_truthy_non_bools(self):
        from javsp.web.exceptions import WebsiteError
        settings=network(flaresolverr_enabled=False,manual_browser_enabled=False,
                         flaresolverr_url='ftp://invalid')
        with patch.object(self.solver,'solve',side_effect=AssertionError('solver called')) as solve, \
                patch.object(self.solver,'service_url',side_effect=AssertionError('url read')) as service_url, \
                patch.object(self.solver,'health',side_effect=AssertionError('health called')) as health:
            self.assertIs(self.solver.fallback(self.challenge,self.challenge.url,settings,{}),self.challenge)
            for value in ['true', 1, {'enabled': True}]:
                settings.flaresolverr_enabled=value
                self.assertIs(self.solver.fallback(self.challenge,self.challenge.url,settings,{}),self.challenge)
                settings.manual_browser_enabled=value
                self.assertIs(self.solver.fallback(self.challenge,self.challenge.url,settings,{}),self.challenge)
        solve.assert_not_called()
        service_url.assert_not_called()
        health.assert_not_called()
        # A real failure stays the site's own challenge error, never FlareSolverr.
        with patch.object(self.solver, 'solve', side_effect=AssertionError('solver called')), \
                self.assertRaises(WebsiteError) as caught:
            self.solver.manual_solve(self.challenge.url, network(flaresolverr_enabled=False), {})
        self.assertIn('人工验证', str(caught.exception))
        self.assertNotIn('FlareSolverr', str(caught.exception))

    def test_manual_without_solver_never_calls_solver_after_env_capability(self):
        settings=network(flaresolverr_enabled=False,manual_browser_enabled=True,
                         manual_browser_timeout=180,flaresolverr_url='ftp://invalid')
        solved=response('<html>manually verified</html>')
        with patch.dict(os.environ,{'JAVSP_MANUAL_BROWSER_URL':'http://127.0.0.1:8090/api/manual-browser/internal/fetch','JAVSP_MANUAL_BROWSER_TOKEN':'fake'}), \
                patch.object(self.solver,'solve',side_effect=AssertionError('solver called')) as solve, \
                patch.object(self.solver,'service_url',side_effect=AssertionError('url read')) as service_url, \
                patch.object(self.solver,'manual_solve',return_value=solved) as manual:
            self.assertIs(self.solver.fallback(self.challenge,self.challenge.url,settings,{}),solved)
        solve.assert_not_called()
        service_url.assert_not_called()
        manual.assert_called_once_with(self.challenge.url,settings,{})

    def test_manual_service_failures_have_distinct_redacted_errors(self):
        from javsp.web.exceptions import WebsiteError
        env={'JAVSP_MANUAL_BROWSER_URL':'http://127.0.0.1:8090/api/manual-browser/internal/fetch','JAVSP_MANUAL_BROWSER_TOKEN':'fake'}
        settings=network(flaresolverr_enabled=False,manual_browser_enabled=True,manual_browser_timeout=180)
        with patch.dict(os.environ, env):
            with patch.object(self.solver, 'bounded_request', side_effect=requests.Timeout('secret-cookie')), \
                    self.assertRaises(WebsiteError) as caught:
                self.solver.manual_solve(self.challenge.url, settings, {})
            self.assertIn('人工验证', str(caught.exception))
            self.assertNotIn('FlareSolverr', str(caught.exception))
            self.assertNotIn('secret-cookie', str(caught.exception))
            with patch.object(self.solver, 'bounded_request', return_value=response('not-json', 200)), \
                    self.assertRaises(WebsiteError) as caught:
                self.solver.manual_solve(self.challenge.url, settings, {})
            self.assertIn('人工验证', str(caught.exception))
            self.assertNotIn('FlareSolverr', str(caught.exception))
            for status, payload, expected in [
                (503, {'detail': '人工验证浏览器不可用'}, '人工验证浏览器不可用'),
                (403, {'detail': '人工验证任务令牌已失效'}, '人工验证任务令牌已失效'),
                (400, {'detail': 'cookie=secret http://user:pw@host/x'}, '<url>'),
            ]:
                with patch.object(self.solver, 'bounded_request', return_value=response(json.dumps(payload), status)), \
                        self.assertRaises(WebsiteError) as caught:
                    self.solver.manual_solve(self.challenge.url, settings, {})
                text = str(caught.exception)
                self.assertIn('人工验证', text)
                self.assertNotIn('FlareSolverr', text)
                self.assertIn(expected, text)
                self.assertNotIn('secret', text)
            # FlareSolverr's own failures keep their original text.
            with patch.object(self.solver, 'bounded_request', side_effect=requests.Timeout('secret')), \
                    self.assertRaises(WebsiteError) as caught:
                self.solver.solve(self.challenge.url, 'http://flaresolverr:8191/v1', 20, '', {})
            self.assertIn('FlareSolverr', str(caught.exception))

    def test_manual_request_polls_job_without_exporting_browser_cookies(self):
        import os
        payloads=[{'job_id':'job'}, {'state':'pending'}, {'state':'done','result':{
            'status':200,'url':'https://site.test/detail','response':'<html>verified</html>'}}]
        with patch.dict(os.environ,{'JAVSP_MANUAL_BROWSER_URL':'http://127.0.0.1:8090/api/manual-browser/internal/fetch','JAVSP_MANUAL_BROWSER_TOKEN':'fake-capability'}), patch.object(self.solver,'_service_call',side_effect=payloads) as call, patch.object(self.solver,'deadline_sleep'):
            solved=self.solver.manual_solve(self.challenge.url,network(),{'session':'fake'})
        self.assertIn('verified',solved.text)
        self.assertEqual(call.call_args.kwargs['headers']['X-Javsp-Browser-Token'],'fake-capability')
        self.assertEqual(dict(solved.cookies),{})

    def test_manual_redirect_to_other_hostname_is_rejected(self):
        import os
        payloads=[{'job_id':'job'},{'state':'done','result':{'status':200,'url':'https://other.test/', 'response':'<html>foreign</html>'}}]
        with patch.dict(os.environ,{'JAVSP_MANUAL_BROWSER_URL':'http://127.0.0.1:8090/api/manual-browser/internal/fetch','JAVSP_MANUAL_BROWSER_TOKEN':'fake'}),patch.object(self.solver,'_service_call',side_effect=payloads):
            with self.assertRaisesRegex(Exception,'其他网站'):
                self.solver.manual_solve(self.challenge.url,network(manual_browser_enabled=True),{})


if __name__ == '__main__': unittest.main()
