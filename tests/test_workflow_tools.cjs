const assert=require('node:assert/strict');
const {test}=require('node:test');
const tools=require('../javsp_web/web/assets/workflow-tools.js');
test('selection only includes retryable local tasks',()=>{
 assert.equal(tools.retryable({status:'failed'}),true);
 assert.equal(tools.retryable({status:'cancelled',task_type:'scan'}),true);
 for(const t of [{status:'running'},{status:'succeeded'},{status:'failed',task_type:'media'},{status:'failed',image_retry_running:true}])assert.equal(tools.retryable(t),false);
});
test('selection state is escaped in task markup',()=>{
 const markup=tools.selectionMarkup({id:'<unsafe>',status:'failed'},new Set(['<unsafe>']));
 assert.match(markup,/checked/);assert.match(markup,/&lt;unsafe&gt;/);assert.doesNotMatch(markup,/<unsafe>/);
});
test('preset fallback and storage scope are explicit',()=>{
 assert.equal(tools.presetChoice([{id:'default'},{id:'custom'}],'','custom'),'custom');
 assert.equal(tools.presetChoice([{id:'default'}],'deleted','deleted'),'default');
 assert.notEqual(tools.presetKey('one'),tools.presetKey('two'));
});
test('incremental check explains states and safely escapes names and reasons',()=>{
 const html=tools.inspectionMarkup({total:2,counts:{new:1,review:1},items:[{name:'<img>',state:'review',reason:'<script>'}]});
 assert.match(html,/待检查/);assert.match(html,/&lt;img&gt;/);assert.match(html,/&lt;script&gt;/);
 assert.doesNotMatch(html,/<script>/);assert.match(html,/不自动覆盖/);
});
