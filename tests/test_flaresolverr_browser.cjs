/* A small static-preview smoke check; no solver or external website requests. */
const assert=require('node:assert/strict');
const {chromium}=require(process.env.PLAYWRIGHT_MODULE||'playwright');
const base=process.env.JAVSP_PREVIEW_URL||'http://127.0.0.1:18791';
(async()=>{
  const browser=await chromium.launch({headless:true});
  try {
    const page=await browser.newPage({viewport:{width:1440,height:1100},colorScheme:'dark'});
    const errors=[];page.on('pageerror',e=>errors.push(e.message));
    await page.route('**/*',route=>new URL(route.request().url()).origin===base?route.continue():route.abort());
    await page.goto(base+'/demo.html#presets');
    await page.locator('[data-preset-tab="network"]').click();
    const field=name=>page.locator(`[data-config-path="network.flaresolverr_${name}"]`);
    await field('enabled').waitFor({state:'visible'});
    assert.equal(await field('enabled').inputValue(),'false');
    assert.equal(await field('timeout').inputValue(),'20');
    await field('url').fill('http://flaresolverr:8191/v1');
    await page.locator('#test-preset-browser').click();
    await page.waitForFunction(()=>document.querySelector('#preset-browser-test-message').textContent.length>0);
    if(process.env.JAVSP_TEST_SCREENSHOTS)await page.screenshot({path:process.env.JAVSP_TEST_SCREENSHOTS+'/flaresolverr-network.png',fullPage:true});
    await page.setViewportSize({width:390,height:844});
    assert.ok(await page.locator('#test-preset-browser').isVisible());
    assert.ok(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth+2));
    assert.deepEqual(errors,[]);
    console.log('PASS: browser fallback network fields, service diagnostic feedback, mobile layout');
  } finally {await browser.close();}
})().catch(error=>{console.error(error);process.exitCode=1;});
