import threading
import time
import unittest
from unittest.mock import patch


class Driver:
    def __init__(self):
        self.current_url = 'about:blank'
        self.page_source = '<html><title>Film metadata</title><body>Film</body></html>'
        self.cookies = []
        self.closed = False
    def get(self, url): self.current_url = url
    def add_cookie(self, cookie): self.cookies.append(cookie)
    def refresh(self): pass
    def quit(self): self.closed = True


class ManualBrowserTests(unittest.TestCase):
    def setUp(self):
        from javsp_web.browser_manager import BrowserManager
        self.drivers=[]
        def create(proxy):
            driver=Driver();self.drivers.append(driver);return driver
        self.manager=BrowserManager(driver_factory=create, desktop_lock=threading.Lock())
        self.addCleanup(self.manager.shutdown)
        self.env=self.manager.register_scope('test')
        self.token=self.env['JAVSP_MANUAL_BROWSER_TOKEN']

    def test_same_task_and_host_reuse_browser_and_never_return_cookies(self):
        for path in ('/search','/detail'):
            result=self.manager.fetch(self.token,'https://site.test'+path,2,{'session':'fake'},'')
            self.assertIn('Film metadata',result['response'])
            self.assertNotIn('cookies',result)
        self.assertEqual(len(self.drivers),1)
        self.assertEqual(self.drivers[0].cookies[0]['domain'],'site.test')
        self.manager.close_scope('test')
        self.assertTrue(self.drivers[0].closed)

    def test_host_change_destroys_previous_browser(self):
        self.manager.fetch(self.token,'https://first.test/',2,{},'')
        self.manager.fetch(self.token,'https://second.test/',2,{},'')
        self.assertEqual(len(self.drivers),2)
        self.assertTrue(self.drivers[0].closed)

    def test_revoked_token_cannot_request_new_browser(self):
        self.manager.close_scope('test')
        with self.assertRaisesRegex(ValueError,'任务|令牌'):
            self.manager.fetch(self.token,'https://site.test/',2,{},'')

    def test_challenge_waits_for_user_then_returns_same_browser_html(self):
        result=[]
        original=self.manager.driver_factory
        def create(proxy):
            driver=original(proxy);driver.page_source='<html><title>Just a moment...</title>cloudflare</html>';return driver
        self.manager.driver_factory=create
        worker=threading.Thread(target=lambda:result.append(self.manager.fetch(self.token,'https://site.test/',3,{},'')))
        worker.start()
        try:
            deadline=time.monotonic()+2
            while time.monotonic()<deadline and not any(s['status']=='waiting' for s in self.manager.status()):time.sleep(.01)
            session=next(s for s in self.manager.status() if s['status']=='waiting')
            self.assertTrue(self.manager.browser_active(session['id']))
            self.drivers[0].page_source='<html><title>Film</title><body>verified</body></html>'
            worker.join(2)
            self.assertFalse(worker.is_alive())
            self.assertIn('verified',result[0]['response'])
        finally:
            self.manager.close_scope('test');worker.join(2)

    def test_cancel_and_wait_timeout_close_browser_without_success(self):
        original=self.manager.driver_factory
        def create(proxy):
            driver=original(proxy);driver.page_source='<html><title>Just a moment...</title>cloudflare</html>';return driver
        self.manager.driver_factory=create
        with self.assertRaisesRegex(ValueError,'超时'):
            self.manager.fetch(self.token,'https://site.test/',.05,{},'')
        self.assertTrue(self.drivers[0].closed)

    def test_cancel_waiting_request_ends_worker_and_remote_access(self):
        errors=[]
        original=self.manager.driver_factory
        def create(proxy):
            driver=original(proxy);driver.page_source='<html><title>Just a moment...</title>cloudflare</html>';return driver
        self.manager.driver_factory=create
        def fetch():
            try:self.manager.fetch(self.token,'https://site.test/',3,{},'')
            except ValueError as exc:errors.append(str(exc))
        worker=threading.Thread(target=fetch);worker.start()
        try:
            deadline=time.monotonic()+2
            while time.monotonic()<deadline and not any(s['status']=='waiting' for s in self.manager.status()):time.sleep(.01)
            session=next(s for s in self.manager.status() if s['status']=='waiting')
            self.manager.cancel(session['id']);worker.join(2)
            self.assertFalse(worker.is_alive());self.assertTrue(errors)
            self.assertFalse(self.manager.browser_active(session['id']))
        finally:self.manager.close_scope('test');worker.join(2)

    def test_scope_limits_manual_jobs_and_expired_jobs_cannot_be_polled(self):
        with patch.object(self.manager,'fetch',return_value={'status':200,'url':'https://site.test/','response':'ok'}):
            first=self.manager.start(self.token,'https://site.test/',30,{},'')['job_id']
            second=self.manager.start(self.token,'https://site.test/',30,{},'')['job_id']
            with self.assertRaisesRegex(ValueError,'次数已用完'):
                self.manager.start(self.token,'https://site.test/',30,{},'')
            for _ in range(100):
                try:
                    if self.manager.result(self.token,first)['state']=='done' and self.manager.result(self.token,second)['state']=='done':break
                except ValueError:pass
                time.sleep(.005)
        with self.manager.lock:self.manager.jobs[first]['expires']=time.monotonic()-1
        with self.assertRaisesRegex(ValueError,'已过期'):
            self.manager.result(self.token,first)

    def test_redirect_to_a_different_host_is_never_returned_as_target_content(self):
        result=[];errors=[]
        original=self.manager.driver_factory
        def create(proxy):
            driver=original(proxy);driver.page_source='<title>Just a moment</title>cloudflare';return driver
        self.manager.driver_factory=create
        worker=threading.Thread(target=lambda:self._fetch_error(result,errors))
        worker.start()
        try:
            deadline=time.monotonic()+2
            while time.monotonic()<deadline and not self.manager.status():time.sleep(.01)
            self.drivers[0].current_url='https://other.test/login';self.drivers[0].page_source='<html><title>Other</title></html>'
            worker.join(2)
            self.assertFalse(worker.is_alive());self.assertEqual(result,[]);self.assertIn('其他网站',errors[0])
        finally:self.manager.close_scope('test');worker.join(2)

    def _fetch_error(self,result,errors):
        try:result.append(self.manager.fetch(self.token,'https://site.test/',2,{},''))
        except ValueError as exc:errors.append(str(exc))

    def test_manual_budget_starts_at_first_request_not_worker_start(self):
        clock=time.monotonic()
        with patch('javsp_web.browser_manager.time.monotonic',return_value=clock):
            token=self.manager.register_scope('slow-auto',30)['JAVSP_MANUAL_BROWSER_TOKEN']
        self.addCleanup(self.manager.close_scope,'slow-auto')
        with patch('javsp_web.browser_manager.time.monotonic',return_value=clock+100),patch.object(self.manager,'fetch',return_value={'status':200,'url':'https://site.test/','response':'ok'}):
            job=self.manager.start(token,'https://site.test/',30,{},'')
            self.assertTrue(job['job_id'])
        self.assertEqual(self.manager.scopes[token]['deadline'],clock+170)

    def test_cancel_during_selenium_read_cannot_publish_success(self):
        manager=self.manager
        class CancelOnRead(Driver):
            @property
            def page_source(self):
                session=next(iter(manager.status()))
                manager.cancel(session['id'])
                return '<html><title>Film</title></html>'
            @page_source.setter
            def page_source(self,value):pass
        self.manager.driver_factory=lambda proxy:CancelOnRead()
        with self.assertRaisesRegex(ValueError,'已取消'):
            self.manager.fetch(self.token,'https://site.test/',2,{},'')


if __name__=='__main__':unittest.main()
