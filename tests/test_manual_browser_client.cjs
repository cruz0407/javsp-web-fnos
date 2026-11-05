const assert=require('node:assert/strict');
const {test}=require('node:test');
const ui=require('../javsp_web/web/assets/manual-browser.js');
test('waiting verification has an explicit open action and no secret or external iframe',()=>{
  const html=ui.statusMarkup([{id:'abc',host:'site.test<unsafe>',scope:'test',status:'waiting'}]);
  assert.match(html,/打开验证窗口/);assert.match(html,/site.test&lt;unsafe&gt;/);
  assert.doesNotMatch(html,/<iframe/);
  assert.match(ui.desktopUrl('abc'),/google-browser\/vnc.html/);
  assert.match(ui.desktopUrl('abc'),/manual-browser/);
});
test('queued request does not expose a desktop before it owns the screen',()=>{
  const html=ui.statusMarkup([{id:'abc',host:'site.test',scope:'test',status:'queued'}]);
  assert.match(html,/排队/);assert.doesNotMatch(html,/data-manual-open=/);
  assert.throws(()=>ui.desktopUrl('../invalid'));
});
