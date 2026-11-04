const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');
const {test} = require('node:test');
const source=fs.readFileSync(path.join(__dirname,'../javsp_web/web/assets/app.js'),'utf8');
function client(request=async()=>({path:'/',parent:null,entries:[]})) {
  const nodes=new Map();
  const node=id=>{if(!nodes.has(id)) nodes.set(id,{innerHTML:'',textContent:'',value:'',disabled:false,hidden:false,classList:{toggle(){}},setAttribute(){},querySelector(){return null;}});return nodes.get(id);};
  const state={pathBrowser:{kind:'any',currentPath:'/',entries:[],selectedIndex:-1}};
  const context=vm.createContext({state,$:node,api:request,encodeURIComponent,formatBytes:value=>value+' B',formatMtime:()=>'',renderPathBreadcrumb(){},renderRecentPathChips(){},savePathHistory(){},PATH_BROWSER_FOLDER_ICON:'folder',PATH_BROWSER_FILE_ICON:'file',escapeHtml:value=>String(value).replaceAll('&','&amp;').replaceAll('<','&lt;').replaceAll('"','&quot;')});
  vm.runInContext(source.slice(source.indexOf('function pathBrowserVisibleEntries()'),source.indexOf('function confirmAction(')),context);
  return {context,state,node};
}
test('directory rows render without the undefined scrapedBadge crash',async()=>{
  const c=client(async()=>({path:'/video',parent:'/',entries:[{name:'新影片',path:'/video/新影片',kind:'directory',scraped:false},{name:'ABC-123.mp4',path:'/video/ABC-123.mp4',kind:'file',scraped:true,size:10}]}));
  await c.context.loadDockerPathBrowser('/video');
  assert.equal(c.node('#path-browser-message').textContent,'');
  assert.match(c.node('#path-browser-list').innerHTML,/新影片/);
  assert.match(c.node('#path-browser-list').innerHTML,/资料有效/);
  assert.equal(c.node('#path-browser-choose').disabled,false);
});
test('file names and paths render as text and unknown flags are not claimed scraped',()=>{
  const c=client();
  c.state.pathBrowser.entries=[{name:'<img src=x>.mp4',path:'/video/"unsafe',kind:'file',size:10}];
  c.context.renderPathBrowserRows();
  assert.doesNotMatch(c.node('#path-browser-list').innerHTML,/<img src=x>/);
  assert.match(c.node('#path-browser-list').innerHTML,/&lt;img/);
  assert.doesNotMatch(c.node('#path-browser-list').innerHTML,/>已刮削</);
});
test('selection footer follows the selected file and directory-only mode rejects files',()=>{
  const c=client();
  c.state.pathBrowser.entries=[{name:'A.mp4',path:'/video/A.mp4',kind:'file',scraped:false}];
  c.state.pathBrowser.selectedIndex=0;
  c.context.renderPathBrowserRows();
  assert.equal(c.node('#path-browser-selection').textContent,'/video/A.mp4');
  assert.match(c.node('#path-browser-choose').textContent,/文件/);
  c.state.pathBrowser.kind='directory';c.state.pathBrowser.currentPath='/video';
  c.context.renderPathBrowserRows();
  assert.equal(c.node('#path-browser-selection').textContent,'/video');
});
test('loading and failed directory reads cannot submit an old or invalid selection',async()=>{
  let reject;
  const c=client(()=>new Promise((_,r)=>reject=r));
  const pending=c.context.loadDockerPathBrowser('/missing');
  assert.equal(c.node('#path-browser-choose').disabled,true);
  reject(new Error('permission denied'));await pending;
  assert.equal(c.node('#path-browser-choose').disabled,true);
  assert.match(c.node('#path-browser-message').textContent,/permission denied/);
});
test('late directory replies cannot overwrite a more recent location',async()=>{
  const replies={};
  const c=client(url=>new Promise(resolve=>replies[url]=resolve));
  const first=c.context.loadDockerPathBrowser('/old');
  const second=c.context.loadDockerPathBrowser('/new');
  replies['/api/path/browse?path=%2Fnew']({path:'/new',parent:'/',entries:[]});await second;
  replies['/api/path/browse?path=%2Fold']({path:'/old',parent:'/',entries:[]});await first;
  assert.equal(c.state.pathBrowser.currentPath,'/new');
});
test('unscraped filter keeps mixed folders navigable while hiding scraped videos',()=>{
  const c=client();
  c.state.pathBrowser.onlyUnscraped=true;
  c.state.pathBrowser.entries=[{name:'混合目录',path:'/video/mixed',kind:'directory',scraped:true},{name:'old.mp4',kind:'file',scraped:true},{name:'new.mp4',kind:'file',scraped:false}];
  assert.deepEqual(Array.from(c.context.pathBrowserVisibleEntries(),entry=>entry.name),['混合目录','new.mp4']);
});
