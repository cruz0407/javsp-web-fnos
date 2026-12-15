import asyncio
import threading
import time
import unittest
from unittest.mock import patch
from fastapi.testclient import TestClient
from javsp_web import server
from javsp_web.browser_manager import manager
from starlette.websockets import WebSocketDisconnect


class ManualApiTests(unittest.TestCase):
    def setUp(self):
        old=dict(server.app.dependency_overrides)
        self.addCleanup(lambda:(server.app.dependency_overrides.clear(),server.app.dependency_overrides.update(old)))
        server.app.dependency_overrides[server.current_user]=lambda:{'username':'admin','role':'admin'}
        self.client=self.enterContext(TestClient(server.app))
        self.env=manager.register_scope('manual-api-test')
        self.addCleanup(manager.close_scope,'manual-api-test')

    def test_internal_endpoint_requires_worker_capability_even_for_admin(self):
        result=self.client.post('/api/manual-browser/internal/fetch',json={'url':'https://site.test/'})
        self.assertEqual(result.status_code,403)

    def test_internal_fetch_validates_proxy_without_exposing_credentials(self):
        result=self.client.post('/api/manual-browser/internal/fetch',headers={'X-Javsp-Browser-Token':self.env['JAVSP_MANUAL_BROWSER_TOKEN']},json={'url':'https://site.test/','proxy':'http://u:SUPERSECRET@proxy:80'})
        self.assertEqual(result.status_code,400);self.assertNotIn('SUPERSECRET',result.text)

    def test_status_and_cancel_are_admin_only(self):
        server.app.dependency_overrides[server.current_user]=lambda:{'username':'operator','role':'operator'}
        self.assertEqual(self.client.get('/api/manual-browser').status_code,403)
        self.assertEqual(self.client.delete('/api/manual-browser/fake').status_code,403)
        self.assertEqual(self.client.post('/api/manual-browser/fake/refresh').status_code,403)
        self.assertEqual(self.client.post('/api/manual-browser/fake/extend').status_code,403)

    def test_refresh_and_extend_return_updated_session_for_admin_only(self):
        server.app.dependency_overrides[server.current_user]=lambda:{'username':'operator','role':'operator'}
        self.assertEqual(self.client.post('/api/manual-browser/live/refresh').status_code,403)
        self.assertEqual(self.client.post('/api/manual-browser/live/extend').status_code,403)
        server.app.dependency_overrides[server.current_user]=lambda:{'username':'admin','role':'admin'}
        live={'id':'live','scope':'manual-api-test','host':'site.test','status':'waiting',
              'phase':'waiting','expires_at':time.time()+60,'cancel':threading.Event(),
              'refresh':threading.Event(),'extended_seconds':0.0,'_watch_epoch':0,
              '_deadline_mono':time.monotonic()+60,'token':self.env['JAVSP_MANUAL_BROWSER_TOKEN']}
        with manager.lock:manager.requests['live']=live
        self.addCleanup(lambda:manager.requests.pop('live',None))
        before=live['expires_at']
        reply=self.client.post('/api/manual-browser/live/refresh')
        self.assertEqual(reply.status_code,200)
        self.assertTrue(reply.json()['ok'])
        self.assertEqual(reply.json()['session']['id'],'live')
        self.assertTrue(live['refresh'].is_set())
        reply=self.client.post('/api/manual-browser/live/extend')
        self.assertEqual(reply.status_code,200)
        self.assertTrue(reply.json()['ok'])
        self.assertAlmostEqual(reply.json()['session']['expires_at']-before,120.0,delta=.01)
        self.assertEqual(self.client.post('/api/manual-browser/ended/refresh').status_code,404)
        self.assertEqual(self.client.post('/api/manual-browser/ended/extend').status_code,404)
        self.client.post('/api/manual-browser/live/extend')
        self.client.post('/api/manual-browser/live/extend')
        capped=self.client.post('/api/manual-browser/live/extend')
        self.assertEqual(capped.status_code,409)

    def test_admin_status_does_not_expose_tokens_or_page_html(self):
        result=self.client.get('/api/manual-browser')
        self.assertEqual(result.status_code,200)
        self.assertNotIn(self.env['JAVSP_MANUAL_BROWSER_TOKEN'],result.text)

    def test_remote_desktop_refuses_ended_session(self):
        from starlette.websockets import WebSocketDisconnect
        with self.assertRaises(WebSocketDisconnect):
            with self.client.websocket_connect('/api/manual-browser/ended/desktop'):pass

    def test_worker_job_is_polled_only_by_its_own_token(self):
        headers={'X-Javsp-Browser-Token':self.env['JAVSP_MANUAL_BROWSER_TOKEN']}
        with patch.object(manager,'fetch',return_value={'status':200,'url':'https://site.test/','response':'<html>verified</html>'}):
            reply=self.client.post('/api/manual-browser/internal/fetch',headers=headers,json={'url':'https://site.test/'})
        self.assertEqual(reply.status_code,200)
        job=reply.json()['job_id']
        import time
        for _ in range(20):
            result=self.client.get('/api/manual-browser/internal/result/'+job,headers=headers)
            if result.json()['state']=='done':break
            time.sleep(.01)
        self.assertEqual(result.json()['result']['response'],'<html>verified</html>')
        other=manager.register_scope('other-api-test')
        self.addCleanup(manager.close_scope,'other-api-test')
        wrong=self.client.get('/api/manual-browser/internal/result/'+job,headers={'X-Javsp-Browser-Token':other['JAVSP_MANUAL_BROWSER_TOKEN']})
        self.assertEqual(wrong.status_code,404)


    def test_status_freezes_fields_expiry_unit_and_redacts(self):
        token=self.env['JAVSP_MANUAL_BROWSER_TOKEN']
        item={'id':'session-1','scope':'manual-api-test','host':'site.test','status':'waiting',
              'expires_at':time.time()+60,'cancel':threading.Event(),'token':token,
              'url':'https://site.test/private?ticket=URLSECRET','cookies':{'session':'COOKIESECRET'},
              'proxy':'http://proxy.test:8080','vnc_port':5900,'response':'<html>PAGESECRET</html>'}
        with manager.lock:manager.requests[item['id']]=item
        self.addCleanup(lambda:manager.requests.pop(item['id'],None))
        before=time.time();reply=self.client.get('/api/manual-browser')
        self.assertEqual(reply.status_code,200)
        data=reply.json();self.assertEqual(set(data),{'sessions'})
        session=next(value for value in data['sessions'] if value['id']=='session-1')
        self.assertEqual(set(session),{
            'id','scope','host','status','expires_at','phase','viewable','needs_interaction',
            'stage_started_at','phase_deadline','total_deadline','terminal_reason','terminal_at'})
        self.assertEqual(session['phase'],'waiting')
        self.assertFalse(session['viewable'])
        self.assertFalse(session['needs_interaction'])
        self.assertIsInstance(session['expires_at'],float)
        self.assertGreaterEqual(session['expires_at'],before+55)
        self.assertLessEqual(session['expires_at'],before+65)
        for secret in (token,'URLSECRET','COOKIESECRET','PAGESECRET','5900','proxy.test'):
            self.assertNotIn(secret,reply.text)

    def test_cancelled_sessions_disappear_from_status(self):
        item={'id':'cancelled-1','scope':'manual-api-test','host':'site.test','status':'waiting',
              'expires_at':time.time()+60,'cancel':threading.Event(),'token':self.env['JAVSP_MANUAL_BROWSER_TOKEN']}
        item['cancel'].set()
        with manager.lock:manager.requests[item['id']]=item
        self.addCleanup(lambda:manager.requests.pop(item['id'],None))
        self.assertFalse(any(s['id']=='cancelled-1' for s in self.client.get('/api/manual-browser').json()['sessions']))

    def test_desktop_requires_same_origin_admin_and_live_session(self):
        with patch('javsp_web.manual_browser_api.current_user_for',return_value={'username':'admin','role':'admin'}),patch.object(manager,'browser_active',return_value=True):
            for headers in ({},{'origin':'https://evil.test'},{'origin':'http://testserver:8443'}):
                with self.assertRaises(WebSocketDisconnect):
                    with self.client.websocket_connect('/api/manual-browser/live/desktop',headers=headers):pass
        with patch('javsp_web.manual_browser_api.current_user_for',return_value={'username':'operator','role':'operator'}),patch.object(manager,'browser_active',return_value=True):
            with self.assertRaises(WebSocketDisconnect):
                with self.client.websocket_connect('/api/manual-browser/live/desktop',headers={'origin':'http://testserver'}):pass

    def test_desktop_refuses_session_that_does_not_own_the_desktop_and_accepts_owned_opening(self):
        with patch('javsp_web.manual_browser_api.current_user_for',return_value={'username':'admin','role':'admin'}),patch.object(manager,'browser_active',side_effect=lambda session_id:session_id=='live'):
            with self.assertRaises(WebSocketDisconnect):
                with self.client.websocket_connect('/api/manual-browser/other/desktop',headers={'origin':'http://testserver'}):pass
        item={'id':'opening-1','scope':'manual-api-test','host':'site.test','status':'opening',
              'phase':'opening','viewable':False,'needs_interaction':False,'expires_at':time.time()+60,
              'cancel':threading.Event(),'token':self.env['JAVSP_MANUAL_BROWSER_TOKEN']}
        with manager.lock:manager.requests[item['id']]=item
        self.addCleanup(lambda:manager.requests.pop(item['id'],None))
        self.assertFalse(manager.browser_active('opening-1'))
        with patch('javsp_web.manual_browser_api.current_user_for',return_value={'username':'admin','role':'admin'}):
            with self.assertRaises(WebSocketDisconnect):
                with self.client.websocket_connect('/api/manual-browser/opening-1/desktop',headers={'origin':'http://testserver'}):pass
        with manager.lock:manager.desktop_session='opening-1'
        self.addCleanup(lambda:setattr(manager,'desktop_session',None))
        self.assertTrue(manager.browser_active('opening-1'))
        gate=asyncio.Event()
        class Reader:
            async def read(self,size):await gate.wait();return b''
        class Writer:
            def close(self):pass
            async def wait_closed(self):pass
            def write(self,data):pass
            async def drain(self):pass
        async def open_vnc(host,port):return Reader(),Writer()
        with patch('javsp_web.manual_browser_api.current_user_for',return_value={'username':'admin','role':'admin'}),patch('javsp_web.vnc_proxy.asyncio.open_connection',side_effect=open_vnc):
            with self.client.websocket_connect('/api/manual-browser/opening-1/desktop',headers={'origin':'http://testserver'}) as socket:
                socket.close()

    def test_desktop_accepts_same_origin_admin_and_rejects_origin_before_vnc(self):
        gate=asyncio.Event()
        class Reader:
            async def read(self,size):await gate.wait();return b''
        class Writer:
            def close(self):pass
            async def wait_closed(self):pass
            def write(self,data):pass
            async def drain(self):pass
        calls=[]
        async def open_vnc(host,port):calls.append((host,port));return Reader(),Writer()
        with patch('javsp_web.manual_browser_api.current_user_for',return_value={'username':'admin','role':'admin'}),patch.object(manager,'browser_active',return_value=True),patch('javsp_web.vnc_proxy.asyncio.open_connection',side_effect=open_vnc):
            with self.client.websocket_connect('/api/manual-browser/live/desktop',headers={'origin':'http://testserver'}) as socket:
                socket.close()
            self.assertEqual(len(calls),1)
            with self.assertRaises(WebSocketDisconnect):
                with self.client.websocket_connect('/api/manual-browser/live/desktop',headers={'origin':'https://evil.test'}):pass
            self.assertEqual(len(calls),1)

    def test_internal_endpoint_rejects_non_loopback_even_with_token(self):
        external=TestClient(server.app,client=('203.0.113.9',5000))
        reply=external.post('/api/manual-browser/internal/fetch',headers={'X-Javsp-Browser-Token':self.env['JAVSP_MANUAL_BROWSER_TOKEN']},json={'url':'https://site.test/'})
        self.assertEqual(reply.status_code,403)
        self.assertNotIn(self.env['JAVSP_MANUAL_BROWSER_TOKEN'],reply.text)

    def test_internal_fetch_rejects_credential_bearing_target(self):
        reply=self.client.post('/api/manual-browser/internal/fetch',headers={'X-Javsp-Browser-Token':self.env['JAVSP_MANUAL_BROWSER_TOKEN']},json={'url':'https://user:password@site.test/'})
        self.assertEqual(reply.status_code,400)
        self.assertNotIn('password',reply.text)


if __name__=='__main__':unittest.main()
