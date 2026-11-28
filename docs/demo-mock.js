(() => {
  const seed = window.JavspDemoSeed;
  document.addEventListener('click', event => {
    if (event.target.closest('#logout')) {
      event.preventDefault();
      event.stopImmediatePropagation();
      location.href = 'index.html';
    }
  }, true);
  const copy = value => JSON.parse(JSON.stringify(value));
  const now = () => new Date().toISOString();
  const id = () => crypto.randomUUID().replaceAll('-', '');
  const json = (value, status = 200) => new Response(JSON.stringify(value), { status, headers: { 'Content-Type': 'application/json' } });
  const denied = () => json({ detail: '静态示例不执行此操作，请在自己部署的 JavSP WEB 中使用。' }, 409);
  const metadata = { dvdid: 'DEMO-001', title: '媒体库整理示例', actress: ['示例演员'], publish_date: '2026-10-10', genre: ['演示数据'], plot: '此资料只用于演示界面。' };
  const makeTask = (name, status = 'succeeded') => ({
    id: id(), name, file_name: `${name}.mkv`, input_directory: `/video/待整理/${name}.mkv`, preset_id: 'default', preset_name: '默认预设', source: 'manual',
    status, created_at: now(), finished_at: now(), cover_count: 0, fanart_count: 0, output_directory: `/video/媒体库/${name}`, error: status === 'failed' ? '资料汇总失败：所有数据源均未取得必需字段：封面' : '',
    log_tail: ['演示扫描完成', status === 'failed' ? '示例失败：封面资料缺失' : '演示整理完成'],
    log_entries: [{ group: 'result', level: status === 'failed' ? 'error' : 'success', message: status === 'failed' ? '封面资料缺失（演示）' : '整理完成（演示）' }, { group: 'notes', level: 'info', message: '此处为模拟结果，未读取文件或访问爬虫站点' }],
    progress: { stages: { concurrent: { percent: 100 }, summary: { percent: 100 }, images: { percent: status === 'failed' ? 0 : 100 } }, crawlers: { javdb: '完成', mgstage:'失败', fanza:'未找到' }, crawler_details: {javdb:{dvdid:name,title:'演示影片资料',url:'https://example.com/movie'},mgstage:{reason:'连接超时：15 秒内未收到数据源响应（演示）'},fanza:{reason:'该番号没有匹配记录（演示）'}}, metadata: { ...metadata, dvdid: name }, images: { cover_done: 0, cover_status: 'pending', fanart_done: 0, fanart_total: 0, fanart_status: 'pending' } },
  });
  const tasks = [makeTask('DEMO-001'), makeTask('DEMO-002', 'failed')];
  const pathHistories={};
  const incrementalDemo=()=>[
    {name:'NEW-001.mkv',state:'new',label:'新影片',reason:'没有对应 NFO，准备获取影片资料'},
    {name:'DONE-002.mkv',state:'complete',label:'已完成',reason:'NFO 有效且对应影片，所需图片完整，跳过'},
    {name:'FIX-003.mkv',state:'repair',label:'待补全',reason:'资料有效，缺少封面，使用已保存来源只补图'},
    {name:'CHECK-004.mkv',state:'review',label:'待检查',reason:'NFO 影片标识与视频文件名冲突，不自动覆盖'},
    {name:'WAIT-005.mkv',state:'deferred',label:'暂缓处理',reason:'视频在最近 15 秒内有写入，等待稳定后再处理'}
  ].map(r=>({...r,path:'/video/智能演示/'+r.name,scraped:['complete','repair'].includes(r.state)}));
  const bridgeRuns=[{id:'demo-history-old',dry_run:true,updated:1,skipped:1,failed:0,finished_at:Date.now()/1000-86400,results_total:2,results:[{name:'DEMO-001',status:'完成',detail:'历史试运行（模拟，不写数据库）'},{name:'DEMO-002',status:'跳过',detail:'未在飞牛影视找到（模拟）'}]}];
  function rememberBridgeRun(run){run.id=id();run.results_total=run.results?.length||0;bridgeRuns.unshift(copy(run));bridgeRuns.splice(20);return run;}
  const bridge = {running:true,syncing:false,enabled:true,auto_sync_pending:false,next_run_tz:'Asia/Shanghai',next_run_ts:Date.now()/1000+3600,last_run:null,
    settings:{media_dirs:['/video'],path_map:{'/video':'/vol1/1000/飞牛影视/11'},trim_db:'/trim/db/trimmedia.db',trim_img_dir:'/trim/img',cron:'5 2 * * *',http_timeout:25,proxy:'',enabled:true,auto_sync_after_scrape:true,overwrite:true,backup_db:true,sync_artwork:true,sync_subtitles:true,download_actor_images:true},
    preflight:{media_dirs:[{path:'/video',exists:true}],trim_db:{path:'/trim/db/trimmedia.db',exists:true},trim_img_dir:{path:'/trim/img',exists:true}}};
  const databaseTables={
    item:{label:'影片',fields:{guid:false,title:true,original_title:true,sort_title:true,overview:true,type:false,path:false,runtime:true,release_date:true,adult:true,content_ratings:true,update_time:false},rows:Array.from({length:32},(_,i)=>({guid:`demo-film-${String(i+1).padStart(3,'0')}`,title:`媒体整理示例 ${String(i+1).padStart(2,'0')}`,original_title:`DEMO-${String(i+1).padStart(3,'0')}`,sort_title:`DEMO-${i+1}`,overview:i===0?null:'此处为演示影片简介，可编辑体验。',type:'Movie',path:`/vol1/1000/飞牛影视/11/DEMO-${i+1}.mkv`,runtime:90+i,release_date:'2026-10-10',adult:0,content_ratings:null,update_time:1}))},
    person:{label:'演员',fields:{guid:false,name:true,original_name:true,biography:true,gender:true,profile_path:false},rows:[{guid:'demo-person-1',name:'示例演员',original_name:null,biography:'人物简介示例。',gender:0,profile_path:null}]},
    item_person:{label:'影片与演员关联',fields:{item_guid:false,person_guid:false,role:false},rows:[{item_guid:'demo-film-001',person_guid:'demo-person-1',role:'Actor'}]},
    item_tag:{label:'影片标签',fields:{item_guid:false,tag:false,type:false},rows:[{item_guid:'demo-film-001',tag:'演示资料',type:'Genre'}]}
  };
  const databaseVersions=new Map();
  const dbColumns=table=>Object.entries(table.fields).map(([name,editable])=>({name,editable,nullable:name!=='guid',type:['runtime','adult','gender','update_time'].includes(name)?'INTEGER':'TEXT'}));
  const dbRecord=(name,row)=>({table:name,key:row.guid,revision:String(databaseVersions.get(row.guid)||1),columns:dbColumns(databaseTables[name]),values:row});
  function dbDeletePlan(name,key){
    const row=databaseTables[name]?.rows.find(r=>r.guid===key);
    if(!row||!['item','person'].includes(name))return null;
    const links=name==='item'?[['item_person','item_guid'],['item_tag','item_guid']]:[['item_person','person_guid']];
    const related=links.map(([table,column])=>({table,column,count:databaseTables[table].rows.filter(r=>r[column]===key).length}));
    const revision=JSON.stringify([databaseVersions.get(key)||1,...links.map(([table,column])=>databaseTables[table].rows.filter(r=>r[column]===key))]);
    return {table:name,key,revision,title:row.title||row.name,path:row.path||null,related,allowed:true,blocked:[]};
  }
  const presets = [{ id: 'default', name: '默认预设', mode: 'form', form_values: copy(seed.config), content: seed.config_yaml, task_concurrency: 1 }];
  let settings = copy(seed.ai);
  let skills = copy(seed.skills);
  const conversations = [];
  const schedules = [{ id: 'demo-schedule', name: '每天整理示例目录', enabled: false, cron: '0 2 * * *', input_directory: '/video/待整理', preset_id: 'default', preset_name: '默认预设', next_run_at: '', runs: [] }];
  let mappings = [{ source_path: '/downloads', target_path: '/video/待整理' }];
  let downloadSettings = { takeover_enabled: false, auto_scrape_enabled: false, auto_scrape_rules: [], ratio_limit: -1, seeding_time_limit: -1, inactive_seeding_time_limit: -1, download_limit_kib: -1, upload_limit_kib: -1 };
  const downloaders = [{ id: 'demo-downloader', name: 'qBittorrent 示例', url: 'http://qbittorrent.example:8080', username: 'demo', password_set: false }];
  const mediaServers = [{ id: 'demo-media', name: 'Emby 示例', type: 'emby', url: 'http://emby.example:8096', external_url: '', api_key_set: false, auto_scan: false, auto_scan_delay: 30, libraries: [] }];
  let cookiecloud = { enabled: false, server_url: '', uuid: '', has_password: false, sync_interval_minutes: 30, sync: {} };
  const update = { current: seed.version, channel: 'bata', settings: { experience_program: true, check_enabled: false, auto_update: false, check_interval_hours: 24 }, result: {}, job: {}, capability: { supported: false, reason: '静态示例不检查或安装软件。正式部署请在此管理更新。' } };
  const crawlerNames = [...new Set(Object.values(seed.config.crawler.selection).flat())];
  const crawlerInfo = name => ({ name, kind: 'builtin', editable: false, source: '此示例展示爬虫入口，不包含可执行爬虫代码。' });
  const publicConversation = conversation => {
    if (conversation.status === 'running' && conversation.demo_started) {
      const elapsed = Date.now() - conversation.demo_started;
      const reply = conversation.turns.at(-1);
      reply.reasoning_content = '演示：先核对任务失败阶段，再区分数据源失败与整理冲突。';
      reply.phase = elapsed < 800 ? 'thinking' : 'answering';
      const answer = '这是固定的演示回复，未调用真实模型。\n\n- **1 个示例任务缺少封面**：先在爬虫配置中测试数据源。\n- **1 个示例任务已完成**：可展开详情查看日志。\n\n建议先核对失败任务的必需字段与预设。';
      reply.content = elapsed < 800 ? '' : answer.slice(0, Math.floor((elapsed - 800) / 12));
      if (reply.content.length === answer.length) { reply.status = 'completed'; conversation.status = 'completed'; }
    }
    const result = copy(conversation);
    delete result.demo_started;
    return result;
  };
  const saveCollection = (items, path, body, method) => {
    const identifier = path.split('/')[3];
    const existing = items.find(item => item.id === identifier);
    if (method === 'DELETE') { if (existing) items.splice(items.indexOf(existing), 1); return json({ ok: true }); }
    if (method === 'POST' || method === 'PUT') {
      const safe = Object.fromEntries(Object.entries(body).filter(([key]) => !/password|api_key|secret|token/i.test(key)));
      const record = existing || { id: id() };
      Object.assign(record, safe);
      if (!existing) items.push(record);
      return json(record);
    }
    return json(existing || items);
  };
  let demoProfile = { username: 'demo', display_name: '演示用户', avatar_id: '', comment_token: 'demo-identity-for-offline-preview-only-00000000' };
  const assetFetch = window.fetch?.bind(window);
  window.fetch = async (input, options = {}) => {
    const url = new URL(typeof input === 'string' ? input : input.url, location.origin);
    const path = url.pathname;
    const method = (options.method || 'GET').toUpperCase();
    let body = {};
    try { body = JSON.parse(options.body || '{}'); } catch { return denied(); }
    if (url.origin === location.origin && path.endsWith('/assets/avatar-catalog.json') && assetFetch) return assetFetch(input, options);
    if (url.origin !== location.origin || !path.startsWith('/api/')) return denied();
    if (path === '/api/profile') { if (method === 'PUT') demoProfile = { ...demoProfile, display_name: body.display_name, avatar_id: body.avatar_id }; return json(demoProfile); }
    if (path === '/api/auth/me') return json({ username: 'demo', role: 'admin' });
    if (path === '/api/fnos-bridge/database/tables') return json({database:'trimmedia.db（模拟）',backup_directory:'/data/fnos_database_backups（模拟）',tables:Object.entries(databaseTables).map(([name,t])=>({name,label:t.label,editable:Object.values(t.fields).some(Boolean)}))});
    if (path === '/api/fnos-bridge/database/rows') {
      const name=url.searchParams.get('table');const table=databaseTables[name];
      if(!table)return json({detail:'数据表不存在。'},400);
      const q=(url.searchParams.get('q')||'').toLowerCase();const offset=Number(url.searchParams.get('offset')||0);const limit=Number(url.searchParams.get('limit')||25);const sort=url.searchParams.get('sort')||'guid';
      const rows=table.rows.filter(row=>Object.values(row).some(value=>String(value??'').toLowerCase().includes(q))).sort((a,b)=>String(a[sort]??'').localeCompare(String(b[sort]??''),'zh-CN',{numeric:true})*(url.searchParams.get('direction')==='desc'?-1:1));
      const editable=Object.values(table.fields).some(Boolean);
      return json({table:name,columns:dbColumns(table),rows:rows.slice(offset,offset+limit).map(row=>({values:row,key:row.guid||null})),total:rows.length,offset,limit,editable,deletable:['item','person'].includes(name),readonly_reason:'此表只读；仅影片与演员的资料字段支持编辑。'});
    }
    if(path === '/api/fnos-bridge/database/delete-preview')return json(dbDeletePlan(url.searchParams.get('table'),url.searchParams.get('key'))||{detail:'此记录不可删除。'},dbDeletePlan(url.searchParams.get('table'),url.searchParams.get('key'))?200:400);
    if (path === '/api/fnos-bridge/database/record') {
      const mutation=['PATCH','DELETE'].includes(method);
      const name=mutation?body.table:url.searchParams.get('table');const key=mutation?body.key:url.searchParams.get('key');const table=databaseTables[name];const row=table?.rows.find(r=>r.guid===key);
      if(!row)return json({detail:'记录不存在。'},404);
      if(method==='DELETE'){
        const plan=dbDeletePlan(name,key);if(!plan)return json({detail:'此表只读。'},400);
        if(plan.revision!==body.revision)return json({detail:'记录或关联已变化，请关闭并重新预览。'},409);
        table.rows.splice(table.rows.indexOf(row),1);
        for(const r of plan.related)databaseTables[r.table].rows=databaseTables[r.table].rows.filter(row=>row[r.column]!==key);
        return json({deleted:1,table:name,key,related_deleted:plan.related.reduce((n,r)=>n+r.count,0),backup:'/data/fnos_database_backups/delete-demo.bak（模拟）'});
      }
      if(method==='PATCH'){
        if(body.revision!==String(databaseVersions.get(key)||1))return json({detail:'记录已发生变化，请重新读取后再修改。'},409);
        if(Object.keys(body.changes||{}).some(k=>!table.fields[k]))return json({detail:'字段不允许修改。'},400);
        Object.assign(row,body.changes);databaseVersions.set(key,(databaseVersions.get(key)||1)+1);
        return json({record:dbRecord(name,row),changed:Object.keys(body.changes),backup:'/data/fnos_database_backups/demo.bak（模拟）'});
      }
      return json(dbRecord(name,row));
    }
    if (path === '/api/fnos-bridge/status') return json(bridge);
    if (path === '/api/fnos-bridge/history') return json({runs:bridgeRuns});
    if (path === '/api/fnos-bridge/logs') return json({logs:['[INFO] 飞牛同步演示：不会访问 NAS 或写入数据库。']});
    if (path === '/api/fnos-bridge/config') {
      if (method === 'PUT') {
        Object.assign(bridge.settings,body.settings || body);
        if (typeof bridge.settings.media_dirs === 'string') bridge.settings.media_dirs=bridge.settings.media_dirs.split(':').filter(Boolean);
        if (typeof bridge.settings.path_map === 'string') bridge.settings.path_map=Object.fromEntries(bridge.settings.path_map.split(',').filter(pair=>pair.includes('=')).map(pair=>pair.split('=')));
        bridge.enabled=bridge.settings.enabled;
      }
      return json({settings:bridge.settings,preflight:bridge.preflight});
    }
    if (path === '/api/fnos-bridge/run') {
      bridge.last_run=rememberBridgeRun({dry_run:!!body.dry_run,updated:1,skipped:1,failed:0,finished_at:Date.now()/1000,results:[{name:'DEMO-001',status:'完成',detail:'模拟匹配结果'},{name:'DEMO-002',status:'跳过',detail:'请先在飞牛影视扫描视频（演示）'}]});
      return json({started:true,dry_run:!!body.dry_run});
    }
    if (path.startsWith('/api/auth/')) return denied();
    if (path === '/api/runtime') return json({ version: seed.version, app_version: seed.version, docker: true, deployment: 'docker', timezone: 'Asia/Shanghai', ai_enabled: settings.enabled });
    if (path === '/api/update') return json(update);
    if (path.startsWith('/api/update/')) return denied();
    if (path === '/api/ai/settings') {
      if (method === 'PUT') { const { api_key, clear_api_key, translation_enabled, ...safe } = body; settings = { ...settings, ...safe, has_api_key: false }; }
      return json(settings);
    }
    if (path === '/api/ai/test' || path === '/api/ai/test-search') return json({ message: '此处为静态演示，未连接模型或搜索服务。请在自己的部署中测试。', tools_supported: false });
    if (path === '/api/ai/models' && method === 'POST') return json({ models: ['演示模型（固定示例回复）'] });
    if (path === '/api/ai/skills/restore-defaults') { skills = copy(seed.skills); return json(skills); }
    if (path === '/api/ai/skills') {
      if (method === 'PUT') {
        const name = body.source?.match(/^name:\s*([a-z][a-z0-9_-]*)\s*$/m)?.[1];
        const description = body.source?.match(/^description:\s*(.+)$/m)?.[1];
        if (!name || !description) return json({ detail: '请填写 name 和 description' }, 400);
        skills = skills.filter(skill => skill.name !== name);
        skills.push({ name, description, source: body.source, kind: 'custom' });
      }
      return json(skills);
    }
    if (path.startsWith('/api/ai/skills/')) {
      const skill = skills.find(item => item.name === decodeURIComponent(path.split('/').at(-1)));
      if (!skill) return json({ detail: 'Skill 不存在' }, 404);
      if (method === 'DELETE') { skills.splice(skills.indexOf(skill), 1); return json({ ok: true }); }
      return json(skill);
    }
    if (path === '/api/ai/chat') {
      if (!settings.enabled) return json({ detail: '请先启用 AI 刮削' }, 400);
      let conversation = conversations.find(item => item.id === body.conversation_id);
      if (!conversation) { conversation = { id: id(), title: body.message.slice(0, 40), turns: [], actions: [], steps: [], created_at: now() }; conversations.unshift(conversation); }
      if (conversation.status === 'running') return json({ detail: '当前对话正在处理中' }, 409);
      conversation.turns.push({ id: id(), role: 'user', content: body.message }, { id: id(), role: 'assistant', content: '', status: 'running', phase: 'thinking' });
      Object.assign(conversation, { status: 'running', error: '', updated_at: now(), demo_started: Date.now() });
      return json(publicConversation(conversation), 202);
    }
    if (path === '/api/ai/conversations') return json(conversations.map(item => { const value = publicConversation(item); return { id: value.id, title: value.title, status: value.status, updated_at: value.updated_at }; }));
    if (path.startsWith('/api/ai/conversations/')) {
      if (!/^\/api\/ai\/conversations\/[^/]+(?:\/stop)?$/.test(path)) return denied();
      const conversation = conversations.find(item => item.id === path.split('/')[4]);
      if (!conversation) return json({ detail: '此演示对话已随刷新重置，请新建对话' }, 404);
      if (path.endsWith('/stop')) { conversation.status = 'stopped'; conversation.turns.at(-1).status = 'stopped'; }
      else if (method === 'PATCH') conversation.title = body.title;
      else if (method === 'DELETE') { conversations.splice(conversations.indexOf(conversation), 1); return json({ ok: true }); }
      return json(publicConversation(conversation));
    }
    if (path === '/api/tasks' && method === 'POST') {
      if(body.input_directory==='/video/智能演示'&&body.skip_scraped!==false){
        const scan=makeTask('智能检查（演示）');scan.task_type='scan';scan.input_directory=body.input_directory;scan.scan={message:'智能检查完成：新影片 1，已完成 1，待补图 1，待检查 1，暂缓 1',created_tasks:2,discovered_files:5,decisions:incrementalDemo(),decisions_total:5,incremental_counts:{new:1,complete:1,repair:1,review:1,deferred:1}};
        const scrape=makeTask('NEW-001','queued');const repair=makeTask('FIX-003','queued');scrape.batch_id=repair.batch_id=scan.id;repair.task_type='artwork_repair';repair.name='只补缺失图片（演示）';
        tasks.unshift(scrape,repair,scan);return json({tasks:[scan],count:1,scan:true},202);
      }
      const duplicate=tasks.find(t=>['queued','running'].includes(t.status)&&t.input_directory===body.input_directory);
      if(duplicate)return json({tasks:[duplicate],scan:false,count:1,reused:true},202);
      const task = makeTask((body.input_directory || 'DEMO-003').split(/[\\/]/).pop().replace(/\.[^.]+$/, '') || 'DEMO-003', 'queued');
      task.input_directory = body.input_directory;
      task.input_files=body.input_files||null;task.preset_id=body.preset_id||'default';task.skip_scraped=body.skip_scraped!==false;
      task.log_entries=[{group:'process',level:'info',message:'已加入队列，等待整理（演示）'}];
      task.log_tail=['已加入队列，等待整理（演示）'];
      tasks.unshift(task);
      setTimeout(() => { if (task.status === 'queued') { task.status = 'running';task.log_tail.push('正在获取影片资料（演示）');task.log_entries.push({group:'process',level:'running',message:'正在获取影片资料（演示）'}); } }, 800);
      setTimeout(() => { if (task.status === 'running') {
        task.status = 'succeeded';task.log_tail.push('资料与 NFO 已生成（演示）');task.log_entries.push({group:'result',level:'success',message:'资料与 NFO 已生成（演示）'});
        if(bridge.settings.auto_sync_after_scrape){
          bridge.auto_sync_pending=true;
          setTimeout(()=>{bridge.auto_sync_pending=false;bridge.last_run=rememberBridgeRun({dry_run:false,updated:1,skipped:0,failed:0,finished_at:Date.now()/1000,results:[{name:task.file_name,status:'完成',detail:'刮削后自动同步（模拟结果）'}]});},1500);
        }
      } }, 2500);
      return json({ scan: false, count: 1, task_id: task.id }, 202);
    }
    if (path === '/api/tasks/overview-groups') {
      const by = url.searchParams.get('by') || 'all';
      const films = tasks.filter(task => ['succeeded', 'failed', 'cancelled'].includes(task.status));
      const values = task => { const meta = task.progress?.metadata || {}; if (by === 'actress') return [].concat(meta.actress || []).filter(Boolean).length ? [].concat(meta.actress) : ['']; if (by === 'year') return [/^\d{4}/.test(meta.publish_date || '') ? meta.publish_date.slice(0, 4) : '']; return by === 'library' || by === 'all' ? [] : [(meta.dvdid || '').match(/[A-Za-z]+/)?.[0].toUpperCase() || '']; };
      const cover = task => task.cover_count ? [{ id: task.id, v: task.finished_at }] : [];
      const groups = new Map();
      films.forEach(task => values(task).forEach(key => { const group = groups.get(key) || { key, name: key || { actress: '未知女优', producer: '未知片商', year: '未知年份' }[by], count: 0, covers: [] }; group.count += 1; group.covers.push(...cover(task)); groups.set(key, group); }));
      const query = (url.searchParams.get('query') || '').toLowerCase();
      const items = [...groups.values()].filter(group => group.name.toLowerCase().includes(query)).sort((a, b) => (!a.key - !b.key) || b.count - a.count);
      const offset = Number(url.searchParams.get('offset') || 0), limit = Number(url.searchParams.get('limit') || 12);
      return json({ by, groups: items.slice(offset, offset + limit), total: items.length, offset, limit, libraries_available: false, all: { count: films.length, covers: films.flatMap(cover).slice(0, 9) }, metrics: { total: tasks.length, running: tasks.filter(task => task.status === 'running').length, latest_status: tasks[0]?.status } });
    }
    if (path === '/api/tasks') {
      let items = tasks.filter(task => !url.searchParams.get('status') || task.status === url.searchParams.get('status'));
      const query = url.searchParams.get('query')?.toLowerCase();
      if (query) items = items.filter(task => JSON.stringify(task).toLowerCase().includes(query));
      const groupBy = url.searchParams.get('group_by'), group = url.searchParams.get('group') || '';
      if (groupBy) items = items.filter(task => { const meta = task.progress?.metadata || {}; if (groupBy === 'actress') return group ? [].concat(meta.actress || []).includes(group) : ![].concat(meta.actress || []).length; if (groupBy === 'year') return (/^\d{4}/.test(meta.publish_date || '') ? meta.publish_date.slice(0, 4) : '') === group; return groupBy === 'library' ? false : ((meta.dvdid || '').match(/[A-Za-z]+/)?.[0].toUpperCase() || '') === group; });
      const offset = Number(url.searchParams.get('offset') || 0), limit = Number(url.searchParams.get('limit') || 20);
      return json({ items: items.slice(offset, offset + limit), total: items.length, offset, limit, metrics: { total: tasks.length, latest_status: tasks[0]?.status, running: tasks.filter(task => ['running','queued'].includes(task.status)).length, executing:tasks.filter(task=>task.status==='running').length,queued:tasks.filter(task=>task.status==='queued').length, succeeded: tasks.filter(task => task.status === 'succeeded').length, failed: tasks.filter(task => task.status === 'failed').length } });
    }
    if (method === 'POST' && ['/api/tasks/completed/clear', '/api/tasks/failed/clear'].includes(path)) {
      const status = path.includes('/failed/') ? 'failed' : 'succeeded';
      const matching = tasks.filter(item => item.status === status);
      const removed = matching.filter(item => !item.image_retry_running && !item.google_cover_search_running);
      for(const item of removed)tasks.splice(tasks.indexOf(item),1);
      return json({deleted:removed.length,deleted_ids:removed.map(item=>item.id),skipped:matching.length-removed.length});
    }
    if(path==='/api/tasks/retry-batch'&&method==='POST'){
      const created=[],skipped=[];
      for(const key of [...new Set(body.ids||[])]){
        const original=tasks.find(t=>t.id===key);
        if(!original||!['failed','cancelled'].includes(original.status)||original.retry_task_id){skipped.push({id:key,name:original?.file_name,reason:'状态已变化或已提交重试'});continue;}
        const task=makeTask(original.name,'queued');task.input_directory=original.input_directory;task.input_files=original.input_files;task.preset_id=original.preset_id;task.skip_scraped=false;task.retry_of=key;original.retry_task_id=task.id;tasks.unshift(task);created.push(task);
      }
      return json({tasks:created,count:created.length,skipped,scan:true},202);
    }
    if (path.startsWith('/api/tasks/')) {
      const task = tasks.find(item => item.id === path.split('/')[3]);
      if (!task) return json({ detail: '任务不存在' }, 404);
      if (path.endsWith('/playback/sessions')) return json({ sessions: [] });
      if (path.endsWith('/playback/seek')) return json({ detail: '演示模式没有连接媒体播放器' }, 409);
      if (path.endsWith('/cancel')) { task.status = 'cancelled'; return json(task); }
      if (method === 'DELETE') { tasks.splice(tasks.indexOf(task), 1); return json({ ok: true }); }
      if (method !== 'GET' || path.split('/').length > 4) return denied();
      return json(task);
    }
    if (path === '/api/manual-browser') return json({sessions:window.manualDemoActive?[{id:'test-session',scope:'demo',host:'site.test',status:'waiting'}]:[]});
    if (path === '/api/manual-browser/test-session' && method === 'DELETE') { window.manualDemoActive=false; return json({ok:true}); }
    if (path === '/api/presets/convert' || path === '/api/presets/network/proxy-test' || path === '/api/presets/network/flaresolverr-test') return denied();
    if (path === '/api/presets' || /^\/api\/presets\/[^/]+$/.test(path)) {
      if (body.mode === 'yaml') return denied();
      if (method === 'POST' || method === 'PUT') body.form_values = body.form || copy(seed.config);
      return saveCollection(presets, path, body, method);
    }
    if (path === '/api/config') return json({ content: seed.config_yaml });
    if(path==='/api/scrape-status'){
      if(body.path==='/video/智能演示'&&!body.input_files)return json({path:body.path,total:5,scraped:2,unscraped:3,items:incrementalDemo(),counts:{new:1,complete:1,repair:1,review:1,deferred:1},algorithm:'smart-incremental-v1',error:''});
      const paths=body.input_files||(/\.(mkv|mp4)$/i.test(body.path||'')?[body.path]:['/video/待整理/DEMO-001.mkv','/video/待整理/DEMO-002.mkv']);
      const items=paths.map(p=>({path:p,name:p.split('/').pop(),scraped:p.includes('DEMO-002'),state:p.includes('DEMO-002')?'complete':'new',label:p.includes('DEMO-002')?'已完成':'新影片',reason:p.includes('DEMO-002')?'资料与图片完整（演示）':'没有有效资料（演示）',nfo:p.includes('DEMO-002')?p.replace(/\.[^.]+$/,'.nfo'):''}));const scraped=items.filter(t=>t.scraped).length;
      return json({path:body.path,total:items.length,scraped,unscraped:items.length-scraped,items,counts:{new:items.length-scraped,complete:scraped},error:''});
    }
    if (path === '/api/path/select') return json({ path: '/video/待整理' });
    if (path === '/api/path-history') {
      if (method === 'PUT') {
        const previous=pathHistories[body.key] || {recent:[]};
        const record={last:body.path,recent:[body.path,...previous.recent.filter(item=>item!==body.path)].slice(0,5)};
        pathHistories[body.key]=record;
        return json({key:body.key,...record});
      }
      return json({histories:pathHistories});
    }
    if (path === '/api/path/browse') {
      const current = url.searchParams.get('path') || '/';
      const folders = {
        '/': [{name:'video',path:'/video',kind:'directory',scraped:false}],
        '/video': [{name:'待整理',path:'/video/待整理',kind:'directory',scraped:true}],
        '/video/待整理': [{name:'DEMO-001.mkv',path:'/video/待整理/DEMO-001.mkv',kind:'file',scraped:false,size:1610612736,mtime:1793653200},{name:'DEMO-002.mkv',path:'/video/待整理/DEMO-002.mkv',kind:'file',scraped:true,size:2147483648,mtime:1793566800}],
      };
      if (!Object.hasOwn(folders,current)) return json({detail:'目录不存在或不可访问（演示）'},400);
      const entries = folders[current];
      return json({ path: current, parent: current === '/' ? null : current.slice(0, current.lastIndexOf('/')) || '/', entries });
    }
    if (path === '/api/crawler-config/names') return json({ crawlers: crawlerNames.map(crawlerInfo), disabled_built_ins: [] });
    if (path === '/api/crawler-config') return json({ ...copy(seed.config), crawlers: crawlerNames.map(crawlerInfo), selection: seed.config.crawler.selection, media_types: seed.config.scanner.media_types });
    if (path.startsWith('/api/crawler-config/') && method !== 'GET') return denied();
    if (path.startsWith('/api/crawler-config/')) return json(crawlerInfo(path.split('/').at(-1)));
    if (path === '/api/downloads/settings') { if (method === 'PUT') downloadSettings = { ...downloadSettings, ...body }; return json(downloadSettings); }
    if (path === '/api/downloads') return json({ downloaders: downloaders.map(item => ({ ...item, connected: false, error: '静态示例未连接下载器', torrents: [] })) });
    if (path.startsWith('/api/downloads/')) return denied();
    if (path === '/api/path-mappings') { if (method === 'PUT') mappings = body.mappings; return json({ mappings }); }
    if (path === '/api/download-auto-scrape-runs') return json([]);
    if (path.startsWith('/api/auto-scrape-schedules/')) {
      if (path.endsWith('/run')) return denied();
      return saveCollection(schedules, path, body, method);
    }
    if (path === '/api/auto-scrape-schedules') return saveCollection(schedules, path, body, method);
    if (path.startsWith('/api/downloaders')) { if (path.endsWith('/test')) return denied(); return saveCollection(downloaders, path, body, method); }
    if (path.startsWith('/api/media-servers')) { if (path.endsWith('/sync') || path.endsWith('/libraries')) return denied(); return saveCollection(mediaServers, path, body, method); }
    if (path === '/api/cookiecloud/test' || path === '/api/cookiecloud/sync') return denied();
    if (path === '/api/cookiecloud') { if (method === 'PUT') { const { password, ...safe } = body; cookiecloud = { ...cookiecloud, ...safe, has_password: false }; } return json(cookiecloud); }
    if (path === '/api/users' && method === 'GET') return json([{ username: 'demo', role: 'admin', created_at: now() }]);
    return denied();
  };
})();
