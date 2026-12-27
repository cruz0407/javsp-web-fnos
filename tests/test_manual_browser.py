import asyncio
import os
import threading
import time
import unittest
from importlib import import_module
from unittest.mock import patch

bm = import_module('javsp_web.browser_manager')
vnc = import_module('javsp_web.vnc_proxy')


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
        self.drivers=[]
        def create(proxy):
            driver=Driver();self.drivers.append(driver);return driver
        self.manager=bm.BrowserManager(driver_factory=create, desktop_lock=threading.Lock())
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

    def test_different_cookie_accounts_never_share_a_browser(self):
        self.manager.fetch(self.token,'https://site.test/',2,{'session':'account-a'},'')
        self.manager.fetch(self.token,'https://site.test/',2,{'session':'account-b'},'')
        self.assertEqual(len(self.drivers),2)
        self.assertTrue(self.drivers[0].closed)
        self.assertEqual(self.drivers[0].cookies[0]['value'],'account-a')
        self.assertEqual(self.drivers[1].cookies[0]['value'],'account-b')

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

    def test_scope_limits_failed_manual_jobs_and_expired_jobs_cannot_be_polled(self):
        with patch.object(self.manager,'fetch',side_effect=ValueError('站点失败')):
            first=self.manager.start(self.token,'https://site.test/',30,{},'')['job_id']
            second=self.manager.start(self.token,'https://site.test/',30,{},'')['job_id']
            with self.assertRaisesRegex(ValueError,'次数已用完'):
                self.manager.start(self.token,'https://site.test/',30,{},'')
            for _ in range(100):
                try:
                    if self.manager.result(self.token,first)['state']=='error' and self.manager.result(self.token,second)['state']=='error':break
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
            # An opening session can be published before the driver exists or navigates.
            while time.monotonic() < deadline and not any(s['status'] == 'waiting' for s in self.manager.status()):
                time.sleep(.01)
            self.assertTrue(any(s['status'] == 'waiting' for s in self.manager.status()))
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


    def test_concurrent_fetches_show_queue_and_only_waiting_session_takes_desktop(self):
        original=self.manager.driver_factory
        def create(proxy):
            driver=original(proxy)
            if len(self.drivers)==1: driver.page_source='<html><title>Just a moment...</title>cloudflare</html>'
            return driver
        self.manager.driver_factory=create
        results=[]
        first=threading.Thread(target=lambda:results.append(self.manager.fetch(self.token,'https://site.test/',3,{},'')))
        first.start()
        try:
            deadline=time.monotonic()+2
            while time.monotonic()<deadline and not any(s['status']=='waiting' for s in self.manager.status()):time.sleep(.01)
            waiting=next(s for s in self.manager.status() if s['status']=='waiting')
            second=threading.Thread(target=lambda:results.append(self.manager.fetch(self.token,'https://site.test/',3,{},'')))
            second.start()
            deadline=time.monotonic()+2
            while time.monotonic()<deadline and not any(s['status']=='queued' for s in self.manager.status()):time.sleep(.01)
            queued=next(s for s in self.manager.status() if s['status']=='queued')
            self.assertTrue(self.manager.browser_active(waiting['id']))
            self.assertFalse(self.manager.browser_active(queued['id']))
            self.drivers[0].page_source='<html><title>Film</title><body>verified</body></html>'
            second.join(5);first.join(5)
            self.assertFalse(first.is_alive());self.assertFalse(second.is_alive())
            self.assertEqual(len(self.drivers),1)
            self.assertEqual(len(results),2)
        finally:
            self.manager.close_scope('test');first.join(5)

    def test_different_tasks_never_share_browser(self):
        other=self.manager.register_scope('other-task')
        self.addCleanup(self.manager.close_scope,'other-task')
        def create(proxy):
            driver=Driver();self.drivers.append(driver)
            if len(self.drivers)==1:driver.page_source='<html><title>Just a moment...</title>cloudflare</html>'
            return driver
        self.manager.driver_factory=create
        first=threading.Thread(target=lambda:self._quiet_fetch(self.token))
        first.start()
        try:
            deadline=time.monotonic()+2
            while time.monotonic()<deadline and not any(s['status']=='waiting' for s in self.manager.status()):time.sleep(.01)
            waiting=next(s for s in self.manager.status() if s['status']=='waiting')
            errors=[]
            def run_other():
                try:self.manager.fetch(other['JAVSP_MANUAL_BROWSER_TOKEN'],'https://site.test/',3,{},'')
                except ValueError as exc:errors.append(str(exc))
            second=threading.Thread(target=run_other);second.start()
            deadline=time.monotonic()+2
            while time.monotonic()<deadline and not any(s['scope']=='other-task' for s in self.manager.status()):time.sleep(.01)
            self.assertEqual(len(self.manager.status()),2)
            self.assertTrue(self.manager.browser_active(waiting['id']))
            self.assertFalse(any(self.manager.browser_active(s['id']) for s in self.manager.status() if s['scope']=='other-task'))
            self.manager.cancel(waiting['id'])
            first.join(5);second.join(5)
            self.assertEqual(errors,[])
            self.assertEqual(len(self.drivers),2)
            self.assertTrue(self.drivers[0].closed)
            self.assertFalse(self.drivers[1].closed)
        finally:
            self.manager.close_scope('test');self.manager.close_scope('other-task');first.join(5)

    def test_expired_or_finished_scope_session_is_not_takeable(self):
        original=self.manager.driver_factory
        self.manager.driver_factory=lambda proxy:self._challenge_driver(proxy)
        worker=threading.Thread(target=lambda:self._quiet_fetch(self.token));worker.start()
        try:
            deadline=time.monotonic()+2
            while time.monotonic()<deadline and not any(s['status']=='waiting' for s in self.manager.status()):time.sleep(.01)
            item=next(s for s in self.manager.status() if s['status']=='waiting')
            with self.manager.lock:self.manager.requests[item['id']]['expires_at']=time.time()-1
            self.assertFalse(self.manager.browser_active(item['id']))
            self.manager.close_scope('test')
            self.assertFalse(self.manager.browser_active(item['id']))
        finally:
            self.manager.driver_factory=original;self.manager.close_scope('test');worker.join(5)

    def test_shutdown_releases_desktop_and_old_tasks_cannot_reuse_it(self):
        self.manager.driver_factory=lambda proxy:self._challenge_driver(proxy)
        errors=[]
        def fetch():
            try:self.manager.fetch(self.token,'https://site.test/',3,{},'')
            except ValueError as exc:errors.append(str(exc))
        worker=threading.Thread(target=fetch);worker.start()
        deadline=time.monotonic()+2
        while time.monotonic()<deadline and not any(s['status']=='waiting' for s in self.manager.status()):time.sleep(.01)
        self.manager.shutdown();worker.join(5)
        self.assertFalse(worker.is_alive());self.assertTrue(errors)
        self.assertEqual(self.manager.status(),[])
        self.assertTrue(self.drivers[0].closed)
        self.assertTrue(self.manager.operation.acquire(blocking=False));self.manager.operation.release()
        with self.assertRaisesRegex(ValueError,'任务|令牌'):
            self.manager.fetch(self.token,'https://site.test/',2,{},'')
        fresh=self.manager.register_scope('restarted')
        self.addCleanup(self.manager.close_scope,'restarted')
        self.manager.driver_factory=lambda proxy:(self.drivers.append(Driver()) or self.drivers[-1])
        self.assertIn('Film metadata',self.manager.fetch(fresh['JAVSP_MANUAL_BROWSER_TOKEN'],'https://site.test/',2,{},'')['response'])

    def test_disabled_browser_environment_fails_closed_and_releases_desktop(self):
        manager=bm.BrowserManager(driver_factory=bm.create_driver,desktop_lock=threading.Lock())
        self.addCleanup(manager.shutdown)
        env=manager.register_scope('disabled')
        with patch.dict(os.environ,{'JAVSP_GOOGLE_BROWSER_VNC':'0'}):
            with self.assertRaisesRegex(ValueError,'人工验证'):
                manager.fetch(env['JAVSP_MANUAL_BROWSER_TOKEN'],'https://site.test/',2,{},'')
        self.assertEqual([item for item in manager.status() if item['phase'] not in ('ended','failed')],[])
        self.assertTrue(manager.operation.acquire(blocking=False));manager.operation.release()
        self.assertTrue(manager.desktop_lock.acquire(blocking=False));manager.desktop_lock.release()

    def test_first_manual_verification_waits_for_late_x11_display_then_starts(self):
        from pathlib import Path
        import shutil, tempfile
        tmp = Path(tempfile.mkdtemp()); self.addCleanup(shutil.rmtree, tmp, True)
        manager = bm.BrowserManager(driver_factory=self.manager.driver_factory, desktop_lock=threading.Lock())
        self.addCleanup(manager.shutdown)
        env = manager.register_scope('late-display')
        def appear():
            time.sleep(0.3)
            (tmp / 'X97').touch()
        thread = threading.Thread(target=appear); thread.start()
        self.addCleanup(thread.join, 2)
        with patch.dict(os.environ, {'JAVSP_GOOGLE_BROWSER_VNC': '1', 'DISPLAY': ':97',
                                     'JAVSP_X11_SOCKET_DIR': str(tmp)}):
            result = manager.fetch(env['JAVSP_MANUAL_BROWSER_TOKEN'], 'https://site.test/', 5, {}, '')
        self.assertIn('Film metadata', result['response'])
        self.assertTrue((tmp / 'X97').exists())

    def test_missing_x11_display_reports_browser_start_error(self):
        from pathlib import Path
        import shutil, tempfile
        tmp = Path(tempfile.mkdtemp()); self.addCleanup(shutil.rmtree, tmp, True)
        manager = bm.BrowserManager(driver_factory=self.manager.driver_factory, desktop_lock=threading.Lock())
        self.addCleanup(manager.shutdown)
        env = manager.register_scope('no-display')
        with patch.dict(os.environ, {'JAVSP_GOOGLE_BROWSER_VNC': '1', 'DISPLAY': ':97',
                                     'JAVSP_X11_SOCKET_DIR': str(tmp)}), patch.object(bm, 'DISPLAY_WAIT_SECONDS', 0.2):
            with self.assertRaisesRegex(ValueError, 'X 显示不可用'):
                manager.fetch(env['JAVSP_MANUAL_BROWSER_TOKEN'], 'https://site.test/', 5, {}, '')
        self.assertEqual(bm._value_error_code(ValueError('X 显示不可用，人工验证浏览器无法启动')), 'browser_start')
        self.assertTrue(manager.operation.acquire(blocking=False)); manager.operation.release()

    def _challenge_driver(self,proxy):
        driver=Driver();driver.page_source='<html><title>Just a moment...</title>cloudflare</html>'
        self.drivers.append(driver);return driver

    def _quiet_fetch(self,token):
        try:self.manager.fetch(token,'https://site.test/',3,{},'')
        except ValueError:pass


class _FakeReader:
    def __init__(self,gate):self.gate=gate
    async def read(self,size):
        await self.gate.wait();return b''


class _FakeWriter:
    def __init__(self,events,index):self.events=events;self.index=index;self.closed=False
    def write(self,data):self.events.append(('vnc-write',self.index,len(data)))
    async def drain(self):pass
    def close(self):
        if not self.closed:self.closed=True;self.events.append(('vnc-close',self.index))
    async def wait_closed(self):pass


class _FakeWebSocket:
    def __init__(self,name,events):
        self.name=name;self.events=events;self.accepted=False;self.closed=False;self.inbox=asyncio.Queue()
    async def accept(self):self.accepted=True;self.events.append(('accept',self.name))
    async def close(self,code=1000):
        if self.closed:return
        self.closed=True;self.events.append(('close',self.name));self.inbox.put_nowait({'type':'websocket.disconnect'})
    async def receive(self):return await self.inbox.get()
    async def send_bytes(self,payload):self.events.append(('send',self.name,payload))


class DesktopHubTests(unittest.IsolatedAsyncioTestCase):
    async def asyncSetUp(self):
        DesktopHub = vnc.DesktopHub
        self.hub=DesktopHub();self.events=[];self.gate=asyncio.Event();self.writers=[]
    async def asyncTearDown(self):
        self.gate.set();self.hub.revoke()
    async def _open(self,host,port):
        writer=_FakeWriter(self.events,len(self.writers));self.writers.append(writer)
        self.events.append(('vnc-connect',len(self.writers)-1))
        return _FakeReader(self.gate),writer
    async def _until(self,condition,timeout=2):
        deadline=time.monotonic()+timeout
        while not condition():
            if time.monotonic()>deadline:self.fail('condition not reached')
            await asyncio.sleep(.01)
    def _start(self,ws,allowed):
        forward_vnc = vnc.forward_vnc
        return asyncio.create_task(forward_vnc(ws,allowed,ws.name,desktop_hub=self.hub))

    async def test_reconnect_and_session_switch_close_previous_stream_before_connecting(self):
        with patch('javsp_web.vnc_proxy.asyncio.open_connection',side_effect=self._open):
            first=_FakeWebSocket('A',self.events);first_task=self._start(first,lambda:True)
            await self._until(lambda:first.accepted)
            second=_FakeWebSocket('B',self.events);second_task=self._start(second,lambda:True)
            await self._until(lambda:second.accepted)
            self.assertTrue(first.closed)
            self.assertLess(self.events.index(('close','A')),self.events.index(('accept','B')))
            self.assertLess(self.events.index(('vnc-close',0)),self.events.index(('vnc-connect',1)))
            await asyncio.wait_for(first_task,2)
            self.gate.set();await asyncio.wait_for(second_task,2)
            self.assertIsNone(self.hub.current)
            self.assertTrue(self.writers[0].closed)

    async def test_same_session_reconnect_replaces_previous_viewer(self):
        with patch('javsp_web.vnc_proxy.asyncio.open_connection',side_effect=self._open):
            first=_FakeWebSocket('A',self.events);first_task=self._start(first,lambda:True)
            await self._until(lambda:first.accepted)
            second=_FakeWebSocket('A',self.events);second_task=self._start(second,lambda:True)
            await self._until(lambda:second.accepted)
            self.assertTrue(first.closed)
            await asyncio.wait_for(first_task,2)
            self.gate.set();await asyncio.wait_for(second_task,2)
            self.assertIsNone(self.hub.current)

    async def test_revoke_and_permission_loss_close_stream_with_vnc_socket(self):
        state={'ok':True}
        with patch('javsp_web.vnc_proxy.asyncio.open_connection',side_effect=self._open):
            ws=_FakeWebSocket('A',self.events);task=self._start(ws,lambda:state['ok'])
            await self._until(lambda:ws.accepted)
            state['ok']=False
            await self._until(lambda:ws.closed)
            await asyncio.wait_for(task,2)
            self.assertTrue(self.writers[0].closed)
            self.assertIsNone(self.hub.current)

            self.events.clear();self.writers.clear();state['ok']=True
            ws=_FakeWebSocket('C',self.events);task=self._start(ws,lambda:True)
            await self._until(lambda:ws.accepted)
            self.hub.revoke('C')
            await self._until(lambda:ws.closed)
            await asyncio.wait_for(task,2)
            self.assertTrue(self.writers[0].closed)
            self.assertIsNone(self.hub.current)


if __name__=='__main__':unittest.main()
