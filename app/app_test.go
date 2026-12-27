package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	cd "github.com/chromedp/chromedp"
	"github.com/xuri/excelize/v2"
	"golang.org/x/sys/windows"
)

func isolate(t *testing.T) {
	t.Helper()
	dataDir = t.TempDir()
	credPrefix = "CNKIResearch-Test-" + token()[:8] + "/"
	legacyKey = `Software\CNKIResearch-Test-None`
}

// fakeAI 模拟兼容 OpenAI 的服务。fail 为 true 时拒绝密钥。
func fakeAI(t *testing.T, fail *atomic.Bool) *httptest.Server {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if fail != nil && fail.Load() {
			w.WriteHeader(401)
			return
		}
		if r.URL.Path == "/models" {
			fmt.Fprint(w, `{"data":[{"id":"m1"},{"id":"m2"}]}`)
			return
		}
		var req struct{ Messages []struct{ Content string } }
		json.NewDecoder(r.Body).Decode(&req)
		var content string
		if strings.Contains(req.Messages[0].Content, "设计方案") {
			content = "```json\n{\"queries\":[\"数字劳动\",\" 数字劳动 \",\"平台 算法\"],\"criteria\":\"关注平台劳动\"}\n```"
		} else {
			var in struct {
				Items []struct{ I int } `json:"文献"`
			}
			json.Unmarshal([]byte(req.Messages[1].Content), &in)
			var rs []string
			for _, p := range in.Items {
				if p.I == 5 {
					continue // 模拟漏掉一篇
				}
				rs = append(rs, fmt.Sprintf(`{"i":%d,"score":%d,"reason":"理由%d"}`, p.I, 90-p.I*10, p.I))
			}
			content = `{"results":[` + strings.Join(rs, ",") + `]}`
		}
		b, _ := json.Marshal(content)
		fmt.Fprintf(w, `{"choices":[{"message":{"content":%s}}]}`, b)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func testAI(srv *httptest.Server) *AI {
	a := newAI(Profile{ID: "p", Name: "测试", Base: srv.URL, Model: "m1"}, "k")
	a.client = srv.Client()
	return a
}

func useTestAITransport(t *testing.T, srv *httptest.Server) {
	t.Helper()
	previous := http.DefaultTransport
	http.DefaultTransport = srv.Client().Transport
	t.Cleanup(func() { http.DefaultTransport = previous })
}

func TestAIPlanScreenAndErrors(t *testing.T) {
	var fail atomic.Bool
	srv := fakeAI(t, &fail)
	a := testAI(srv)
	ctx := context.Background()
	qs, crit, err := a.plan(ctx, "研究平台劳动")
	if err != nil || len(qs) != 2 || qs[1] != "平台 算法" || crit != "关注平台劳动" {
		t.Fatal(qs, crit, err)
	}
	batch := make([]*Paper, 7)
	for i := range batch {
		batch[i] = &Paper{Title: fmt.Sprint(i), Abstract: "摘要"}
	}
	res, err := a.screen(ctx, "需求", "标准", batch)
	if err != nil || len(res) != 6 || res[0].Score != 90 || res[6].Score != 30 {
		t.Fatal(res, err)
	}
	if ms, err := a.models(ctx); err != nil || len(ms) != 2 {
		t.Fatal(ms, err)
	}
	fail.Store(true)
	_, _, err = a.plan(ctx, "x")
	var ce configError
	if !asConfig(err, &ce) {
		t.Fatal("401 应当是配置错误", err)
	}
}

func asConfig(err error, ce *configError) bool {
	c, ok := err.(configError)
	*ce = c
	return ok
}

func TestAIKeyStaysOutOfServiceErrors(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, r.Header.Get("Authorization"))
	}))
	t.Cleanup(srv.Close)
	a := testAI(srv)
	_, err := a.models(context.Background())
	if err == nil || err.Error() != "AI 服务返回错误（HTTP 400）" {
		t.Fatal("预期只返回 HTTP 状态")
	}

	a.Profile.Base = "http://example.invalid"
	_, err = a.models(context.Background())
	var ce configError
	if !asConfig(err, &ce) {
		t.Fatal("预期在发送请求前拒绝 HTTP 地址")
	}
}

func TestConsoleProfiles(t *testing.T) {
	isolate(t)
	c, err := loadConsole()
	if err != nil || c.Defaults.Limit != 100 || c.Pace.Min != 2 || c.Pace.Max != 6 {
		t.Fatal(c, err)
	}
	if err := c.putProfile(Profile{Name: "甲", Base: "http://x.com", Model: "m"}, "k"); err == nil {
		t.Fatal("http 地址应被拒绝")
	}
	if err := c.putProfile(Profile{Name: "甲", Base: "https://api.deepseek.com/", Model: "m"}, "k1"); err != nil {
		t.Fatal(err)
	}
	id := c.Profiles[0].ID
	defer dropSecret(id)
	if c.Active != id || secret(c.Profiles[0]) != "k1" {
		t.Fatal("新配置应成为默认并保存密钥")
	}
	p := c.Profiles[0]
	p.Model = "m2"
	if err := c.putProfile(p, "k2"); err != nil || c.Profiles[0].ID != id || secret(c.Profiles[0]) != "k2" {
		t.Fatal("换密钥时应保留同一个编号", err)
	}
	p.Base = "https://other.example"
	if err := c.putProfile(p, ""); err == nil {
		t.Fatal("改地址必须重新输入密钥")
	}
	if err := c.setGeneral(`C:\结果`, Pace{5, 2}, c.Defaults); err == nil {
		t.Fatal("间隔范围应被检查")
	}
	if err := c.setGeneral(`C:\结果`, Pace{2, 5}, Defaults{Span: 5, Limit: 50, Levels: []string{"北大核心", "乱写", "CSSCI"}}); err != nil || strings.Join(c.Defaults.Levels, ",") != "CSSCI,北大核心" {
		t.Fatal(c.Defaults, err)
	}
	if err := saveConsole(c); err != nil {
		t.Fatal(err)
	}
	back, err := loadConsole()
	if err != nil || back.Folder != `C:\结果` || len(back.Profiles) != 1 {
		t.Fatal(back, err)
	}
	if err := c.deleteProfile(id); err != nil || c.Active != "" || secret(p) != "" {
		t.Fatal("删除配置应同时删除密钥")
	}
}

func TestConsoleResultFolder(t *testing.T) {
	isolate(t)
	desktop, err := windows.KnownFolderPath(windows.FOLDERID_Desktop, windows.KF_FLAG_DONT_VERIFY)
	if err != nil {
		t.Fatal(err)
	}
	assertFolder := func(want string) Console {
		t.Helper()
		c, err := loadConsole()
		if err != nil || c.Folder != want {
			t.Fatalf("结果目录 = %q，期望 %q，错误：%v", c.Folder, want, err)
		}
		return c
	}
	c := assertFolder(desktop)
	oldFolder := filepath.Join(windowsFolder("", windows.FOLDERID_Documents), "知网检索结果")
	c.Folder = oldFolder
	if err := saveConsole(c); err != nil {
		t.Fatal(err)
	}
	c = assertFolder(desktop)
	if err := c.setGeneral(oldFolder, c.Pace, c.Defaults); err != nil {
		t.Fatal(err)
	}
	if err := saveConsole(c); err != nil {
		t.Fatal(err)
	}
	assertFolder(oldFolder)
}

func TestPlanRules(t *testing.T) {
	ok := Plan{Need: "需求", Queries: []string{" a ", "a", "b"}, Limit: 10, Start: 2020, End: 2024}
	p, err := cleanPlan(ok)
	if err != nil || len(p.Queries) != 2 {
		t.Fatal(p, err)
	}
	for _, bad := range []Plan{{Queries: []string{"a"}, Limit: 1}, {Need: "x", Limit: 1}, {Need: "x", Queries: []string{"a"}}, {Need: "x", Queries: []string{"a"}, Limit: 1, Start: 2025, End: 2020}} {
		if _, err := cleanPlan(bad); err == nil {
			t.Fatal("应拒绝", bad)
		}
	}
	task := &Task{Plan: p}
	if task.eligible(&Paper{Date: "2019-01-01"}) || !task.eligible(&Paper{Date: "2022-01-01"}) || !task.eligible(&Paper{}) {
		t.Fatal("年份规则不对")
	}
}

func TestWorkbook(t *testing.T) {
	dir := t.TempDir()
	task := &Task{File: filepath.Join(dir, "结果.xlsx"), Plan: Plan{Need: "需求", Queries: []string{"q"}, Limit: 3}, Profile: Profile{Name: "A", Model: "m"}, Notes: []string{"说明一"}}
	task.Papers = []*Paper{
		{Title: "=1+2 低分", Date: "2021-01-01", Checked: true, Scored: true, Score: 20, Link: "https://kns.cnki.net/a", Abstract: "x"},
		{Title: "无摘要", Checked: true, Reason: "没有摘要"},
		{Title: "高分", Checked: true, Scored: true, Score: 88, Abstract: "y", Full: true},
	}
	if err := writeWorkbook(task, true); err != nil {
		t.Fatal(err)
	}
	b, _ := excelize.OpenFile(task.File)
	if names := b.GetSheetList(); strings.Join(names, ",") != "采集结果,检索说明" {
		t.Fatal(names)
	}
	b.Close()
	if err := writeWorkbook(task, false); err != nil {
		t.Fatal(err)
	}
	b, err := excelize.OpenFile(task.File)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if names := b.GetSheetList(); strings.Join(names, ",") != "最终筛选结果,采集结果,检索说明" {
		t.Fatal(names)
	}
	first, _ := b.GetCellValue("最终筛选结果", "D2")
	last, _ := b.GetCellValue("最终筛选结果", "B4")
	formula, _ := b.GetCellFormula("采集结果", "A2")
	raw, _ := b.GetCellValue("采集结果", "A2")
	if first != "高分" || last != "待人工审核" || formula != "" || raw != "=1+2 低分" {
		t.Fatal(first, last, formula, raw)
	}
	if ok, link, _ := b.GetCellHyperLink("最终筛选结果", "D3"); !ok || link != "https://kns.cnki.net/a" {
		t.Fatal("题名应带链接")
	}
}

// ---- 浏览器集成测试：CNKI_EDGE_TEST=1 时运行 ----

const fakeList = `<!doctype html><html><head><meta charset="utf-8"><title>检索-中国知网</title></head><body>
<dl groupid="LYBSM"><dd><ul><li><input type="checkbox" text="CSSCI"> CSSCI</li><li><input type="checkbox" text="北大核心"> 北大核心</li></ul></dd></dl>
<i class="icon-detail">详细</i>
<div id="perPageDiv"><div class="sort-default"><span>20</span></div><ul class="sort-list" style="display:none"><li data-val="50"><a href="javascript:void(0)">50</a></li></ul></div>
<div class="pagerTitleCell"></div><div id="gridTable"></div><a id="PageNext" href="javascript:void(0)">下一页</a>
<script>
const kw=new URLSearchParams(location.search).get('kw');
let detail=false,per=20,page=1,level='',open=false;
function total(){if(kw==='空词')return 0;if(kw==='单类词'&&level==='北大核心')return 0;return level?24:48}
function render(){document.getElementById('gridTable').innerHTML='<p>加载中</p>';setTimeout(()=>{const g=document.getElementById('gridTable'),nTotal=total();
 document.querySelector('.pagerTitleCell').innerText='共找到 '+nTotal.toLocaleString()+' 条结果';
 document.querySelector('#perPageDiv span').textContent=per;document.getElementById('PageNext').style.display=page*per<nTotal?'inline':'none';
 if(!nTotal){g.innerHTML='<p>暂无数据</p>';return}
 const n=Math.max(0,Math.min(per,nTotal-(page-1)*per));let h='';
 for(let i=0;i<n;i++){const k=(page-1)*per+i,year=2015+k%10,prefix=level==='CSSCI'?'c':level==='北大核心'?'b':'a',id=kw+'-'+prefix+k;
  h+=detail?'<dd><h6><a href="/detail?id='+id+'">'+kw+' 论文 '+k+'</a></h6><div class="authorinfo"><p><a href="/author/x">作者'+k+'</a></p></div><p class="baseinfo"><span>【期刊】</span><span><a>期刊'+k%3+'</a></span><span class="date">'+year+'-05-01</span></p><p class="abstract"><span>摘要：</span><span>'+(k%4==0?'':'关于'+kw+'的摘要'+k+(k%2?'...':'。'))+'</span></p><p class="keywords"><span><a>关键A; </a></span><span><a>关键B; </a></span></p><a class="icon-collect" data-dbname="CJFD" data-filename="'+id+'"></a></dd>'
   :'<tr><td class="name"><a class="fz14" href="/detail?id='+id+'">'+kw+' 论文 '+k+'</a></td></tr>'}
 g.innerHTML=detail?'<dl>'+h+'</dl>':'<table class="result-table-list">'+h+'</table>'},200)}
document.querySelectorAll('[type=checkbox]').forEach(b=>b.addEventListener('click',()=>{level=b.getAttribute('text');document.querySelector('dl[groupid=LYBSM]').remove();page=1;render()}));
document.querySelector('.icon-detail').onclick=()=>{detail=true;render()};
document.querySelector('#perPageDiv .sort-default').onclick=()=>{open=true;document.querySelector('#perPageDiv .sort-list').style.display='block'};
document.querySelector('[data-val="50"] a').onclick=()=>{if(!open)return;open=false;document.querySelector('#perPageDiv .sort-list').style.display='none';per=50;page=1;render()};
document.getElementById('PageNext').onclick=()=>{page++;render()};
render();
</script></body></html>`

func fakeCNKI(t *testing.T) (*httptest.Server, *atomic.Int32) {
	var gates atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html;charset=utf-8")
		switch r.URL.Path {
		case "/search":
			if _, err := r.Cookie("passed"); err != nil && r.URL.Query().Get("kw") == "验证词" {
				gates.Add(1)
				back := "/search?" + r.URL.RawQuery
				fmt.Fprintf(w, `<html><head><title>安全验证</title></head><body>请完成安全验证<script>setTimeout(()=>{document.cookie="passed=1";location.href=%q},1500)</script></body></html>`, back)
				return
			}
			io.WriteString(w, fakeList)
		case "/detail":
			fmt.Fprintf(w, `<html><body><div id="ChDivSummary">完整摘要 %s</div></body></html>`, r.URL.Query().Get("id"))
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &gates
}

func edgeTest(t *testing.T) {
	if os.Getenv("CNKI_EDGE_TEST") == "" {
		t.Skip("设置 CNKI_EDGE_TEST=1 运行浏览器集成测试")
	}
	browserExtra = []cd.ExecAllocatorOption{cd.Headless, cd.UserDataDir(t.TempDir())}
}

func waitLive(t *testing.T, r *Runner, done func(Live, *Task) bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Minute)
	for time.Now().Before(deadline) {
		r.mu.Lock()
		ready := done(r.live, r.task)
		r.mu.Unlock()
		if ready {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	t.Fatalf("超时：%+v", r.live)
}

func TestRunnerEndToEnd(t *testing.T) {
	edgeTest(t)
	isolate(t)
	site, gates := fakeCNKI(t)
	searchURL = site.URL + "/search?kw="
	var fail atomic.Bool
	fail.Store(true) // 先模拟密钥错误，验证任务会停下并能重试
	ai := fakeAI(t, &fail)
	useTestAITransport(t, ai)
	task := &Task{ID: "t", Plan: Plan{Need: "研究数字劳动", Criteria: "标准", Queries: []string{"数字劳动", "验证词", "空词", "单类词"}, Limit: 200, Start: 2018, Levels: []string{"CSSCI", "北大核心"}},
		Profile: Profile{Base: ai.URL, Model: "m1"}, File: filepath.Join(t.TempDir(), "中文 结果目录", "结果.xlsx"), Stage: stageCollect}
	r := &Runner{}
	if err := r.begin(task, "k"); err != nil {
		t.Fatal(err)
	}
	defer r.shutdown()
	waitLive(t, r, func(l Live, _ *Task) bool { return !l.Running && l.Problem != "" })
	r.mu.Lock()
	stage, n, problem := task.Stage, len(task.Papers), r.live.Problem
	pausedBrowser := r.window
	r.mu.Unlock()
	if pausedBrowser != nil {
		t.Fatal("任务失败后应先关闭旧浏览器，再允许重试")
	}
	if stage != stageScreen || n != 75 || !strings.Contains(problem, "密钥") {
		t.Fatalf("阶段 %s，篇数 %d，问题 %s", stage, n, problem)
	}
	if gates.Load() != 1 {
		t.Fatal("应经历一次验证", gates.Load())
	}
	if _, err := os.Stat(task.File); err != nil {
		t.Fatal("采集结束应先生成采集结果表", err)
	}
	// 断点续跑：从任务记录重新载入
	saved := loadTask()
	if saved == nil || len(saved.Papers) != 75 || len(saved.Finished) != 8 {
		t.Fatal("任务记录不完整", saved)
	}
	finished := map[string]bool{}
	for _, id := range saved.Finished {
		finished[id] = true
	}
	for _, q := range []string{"数字劳动", "验证词", "空词", "单类词"} {
		for _, level := range []string{"CSSCI", "北大核心"} {
			if id := q + "|" + level; !finished[id] {
				t.Fatal("缺少已完成的检索轮次", id, saved.Finished)
			}
		}
	}
	fail.Store(false)
	if err := r.retry(); err != nil {
		t.Fatal(err)
	}
	waitLive(t, r, func(l Live, tk *Task) bool { return !l.Running && (l.Problem != "" || tk.Stage == stageDone) })
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.live.Problem != "" {
		t.Fatal(r.live.Problem)
	}
	s := task.summary()
	if s.High == 0 || s.Review == 0 || s.Enriched == 0 {
		t.Fatalf("%+v", s)
	}
	levels := map[string]int{}
	for _, p := range task.Papers {
		if p.Tried && !strings.HasPrefix(p.Abstract, "完整摘要") {
			t.Fatal("补全摘要失败", p.Abstract)
		}
		if y := p.Year(); y < 2018 {
			t.Fatal("年份未过滤", p.Date)
		}
		levels[p.Level]++
		switch p.Level {
		case "CSSCI":
			if !strings.Contains(p.ID, "-c") {
				t.Fatal("CSSCI 来源类别未生效", p.ID)
			}
		case "北大核心":
			if !strings.Contains(p.ID, "-b") {
				t.Fatal("北大核心来源类别未生效", p.ID)
			}
		default:
			t.Fatal("文献缺少来源类别", p.ID, p.Level)
		}
	}
	if levels["CSSCI"] == 0 || levels["北大核心"] == 0 {
		t.Fatal("两个来源类别都应采到文献", levels)
	}
	if _, err := os.Stat(taskPath()); err == nil {
		t.Fatal("完成后应删除任务记录")
	}
	notes := strings.Join(task.Notes, "\n")
	if !strings.Contains(notes, "「单类词」在 北大核心 下没有结果") {
		t.Fatal("单个类别没有结果时应记录说明", task.Notes)
	}
}

func TestUI(t *testing.T) {
	edgeTest(t)
	isolate(t)
	srv := fakeAI(t, nil)
	useTestAITransport(t, srv)
	installed := browserCandidates(defaultBrowserPath(), registeredBrowserPaths)
	if len(installed) == 0 {
		t.Fatal("没有可用的浏览器")
	}
	alloc, end := cd.NewExecAllocator(context.Background(), append(installed[0].options(), browserExtra...)...)
	defer end()
	ctx, stop := cd.NewContext(alloc)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	app := newApp()
	const updateTag = "v0.10.0"
	const updateURL = releaseURL + "download/" + updateTag + "/CNKI.Research.exe"
	var checks atomic.Int32
	app.updates.lookup = func() UpdateView {
		if checks.Add(1) == 2 {
			return UpdateView{Current: appVersion, Message: "检查更新失败，请稍后重试。"}
		}
		return UpdateView{Current: appVersion, Latest: updateTag, Notes: "试用更新说明", download: updateURL}
	}
	var downloadOpened atomic.Bool
	var cleanupRequested atomic.Bool
	app.closeForCleanup = func() { cleanupRequested.Store(true) }
	bridge := app.bridge("test")
	html := desktopHTML("test")
	if err := cd.Do(ctx, cd.ExposeFunc("desktopCall", func(_ context.Context, in call) (any, error) {
		if in.Action == "state" {
			t.Error("页面进度应由桌面主动送出")
		}
		if in.Action == "download-update" {
			downloadOpened.Store(app.updates.state().download == updateURL)
			return nil, nil
		}
		return bridge(in)
	}), cd.EmulateViewport(1240, 860), cd.Navigate("data:text/html;charset=utf-8;base64,"+base64.StdEncoding.EncodeToString([]byte(html)))); err != nil {
		t.Fatal(err)
	}
	publish := app.publishState(func(script string) {
		if _, err := evalJS[bool](ctx, script+"; true"); err != nil && ctx.Err() == nil {
			t.Error(err)
		}
	})
	publisherDone := make(chan struct{})
	go func() {
		defer close(publisherDone)
		ticker := time.NewTicker(100 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				publish()
			}
		}
	}()
	defer func() { cancel(); <-publisherDone }()
	check := func(js string) {
		t.Helper()
		deadline := time.Now().Add(8 * time.Second)
		for time.Now().Before(deadline) {
			if v, err := evalJS[bool](ctx, js); err == nil && v {
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
		t.Fatal(js)
	}
	snap := func(name string) {
		if d := os.Getenv("CNKI_UI_CAPTURE"); d != "" {
			time.Sleep(300 * time.Millisecond)
			b, err := cd.Run(ctx, cd.CaptureScreenshot())
			if err == nil {
				os.WriteFile(filepath.Join(d, name+".png"), b, 0o600)
			}
		}
	}
	// 没有配置时直接进入控制台并打开编辑器
	check("!$('consoleView').classList.contains('hidden')&&!$('editor').classList.contains('hidden')")
	check("$('steps').querySelector('.on')===$('steps').firstElementChild")
	check("document.querySelector('.brand img').naturalWidth === 64")
	check(`($("preset").value="ChatGPT 订阅（预览）",$("preset").onchange(),
		$("planLogout").classList.contains("hidden")&&$("pKey").parentElement.classList.contains("hidden"))`)
	defer session.set(planSession{})
	session.set(planSession{registration: registration{Refresh: "test-only"}})
	check(`!$("planLogout").classList.contains("hidden")&&$("modelHint").textContent.includes("已保持登录")`)
	session.set(planSession{})
	check(`$("planLogout").classList.contains("hidden")&&$("planLogin").textContent==="Continue with ChatGPT"`)
	check(`Array.from($("preset").options).some(o=>o.value==="硅基流动")
		&&($("preset").value="硅基流动",$("preset").onchange(),$("pBase").value==="https://api.siliconflow.cn/v1"&&$("pModel").value==="deepseek-ai/DeepSeek-V3.2")`)
	check(fmt.Sprintf("!$('updateNotice').classList.contains('hidden')&&$('appVersion').textContent===%q&&$('updateNotes').textContent==='试用更新说明'", appVersion))
	check("($('quickDownload').click(),true)")
	check("!$('quickDownload').disabled")
	if !downloadOpened.Load() {
		t.Fatal("下载按钮没有请求对应的发布包")
	}
	check("($('dismissUpdate').click(),$('updateNotice').classList.contains('hidden'))")
	check("($('checkUpdate').click(),true)")
	check("$('updateStatus').textContent.includes('检查更新失败')&&$('downloadUpdate').classList.contains('hidden')")
	check("($('checkUpdate').click(),true)")
	check("!$('downloadUpdate').classList.contains('hidden')&&$('updateNotice').classList.contains('hidden')")
	snap("1-console-empty")
	check(fmt.Sprintf("($('preset').value='自定义',$('preset').onchange(),$('pName').value='测试服务',$('pBase').value=%q,$('pModel').value='m1',$('pKey').value='k',$('saveProfile').click(),true)", srv.URL))
	check("document.querySelectorAll('.profile').length===1&&!!document.querySelector('.tag.def')&&!!document.querySelector('.profile .av svg')")
	check(`(()=>{
		const years=$("dSpan"), count=$("dLimit");
		const input=years.getBoundingClientRect(), limit=count.getBoundingClientRect();
		const unit=years.nextElementSibling.getBoundingClientRect();
		return input.top===limit.top&&unit.left>=input.right&&unit.right<limit.left
			&&$("dSpanHint").getBoundingClientRect().top>=unit.bottom;
	})()`)
	snap("2-console")
	check("($('dSpan').value='5',$('dLimit').value='40',$('saveGeneral').click(),true)")
	check("C.Defaults.Limit===40")
	if app.console.Defaults.Span != 5 {
		t.Fatal("默认值未保存")
	}
	check(`(()=>{
		const root=document.documentElement;
		const viewport=document.querySelector("main");
		window.switchFits=false;
		let fits=true;
		$("navTask").click();
		function checkFrame(){
			fits=fits&&root.scrollWidth===root.clientWidth&&viewport.scrollWidth===viewport.clientWidth;
			if(viewport.classList.contains("leave")||viewport.classList.contains("enter"))requestAnimationFrame(checkFrame);
			else window.switchFits=fits;
		}
		requestAnimationFrame(checkFrame);
		return true;
	})()`)
	check("window.switchFits")
	check("($('need').value='平台算法如何影响骑手劳动自主性',$('genPlan').click(),true)")
	check("!$('sPlan').classList.contains('hidden')&&document.querySelectorAll('.term input').length===2")
	check("$('limit').value==='40'&&$('start').value===String(new Date().getFullYear()-4)&&$('criteria').value==='关注平台劳动'")
	snap("3-plan")
	check("($('addTerm').click(),document.querySelectorAll('.term input').length===3)")
	check("(document.querySelectorAll('.term button')[2].click(),document.querySelectorAll('.term input').length===2)")
	check("$('estimate').textContent.includes('页')")
	// 用假数据展示运行中和完成界面
	app.runner.mu.Lock()
	app.runner.task = &Task{Stage: stageScreen, File: `C:\结果\文献.xlsx`, Plan: Plan{Need: "平台算法如何影响骑手劳动自主性", Limit: 40}, Profile: Profile{Name: "测试服务", Model: "m1"},
		Papers: []*Paper{{Title: "算法管理与骑手劳动过程", Journal: "社会学研究", Date: "2023-02-01", Checked: true, Scored: true, Score: 86, Reason: "直接讨论算法控制"}, {Title: "零工经济综述", Journal: "经济学动态", Date: "2021-01-01"}}}
	app.runner.live = Live{Running: true, Activity: "AI 正在筛选", Gate: true}
	app.runner.mu.Unlock()
	check("!$('sRun').classList.contains('hidden')&&!$('gate').classList.contains('hidden')&&$('skip').textContent.includes('停止筛选')")
	snap("4-running")
	if _, err := cd.Run(ctx, cd.EmulateViewport(480, 560, cd.EmulateScale(1.5))); err != nil {
		t.Fatal(err)
	}
	check("devicePixelRatio===1.5&&getComputedStyle(document.body).fontSize==='15px'&&getComputedStyle($('sRun').querySelector('.grid')).gridTemplateColumns.split(' ').length===1")
	check("document.querySelector('main').scrollWidth===document.querySelector('main').clientWidth")
	snap("4-running-narrow")
	app.runner.set(func() {
		app.runner.task.Papers[1].Checked = true
		app.runner.live.Gate = false
		app.runner.live.Activity = "正在生成筛选结果"
	})
	check("$('gate').classList.contains('hidden')&&$('mScreen').querySelector('em').textContent==='2 / 2'&&$('activity').textContent==='正在生成筛选结果'")
	app.runner.mu.Lock()
	app.runner.task.Stage = stageDone
	app.runner.live = Live{}
	app.runner.mu.Unlock()
	check("!$('sDone').classList.contains('hidden')&&$('tHigh').textContent==='1'")
	check("getComputedStyle(document.querySelector('.tiles')).gridTemplateColumns.split(' ').length===2&&document.querySelector('main').scrollWidth===document.querySelector('main').clientWidth")
	snap("5-done")
	app.runner.mu.Lock()
	app.runner.task.Stage = stageCollect
	app.runner.live = Live{Problem: "知网浏览器窗口被关掉了，点重试会重新打开"}
	app.runner.mu.Unlock()
	check("!$('problem').classList.contains('hidden')&&$('steps').children[2].classList.contains('on')")
	snap("6-problem")
	check("($('navConsole').click(),true)")
	check("!$('consoleView').classList.contains('hidden')")
	check(`(()=>{
		$("addProfile").click();
		$("preset").value="硅基流动";
		$("preset").onchange();
		$("pName").value="我的文献助手";
		$("pKey").value="k";
		$("saveProfile").click();
		return true;
	})()`)
	check(`Array.from($("profiles").querySelectorAll(".profile")).some(p=>p.querySelector("b").textContent==="我的文献助手"&&p.querySelector(".av img")?.alt==="硅基流动"&&p.querySelector(".av img").naturalWidth>0)`)
	check("($('navConsole').click(),$('clearLocalData').click(),$('cleanupDialog').open)")
	check(`(()=>{
		const years=$("dSpan"), count=$("dLimit");
		return years.nextElementSibling.getBoundingClientRect().right<=years.parentElement.getBoundingClientRect().right
			&&count.getBoundingClientRect().top>$("dSpanHint").getBoundingClientRect().bottom;
	})()`)
	check("document.activeElement === $('cancelCleanup')")
	check("($('cancelCleanup').click(),!$('cleanupDialog').open)")
	if cleanupRequested.Load() {
		t.Fatal("取消后不应开始清理")
	}
	app.runner.set(func() { app.runner.live.Running = true })
	check("($('clearLocalData').click(),$('confirmCleanup').click(),!$('cleanupDialog').open)")
	check("$('toast').textContent.includes('请等当前操作结束')")
	if cleanupRequested.Load() {
		t.Fatal("任务运行时不应开始清理")
	}
	app.runner.set(func() { app.runner.live.Running = false })
	check("($('clearLocalData').click(),$('confirmCleanup').click(),!$('cleanupDialog').open)")
	check("!$('clearLocalData').disabled")
	if !cleanupRequested.Load() {
		t.Fatal("确认后应开始清理")
	}
	for _, p := range app.console.Profiles {
		dropSecret(p.ID)
	}
}
