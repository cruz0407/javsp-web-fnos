const assert = require('node:assert/strict');
const vm = require('node:vm');
const fs = require('node:fs');
const path = require('node:path');
const consoleUi = require('../javsp_web/web/assets/console.js');
assert.equal(consoleUi.resolveView('nonsense', 'admin'), 'scrape');
assert.equal(consoleUi.resolveView('settings', 'operator'), 'scrape');
assert.equal(consoleUi.resolveView('tasks', 'operator'), 'scrape');
assert.equal(consoleUi.resolveView('dashboard','admin'),'scrape');
assert.equal(consoleUi.initialView('#fnos-bridge', 'overview', 'admin'), 'fnos-bridge');
assert.equal(consoleUi.initialView('', 'overview', 'admin'), 'overview');
assert.equal(consoleUi.initialView('#settings', 'scrape', 'operator'), 'scrape');
assert.equal(consoleUi.initialView('#%broken', '', 'admin'), 'scrape');
const source = fs.readFileSync(path.join(__dirname, '../javsp_web/web/assets/app.js'), 'utf8');
const context = vm.createContext({document:{querySelector:()=>({dataset:{panel:'scrape'}})}, state:{taskPage:0,taskPageSize:50}, URLSearchParams, $:()=>null});
vm.runInContext(source.slice(source.indexOf('function taskPageRequest()'), source.indexOf('async function loadTasks()')),context);
assert.match(context.taskPageRequest(), /view=all/);
console.log('Console routing and all-source task requests passed.');

async function verifyRetryPreparation() {
  const nodes = new Map();
  const node = id => { if (!nodes.has(id)) nodes.set(id, {value:'',textContent:'',checked:false,options:[{value:'original'}]}); return nodes.get(id); };
  const task = {input_directory:'/video/original',input_files:['/video/a.mp4','/video/b.mp4'],preset_id:'original'};
  let view, selected;
  const retry = vm.createContext({api:async()=>task,$:node,document:{querySelector:node},showView:value=>view=value,loadPresets:async()=>{},setManualFileSelection:files=>selected=files,clearManualFileSelection(){},rememberManualPath(){}});
  vm.runInContext(source.slice(source.indexOf('async function prepareTaskRetry('),source.indexOf('async function checkScrapeStatus()')),retry);
  await retry.prepareTaskRetry('failed');
  assert.equal(view, 'scrape');
  assert.deepEqual(selected, task.input_files);
  assert.equal(node('#task-preset').value, 'original');
  assert.equal(node('input[name="scrape-scope"][value="all"]').checked, true);
  assert.match(node('#task-message').textContent, /核对/);
}
verifyRetryPreparation().catch(error=>{console.error(error);process.exitCode=1;});
