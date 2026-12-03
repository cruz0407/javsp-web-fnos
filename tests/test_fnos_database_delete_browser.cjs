const assert=require('node:assert/strict');
const path=require('node:path');
const {chromium}=require(process.env.PLAYWRIGHT_MODULE||'playwright');
const base=process.env.JAVSP_PREVIEW_URL||'http://127.0.0.1:18791';
const out=process.env.JAVSP_TEST_SCREENSHOTS;
async function main(){
 const browser=await chromium.launch({headless:true});
 try{
  const page=await browser.newPage({viewport:{width:1500,height:1050},colorScheme:'dark'});
  const errors=[];page.on('pageerror',e=>errors.push(e.message));
  await page.route('**/*',route=>new URL(route.request().url()).origin===base?route.continue():route.abort());
  if(process.env.JAVSP_TEST_APP==='1')assert.equal((await page.request.post(base+'/api/auth/login',{data:{username:'admin',password:'admin'}})).status(),200);
  await page.goto(base+(process.env.JAVSP_TEST_APP==='1'?'/classic#fnos-bridge':'/demo.html#fnos-bridge'));
  await page.locator('[data-bridge-tab="database"]').click();
  await page.waitForFunction(()=>document.querySelector('#fdb-count').textContent.includes('共 32 条'));
  const open=async()=>{await page.locator('[data-fdb-delete]').first().click();await page.locator('#fdb-delete-dialog').waitFor({state:'visible'});};
  await open();
  assert.match(await page.locator('#fdb-delete-target').textContent(),/demo-film-001/);
  assert.match(await page.locator('#fdb-delete-related').textContent(),/item_person/);
  if(out)await page.screenshot({path:path.join(out,'fnos-delete-confirm.png')});
  await page.locator('#fdb-delete-cancel').click();
  assert.match(await page.locator('#fdb-count').textContent(),/共 32 条/);
  await open();
  await page.evaluate(async()=>{
   const r=await (await fetch('/api/fnos-bridge/database/record?table=item&key=demo-film-001')).json();
   const result=await fetch('/api/fnos-bridge/database/record',{method:'PATCH',headers:{'Content-Type':'application/json'},body:JSON.stringify({table:'item',key:r.key,revision:r.revision,changes:{title:'外部改动的新片名'}})});
   if(!result.ok)throw new Error('test concurrent edit failed');
  });
  await page.locator('#fdb-delete-confirm').click();
  await page.waitForFunction(()=>document.querySelector('#fdb-delete-message').textContent.includes('删除失败'));
  await page.locator('#fdb-delete-close').click();
  await open();
  assert.match(await page.locator('#fdb-delete-target').textContent(),/外部改动的新片名/);
  // Exercise failure feedback without modifying any database or issuing a DELETE.
  await page.evaluate(()=>{
   const original=window.fetch.bind(window);window.failDatabaseDelete=true;
   window.fetch=(url,options={})=>window.failDatabaseDelete&&options.method==='DELETE'?Promise.resolve(new Response(JSON.stringify({detail:'备份失败（测试）'}),{status:503,headers:{'Content-Type':'application/json'}})):original(url,options);
  });
  await page.locator('#fdb-delete-confirm').click();
  await page.waitForFunction(()=>document.querySelector('#fdb-delete-message').textContent.includes('备份失败'));
  assert.match(await page.locator('#fdb-count').textContent(),/共 32 条/);
  await page.evaluate(()=>{window.failDatabaseDelete=false;});
  await page.locator('#fdb-delete-confirm').click();
  await page.locator('#fdb-delete-dialog').waitFor({state:'hidden'});
  await page.waitForFunction(()=>document.querySelector('#fdb-count').textContent.includes('共 31 条'));
  assert.match(await page.locator('#fdb-message').textContent(),/媒体文件已保留/);
  const check=await page.evaluate(async()=>{
   const record=await fetch('/api/fnos-bridge/database/record?table=item&key=demo-film-001');
   const links=await (await fetch('/api/fnos-bridge/database/rows?table=item_person&q=demo-film-001')).json();
   return {status:record.status,total:links.total};
  });
  assert.equal(check.status,404);assert.equal(check.total,0);
  // Delete every record remaining on the last page, then return to the valid page.
  await page.locator('#fdb-next').click();
  await page.waitForFunction(()=>document.querySelector('#fdb-page').textContent==='2 / 2');
  for(let total=30;total>=25;total--){await open();await page.locator('#fdb-delete-confirm').click();await page.locator('#fdb-delete-dialog').waitFor({state:'hidden'});await page.waitForFunction(n=>document.querySelector('#fdb-count').textContent.includes(`共 ${n} 条`),total);}
  assert.equal(await page.locator('#fdb-page').textContent(),'1 / 1');
  await page.locator('#fdb-table').selectOption('item_person');
  await page.waitForFunction(()=>document.querySelector('#fdb-table-hint').textContent.includes('此表只读'));
  assert.equal(await page.locator('[data-fdb-delete]').count(),0);
  await page.locator('#fdb-table').selectOption('person');
  await page.waitForFunction(()=>document.querySelector('.fdb-table')?.textContent.includes('示例演员'));
  await open();
  await page.setViewportSize({width:390,height:844});
  assert.ok(await page.locator('#fdb-delete-dialog').evaluate(el=>el.scrollWidth<=el.clientWidth+1));
  if(out)await page.screenshot({path:path.join(out,'fnos-delete-mobile.png')});
  await page.locator('#fdb-delete-cancel').click();
  await page.locator('[data-theme-toggle]').click();
  await open();
  if(out)await page.screenshot({path:path.join(out,'fnos-delete-light.png')});
  await page.locator('#fdb-delete-confirm').click();
  await page.waitForFunction(()=>document.querySelector('#fdb-count').textContent.includes('共 0 条'));
  assert.match(await page.locator('#fdb-table-area').textContent(),/暂无记录/);
  const movies=await page.evaluate(async()=>(await (await fetch('/api/fnos-bridge/database/rows?table=item')).json()).total);
  assert.equal(movies,25,'actor deletion preserves all remaining movies');
  assert.deepEqual(errors,[]);
  console.log('Database deletion browser passed: preview/cancel, concurrency and backup-failure feedback, successful delete/link cleanup, last-page clamping, readonly tables, actor deletion, themes and mobile.');
 }finally{await browser.close();}
}
main().catch(e=>{console.error(e);process.exitCode=1;});
