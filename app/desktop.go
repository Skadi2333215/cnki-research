package main

// 桌面外壳：主窗口、界面桥接和程序入口。

import (
	"bytes"
	"context"
	"embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	webview "github.com/jchv/go-webview2"
)

//go:embed assets/ui.html
var ui string

//go:embed assets/logo.png
var logoPNG []byte

// Brand artwork from https://github.com/lobehub/lobe-icons.
//
//go:embed assets/ai-providers/*.svg
var providerIcons embed.FS

//go:generate go run github.com/akavel/rsrc@v0.10.2 -arch amd64 -manifest assets/windows.manifest -ico assets/logo.ico -o logo_windows_amd64.syso
//go:generate go run github.com/akavel/rsrc@v0.10.2 -arch arm64 -manifest assets/windows.manifest -ico assets/logo.ico -o logo_windows_arm64.syso

// Windows 图标组的资源 ID，由 rsrc 生成。
const appIconID = 1

func desktopHTML(key string) string {
	logo := "data:image/png;base64," + base64.StdEncoding.EncodeToString(logoPNG)
	const iconDir = "assets/ai-providers"
	files, _ := providerIcons.ReadDir(iconDir)
	icons := make(map[string]string, len(files))
	for _, file := range files {
		svg, _ := providerIcons.ReadFile(iconDir + "/" + file.Name())
		icons[strings.TrimSuffix(file.Name(), ".svg")] = "data:image/svg+xml;base64," + base64.StdEncoding.EncodeToString(svg)
	}
	iconJSON, _ := json.Marshal(icons)
	return strings.NewReplacer(
		"__DESKTOP_KEY__", key,
		"__APP_LOGO__", logo,
		"__PROVIDER_ICONS__", string(iconJSON),
	).Replace(ui)
}

type App struct {
	loginResult     chan error
	logout          sync.WaitGroup
	mu              sync.Mutex
	console         Console
	notice          string // 启动时要告诉用户的事
	runner          Runner
	plan            Planning
	updates         updateChecker
	closeForCleanup func()
	cleanupPending  atomic.Bool
}

// Planning 是“生成检索方案”的进度，它属于任务开始前的草稿阶段。
type Planning struct {
	Busy     bool
	Error    string
	Queries  []string
	Criteria string
	Seq      int
}

type Input struct {
	Plan     Plan
	Stage    taskStage
	Profile  Profile
	Key      string
	ID       string
	Need     string
	Folder   string
	Pace     Pace
	Defaults Defaults
}

type ConsoleView struct {
	Profiles []ProfileView
	Active   string
	Folder   string
	Pace     Pace
	Defaults Defaults
	Year     int
}

func (a *App) consoleView() ConsoleView {
	c := a.console
	return ConsoleView{c.views(), c.Active, c.Folder, c.Pace, c.Defaults, time.Now().Year()}
}

type StateView struct {
	PlanReady bool
	Live      Live
	Task      *Summary
	Planning  Planning
	Update    UpdateView
}

func (a *App) state() StateView {
	r := &a.runner
	r.mu.Lock()
	v := StateView{Live: r.live, PlanReady: session.ready.Load()}
	if r.task != nil {
		s := r.task.summary()
		v.Task = &s
	}
	r.mu.Unlock()
	a.mu.Lock()
	v.Planning = a.plan
	a.mu.Unlock()
	v.Update = a.updates.state()
	return v
}

// publishState runs on the window thread. Send only changed snapshots so the
// page can keep rendering progress even when its own timers are throttled.
func (a *App) publishState(eval func(string)) func() {
	var previous []byte
	return func() {
		if a.cleanupPending.Load() {
			return
		}
		state, err := json.Marshal(a.state())
		if err != nil || bytes.Equal(previous, state) {
			return
		}
		previous = state
		eval("window.receiveResearchState?.(" + string(state) + ")")
	}
}

func (a *App) aiFor(id string) (*AI, error) {
	a.mu.Lock()
	p, ok := a.console.profile(id)
	a.mu.Unlock()
	if !ok {
		return nil, errors.New("请先在控制台添加 AI 配置")
	}
	return newAI(p, secret(p)), nil
}

func (a *App) startPlanning(need, id string) error {
	need = strings.TrimSpace(need)
	if need == "" {
		return errors.New("请先写下研究需求")
	}
	ai, err := a.aiFor(id)
	if err != nil {
		return err
	}
	a.mu.Lock()
	if a.plan.Busy {
		a.mu.Unlock()
		return nil
	}
	a.plan = Planning{Busy: true, Seq: a.plan.Seq + 1}
	seq := a.plan.Seq
	a.mu.Unlock()
	go func() {
		defer recoverTo(func(msg string) { a.mu.Lock(); a.plan = Planning{Error: msg, Seq: seq}; a.mu.Unlock() })
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		qs, criteria, err := ai.plan(ctx, need)
		a.mu.Lock()
		defer a.mu.Unlock()
		a.plan = Planning{Queries: qs, Criteria: criteria, Seq: seq}
		if err != nil {
			a.plan.Error = err.Error()
		}
	}()
	return nil
}

func (a *App) startTask(in Input) error {
	plan, err := cleanPlan(in.Plan)
	if err != nil {
		return err
	}
	a.mu.Lock()
	c := a.console
	a.mu.Unlock()
	p, ok := c.profile(in.ID)
	if !ok {
		return errors.New("请选择 AI 配置")
	}
	key := secret(p)
	if p.Base == planBase && !session.ready.Load() {
		return errors.New("请在控制台重新登录 ChatGPT")
	}
	if p.Base != planBase && key == "" {
		return errors.New("这套 AI 配置还没有密钥，请到控制台填写")
	}
	if err := os.MkdirAll(c.Folder, 0o755); err != nil {
		return fmt.Errorf("结果文件夹建不了：%v", err)
	}
	id := token()
	t := &Task{ID: id, Created: time.Now(), Plan: plan, Profile: p, Pace: c.Pace, File: resultFile(c.Folder, plan.Need, id), Stage: stageCollect}
	return a.runner.begin(t, key)
}

func (a *App) handle(action string, in Input) (any, error) {
	if a.cleanupPending.Load() {
		return nil, errors.New("正在清除本机数据")
	}
	switch action {
	case "plan-login", "plan-login-status", "plan-logout":
		// WebView2 runs the bridge on the UI thread. Never wait here for the browser.
		a.mu.Lock()
		defer a.mu.Unlock()
		switch action {
		case "plan-login", "plan-logout":
			if a.loginResult != nil {
				return nil, errors.New("请先完成正在进行的登录")
			}
			done := make(chan error, 1)
			a.loginResult = done
			if action == "plan-logout" {
				a.logout.Add(1)
			}
			go func() {
				defer recoverTo(func(string) { done <- errors.New("ChatGPT 登录未完成") })
				if action == "plan-logout" {
					defer a.logout.Done()
					done <- logoutPlan(http.DefaultClient)
				} else {
					done <- loginPlan()
				}
			}()
			return nil, nil
		case "plan-login-status":
			if a.loginResult == nil {
				return nil, errors.New("登录已结束")
			}
			select {
			case err := <-a.loginResult:
				a.loginResult = nil
				if err != nil {
					return nil, err
				}
			default:
				return nil, nil
			}
		}
		return a.consoleView(), nil
	case "boot":
		a.updates.check()
		a.mu.Lock()
		defer a.mu.Unlock()
		n := a.notice
		a.notice = ""
		return map[string]any{"Console": a.consoleView(), "Notice": n}, nil
	case "state":
		return a.state(), nil
	case "check-update":
		a.updates.check()
		return nil, nil
	case "download-update":
		return nil, a.updates.download()
	case "plan":
		return nil, a.startPlanning(in.Need, in.ID)
	case "start":
		return nil, a.startTask(in)
	case "resume":
		return nil, a.runner.retry()
	case "skip":
		return nil, a.runner.skipStage(in.Stage)
	case "discard":
		return nil, a.runner.discard()
	case "open", "reveal":
		a.runner.mu.Lock()
		var file string
		if a.runner.task != nil {
			file = a.runner.task.File
		}
		a.runner.mu.Unlock()
		if in.Folder != "" {
			file = in.Folder
		}
		if _, err := os.Stat(file); file == "" || err != nil {
			return nil, errors.New("结果文件还没有生成")
		}
		if action == "reveal" {
			return nil, exec.Command("explorer.exe", "/select,", file).Start()
		}
		return nil, exec.Command("explorer.exe", file).Start()
	case "link":
		u, err := url.Parse(in.Folder)
		if err != nil || u.Scheme != "https" || !strings.HasSuffix(u.Hostname(), "cnki.net") {
			return nil, errors.New("只能打开知网链接")
		}
		return nil, exec.Command("rundll32.exe", "url.dll,FileProtocolHandler", u.String()).Start()
	case "pick-folder":
		return pickFolder()
	case "clear-local-data":
		a.mu.Lock()
		pending := a.loginResult != nil
		a.mu.Unlock()
		if pending {
			return nil, errors.New("请先完成登录")
		}
		return nil, a.requestCleanup()
	case "models":
		if in.Profile.Base == planBase {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			return newAI(in.Profile, "").models(ctx)
		}
		p, err := cleanProfile(in.Profile)
		if err != nil && (p.Base == "" || !validBase(p.Base)) {
			return nil, errors.New("请先填写以 https:// 开头的服务地址")
		}
		key := strings.TrimSpace(in.Key)
		if key == "" {
			a.mu.Lock()
			old, ok := a.console.profile(in.Profile.ID)
			a.mu.Unlock()
			if ok && old.Base == p.Base {
				key = secret(old)
			}
		}
		if key == "" {
			return nil, errors.New("请先输入密钥")
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		return newAI(p, key).models(ctx)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	c := a.console
	c.Profiles = append([]Profile(nil), c.Profiles...)
	var err error
	switch action {
	case "profile-save":
		err = c.putProfile(in.Profile, in.Key)
	case "profile-delete":
		err = c.deleteProfile(in.ID)
	case "profile-active":
		err = c.setActive(in.ID)
	case "general":
		err = c.setGeneral(in.Folder, in.Pace, in.Defaults)
	default:
		return nil, errors.New("未知操作")
	}
	if err != nil {
		return nil, err
	}
	if err = saveConsole(c); err != nil {
		return nil, fmt.Errorf("控制台设置保存失败：%v", err)
	}
	a.console = c
	return a.consoleView(), nil
}

type call struct {
	Token, Action string
	Data          json.RawMessage
}

func (a *App) bridge(secretToken string) func(call) (any, error) {
	return func(c call) (out any, err error) {
		defer recoverTo(func(msg string) { err = errors.New(msg) })
		if c.Token != secretToken {
			return nil, errors.New("页面来源无效")
		}
		var in Input
		if len(c.Data) > 0 && string(c.Data) != "null" {
			if err := json.Unmarshal(c.Data, &in); err != nil {
				return nil, errors.New("界面传来的数据不完整")
			}
		}
		return a.handle(c.Action, in)
	}
}

func newApp() *App {
	c, err := loadConsole()
	a := &App{console: c}
	a.updates.lookup = func() UpdateView {
		return lookupUpdate(releaseHTTP, latestRelease, appVersion, nativeWindowsArch())
	}
	if err != nil {
		a.notice = err.Error()
	}
	if t := loadTask(); t != nil {
		a.runner.task = t
		a.runner.live = Live{Problem: "上次的任务还没做完，可以接着做，也可以放弃。"}
	}
	return a
}

// ---- 防崩溃 ----

func logCrash(v any) {
	os.MkdirAll(dataDir, 0o755)
	f, err := os.OpenFile(filepath.Join(dataDir, "error.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "%s %v\n%s\n", time.Now().Format(time.DateTime), v, debug.Stack())
}

func debugLog(format string, args ...any) {
	os.MkdirAll(dataDir, 0o755)
	f, err := os.OpenFile(filepath.Join(dataDir, "error.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "%s %s\n", time.Now().Format(time.DateTime), fmt.Sprintf(format, args...))
}

func recoverTo(report func(string)) {
	if v := recover(); v != nil {
		logCrash(v)
		report(fmt.Sprintf("程序内部出错：%v（详情已写入 %s）", v, filepath.Join(dataDir, "error.log")))
	}
}

func alert(msg string) {
	m, _ := syscall.UTF16PtrFromString(msg)
	t, _ := syscall.UTF16PtrFromString("知网文献检索")
	showError(m, t)
}

func main() {
	defer func() {
		if v := recover(); v != nil {
			logCrash(v)
			alert(fmt.Sprintf("程序意外退出：%v\n已采到的结果保存在任务记录里，重新打开程序可以接着做。", v))
		}
	}()
	cache := appCacheDir()
	if dataDir == "" || cache == "" {
		alert("无法找到 Windows 用户数据文件夹。请检查当前 Windows 用户配置后重试。")
		return
	}
	release, err := lockDesktop()
	if err != nil {
		alert(err.Error())
		return
	}
	defer release()
	width, height := desktopWindowSize()
	w := webview.NewWithOptions(webview.WebViewOptions{
		AutoFocus:     true,
		DataPath:      filepath.Join(cache, "WebView2"),
		WindowOptions: webview.WindowOptions{Title: "知网文献检索", Width: width, Height: height, Center: true, IconId: appIconID},
	})
	if w == nil {
		alert("无法创建主窗口，请安装 Microsoft Edge WebView2 运行时。")
		return
	}
	defer w.Destroy()
	app := newApp()
	if err := restorePlan(); err != nil {
		app.notice = strings.TrimSpace(app.notice + " " + err.Error())
	}
	app.closeForCleanup = w.Destroy
	key := token()
	hwnd := uintptr(w.Window())
	var resize func(bool)
	if err := w.Bind("desktopWindow", func(token, action string) (bool, error) {
		if token != key {
			return false, errors.New("窗口操作无效")
		}
		return desktopWindowCommand(hwnd, action)
	}); err == nil && useClientTitleBar(hwnd) {
		w.Init("window.clientTitleBar = true")
		resize = func(maximized bool) {
			w.Eval(fmt.Sprintf("window.receiveWindowSize?.(%t)", maximized))
		}
	}
	bridge := app.bridge(key)
	var publish func()
	if err := w.Bind("desktopCall", func(c call) (any, error) {
		out, err := bridge(c)
		if err == nil && c.Action == "boot" {
			publish = app.publishState(w.Eval)
		}
		return out, err
	}); err != nil {
		alert(err.Error())
		return
	}
	if err := watchDesktopWindow(hwnd, func() {
		if publish != nil {
			publish()
		}
	}, resize); err != nil {
		alert(fmt.Sprintf("无法启动桌面窗口：%v", err))
		return
	}
	w.SetHtml(desktopHTML(key))
	w.Run()
	app.runner.shutdown()
	app.logout.Wait()
	if app.cleanupPending.Load() {
		if err := logoutPlan(http.DefaultClient); err != nil {
			alert(err.Error())
		}
		if err := clearLocalData(cache); err != nil {
			alert(fmt.Sprintf("部分本机数据未能清除。请关闭其他版本的知网文献检索和它打开的浏览器窗口，重新打开软件后再试。\n\n%v", err))
		}
	} else {
		// 关闭窗口时等正在轮换的凭据保存完毕，再释放单实例锁。
		session.mu.Lock()
		session.set(planSession{})
		session.mu.Unlock()
	}
}
