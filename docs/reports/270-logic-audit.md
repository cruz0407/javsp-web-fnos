# 270 · 任务并发与恢复审计

基线 `b7ea49b418f5b9b0286f716e2fde1cfa41e77c82`；只读、单轮、按风险抽查。下文 Go 路径相对 `go/internal/`，Python 路径相对仓库根目录。**8 项离线复现（高 4、中 2、低 2），另有 1 项并发错误路径待动态验证。** 未改产品、未接触真实资料库或外部服务。

建议先修 **01 + 02**：在数据库中将父任务从 running 改为 succeeded 的条件更新与全体子任务写入放进同一事务，条件不满足则回滚，提交后才入队。然后修 **03 + 04**，使真正启动 scraper 的判断与用户停止、文件变化一致。以下是本次 Hunter 假设经 Skeptic 反证后保留的 Referee 结论；未将重启、损坏、竞态的推测后果写成实测结果。

## 高优先级

### 01 高 · scan / gap 在取消成功后仍创建并排队子任务（高置信）

- **触发与实际**：`taskscan/scan.go:619–630,660–678` 和 `taskscan/gap.go:688–741` 在最后一次取消查询之后做活动路径过滤、统计和持久化。此时停止父任务，接口可以返回成功，但父行随后变回 succeeded，且新任务已入队。期望取消胜出时不再下发子任务。
- **见证**：`TestAuditScan/cancel`、`TestAuditGap` 在 `filterActiveChildren → activeRecords → ReservedIDs`（`taskscan/scan.go:111–147`）同步模拟另一个请求执行 `Manager.Cancel`，先读到 cancelled，并将父 ID 作为保留项返回。两条路径均得到 succeeded、pending=1。真实接线为 `wire/app.go:534,1210–1230`、`wire/routes.go:966–981`。
- **反证与修复**：`queueMu` 不是 `tasks/queue.go:448–504` 的 manager 锁；保留项中的 scan/gap 明确被过滤掉。gap 的 `UpsertMany` 有事务却没有父状态前置条件，`tasks/store.go:878–883` 冲突时直接覆盖。已有取消测试在更早位置停止。对父行做带状态条件的原子提交，进度写同样禁止覆盖取消；提交失败释放预制配置。

### 02 高 · scan 先报成功再逐个写子任务，崩溃时可永久漏单（高置信）

- **证据**：`taskscan/scan.go:630,660–679` 先 `committed=true`、写成功父行，再逐条 `Upsert`，最后才批量入内存队列。`tasks/store.go:950–977,1187–1194` 每次单写独立提交，恢复不读取普通 succeeded 父行。期望恢复后要么整个批次存在，要么父任务可重试。
- **见证**：`TestAuditScan/interrupt` 在临时 SQLite 用 trigger 阻断第一条 queued 子记录，观察 `RunTask` 刚返回错误时的持久快照：父行称创建 1，实际 0，`Recoverable` 为空。这对应父提交后、首子提交前进程退出的状态；没有杀进程。若第 k 个失败，已写的前缀也尚未入队。
- **反证与影响**：普通错误若进程继续工作，`tasks/queue.go:361–366` 会尝试把父行改失败，不能说每次错误都永久成功；崩溃则不会执行补偿。外部下载重交按相同 ref 和清单复用已有父行，未核对子数（`taskscan/external.go:58–103,147–160`）。照 gap 的批量事务实现并加 01 的条件；事务成功后再设 committed。

### 03 高 · scrape 启动前取消被 running 覆写，重启会重排（高置信）

- **触发**：`tasks/queue.go:740–758` 检查取消后解锁，才将私有 map 写 running。若在解锁与写库间 `Cancel` 已持久化 cancelled，后写的 running 会覆盖它。`779–784` 在启动前再次看到标记，关闭管道直接返回 nil，没有恢复终态。
- **见证**：`TestAuditStart` 用 `Now` 回调精确插入上述顺序。结果 `Cancel=true → Recoverable=[running] → RecoverInterruptedTasks 后 pending=1`。期望保持 cancelled，恢复数为 0。未执行任何外部命令。
- **反证与修复**：二次检查确实挡住本次进程启动，但也绕开 `902–932` 的终态保护；worker 正常清理仅归还槽位。`1316–1355` 对此类行会重排，真正重启又没有旧内存取消标志。在同一锁内持久化 queued→running 或使用条件更新，所有早退均验证终态，不能用无条件 upsert 补回已删除行。

### 04 高 · 增量重查逻辑存在但生产管理器未接线（高置信）

- **触发与实际**：`tasks/prepare.go:179–181,562–570` 给新影片的增量子任务打 `incremental_check`。排队时外部补入不可解析的 NFO，此时应进入 review、不启动全量刮削。`wire/app.go:411–424` 未传 `Classifier`，`tasks/queue.go:104–150` 不提供默认值，`710–738` 整段跳过。
- **见证**：`TestAuditRecheck` 创建真实扫描子任务后新增损坏 NFO；同一视频用 `ClassifyGroup` 非缓存复查得 review，而与生产一样没有 Classifier 的 manager 到达命令构造器（此处主动截断）。证实错误进入全刮路径，不声称发生过文件覆盖。
- **反证与修复**：Python `javsp_web/tasks.py:2954–2964` 做了复查，但 Go 执行 `-m javsp` 而非该调度器（`tasks/queue.go:552–561`），且任务快照显式 `skip_nfo_dir=false`（`tasks/taskconfig.go:673–701`）。按任务快照注入 Inspector，排除自身 active、重新读取文件证据；非 new 不启动，显式强制任务保留原行为。

## 中优先级

### 05 中 · 下载列表慢响应可把已取消作业持久化回下载中（高置信）

- **触发与见证**：`TestAuditLateGet` 通过本机 `httptest` 阻塞列表刷新 GET，先让 CancelJob 返回 cancelled，再释放旧 downloading 响应。重新打开本地服务读取为 downloading；期望旧请求作废。错误会影响列表、清除资格及轮询，**并非远端下载真的重新启动**。
- **反证**：`dlmgr/service.go:773–818` 的 `pollMu` 不覆盖 `704–734` 的取消，`s.mu` 只序列化单次更新；`587–611` 不比较请求代次。单刷 `637–651`、后台 `997–1012` 同形。下一次成功刷新可能自愈，不保证永久卡住。建议为每个 job 维护变更序号，GET 返回时比较序号和实例；取消/重试/清除使旧读失效。

### 06 中 · 启动时挂载未就绪，唯一的预览恢复标志被清掉（高置信）

- **触发**：刮削结果已落 checkpoint，但尚无预览状态文件时中断。`tasks/queue.go:1285–1315` 恢复为成功并设 pending。`artwork/taskops.go:132–150` 在视频暂不可达时返回 false，`wire/app.go:612–624` 无论结果都清标志。
- **见证**：`TestAuditOffline` 从该持久状态开始，第一次恢复时视频不存在，随后创建合成文件并用新 Artwork 实例消除负缓存。已能解析视频，再次恢复仍无 pending、无状态文件。期望延后重试且不重复刮削。
- **反证与修复**：已生成预览时 false 正常；有旧 pending/running 文件时 `artwork/preview.go:1377–1396,1432–1470` 也可独立恢复。此处两者均无。返回“已存在 / 已可靠接管 / 暂不可用”等结果，仅前两者确认消费；暂不可用限次退避并保留说明。

## 低优先级

### 07 低 · 普通任务完成后仍永久保留历史配对 ID（高置信）

`tasks/queue.go:181–218,332–365,509–514` 每个非配对子任务启动都写 `primaryStarted`，结束只删 running 和释放 batch；取消也无条件写 `pairBlocked`。`TestAuditRetain` 用真实 worker 执行 1,000 个互异 ID 的空 scan handler，Wait、Close 后 running=0 而 `primaryStarted` 仍为 1,000。历史配对子任务确实可能迟到，不能在主任务结束时一律清掉；但现在正常新批次没有这类子行。预期内存随活跃配对数而非累计任务数变化。建议仅在恢复历史配对时建索引，最后一个关联子任务出队/结束后释放。未测 RSS 或推断 OOM。

### 08 低 · MissAV 的 Twitter 备用图忽略同格式宽高，竖图被当作横图候选（高置信，线上出现率未知）

`vendor/JavSP/javsp/web/missavfix.py:218–219,284–316` 按 `name` 读取 twitter:image，却固定按 `property` 查其尺寸。`docs/reports/269-missav-crawler.md:24` 明确要求存在宽高时拒绝竖图。无 OG 图且文件名没有 poster 等提示时，下面的合成 DOM 使 Twitter 返回 `(0,0), True`，OG 对照为 `(400,800), False`。期望均拒绝。此处只证实候选选错，不推断下游一定落盘。传递相同 attr 并兼容另一种标法，补充对照测试。

```python
from lxml import html
from javsp.web import missavfix as m  # vendor/JavSP 加入模块搜索路径
for attr, p in [('name', 'twitter:image'), ('property', 'og:image')]:
    doc = html.fromstring(''.join(
        f'<meta {attr}="{p}{k}" content="{v}">'
        for k, v in [('', 'https://surrit.com/frame.jpg'), (':width', 400), (':height', 800)]))
    print(p, m._image_dimensions(doc, p), bool(m._extract_cover(doc, 'https://missav.live/')))
```

## 反证、范围与未完成验证

- **待动态验证，不计入 8 项**：强制多组扫描在一个配置写失败时，`tasks/prepare.go:515–527` 从交付回调读取后续 `outTasks[later]`，另一 worker 可能仍在 `516` 写同一槽；`tasks/scanpool.go:64–91` 的完成通知只确保已交付项，`wg.Wait()` 在回调之后。可在两组中令首组写失败、第二组延迟成功，以 `-race` 检查以及核实残留配置。建议所有 worker join 后再清理。当前 CGO=0、无 gcc，未运行竞态检测。
- **排除**：同 ref 正常并发提交有互斥、唯一索引和回读，不等同 02；OnFinish 内取消已有最终持锁复核，不等同 03；图片索引暂停走 `imagesearch/index.go:445–459` 的 dirty/rebuild 回填，并非暂停必丢队列。未把预览短时负缓存或资料库默认 TTL 内的旧结果算作永久失效。
- **检查方式**：按近期 `b59ea585`、`89f50067`、`be3431a1`、`a842ec45` 及其调用链选取状态变化和数据库提交边界。所给 Bug Hunter 包只有 SKILL 与三篇说明，无 scripts/角色运行文件，按文档手工逐项执行 Hunter → Skeptic → Referee；未运行自动 triage、未生成规范 JSON 或声称工具全覆盖。除上述路径，抽查 copy、actor_backfill、artwork_repair、media 映射、快照、日志存储、批量清理、预览槽位和资料库 TTL/ETag 入口。未遍历所有错误分支，未压测长日志、真实 NAS、远端下载、真实 CookieCloud/CF、ffmpeg 进程树、断电或跨进程锁。未授权改产品或部署。
- **验证环境与结果**：Windows Go 1.24.5，`GOPROXY=off GOTOOLCHAIN=local`，以下 4 包附录 7 个测试函数（含两个 scan 子例，共 8 个叶场景）见证故障。另跑原有定向测试 15/15 通过（tasks 3、taskscan 7、wire 2、dlmgr 3），覆盖启动恢复、取消、单主任务、联动去重、记录清理与重试。Python 3.12.10 禁联网、临时数据目录、禁用 pytest 缓存与插件自动加载，`tests/test_movie_copy.py tests/test_missav_copy.py tests/test_missav_crawler.py -k 'jav321 or missav'`：48 passed、25 deselected、8 subtests passed。08 单独 DOM 对照实测；既有测试通过不否定新边界。

## 附录：离线见证测试

在 `go/` 目录以 Python 执行以下代码，依赖已缓存的 Go 模块。临时目录在退出时自动清理，网络仅用本机模拟服务。

```python
import json, re, subprocess, tempfile
from pathlib import Path
report = Path('../docs/reports/270-logic-audit.md').read_text(encoding='utf8')
with tempfile.TemporaryDirectory() as d:
    overlays, packages = {}, []
    for code in re.findall(r'```go\n(.*?)```', report, re.S):
        pkg = code.split()[1]
        f = Path(d) / (pkg + '_test.go')
        f.write_text(code, encoding='utf8')
        overlays[str(Path('internal', pkg, 'zz_audit_test.go').resolve())] = str(f)
        packages.append('./internal/' + pkg)
    j = Path(d) / 'overlay.json'
    j.write_text(json.dumps({'Replace': overlays}))
    subprocess.run(['go','test','-overlay',str(j),'-run','^TestAudit','-v',
                    '-count=1','-timeout=25s',*packages],check=True)
```

以下是临时 overlay 的完整 Go 源码，断言的是**故障确实发生**，通过不代表行为正确。每块按 package 放入对应 `go/internal/<package>/zz_audit_test.go` 虚拟路径，不覆盖任何现有文件。

```go
package taskscan
import ("testing"; "context"; "javsp-go/internal/tasks"; "os"; "path/filepath"; "strings"; "errors")
func TestAuditRecheck(t *testing.T) {
 e:=newTestEnv(t); c:=context.Background(); dir,video:=makeMovieDir(t,e.root,"movies","SYNTH-999")
 _,err:=e.svc.submitScan(c,scanRequest{InputDirectory:dir,SkipScraped:true});if err!=nil {t.Fatal(err)}
 if err=e.manager.RunTask(c,e.takePending());err!=nil {t.Fatal(err)}; var x tasks.Task;for _,id:=range e.taskIDs(){if r:=e.record(id);r.Status()==tasks.TaskQueued{x=r}};if !x.Bool("incremental_check") {t.Fatal("flag")}
 if err=os.WriteFile(strings.TrimSuffix(video,filepath.Ext(video))+".nfo",[]byte("<broken"),0600);err!=nil {t.Fatal(err)}
 cfg,err:=tasks.LoadPresetConfigData(e.dataDir,e.vendorDir,"default");if err!=nil {t.Fatal(err)}
 i:=tasks.NewInspector(tasks.InspectorConfig{Config:cfg.Config,ExcludeActive:true,Tasks:e.store}); d,err:=i.ClassifyGroup(c,[]string{video},false,false)
 if err!=nil||tasks.DecisionState(d)!="review" {t.Fatal("classification",tasks.DecisionState(d))}
 called:=false; m,err:=tasks.NewManager(tasks.ManagerConfig{Store:e.store,DataDir:e.dataDir,VendorDir:e.vendorDir,CommandBuilder:func(tasks.Task)(string,[]string,error){called=true;return "",nil,errors.New("stop")}});if err!=nil {t.Fatal(err)}
 if err=m.RunTask(c,x);err!=nil||!called {t.Fatal("command")};t.Log("review -> command builder reached")
}
func TestAuditGap(t *testing.T) {
 e:=newTestEnv(t);c:=context.Background();dir,_:=makeMovieDir(t,e.root,"movies","SYNTH-999")
 x,err:=e.svc.createGapPlan(c,dir,"default",nil);if err!=nil {t.Fatal(err)};fired:=false
 e.svc.deps.ReservedIDs=func() []string {ok,err:=e.manager.Cancel(c,x.ID());if !ok||err!=nil||e.record(x.ID()).Status()!=tasks.TaskCancelled {t.Fatal("cancel")};fired=true;return []string{x.ID()}}
 err=e.manager.RunTask(c,e.takePending());if err!=nil||!fired||e.record(x.ID()).Status()!=tasks.TaskSucceeded {t.Fatal("gap")};t.Log("cancel -> succeeded; pending",e.manager.PendingCount())
}
func TestAuditScan(t *testing.T) {
 for _, mode := range []string{"cancel", "interrupt"} { t.Run(mode,func(t *testing.T){
  e:=newTestEnv(t); c:=context.Background(); dir,_:=makeMovieDir(t,e.root,"movies","SYNTH-999")
  x,err:=e.svc.submitScan(c,scanRequest{InputDirectory:dir,SkipScraped:true}); if err!=nil {t.Fatal(err)}
  if mode=="cancel" {
   e.svc.deps.ReservedIDs=func() []string {
    ok,err:=e.manager.Cancel(c,x.ID()); if !ok||err!=nil||e.record(x.ID()).Status()!=tasks.TaskCancelled {t.Fatal("cancel")}; return []string{x.ID()}
   }
  } else {
   _,err=e.store.DB().Exec(`CREATE TRIGGER stop_child BEFORE INSERT ON tasks WHEN NEW.status='queued' BEGIN SELECT RAISE(ABORT,'stop_child'); END`); if err!=nil {t.Fatal(err)}
  }
  err=e.manager.RunTask(c,e.takePending()); rec:=e.record(x.ID()); n:=len(e.taskIDs())-1
  if rec.Status()!=tasks.TaskSucceeded || tasks.MapValue(rec["scan"])["created_tasks"].(float64)!=1 {t.Fatal("parent")}
  if mode=="cancel" && (err!=nil||n!=1||e.manager.PendingCount()!=1) {t.Fatal("no child")}
  if mode=="interrupt" {r,re:=e.store.Recoverable(c);if err==nil||re!=nil||len(r)!=0||n!=0 {t.Fatal("unexpected recovery")}}
  t.Log(mode,rec.Status(),"children",n,"pending",e.manager.PendingCount())
 }) }
}
```

```go
package tasks
import ("context"; "testing"; "time")
func TestAuditRetain(t *testing.T) {
 d:=t.TempDir(); s,err:=OpenTaskStore(d);if err!=nil {t.Fatal(err)};defer s.Close()
 m,err:=NewManager(ManagerConfig{Store:s,Workers:2,Handlers:map[string]TaskHandler{"scan":func(context.Context,*Manager,Task)error{return nil}}});if err!=nil {t.Fatal(err)}
 for i:=0;i<1000;i++ {m.Enqueue(Task{"id":string(rune(10000+i)),"task_type":"scan"})};m.Wait();m.Close()
 if len(m.running)!=0||len(m.primaryStarted)!=1000 {t.Fatal("counts")};t.Log("idle retained",len(m.primaryStarted))
}
func TestAuditStart(t *testing.T) {
 d:=t.TempDir(); s,err:=OpenTaskStore(d); if err!=nil {t.Fatal(err)}; defer s.Close(); c:=context.Background()
 x:=Task{"id":"sample","status":TaskQueued,"task_type":"scrape"}; if err=s.Upsert(c,x);err!=nil {t.Fatal(err)}
 var m *Manager; fired:=false
 m,err=NewManager(ManagerConfig{Store:s,DataDir:d,VendorDir:d,DisableWorkerStart:true,
  Now:func() time.Time {if !fired && x.Status()==TaskRunning {fired=true;ok,err:=m.Cancel(c,x.ID());if !ok||err!=nil {t.Fatal("cancel")}};return time.Now()},
  CommandBuilder:func(Task)(string,[]string,error){return "not-started",nil,nil}}); if err!=nil {t.Fatal(err)}
 if err=m.RunTask(c,x);err!=nil {t.Fatal(err)}; r,err:=s.Recoverable(c);if !fired||err!=nil||len(r)!=1||r[0].Status()!=TaskRunning {t.Fatal("not running")}
 if _,err=m.RecoverInterruptedTasks(c);err!=nil||m.PendingCount()!=1 {t.Fatal("not queued")}; t.Log("cancel true -> running -> queued")
}
```

```go
package wire
import ("context"; "testing"; "path/filepath"; "os"; "javsp-go/internal/tasks"; "javsp-go/internal/artwork")
func TestAuditOffline(t *testing.T) {
 a:=newPreviewHookApp(t); c:=context.Background(); v:=filepath.Join(t.TempDir(),"sample.mp4")
 x:=tasks.Task{"id":"sample","task_type":"scrape","status":tasks.TaskSucceeded,"preview_recovery_pending":true,"input_directory":v,"input_files":[]any{v}}
 if err:=a.Tasks.Upsert(c,x);err!=nil {t.Fatal(err)}; p,err:=a.Tasks.PendingPreviewRecovery(c);if err!=nil||len(p)!=1 {t.Fatal("setup")}
 a.resumeRecoveredScrapePreviews(); if err=os.WriteFile(v,[]byte("sample"),0600);err!=nil {t.Fatal(err)}
 a.Artwork=artwork.New(artwork.Deps{DataDir:a.Options.DataDir,Tasks:a.Tasks,FFmpeg:previewHookSuccessFFmpeg()})
 if a.Artwork.ResolveTaskVideo(x)=="" {t.Fatal("video")}; p,err=a.Tasks.PendingPreviewRecovery(c);if err!=nil||len(p)!=0 {t.Fatal("marker")}
 a.resumeRecoveredScrapePreviews(); _,state:=previewStateJSONByTaskID(t,a.Options.DataDir,x.ID()); if state!=nil {t.Fatal("state")}; t.Log("online again: no marker or preview state")
}
```

```go
package dlmgr
import ("context"; "testing"; "net/http"; "net/http/httptest"; "encoding/json")
func TestAuditLateGet(t *testing.T) {
 e:=newTestEnv(t,false,0); s:=e.newService(); c:=context.Background(); read:=make(chan struct{}); release:=make(chan struct{}); done:=make(chan bool,1)
 server:=httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter,r *http.Request){
  status:=statusCancelled; if r.Method=="GET" {status=statusDownloading;close(read);<-release};json.NewEncoder(w).Encode(map[string]any{"job":ServiceJob{JobID:"sample",Status:status}})
 }));defer server.Close();s.cfg.ServiceURL=server.URL;s.client=newServiceClient(s.cfg,server.Client());s.jobs["sample"]=&Job{ID:"sample",Status:statusDownloading}
 go func(){s.RefreshActiveJobs(c);done<-true}();<-read; j,err:=s.CancelJob(c,"sample");close(release);<-done
 if err!=nil||j.Status!=statusCancelled {t.Fatal("cancel")}; after,err:=e.restart().GetJob("sample");if err!=nil||after.Status!=statusDownloading {t.Fatal("stale GET")}; t.Log(j.Status,"->",after.Status)
}
```
