const assert=require('node:assert/strict');
const {test}=require('node:test');
const film=require('../javsp_web/web/assets/film-detail.js');
test('failed task shows its actual reason and a direct retry action',()=>{
  const html=film.resultMarkup({id:'bad',status:'failed',error:'HTTP 403 <unsafe>',progress:{crawlers:{javdb:'失败'},crawler_details:{javdb:{reason:'timeout'}}}});
  assert.match(html,/HTTP 403 &lt;unsafe&gt;/);
  assert.match(html,/timeout/);
  assert.match(html,/data-retry-scrape="bad"/);
});
test('media library items never claim they were scraped successfully',()=>{
  const html=film.resultMarkup({id:'media-1',task_type:'media',status:'succeeded'});
  assert.match(html,/媒体库影片/);
  assert.doesNotMatch(html,/刮削完成/);
});
test('source success and missing historical reasons have explicit descriptions',()=>{
  const html=film.resultMarkup({id:'done',status:'succeeded',progress:{crawlers:{a:'完成',b:'失败'},crawler_details:{a:{title:'returned title',dvdid:'ABC-123'}}}});
  assert.match(html,/returned title/);assert.match(html,/未记录/);
});
test('successful metadata still explains rejected placeholder artwork',()=>{
  const html=film.resultMarkup({id:'done',status:'succeeded',progress:{images:{errors:[{kind:'fanart',current:2,error:'NOW PRINTING 占位图 <unsafe>'}]}}});
  assert.match(html,/剧照 2/);assert.match(html,/NOW PRINTING 占位图 &lt;unsafe&gt;/);
  assert.match(html,/刮削完成/);
});
