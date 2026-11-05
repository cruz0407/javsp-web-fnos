const assert=require('node:assert/strict');
const {chromium}=require(process.env.PLAYWRIGHT_MODULE||'playwright');
const base=process.env.JAVSP_PREVIEW_URL||'http://127.0.0.1:18791';
(async()=>{
  const browser=await chromium.launch({headless:true});
  try{
    const page=await browser.newPage({viewport:{width:1440,height:1000}});
    await page.addInitScript(()=>{window.manualDemoActive=true;});
    const errors=[];page.on('pageerror',error=>errors.push(error.message));
    await page.route('**/*',route=>new URL(route.request().url()).origin===base?route.continue():route.abort());
    let active=true;
    await page.goto(base+'/demo.html#scrape');
    await page.locator('[data-manual-open]').waitFor({state:'visible',timeout:5000});
    await page.route('**/google-browser/vnc.html?*',route=>route.fulfill({contentType:'text/html',body:'<html><body>模拟 NAS 验证窗口</body></html>'}));
    await page.locator('[data-manual-open]').click();
    assert.ok(await page.locator('.manual-browser-dialog').isVisible());
    assert.match(await page.locator('.manual-browser-dialog iframe').getAttribute('src'),/api%2Fmanual-browser%2Ftest-session%2Fdesktop/);
    await page.locator('[data-manual-close]').click();
    assert.ok(await page.locator('[data-manual-open]').isVisible());
    await page.setViewportSize({width:390,height:844});
    await page.locator('[data-manual-open]').click();
    assert.ok(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth+2));
    if(process.env.JAVSP_TEST_SCREENSHOTS)await page.screenshot({path:process.env.JAVSP_TEST_SCREENSHOTS+'/manual-browser-mobile.png',fullPage:true});
    await page.locator('[data-manual-close]').click();
    await page.locator('[data-manual-cancel]').click();
    await page.locator('.manual-browser-notice').waitFor({state:'hidden'});
    assert.deepEqual(errors,[]);
    console.log('PASS: manual verification prompt, safe iframe, close keeps waiting, cancel, mobile layout');
  }finally{await browser.close();}
})().catch(error=>{console.error(error);process.exitCode=1;});
