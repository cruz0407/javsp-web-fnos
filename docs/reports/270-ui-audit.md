# 270 · 新版 UI 隔离浏览器审计

基线 `b7ea49b4`，Node 24.16.0，Playwright Chromium（headless），桌面 1440×900、移动宽度 390×844（非真机）。仅用本地随机端口 mock、全新浏览器上下文和合成数据；没有启动业务后端、访问 NAS、登录真实账号、推送或部署。以下 5 项均为**浏览器实测**，请求与 DOM 是主要证据，截图只展示当时界面。P1 表示可能发错操作或把未执行报为成功，P2 表示丢草稿或重复请求，P3 表示受限页面的错误入口。

## 1. P1 · 解析中的输入可被替换，确认的文件不属于提交的磁链

`#/downloads?tab=magnet`，390×844。已连接状态下填入合成链接 A，点下一步，让 `/resolve` 延迟 1.2 秒，期间改为 B；待出现 Sample 的两个文件，保留默认第一项，点立即添加。

- 观察：解析请求是 A，提交 `/jobs` 却是 B，仍带 `name=Sample, selection.file_indexes=[0]`；B 从未解析。双击只产生一次创建请求，但内容错了。不能据此断言真实服务会接受或实际下载错误文件。
- 预期：确认、提交必须对应同一个资源。`frontend/src/features/downloads/MagnetManager.tsx:335–350,373–380,411–417` 只禁用按钮，选择态读的是最新输入；`resolve.ts:151–166` 用该输入拼接旧索引。建议绑定解析快照，解析中锁定输入，或编辑时废弃旧响应并强制重解。另测返回修改后重新选择。
- STEP_FAIL|resource-binding|A → B + A 的索引|[等待](270-ui-evidence/pending.png) / [选择](270-ui-evidence/selection.png) / [提交](270-ui-evidence/submitted.png)

## 2. P1 · 任务详情把全部跳过报成重试成功

`#/task/demo`，1440×900。准备无输入路径、失败的补预览任务，详情显示一个失败流程节点。点“重试任务”，模拟 `POST /api/tasks/retry-batch` 返回 HTTP 202、`count:0, tasks:[], skipped:[{id:'demo',reason:'历史记录缺少输入路径'}]`。

- 实际：状态区显示“已提交重试，新的扫描任务会出现在列表中。”没有新任务，也没有说明跳过原因。预期：显示未提交和原因，只有确实创建后才报成功。
- 契约：`go/internal/taskscan/routes.go:238–251`、`retry.go:141,216`，`go/internal/taskscan/retry_test.go:71–82`；202 不保证数量非零。**代码推断**：成功重试补预览等任务时也不一定生成扫描，固定“扫描任务”会误导。`frontend/src/organize/TaskInspector.tsx:400–413,533–541` 丢弃响应；复用 `frontend/src/pages/Scrape.tsx:279–286` 的 `BatchRetryResult` 和单条反馈逻辑，测试跳过与成功两种回包。
- STEP_FAIL|retry-skipped|0 条 → 已提交|[详情状态](270-ui-evidence/retry.png)

## 3. P2 · 预设保存期间继续编辑，新输入被旧响应覆盖

`#/scrape?tab=presets`，1440×900。在“影片简介”搜索合成来源 example，Enter 加入、Esc 收起。改名称为 Saved，保存并延迟 PUT 1.5 秒，立即改成 Later。

- 实际：PUT 带 `copy_crawlers:['example']` 和 Saved；输入框允许编辑为 Later，响应后又变回 Saved，未提示后续编辑已丢失。预期：要么暂时只读，要么保留新草稿并标记未保存。
- `frontend/src/features/presets/Presets.tsx:54,260–278,306–320,366`：busy 限制保存但没有锁定名称，响应无条件回填。建议覆盖整个编辑器与预设切换的等待态，或比较提交时的草稿版本再回填。
- STEP_FAIL|draft-race|Later → Saved|[保存中](270-ui-evidence/draft.png) / [回包后](270-ui-evidence/saved.png)

## 4. P2 · 跨卡片操作提前解锁首条作业

`#/downloads?tab=magnet`，390×844。放两条失败作业 A、B，让阶段刷新延迟 3.5 秒。点 A 的刷新阶段（disabled=true），再点 B，A 变回可点（disabled=false），再点 A。

- 实际：首个响应前收到三次 POST，顺序 A/refresh、B/refresh、A/refresh。预期：同一作业未返回时不得重复发送。`frontend/src/features/downloads/MagnetManager.tsx:521–528,534–555,594–596` 使用单一 busyId，后一次覆盖前一次，任一 finally 还会清空它。改为每作业独立的 pending 集合，或全列表串行。重试、取消共用入口，但未验证重复副作用。
- STEP_FAIL|job-busy|首条未完成 → 按钮再次可用|[第二次点击后](270-ui-evidence/repeat.png)

## 5. P3 · 无权限页“刷新下载”请求 `/null`

`#/downloads?tab=settings`，1440×900。以 operator 直接加载，提示权限不足，点击右上“刷新下载”。

- 实际：网络只收到 `GET /null`，本地 404，页面未进入任务列表。预期：提供“返回下载任务”，不触发禁用查询。`frontend/src/pages/Downloads.tsx:84–96,105` 将 forbidden 的查询路径置空但仍绑定 refetch；`frontend/src/query.ts:154–159` 的非空断言不提供运行时保护，`frontend/src/api.ts:14–18` 将其传给 fetch。建议 forbidden 使用返回链接并防止空路径手动 refetch。
- STEP_FAIL|forbidden-refresh|返回有效页面 → /null|[无权限入口](270-ui-evidence/operator.png)

## 验证和边界

- README 第 122 行与 `frontend/vite.config.ts` 指向构建版 React。当前 worktree 原无依赖，执行 `npm --prefix frontend ci --offline --no-audit --no-fund`（80 包，仅本 worktree）；`npm --prefix frontend test`：269/269 通过。未执行常规落盘 build，用 `vite.build({build:{write:false}})` 内存生成 28 个产物。`which browse` 未找到，Python 无 playwright、指南配套 `with_server.py --help` 文件缺失，改用项目 Node Playwright，按两份指南先等 networkidle、检查 DOM，再操作及采集证据。
- STEP_PASS|downloads-regression|附录命令加 `RUN_STOCK=1` 执行 `tests/next_magnet_downloads_browser.cjs` 的原有两组断言，仅内存替换静态资源服务和磁盘存在检查；两视口通过配对异常/连接、折叠、配置保存、文件选择、活动轮询、终态停轮询、清除取消/确认与断开。非直接执行 npm browser 脚本。
- STEP_PASS|keyboard|文件选择是内联表单，不是对话框；切换时焦点 BODY，Tab 到任务名称。清除确认初始焦点“取消”，Escape 后 dialog=0、清除调用=0。预设来源 Esc 后 aria-expanded=false。
- STEP_PASS|error-width|390px 下任务列表、任务详情、预设、影片库、影片详情、系统设置、发现分别注入 503，均有错误及重试，根 scrollWidth 均 390。单独中断任务详情请求显示“无法连接服务，请检查网络后重试”。下载空态显示暂无作业；桌面任务卡显示失败 1、手动 · 补预览，与 fixture 一致。
- 附录不加变量即探索运行。最终运行没有捕获 pageerror；控制台含注入的断网/503、未实现的人工验证、图搜、运行配置、定时任务、同步、预览状态、下载设置等 mock 404，不作为产品缺陷。初版静态适配器返回标记及任务 metrics、预设必填字段不完整造成的试跑失败已修正，未计入缺陷。脚本打印观察值而非将上述产品缺陷设为非零退出。
- STEP_SKIP|integration|未运行依赖后端的 `tests/next_task_workflow_browser.cjs`、`tests/next_preset_editor_browser.cjs` 及其余浏览器套件。未验证真实播放、预览生成、实际写入/持久化、真实批量作业、库/发现有内容状态、完整多节点流程、真机触控、其他浏览器或 axe/对比度；不据此判定通过。无产品代码修改。

## 附录：浏览器复现脚本

在 frontend 下执行 `node -e "eval(require('fs').readFileSync('../docs/reports/270-ui-audit.md','utf8').split('~~~js').at(-1).split('~~~')[0])"`（会重拍证据）。

~~~js
const fs=require('fs'), path=require('path'), {createRequire}=require('module');
(async()=>{
 const files=(await require('vite').build({build:{write:false},logLevel:'error'})).output;
 const file=path.resolve('../tests/next_magnet_downloads_browser.cjs');
 const src=fs.readFileSync(file,'utf8').replace('let relative =',`if(url.pathname.startsWith('/assets/next/')){
  const f=files.find(f=>url.pathname.endsWith('/'+f.fileName));
  response.setHeader('Content-Type',url.pathname.endsWith('.js')?'application/javascript':'text/css');
  response.end(f.code||f.source);return true;} let relative =`).replace('await stat(appJs)','await Promise.resolve()');
 const load=code=>new Function('files','require','__dirname',code)(files,createRequire(file),path.dirname(file));
 if(process.env.RUN_STOCK==='1')return load(src);
 const start=load(src.split('async function runViewport')[0].replaceAll(/[A-Z]{3}-\d{3}/g,'Sample').replace(/service_path: '[^']+'/,"service_path: '/demo'")+';return startServer');
 const browser=await require('playwright').chromium.launch();
 const {fixture:f,server,url}=await start();f.approvePair();
 try{
 const p=await browser.newPage({viewport:{width:390,height:844}});p.setDefaultTimeout(4000);
 const shot=name=>p.screenshot({path:`../docs/reports/270-ui-evidence/${name}.png`,animations:'disabled'});
 const btn=name=>p.getByRole('button',{name,exact:true});
 const go=async route=>{await p.goto(`${url}/#/${route}`);await p.waitForLoadState('networkidle');await p.waitForTimeout(350)};
 p.on('pageerror',e=>console.log('exception',e.message));p.on('console',m=>{if(m.type()==='error')console.log(m.text().slice(0,100))});
 const clicks=[];const task={id:'demo',status:'failed',task_type:'preview',name:'Demo',file_name:'Demo',error:'fixture',linked_film_status:'missing',workflow:{kind:'preview',nodes:[{id:'preview',label:'预览',state:'failed',retryable:true,error:'fixture'}]}};
 const form=new Function('return '+fs.readFileSync('tests/presets.test.ts','utf8').split('function presetValues(): Record<string, any> {')[1].split('return ')[1].split('};')[0]+'}')();
 form.network.proxy_free={};form.copywriting.copy_crawlers=[];
 let preset={id:'demo',name:'First',task_concurrency:1,mode:'form',form};
 let role='admin',fail=false;const wait=ms=>new Promise(r=>setTimeout(r,ms));
 await p.route('**/*',async r=>{const u=new URL(r.request().url());if(u.origin!==url)return r.abort();
 if(u.pathname==='/api/auth/me')return r.fulfill({json:{role,username:'demo'}});
 if(u.pathname.endsWith('/resolve'))await wait(1200);
 if(u.pathname.endsWith('/refresh')){clicks.push(u.pathname);await wait(3500);return r.fulfill({json:{job:f.jobs[0]}})}
 if(fail&&u.pathname.startsWith('/api/'))return r.fulfill({status:503,json:{detail:'fixture unavailable'}});
 if(u.pathname==='/api/tasks/demo')return r.fulfill({json:task});
 if(u.pathname==='/api/tasks')return r.fulfill({json:{items:[task],metrics:{total:1,failed:1,succeeded:0,cancelled:0,executing:0,running:0,queued:0},total:1,offset:0,limit:12}});
 if(u.pathname==='/api/tasks/retry-batch')return r.fulfill({status:202,json:{tasks:[],count:0,scan:true,skipped:[{id:'demo',reason:'历史记录缺少输入路径'}]}});
 if(u.pathname==='/api/presets')return r.fulfill({json:[preset]});
 if(u.pathname==='/api/copy-crawlers')return r.fulfill({json:{sources:[{label:'Example',name:'example',available:true,copy_capable:true,kind:'builtin'}],defaults:[]}});
 if(u.pathname==='/api/presets/demo'){const data=r.request().postDataJSON();console.log('save',data.name,data.form.copywriting);await wait(1500);preset={...preset,...data};return r.fulfill({json:preset})}
 return r.continue()});
 p.on('response',res=>{if(res.status()===404)console.log('mock 404',new URL(res.url()).pathname)});
 await go('downloads?tab=magnet');console.log(await p.locator('body').innerText());
 const m=p.getByLabel('磁力链接'),link=c=>'magnet:?xt=urn:btih:'+c.repeat(40);
 await m.fill(link('a'));await btn('下一步：解析任务').click();await m.fill(link('b'));await m.scrollIntoViewIfNeeded();await shot('pending');
 await btn('立即添加').waitFor();console.log('focus',await p.evaluate(()=>document.activeElement.tagName));await p.keyboard.press('Tab');console.log('tab',await p.evaluate(()=>[document.activeElement.tagName,document.activeElement.getAttribute('aria-label'),document.activeElement.textContent.slice(0,30)]));await btn('立即添加').scrollIntoViewIfNeeded();await shot('selection');
 await btn('立即添加').dblclick();await p.waitForTimeout(500);console.log(JSON.stringify(f.bodies.filter(x=>x.method==='POST')));
 await shot('submitted');
 const seed=f.jobs[0];Object.assign(seed,{status:'failed',stage:'失败',name:'First'});f.jobs.push({...seed,id:'other',name:'Second'});
 await p.reload({waitUntil:'networkidle'});const refresh=btn('刷新阶段');await refresh.nth(0).click();console.log('busy',await refresh.first().isDisabled());await refresh.nth(1).click();console.log('after second',await refresh.first().isDisabled());await shot('repeat');await refresh.first().click();await wait(150);console.log(clicks);
 await wait(3800);await btn('清除记录').first().click();console.log('dialog focus',await p.evaluate(()=>document.activeElement.innerText.slice(0,12)));await p.keyboard.press('Escape');console.log('dialog closed',await p.getByRole('dialog').count(),f.counters.clearCalls);
 await p.route('**/api/tasks/offline',r=>r.abort('internetdisconnected'));await go('task/offline');console.log('offline',(await p.locator('body').innerText()).slice(0,130));
 for(const route of ['scrape?tab=tasks','task/demo','scrape?tab=presets','library','film/demo','settings','discover']){
 fail=true;await go(route);console.log(route,await p.evaluate(()=>[document.documentElement.scrollWidth,document.body.innerText.slice(-180)]));}
 fail=false;await p.setViewportSize({width:1440,height:900});
 await go('scrape?tab=tasks');await p.reload({waitUntil:'networkidle'});console.log('card',(await p.locator('body').innerText()).slice(-240));
 await go('task/demo');console.log('workflow',await p.locator('.workflow-node').count());
 await btn('重试任务').last().click();const msg=p.getByText(/已提交重试，新的扫描任务/).first();await msg.scrollIntoViewIfNeeded();console.log(await msg.innerText());await shot('retry');
 await go('scrape?tab=presets');await p.getByText('影片简介',{exact:true}).first().click();
 const combo=p.getByRole('combobox',{name:'添加文案爬虫'});await combo.fill('example');await combo.press('Enter');await combo.press('Escape');console.log('expanded',await combo.getAttribute('aria-expanded'));
 const name=p.getByLabel('预设名称');await name.fill('Saved');await btn('保存预设').click();await name.fill('Later');await name.scrollIntoViewIfNeeded();console.log('before',await name.inputValue());await shot('draft');await wait(1950);console.log('after',await name.inputValue(),(await p.locator('.preset-editor').innerText()).slice(-160));await shot('saved');
 role='operator';await go('downloads?tab=settings');await p.reload({waitUntil:'networkidle'});console.log('permission',(await p.locator('body').innerText()).slice(-150));
 const seen=[];p.on('request',r=>seen.push(new URL(r.url()).pathname));await btn('刷新下载').click();await wait(600);console.log('refresh',seen);await shot('operator');
 }finally{await browser.close();server.close()}
})().catch(e=>{console.error(e);process.exitCode=1});
~~~
