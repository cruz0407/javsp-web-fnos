/* Only run against scripts' isolated synthetic fixture with queue workers disabled. */
const assert=require('node:assert/strict');
const {chromium}=require(process.env.PLAYWRIGHT_MODULE||'playwright');
const base=process.env.JAVSP_TEST_URL||'http://127.0.0.1:18795';
async function main(){
 const browser=await chromium.launch({headless:true});
 try{
  const page=await browser.newPage({viewport:{width:1500,height:1050}});
  const errors=[];page.on('pageerror',e=>errors.push(e.message));
  await page.route('**/*',r=>new URL(r.request().url()).origin===base?r.continue():r.abort());
  assert.equal((await page.request.post(base+'/api/auth/login',{data:{username:'admin',password:'admin'}})).status(),200);
  const created=await page.request.post(base+'/api/presets',{data:{name:'日常增量测试',mode:'form',form:{}}});
  assert.equal(created.status(),200);const preset=await created.json();
  await page.goto(base+'/classic#scrape');
  await page.waitForFunction(()=>document.querySelector('#task-preset').options.length>=2);
  await page.locator('#task-preset').selectOption(preset.id);
  await page.locator('input[name="scrape-scope"][value="all"]').check();
  await page.reload();
  await page.waitForFunction(id=>document.querySelector('#task-preset').value===id,preset.id);
  assert.equal(await page.locator('input[name="scrape-scope"][value="skip"]').isChecked(),true,'forced re-scrape never persists');
  await page.locator('#workflow-select-page').click();await page.locator('#workflow-retry-selected').click();await page.locator('#action-confirm-button').click();
  await page.waitForFunction(()=>document.querySelector('#workflow-result').textContent.includes('已提交 1'));
  const records=await (await page.request.get(base+'/api/tasks?limit=50')).json();
  const retry=records.items.find(t=>t.task_type==='scan');assert.ok(retry);
  const actual=await (await page.request.get(base+'/api/tasks/'+retry.id)).json();
  assert.equal(actual.preset_id,'default');assert.equal(actual.skip_scraped,false);assert.equal(actual.input_files.length,1);
  await page.locator('#input-directory').fill(actual.input_directory);
  await page.locator('#task-preset').selectOption('default');
  await page.locator('#task-form button[type="submit"]').click();
  await page.waitForFunction(()=>document.querySelector('#task-message').textContent.includes('未重复创建'));
  const duplicate=await page.request.post(base+'/api/tasks',{data:{input_directory:actual.input_directory,preset_id:'default'}});
  assert.equal((await duplicate.json()).reused,true);
  const selected=await (await page.request.post(base+'/api/scrape-status',{data:{path:actual.input_directory,input_files:[actual.input_directory,actual.input_directory.replace('ABC-123.mp4','XYZ-789.mp4')]}})).json();
  assert.equal(selected.total,2);assert.equal(selected.scraped,1);
  await page.evaluate(paths=>setManualFileSelection(paths),[actual.input_directory,actual.input_directory.replace('ABC-123.mp4','XYZ-789.mp4')]);
  await page.locator('#check-scrape-status').click();
  await page.waitForFunction(()=>document.querySelector('#scrape-status-result').textContent.includes('检查 2 个视频文件'));

  await page.locator('.nav-item[data-view="fnos-bridge"]').click();
  await page.waitForFunction(()=>document.querySelector('#bridge-history').options.length>1);
  const old=await page.locator('#bridge-history option').nth(1).getAttribute('value');
  await page.locator('#bridge-history').selectOption(old);
  assert.match(await page.locator('#bridge-results').textContent(),/真实 API 合成结果/);
  const exported=page.waitForEvent('download');await page.locator('#bridge-export-result').click();assert.match((await exported).suggestedFilename(),/fnos-sync/);
  await page.reload();await page.waitForFunction(()=>document.querySelector('#bridge-history').options.length>1);
  assert.deepEqual(errors,[]);
  console.log('Real application daily workflow passed: remembered custom preset, safe new-only default, original-preset retry, queue reuse, exact selected-file inspection, durable history and export.');
 }finally{await browser.close();}
}
main().catch(error=>{console.error(error);process.exitCode=1;});
