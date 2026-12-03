const assert=require('node:assert/strict');
const path=require('node:path');
const {chromium}=require(process.env.PLAYWRIGHT_MODULE||'playwright');
const real=process.env.JAVSP_TEST_APP==='1';
const base=process.env.JAVSP_PREVIEW_URL||(real?'http://127.0.0.1:18797':'http://127.0.0.1:18791');
const out=process.env.JAVSP_TEST_SCREENSHOTS;
async function main(){
 const browser=await chromium.launch({headless:true});
 try{
  const page=await browser.newPage({viewport:{width:1536,height:1150},colorScheme:'dark'});
  const errors=[];page.on('pageerror',e=>errors.push(e.message));
  await page.route('**/*',r=>new URL(r.request().url()).origin===base?r.continue():r.abort());
  let fixture={path:'/video/智能演示'};
  if(real){assert.equal((await page.request.post(base+'/api/auth/login',{data:{username:'admin',password:'admin'}})).status(),200);fixture=await(await page.request.get(base+'/fixture/info')).json();}
  await page.goto(base+(real?'/classic#scrape':'/demo.html#scrape'));
  await page.locator('#task-preset option').first().waitFor({state:'attached'});
  if(real)await page.locator('#task-preset').selectOption('smart-test');
  assert.match(await page.locator('#scrape-scope').textContent(),/智能增量处理/);
  assert.match(await page.locator('#scrape-scope').textContent(),/强制重新刮削/);
  assert.equal(await page.locator('input[name="scrape-scope"][value="skip"]').isChecked(),true);
  await page.locator('#input-directory').fill(fixture.path);
  await page.locator('#check-scrape-status').click();
  await page.locator('.incremental-counts').waitFor();
  const counts=await page.locator('.incremental-counts').textContent();
  for(const label of ['新影片','已完成','待补图','待检查','暂缓处理'])assert.ok(counts.includes(label));
  assert.match(await page.locator('.incremental-decisions').textContent(),/NFO|资料/);
  assert.ok(await page.locator('.incremental-label.review').count());
  if(out)await page.screenshot({path:path.join(out,real?'incremental-real-check.png':'incremental-smart-check.png')});
  await page.locator('#task-form button[type="submit"]').click();
  await page.waitForFunction(()=>document.querySelector('#task-message').textContent.includes('扫描任务已创建'));
  if(real){
   const result=await page.request.post(base+'/fixture/run');assert.equal(result.status(),200);const content=await result.json();
   assert.equal(content.poster,true,'real missing poster was rebuilt');assert.equal(content.media_preserved,true,'video remains unchanged');
  }
  await page.locator('#workspace-reload').click();
  await page.waitForFunction(()=>document.querySelector('#task-table').textContent.includes('补图'));
  const records=await page.evaluate(async()=>(await(await fetch('/api/tasks?limit=50')).json()).items);
  const scan=records.find(r=>r.task_type==='scan');assert.ok(scan);
  assert.equal(scan.scan.incremental_counts.new,1);assert.equal(scan.scan.incremental_counts.repair,1);assert.equal(scan.scan.incremental_counts.review,1);assert.equal(scan.scan.incremental_counts.complete,1);
  assert.equal(records.filter(r=>r.task_type!=='scan'&&r.batch_id===scan.id).length,2,'only new scrape and missing-artwork jobs are created');
  const repair=records.find(r=>r.task_type==='artwork_repair');assert.ok(repair);
  if(real)assert.equal(repair.status,'succeeded');
  await page.locator(`[data-inspect-task="${scan.id}"]`).click();
  await page.waitForFunction(()=>document.querySelector('#workspace-task-log').textContent.includes('智能判断明细'));
  assert.match(await page.locator('#workspace-task-log').textContent(),/待检查/);
  if(out)await page.screenshot({path:path.join(out,real?'incremental-real-queue.png':'incremental-smart-queue.png')});
  await page.locator('[data-theme-toggle]').click();await page.setViewportSize({width:390,height:844});
  assert.ok(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth+1));
  if(out)await page.screenshot({path:path.join(out,real?'incremental-real-mobile.png':'incremental-smart-mobile.png')});
  assert.deepEqual(errors,[]);
  console.log(`${real?'Real app':'Demo'} incremental browser passed: states/reasons, safe default/force label, grouped scan decisions, only new scrape and missing-artwork jobs, video preservation, logs, theme and mobile.`);
 }finally{await browser.close();}
}
main().catch(error=>{console.error(error);process.exitCode=1;});
