const assert = require('node:assert/strict');
const {test} = require('node:test');
const fs = require('node:fs');
const vm = require('node:vm');
const source = fs.readFileSync('javsp_web/web/assets/app.js','utf8');
function context(api) {
  const begin=source.indexOf('// --- FlareSolverr settings ---');
  const end=source.indexOf('// --- end FlareSolverr settings ---');
  assert.ok(begin>=0 && end>begin, 'browser service UI must be implemented');
  const message={textContent:''};
  const ctx={FIELD_LABELS:{},FIELD_DESCRIPTIONS:{},readConfigFields:()=>({network:{flaresolverr_url:'http://solver:8191'}}),
    api,$:()=>message};
  vm.createContext(ctx);vm.runInContext(source.slice(begin,end),ctx);
  return {ctx,message};
}
test('service connection test sends unsaved network URL and explains readiness limit',async()=>{
  let sent;
  const {ctx,message}=context(async(url,args)=>{sent={url,body:JSON.parse(args.body)};return {ok:true,version:'3.test'};});
  const button={disabled:false,textContent:'测试浏览器服务'};
  await ctx.testBrowserService(button);
  assert.equal(sent.url,'/api/presets/network/flaresolverr-test');
  assert.equal(sent.body.url,'http://solver:8191');
  assert.match(message.textContent,/3.test/);assert.match(message.textContent,/不代表/);
  assert.equal(button.disabled,false);assert.equal(button.textContent,'测试浏览器服务');
});
test('connection failure is shown as text and button is restored',async()=>{
  const {ctx,message}=context(async()=>{throw Error('service unavailable <unsafe>');});
  const button={disabled:false,textContent:'测试'};
  await ctx.testBrowserService(button);
  assert.equal(message.textContent,'service unavailable <unsafe>');
  assert.equal(button.disabled,false);
});
