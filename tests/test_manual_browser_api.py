import unittest
from unittest.mock import patch
from fastapi.testclient import TestClient
from javsp_web import server
from javsp_web.browser_manager import manager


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


if __name__=='__main__':unittest.main()
