/* Run against an isolated local test server; bridge writes are intercepted. */
const assert = require('node:assert/strict');
const {chromium} = require(process.env.PLAYWRIGHT_MODULE || 'playwright');
const path = require('node:path');
const base = process.env.JAVSP_TEST_URL || 'http://127.0.0.1:18790';
const out = process.env.JAVSP_TEST_SCREENSHOTS;

async function main() {
  const browser = await chromium.launch({headless:true});
  try {
    const context = await browser.newContext({viewport:{width:1440,height:1040},colorScheme:'light'});
    const auth = await context.request.post(base + '/api/auth/login', {data:{username:'admin',password:'admin'}});
    assert.equal(auth.status(),200,'Use an isolated server with seeded test credentials');
    const page = await context.newPage();
    const errors=[]; page.on('pageerror',e=>errors.push(e.message));
    await page.route('**/*',route=>new URL(route.request().url()).origin === base ? route.continue() : route.abort());
    const settings={media_dirs:['/video'],path_map:{'/video':'/vol1/1000/影视'},trim_db:'/trim/db/trimmedia.db',trim_img_dir:'/trim/img',cron:'5 2 * * *',http_timeout:25,auto_sync_after_scrape:true,enabled:false,overwrite:true,backup_db:true,sync_artwork:true,download_actor_images:false,proxy:''};
    let status={running:true,syncing:false,enabled:false,settings,auto_sync_pending:false,next_run_tz:'Asia/Shanghai',preflight:{media_dirs:[{path:'/video',exists:true}],trim_db:{path:settings.trim_db,exists:true},trim_img_dir:{path:'/trim/img',exists:true}},last_run:null};
    let runs=0,saves=0,statusRequests=0,failStatus=false,delaySave=null;
    await page.route('**/api/fnos-bridge/**',async route=>{
      const request=route.request(), endpoint=new URL(request.url()).pathname.split('/').pop();
      const json = (body,code=200)=>route.fulfill({status:code,json:body});
      if(endpoint==='status') {statusRequests++; return failStatus ? json({detail:'temporary offline'},503) : json(status);}
      if(endpoint==='logs') return json({logs:['[INFO] test log']});
      if(endpoint==='config') {
        saves++; if(delaySave) await delaySave;
        Object.assign(settings,request.postDataJSON().settings);
        if (typeof settings.media_dirs === 'string') settings.media_dirs=settings.media_dirs.split(':');
        if (typeof settings.path_map === 'string') settings.path_map=Object.fromEntries(settings.path_map.split(',').map(pair=>pair.split('=')));
        return json({settings,preflight:status.preflight});
      }
      if(endpoint==='run') {
        runs++;
        const dry=request.postDataJSON().dry_run;
        status.last_run={dry_run:dry,updated:1,skipped:1,failed:1,finished_at:Date.now()/1000,results:[{name:'<img src=x onerror="window.injected=1">',status:'失败',detail:'<script>bad</script>'},{name:'Skipped',status:'跳过',detail:'请先扫描飞牛影视'},{name:'Good',status:'完成',detail:'已更新'}]};
        return json({started:true,dry_run:dry});
      }
      return json({});
    });
    const task={id:'test-failed',task_type:'scrape',status:'failed',name:'测试任务',file_name:'ABC-123.mp4',input_directory:'/video',input_files:['/video/ABC-123.mp4'],preset_id:'default',created_at:'2026-11-04T01:00:00Z',error:'资料源不可用',log_tail:['资料源暂时不可用，请检查连接'],progress:{metadata:{},stages:{},images:{}}};
    let items=[task];
    const metrics=()=>({total:items.length,running:items.filter(t=>['running','queued'].includes(t.status)).length,executing:items.filter(t=>t.status==='running').length,queued:items.filter(t=>t.status==='queued').length,failed:items.filter(t=>t.status==='failed').length,succeeded:items.filter(t=>t.status==='succeeded').length});
    await page.route('**/api/tasks?*',route=>{
      const status=new URL(route.request().url()).searchParams.get('status');
      const filtered=status?items.filter(item=>item.status===status):items;
      return route.fulfill({json:{items:filtered,total:filtered.length,limit:50,offset:0,metrics:metrics()}});
    });
    await page.route('**/api/tasks/test-failed',route=>route.fulfill({json:task}));
    const scan={id:'test-scan',task_type:'scan',status:'running',name:'扫描 /video',input_directory:'/video',preset_id:'default',scan:{discovered_files:2,created_tasks:0,message:'正在扫描目录'},log_tail:['正在扫描目录：发现 2 个文件'],progress:{}};
    await page.route('**/api/tasks/test-scan',route=>route.fulfill({json:scan}));
    await page.route('**/api/tasks',route=>{items.unshift(scan);return route.fulfill({status:202,json:{scan:true,tasks:[scan]}});});
    const view=async name=>{
      const nav=page.locator(`.nav-item[data-view="${name}"]`);
      if(await nav.count())await nav.click();
      else{await page.locator('.nav-item[data-view="scrape"]').click();await page.locator(`[data-panel="scrape"] .workspace-nav [data-workspace-go="${name}"]`).click();}
      await page.waitForSelector(`[data-panel="${name}"].active`);
    };
    await page.goto(base+'/classic#dashboard');
    await page.waitForFunction(()=>document.querySelector('#workspace-total').textContent==='1');
    assert.equal(new URL(page.url()).hash,'#scrape');
    assert.equal(await page.locator('[data-panel="scrape"] #task-form').isVisible(),true);
    assert.equal(await page.locator('[data-panel="scrape"] #task-table').isVisible(),true);
    await page.waitForFunction(()=>document.querySelector('#workspace-task-log').textContent.includes('资料源'));
    if(out) await page.screenshot({path:path.join(out,'workbench-desktop.png'),fullPage:true});
    assert.equal(await page.locator('input[name="scrape-scope"][value="skip"]').isChecked(),true);
    await page.goto(base+'/classic#tasks');
    await page.waitForFunction(()=>location.hash==='#scrape');
    await page.locator('#task-table [data-retry-scrape]').click();
    await page.waitForFunction(()=>document.querySelector('#task-message').textContent.includes('核对'));
    assert.equal(await page.locator('#input-directory').inputValue(),'/video/ABC-123.mp4');
    assert.equal(await page.locator('input[name="scrape-scope"][value="all"]').isChecked(),true);
    await page.locator('#input-directory').fill('/video');
    await page.locator('#task-form button[type="submit"]').click();
    await page.waitForFunction(()=>document.querySelector('#workspace-task-log').textContent.includes('发现 2 个文件'));
    assert.equal(new URL(page.url()).hash,'#scrape');
    assert.equal(await page.locator('#input-directory').inputValue(),'/video');
    assert.equal(await page.locator('#workspace-count-executing').textContent(),'1');
    if(out)await page.screenshot({path:path.join(out,'unified-workspace-desktop.png'),fullPage:true});
    await page.locator('.workspace-status-tabs [data-workspace-status="failed"]').click();
    await page.waitForFunction(()=>document.querySelectorAll('#task-table [data-task-card]').length===1);
    await page.locator('#task-table [data-inspect-task]').click();
    await page.waitForFunction(()=>document.querySelector('#workspace-task-log').textContent.includes('资料源'));
    await page.locator('.workspace-status-tabs [data-workspace-status=""]').click();
    await view('fnos-bridge');
    await page.waitForFunction(()=>!document.querySelector('#bridge-dry').disabled);
    await page.locator('#bridge-dry').click();
    await page.waitForFunction(()=>document.querySelector('#bridge-result-summary').textContent.includes('预计更新 1'));
    assert.equal(runs,1);
    assert.equal(await page.locator('#bridge-results img,#bridge-results script').count(),0);
    assert.equal(await page.evaluate(()=>window.injected),undefined);
    await page.locator('#bridge-result-filter').selectOption('失败');
    assert.equal(await page.locator('.bridge-result-row').count(),1);
    await page.locator('.console-tabs [data-bridge-tab="settings"]').click();
    await page.locator('#bridge-media').fill('/video:/new');
    assert.equal(await page.locator('#bridge-run').isDisabled(),true);
    await page.locator('.console-tabs [data-bridge-tab="logs"]').click();
    await page.locator('#bridge-refresh').click();
    await page.locator('.console-tabs [data-bridge-tab="settings"]').click();
    assert.equal(await page.locator('#bridge-media').inputValue(),'/video:/new');
    let releaseSave; delaySave=new Promise(resolve=>releaseSave=resolve);
    await page.locator('#bridge-save').click();
    await page.waitForFunction(()=>document.querySelector('#bridge-settings-fields').disabled);
    assert.equal(await page.locator('#bridge-save').isDisabled(),true);
    releaseSave(); delaySave=null;
    await page.waitForFunction(()=>document.querySelector('#bridge-save-message').textContent.includes('已保存'));
    assert.equal(saves,1); assert.deepEqual(settings.media_dirs,['/video','/new']);
    status.last_run.results[0]={name:'ABC-123',status:'失败',detail:'示例资料暂未匹配，请核对路径映射'};
    await page.locator('.console-tabs [data-bridge-tab="logs"]').click();
    await page.locator('#bridge-refresh').click();
    await page.locator('.console-tabs [data-bridge-tab="status"]').click();
    await page.locator('#bridge-result-filter').selectOption('');
    if(out) await page.screenshot({path:path.join(out,'fnos-sync-desktop.png'),fullPage:true});
    await page.locator('[data-theme-toggle]').click();
    assert.equal(await page.locator('html').getAttribute('data-theme'),'dark');
    if(out) await page.screenshot({path:path.join(out,'fnos-sync-dark.png'),fullPage:true});
    await view('settings');
    await page.locator('[data-settings-group="ai"]').click();
    await page.waitForSelector('.ai-settings-card:visible');
    assert.equal(await page.locator('#users-table').isVisible(),false);
    await page.locator('[data-settings-group="account"]').click();
    assert.equal(await page.locator('#users-table').isVisible(),true);
    for (const name of ['overview','presets','auto-scrape','downloads','ai-scrape','crawler-config']) await view(name);
    await page.locator('#sidebar-toggle').click();
    for (const button of await page.locator('.nav-item').all()) assert.ok(await button.getAttribute('aria-label'),'collapsed navigation keeps accessible labels');
    await page.locator('#sidebar-toggle').click();
    await page.goto(base+'/classic#fnos-bridge');
    await page.waitForFunction(()=>location.hash==='#fnos-bridge' && document.querySelector('[data-panel="fnos-bridge"].active'));
    await view('scrape'); await page.goBack();
    await page.waitForSelector('[data-panel="fnos-bridge"].active');
    await page.setViewportSize({width:390,height:844});
    assert.equal(await page.locator('#mobile-nav-toggle').isVisible(),true);
    await page.locator('#mobile-nav-toggle').click();
    await view('scrape');
    if(out) await page.screenshot({path:path.join(out,'workbench-mobile.png'),fullPage:true});
    assert.ok(await page.evaluate(()=>document.documentElement.scrollWidth <= innerWidth),'mobile page must not overflow');
    await page.locator('#mobile-nav-toggle').click();await view('fnos-bridge');
    await page.locator('.console-tabs [data-bridge-tab="settings"]').click();
    assert.ok(await page.evaluate(()=>document.documentElement.scrollWidth <= innerWidth),'mobile form must not overflow');
    if(out) await page.screenshot({path:path.join(out,'fnos-settings-mobile.png'),fullPage:true});
    // Error recovery uses the production timer; no reload or second controller.
    await page.clock.install();
    failStatus=true;
    await page.locator('.console-tabs [data-bridge-tab="logs"]').click(); await page.locator('#bridge-refresh').click();
    await page.clock.fastForward(3000);
    await page.waitForFunction(()=>document.querySelector('#bridge-action-message').textContent.includes('读取失败'));
    failStatus=false;
    await page.clock.fastForward(11000);
    await page.waitForFunction(()=>!document.querySelector('#bridge-action-message').textContent.includes('读取失败'));
    const beforeLeave=statusRequests;
    await page.locator('#mobile-nav-toggle').click();await view('scrape');
    await page.clock.fastForward(31000);
    assert.ok(statusRequests-beforeLeave<=9,'workspace uses bounded shared status refresh without accumulating bridge timers');
    assert.deepEqual(errors,[],'no browser runtime errors');
    console.log('Browser checks passed: routing, retry, dirty settings, exclusive save/run, XSS, filters, themes, responsive layout, legacy URL, back navigation, polling recovery and disposal.');
  } finally {await browser.close();}
}
main().catch(error=>{console.error(error);process.exitCode=1;});
