const assert=require('node:assert/strict');
const path=require('node:path');
const {chromium}=require(process.env.PLAYWRIGHT_MODULE||'playwright');
const base=process.env.JAVSP_PREVIEW_URL||'http://127.0.0.1:18791';
const out=process.env.JAVSP_TEST_SCREENSHOTS;
async function main(){
 const browser=await chromium.launch({headless:true});
 try{
  const page=await browser.newPage({viewport:{width:1536,height:1100},colorScheme:'dark'});
  const errors=[];page.on('pageerror',e=>errors.push(e.message));
  await page.route('**/*',route=>new URL(route.request().url()).origin===base?route.continue():route.abort());
  await page.goto(base+'/demo.html#scrape');
  await page.locator('[data-workflow-select]').waitFor();
  await page.locator('#workflow-select-page').click();
  assert.equal(await page.locator('#workflow-selected-count').textContent(),'1');
  await page.locator('#workspace-reload').click();
  assert.equal(await page.locator('[data-workflow-select]').isChecked(),true,'polling preserves checked selection');
  await page.locator('#workflow-retry-selected').click();
  await page.locator('#action-confirm-dialog').waitFor({state:'visible'});
  assert.match(await page.locator('#action-confirm-text').textContent(),/原预设/);
  await page.locator('#action-confirm-dialog [data-dialog-close]').last().click();
  assert.equal(await page.locator('#workflow-selected-count').textContent(),'1');
  await page.locator('#workflow-retry-selected').click();await page.locator('#action-confirm-button').click();
  await page.waitForFunction(()=>document.querySelector('#workflow-result').textContent.includes('已提交 1'));
  assert.equal(await page.locator('#workflow-selected-count').textContent(),'0');
  await page.locator('#workflow-select-page').click();await page.locator('#workflow-retry-selected').click();await page.locator('#action-confirm-button').click();
  await page.waitForFunction(()=>document.querySelector('#workflow-result').textContent.includes('跳过 1'));
  if(out)await page.screenshot({path:path.join(out,'daily-workflow-queue.png')});
  // Add a synthetic preset and exercise per-account restoration after reload.
  await page.evaluate(async()=>{await fetch('/api/presets',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({name:'日常增量预设',mode:'form'})});});
  await page.locator('#workspace-reload').click();
  await page.locator('.nav-item[data-view="fnos-bridge"]').click();
  await page.locator('.nav-item[data-view="scrape"]').click();
  await page.waitForFunction(()=>document.querySelector('#task-preset').options.length===2);
  const custom=await page.locator('#task-preset option').last().getAttribute('value');
  await page.locator('#task-preset').selectOption(custom);
  await page.reload();
  // The demo loses added presets on reload; stale memory must fall back safely.
  await page.waitForFunction(()=>document.querySelector('#task-preset').value==='default');
  await page.locator('#input-directory').fill('/video/待整理');
  await page.locator('#check-scrape-status').click();
  await page.waitForFunction(()=>document.querySelector('#scrape-status-result').textContent.includes('检查 2 个视频文件'));
  await page.evaluate(()=>{
   const original=window.fetch.bind(window);window.delayCheck=true;
   window.fetch=async(url,options)=>{if(String(url)==='/api/scrape-status'&&window.delayCheck){await new Promise(resolve=>window.releaseCheck=resolve);}return original(url,options);};
  });
  await page.locator('#check-scrape-status').click();await page.locator('#input-directory').fill('/video/另一个目录');
  await page.evaluate(()=>{window.delayCheck=false;window.releaseCheck?.();});
  assert.equal(await page.locator('#scrape-status-result').isHidden(),true,'changed path invalidates old inspection');
  await page.locator('.nav-item[data-view="fnos-bridge"]').click();
  await page.waitForFunction(()=>document.querySelector('#bridge-history').options.length>1);
  await page.locator('#bridge-history').selectOption('demo-history-old');
  assert.match(await page.locator('#bridge-results').textContent(),/历史试运行/);
  await page.locator('#bridge-dry').click();
  await page.waitForFunction(()=>document.querySelector('#bridge-action-message').textContent.includes('预计更新'));
  assert.equal(await page.locator('#bridge-history').inputValue(),'demo-history-old','new result does not replace selected history');
  const downloaded=page.waitForEvent('download');await page.locator('#bridge-export-result').click();
  const download=await downloaded;assert.match(download.suggestedFilename(),/demo-history-old/);
  await page.locator('#bridge-history').selectOption('');
  assert.match(await page.locator('#bridge-result-summary').textContent(),/试运行/);
  assert.match(await page.locator('#bridge-history').textContent(),/正式同步|试运行/);
  if(out)await page.screenshot({path:path.join(out,'daily-sync-history.png')});
  await page.locator('[data-theme-toggle]').click();await page.setViewportSize({width:390,height:844});
  assert.ok(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth+1),'mobile page fits');
  assert.deepEqual(errors,[]);
  console.log('Daily workflow browser passed: failure multi-select/cancel/retry/skip feedback, selection polling, preset fallback, accurate counts/stale check invalidation, historical sync selection/export, theme and mobile.');
 }finally{await browser.close();}
}
main().catch(error=>{console.error(error);process.exitCode=1;});
