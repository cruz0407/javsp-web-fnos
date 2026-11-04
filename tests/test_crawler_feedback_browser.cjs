const assert=require('node:assert/strict');
const path=require('node:path');
const {chromium}=require(process.env.PLAYWRIGHT_MODULE || 'playwright');
const base=process.env.JAVSP_PREVIEW_URL || 'http://127.0.0.1:18791';
const out=process.env.JAVSP_TEST_SCREENSHOTS;
function luminance(css){const values=css.match(/[\d.]+/g).slice(0,3).map(Number).map(v=>{const s=v/255;return s<=0.04045?s/12.92:((s+0.055)/1.055)**2.4;});return values[0]*0.2126+values[1]*0.7152+values[2]*0.0722;}
async function main(){
  const browser=await chromium.launch({headless:true});
  try{
    const page=await browser.newPage({viewport:{width:1440,height:1100},colorScheme:'dark'});
    const errors=[];page.on('pageerror',e=>errors.push(e.message));
    await page.route('**/*',route=>new URL(route.request().url()).origin===base?route.continue():route.abort());
    await page.goto(base+'/demo.html#scrape');
    const task=page.locator('#task-table .workspace-task').first();
    await task.locator('.workspace-task-more>summary').click();
    await task.locator('[data-task-toggle]').click();
    await task.locator('.workspace-task-more>summary').click();
    const failed=task.locator('.crawler-result').filter({has:page.locator('.crawler-failed')});
    const tooltip=failed.locator('.crawler-tooltip');
    await failed.locator('summary').hover();
    await tooltip.waitFor({state:'visible'});
    assert.match(await tooltip.textContent(),/连接超时/);
    const colors=await tooltip.evaluate(el=>({background:getComputedStyle(el).backgroundColor,text:getComputedStyle(el).color}));
    const a=luminance(colors.background),b=luminance(colors.text);
    assert.ok((Math.max(a,b)+0.05)/(Math.min(a,b)+0.05)>4.5,'dark tooltip text has readable contrast');
    await failed.locator('summary').click();
    await failed.locator('.crawler-result-body').waitFor({state:'visible'});
    assert.match(await failed.locator('.crawler-result-body').textContent(),/15 秒/);
    assert.equal(await tooltip.isVisible(),false);
    await failed.locator('.crawler-result-body').scrollIntoViewIfNeeded();
    if(out)await page.screenshot({path:path.join(out,'crawler-result-dark.png'),fullPage:true});
    const success=task.locator('.crawler-result').filter({has:page.locator('.crawler-completed')});
    await success.locator('summary').focus();await page.keyboard.press('Enter');
    assert.match(await success.locator('.crawler-result-body').textContent(),/番号：DEMO-001/);
    await page.locator('[data-theme-toggle]').click();
    await failed.locator('summary').click();await failed.locator('summary').hover();
    await tooltip.waitFor({state:'visible'});
    const light=await tooltip.evaluate(el=>({background:getComputedStyle(el).backgroundColor,text:getComputedStyle(el).color}));
    const c=luminance(light.background),d=luminance(light.text);
    assert.ok((Math.max(c,d)+0.05)/(Math.min(c,d)+0.05)>4.5,'light tooltip text has readable contrast');
    await failed.locator('summary').click();
    if(out)await page.screenshot({path:path.join(out,'crawler-result-light.png'),fullPage:true});
    assert.deepEqual(errors,[]);
    console.log('Crawler result browser checks passed: dark/light hover contrast, actual failure reason, persistent click expansion, keyboard access and success metadata.');
  }finally{await browser.close();}
}
main().catch(error=>{console.error(error);process.exitCode=1;});
