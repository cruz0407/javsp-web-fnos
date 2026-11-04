const assert=require('node:assert/strict');
const {test}=require('node:test');
const db=require('../javsp_web/web/assets/fnos-database.js');
test('changed fields preserve null, empty and numeric semantics',()=>{
 const record={values:{title:'old',overview:null,runtime:'90'},columns:[{name:'title',editable:true},{name:'overview',editable:true},{name:'runtime',editable:true}]};
 assert.deepEqual(db.changesFor(record,{title:'old',overview:null,runtime:90}),{});
 assert.deepEqual(db.changesFor(record,{title:'new',overview:'',runtime:100}),{title:'new',overview:'',runtime:100});
});
test('table values and diff previews escape markup and distinguish NULL',()=>{
 assert.match(db.cell(null),/NULL/);
 assert.match(db.cell('<script>'),/&lt;script&gt;/);
 assert.doesNotMatch(db.diffMarkup({values:{title:'before'}},{title:'<img>'}),/<img>/);
 assert.match(db.diffMarkup({values:{overview:null}},{overview:''}),/空字符串/);
});
