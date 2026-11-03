const assert=require('node:assert/strict');
const fs=require('node:fs');
const vm=require('node:vm');
const path=require('node:path');
const {test}=require('node:test');
const modulePath=path.join(__dirname,'../javsp_web/web/assets/scrape-workspace.js');
const workspace=require(modulePath);
test('scan and scrape stages are named by the operation the user is waiting for',()=>{
  assert.equal(workspace.statusLabel({task_type:'scan',status:'running'}),'扫描中');
  assert.equal(workspace.statusLabel({task_type:'scrape',status:'running'}),'刮削中');
  assert.equal(workspace.statusLabel({status:'failed'}),'失败');
  assert.equal(workspace.statusLabel({status:'unrecognized'}),'未知状态');
});
test('logs preserve actual messages rather than interpreting file contents as HTML',()=>{
  assert.equal(workspace.logText({log_entries:[{message:'<script>test</script>',detail:'timeout'}]}),'<script>test</script>\n  timeout');
  assert.equal(workspace.logText({log_tail:['one','two']}),'one\ntwo');
  assert.match(workspace.logText({}),/暂无日志/);
});
function controller(api){
  const nodes=new Map();
  const node=id=>{if(!nodes.has(id))nodes.set(id,{textContent:'',hidden:false,disabled:false,scrollHeight:100,scrollTop:0,clientHeight:100,classList:{toggle(){}},setAttribute(){},addEventListener(){}});return nodes.get(id);};
  const context=vm.createContext({module:{exports:{}},document:{hidden:false,getElementById:node,addEventListener(){},querySelectorAll:()=>[]},window:{setTimeout:()=>1,clearTimeout(){},matchMedia:()=>({matches:true})},setTimeout:()=>1,clearTimeout(){}});
  vm.runInContext(fs.readFileSync(modulePath,'utf8'),context);
  return {ui:context.module.exports.createController({api,reloadTasks:async()=>{}}),node};
}
test('late task logs cannot replace the currently selected task',async()=>{
  const pending={};const c=controller(url=>new Promise(resolve=>pending[url]=resolve));
  c.ui.activate();
  const a=c.ui.inspect('A');const b=c.ui.inspect('B');
  pending['/api/tasks/B']({id:'B',status:'failed',file_name:'B.mp4',log_tail:['B log']});await b;
  pending['/api/tasks/A']({id:'A',status:'succeeded',file_name:'A.mp4',log_tail:['A log']});await a;
  assert.equal(c.node('workspace-inspector-name').textContent,'B.mp4');
  assert.equal(c.node('workspace-task-log').textContent,'B log');
});
test('failed log reads leave a retryable state and can recover',async()=>{
  let failed=true;
  const c=controller(async url=>{if(url.includes('fnos'))return {};if(failed)throw Error('offline');return {id:'A',file_name:'A.mp4',status:'running',log_tail:['recovered']};});
  c.ui.activate();await c.ui.inspect('A');
  assert.match(c.node('workspace-inspector-message').textContent,/offline/);
  failed=false;await c.ui.inspect('A');
  assert.equal(c.node('workspace-task-log').textContent,'recovered');
});
test('leaving the workspace makes pending log responses harmless',async()=>{
  let resolve;
  const c=controller(url=>url.includes('fnos')?Promise.resolve({}):new Promise(r=>resolve=r));
  c.ui.activate();const pending=c.ui.inspect('A');c.ui.deactivate();
  resolve({id:'A',file_name:'stale.mp4',log_tail:['stale']});await pending;
  assert.notEqual(c.node('workspace-inspector-name').textContent,'stale.mp4');
});
test('switching tasks hides the previous task actions until the new detail arrives',async()=>{
  let resolve;
  const c=controller(url=>url.endsWith('/A')?Promise.resolve({id:'A',status:'running',file_name:'A.mp4'}):url.endsWith('/B')?new Promise(r=>resolve=r):Promise.resolve({}));
  c.ui.activate();await c.ui.inspect('A');
  assert.equal(c.node('workspace-inspector-stop').hidden,false);
  const second=c.ui.inspect('B');
  assert.equal(c.node('workspace-inspector-stop').hidden,true);
  assert.equal(c.node('workspace-inspector-retry').hidden,true);
  resolve({id:'B',status:'failed',file_name:'B.mp4'});await second;
});
test('deleting the inspected task clears obsolete controls and selects the remaining task',async()=>{
  const c=controller(async url=>url.includes('fnos')?{}:{id:url.split('/').at(-1),file_name:url.split('/').at(-1)+'.mp4',status:'failed'});
  c.ui.activate();await c.ui.inspect('A');
  c.ui.removed('A');
  assert.equal(c.node('workspace-inspector-retry').hidden,true);
  assert.equal(c.node('workspace-inspector').hidden,true);
  c.ui.updateTasks({items:[{id:'B',status:'failed'}],metrics:{total:1}});
  await c.ui.inspect('B');
  assert.equal(c.node('workspace-inspector-name').textContent,'B.mp4');
});
