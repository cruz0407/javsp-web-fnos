/* Real DOM integration against the generated, offline demo. */
const assert=require('node:assert/strict');
const path=require('node:path');
const {chromium}=require(process.env.PLAYWRIGHT_MODULE || 'playwright');
const base=process.env.JAVSP_PREVIEW_URL || 'http://127.0.0.1:18791';
const out=process.env.JAVSP_TEST_SCREENSHOTS;
async function main(){
  const browser=await chromium.launch({headless:true});
  try{
    const page=await browser.newPage({viewport:{width:1440,height:1000},colorScheme:'dark'});
    const errors=[];page.on('pageerror',e=>errors.push(e.message));
    await page.route('**/*',route=>new URL(route.request().url()).origin===base ? route.continue() : route.abort());
    if(process.env.JAVSP_TEST_APP==='1') {
      const auth=await page.request.post(base+'/api/auth/login',{data:{username:'admin',password:'admin'}});
      assert.equal(auth.status(),200);
    }
    await page.goto(base+(process.env.JAVSP_TEST_APP==='1' ? '/classic#scrape' : '/demo.html#scrape'));
    await page.locator('#docker-path-browser').click();
    const row=location=>page.locator(`[data-path-browser-enter="${location}"]`);
    await row('/video').waitFor();
    assert.equal(await page.locator('#path-browser-message').textContent(),'');
    await row('/video').dblclick();
    await row('/video/待整理').waitFor();
    await row('/video/待整理').locator('[data-path-browser-action="enter"]').click();
    await row('/video/待整理/DEMO-001.mkv').waitFor();
    assert.equal(await page.locator('#path-browser-address').inputValue(),'/video/待整理');
    assert.equal(await page.locator('.path-browser-row').count(),2);
    await page.locator('#path-browser-search').fill('DEMO-002');
    assert.equal(await page.locator('.path-browser-row').count(),1);
    await page.locator('#path-browser-search').fill('');
    await page.locator('#path-browser-only-unscraped').check();
    assert.equal(await page.locator('.path-browser-row').count(),1);
    assert.match(await page.locator('.path-browser-row').textContent(),/DEMO-001/);
    await page.locator('#path-browser-only-unscraped').uncheck();
    await row('/video/待整理/DEMO-001.mkv').click();
    assert.equal(await page.locator('#path-browser-selection').textContent(),'/video/待整理/DEMO-001.mkv');
    if(out)await page.screenshot({path:path.join(out,'path-picker-dark.png')});
    await page.locator('#path-browser-choose').click();
    assert.equal(await page.locator('#input-directory').inputValue(),'/video/待整理/DEMO-001.mkv');
    assert.equal(await page.locator('#path-browser-dialog').isVisible(),false);
    await page.reload();
    await page.waitForFunction(()=>document.querySelector('#input-directory').value==='/video/待整理/DEMO-001.mkv');
    if(process.env.JAVSP_TEST_APP!=='1') {
      await page.locator('#task-form button[type="submit"]').click();
      await page.waitForFunction(()=>document.querySelector('#task-message').textContent.includes('已加入'));
      assert.equal(await page.locator('#input-directory').inputValue(),'/video/待整理/DEMO-001.mkv');
    }
    await page.locator('#input-directory').fill('/video/手动输入');
    await page.reload();
    await page.waitForFunction(()=>document.querySelector('#input-directory').value==='/video/手动输入');
    await page.locator('#input-directory').fill('');
    await page.reload();
    await page.locator('#docker-path-browser').waitFor({state:'visible'});
    assert.equal(await page.locator('#input-directory').inputValue(),'');
    await page.locator('#input-directory').fill('/video');
    await page.locator('#docker-path-browser').click();
    await row('/video/待整理').waitFor();
    await page.locator('#path-browser-address').fill('/video/待整理');
    await page.locator('#path-browser-address').press('Enter');
    await row('/video/待整理/DEMO-001.mkv').waitFor();
    await page.locator('#path-browser-up').click();
    await row('/video/待整理').waitFor();
    await row('/video/待整理').click();
    await page.locator('#path-browser-choose').click();
    assert.equal(await page.locator('#input-directory').inputValue(),'/video/待整理');
    await page.locator('[data-theme-toggle]').click();
    await page.locator('#docker-path-browser').click();
    await row('/video/待整理/DEMO-001.mkv').waitFor();
    if(out)await page.screenshot({path:path.join(out,'path-picker-light.png')});
    await page.locator('#path-browser-address').fill('/missing');
    await page.locator('#path-browser-go').click();
    await page.waitForFunction(()=>document.querySelector('#path-browser-message').textContent.includes('不存在'));
    assert.equal(await page.locator('#path-browser-choose').isDisabled(),true);
    await page.locator('#path-browser-locations [data-path-browser-goto="/video"]').click();
    await row('/video/待整理').waitFor();
    await page.locator('#path-browser-refresh').click();
    await row('/video/待整理').waitFor();
    assert.equal(await page.locator('#path-browser-message').textContent(),'');
    await page.locator('#path-browser-breadcrumb [data-path-browser-goto="/"]').click();
    await row('/video').waitFor();
    await page.setViewportSize({width:390,height:844});
    assert.ok(await page.evaluate(()=>document.querySelector('#path-browser-dialog').getBoundingClientRect().right<=innerWidth));
    assert.ok(await page.evaluate(()=>document.querySelector('#path-browser-dialog').getBoundingClientRect().left>=0));
    if(out)await page.screenshot({path:path.join(out,'path-picker-mobile.png')});
    await page.locator('#path-browser-list').focus();await page.keyboard.press('ArrowDown');
    assert.equal(await row('/video').getAttribute('aria-selected'),'true');
    await page.keyboard.press('Enter');await row('/video/待整理').waitFor();
    await page.keyboard.press('Backspace');await row('/video').waitFor();
    assert.deepEqual(errors,[]);
    console.log('Path picker browser checks passed: folders, nested paths, file and directory selection, typed path, status/search filtering, error recovery, refresh, keyboard, light/dark and mobile.');
  }finally{await browser.close();}
}
main().catch(error=>{console.error(error);process.exitCode=1;});
