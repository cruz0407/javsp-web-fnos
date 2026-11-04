const assert=require('node:assert/strict');
const fs=require('node:fs');
const path=require('node:path');
const vm=require('node:vm');
const {test}=require('node:test');
const source=fs.readFileSync(path.join(__dirname,'../javsp_web/web/assets/app.js'),'utf8');
const context=vm.createContext({escapeHtml:value=>String(value??'').replaceAll('&','&amp;').replaceAll('<','&lt;').replaceAll('"','&quot;'),imageCountsMarkup:()=>''});
vm.runInContext(source.slice(source.indexOf('function crawlerStatusClass('),source.indexOf('function imageCountsMarkup(')),context);
test('failed legacy records describe missing reason rather than claiming the crawler is still running',()=>{
  assert.match(context.crawlerTooltip('失败',{}),/失败/);
  assert.match(context.crawlerTooltip('失败',{}),/未记录/);
  assert.doesNotMatch(context.crawlerTooltip('失败',{}),/正在等待/);
});
test('crawler feedback exposes actual failure reason and successful metadata',()=>{
  assert.match(context.crawlerTooltip('失败',{reason:'HTTP 403: access denied'}),/HTTP 403: access denied/);
  const text=context.crawlerTooltip('完成',{dvdid:'ABC-123',title:'Test title',url:'https://example.test/movie'});
  for(const value of ['ABC-123','Test title','https://example.test/movie'])assert.ok(text.includes(value));
  assert.match(context.crawlerTooltip('完成',{}),/未记录/);
});
test('not found and retry are distinguished from failures',()=>{
  assert.match(context.crawlerTooltip('未找到',{}),/未找到/);
  assert.match(context.crawlerTooltip('重试 2/3',{attempt:2,total:3,reason:'timeout'}),/2\/3/);
  assert.match(context.crawlerTooltip('重试 2/3',{attempt:2,total:3,reason:'timeout'}),/timeout/);
});
test('each source has an accessible click-to-expand result and escaped user content',()=>{
  const html=context.progressMarkup({id:'test',progress:{crawlers:{javdb:'失败'},crawler_details:{javdb:{reason:'<img src=x>'}},stages:{}}});
  assert.match(html,/<details class="crawler-result/);
  assert.match(html,/<summary/);
  assert.match(html,/&lt;img/);
  assert.doesNotMatch(html,/<img src=x>/);
});
