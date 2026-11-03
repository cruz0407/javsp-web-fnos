const assert=require('node:assert/strict');
const fs=require('node:fs');
const path=require('node:path');
const vm=require('node:vm');
const {test}=require('node:test');
const source=fs.readFileSync(path.join(__dirname,'../javsp_web/web/assets/app.js'),'utf8');
function client(storage=new Map(),username='alice'){
  const input={value:''};
  const context=vm.createContext({state:{user:{username}},$:()=>input,localStorage:{getItem:key=>storage.has(key)?storage.get(key):null,setItem:(key,value)=>storage.set(key,value)}});
  vm.runInContext(source.slice(source.indexOf('function manualPathMemoryKey()'),source.indexOf('function clearManualFileSelection()')),context);
  return {context,input,storage};
}
test('typed path survives a fresh page session',()=>{
  const first=client();first.input.value='/video/新影片';first.context.rememberManualPath();
  const second=client(first.storage);second.context.restoreManualPath();
  assert.equal(second.input.value,'/video/新影片');
});
test('explicit clearing remains empty after refresh',()=>{
  const first=client();first.input.value='/video';first.context.rememberManualPath();
  first.input.value='';first.context.rememberManualPath();
  const second=client(first.storage);second.context.restoreManualPath();
  assert.equal(second.input.value,'');
});
test('path memory does not leak between login accounts',()=>{
  const alice=client();alice.input.value='/video/alice';alice.context.rememberManualPath();
  const bob=client(alice.storage,'bob');bob.context.restoreManualPath();
  assert.equal(bob.input.value,'');
});
test('restoring memory never replaces a path already being edited',()=>{
  const first=client();first.input.value='/video/old';first.context.rememberManualPath();
  const second=client(first.storage);second.input.value='/video/new';second.context.restoreManualPath();
  assert.equal(second.input.value,'/video/new');
});
test('unavailable browser storage does not prevent path entry',()=>{
  const c=client();c.context.localStorage={getItem(){throw Error('denied');},setItem(){throw Error('denied');}};
  assert.doesNotThrow(()=>c.context.restoreManualPath());
  c.input.value='/video';assert.doesNotThrow(()=>c.context.rememberManualPath());
  assert.equal(c.input.value,'/video');
});
