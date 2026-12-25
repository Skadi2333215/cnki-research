package main

// 知网页面操作：只负责打开、识别和读取页面，不包含检索规则。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/page"
	cd "github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/remote"
)

var searchURL = "https://kns.cnki.net/kns8s/defaultresult/index?kw="

// Edge may relaunch itself on Windows and drop its startup connection.
const edgeSkipCompatRelaunch = "edge-skip-compat-layer-relaunch"

// browserExtra 供测试追加浏览器参数。
var browserExtra []cd.ExecAllocatorOption

// errRestart 表示页面被验证打断后回到了初始状态，需要从头重新检索这个词。
var errRestart = errors.New("知网验证后页面已重置")

// Browser 是一个会记住验证状态的浏览器窗口。
type Browser struct {
	ctx    context.Context
	cancel func()
	gate   func(bool)  // 遇到或通过人机验证时通知
	stop   func() bool // 用户是否要求结束当前步骤
}

func (b installation) options() []cd.ExecAllocatorOption {
	opts := []cd.ExecAllocatorOption{cd.ExecPath(b.path), cd.NoFirstRun, cd.NoDefaultBrowserCheck}
	if b.name == "Edge" {
		opts = append(opts, cd.Flag(edgeSkipCompatRelaunch, true))
	}
	return opts
}

func openBrowser(parent context.Context, gate func(bool), stop func() bool) (*Browser, error) {
	cache := appCacheDir()
	if cache == "" {
		return nil, errors.New("无法找到 Windows 用户缓存文件夹")
	}
	var failures []error
	for _, candidate := range browserCandidates(defaultBrowserPath(), registeredBrowserPaths) {
		if parent.Err() != nil {
			return nil, parent.Err()
		}
		browser, err := candidate.start(parent, cache, gate, stop)
		if err == nil {
			return browser, nil
		}
		failures = append(failures, fmt.Errorf("%s：%w", candidate.name, err))
	}
	if len(failures) == 0 {
		return nil, errors.New("未找到可用的浏览器，请安装 Edge、Chrome 或 Brave 后重试")
	}
	return nil, errors.Join(failures...)
}

func (candidate installation) start(parent context.Context, cache string, gate func(bool), stop func() bool) (*Browser, error) {
	lifetime, cancel := context.WithCancel(parent)
	opts := append(candidate.options(), cd.UserDataDir(filepath.Join(cache, candidate.name)),
		remote.WebSocket, cd.Flag("remote-debugging-port", "0"), cd.WindowSize(1280, 900))
	alloc, a := cd.NewExecAllocator(lifetime, append(opts, browserExtra...)...)
	ctx, b := cd.NewContext(alloc)
	closeBrowser := func() { cancel(); b(); a() }
	// The first Run starts the browser and attaches to its tab. Cancel the browser
	// only if startup hangs so a successful session can outlive the timer.
	startup := time.AfterFunc(20*time.Second, cancel)
	_, err := cd.Run(ctx, cd.Evaluate[bool]("true"))
	if !startup.Stop() {
		closeBrowser()
		return nil, errors.New("启动超时，点重试会重新打开知网")
	}
	if err != nil {
		debugLog("browser startup: %v", err)
		closeBrowser()
		if strings.Contains(err.Error(), "exit") || strings.Contains(err.Error(), "websocket") {
			return nil, errors.New("没能启动。如果上一次的知网窗口还开着，请先关掉它再重试")
		}
		return nil, fmt.Errorf("没能启动：%v", err)
	}
	return &Browser{ctx: ctx, cancel: closeBrowser, gate: gate, stop: stop}, nil
}

func (e *Browser) close() {
	if e != nil {
		e.cancel()
	}
}

func (e *Browser) alive() bool {
	if e == nil || e.ctx.Err() != nil {
		return false
	}
	_, err := evalJS[bool](e.ctx, "true")
	return err == nil
}

func evalJS[T any](ctx context.Context, js string) (T, error) {
	t, c := context.WithTimeout(ctx, 10*time.Second)
	defer c()
	return cd.Run(t, cd.Evaluate[T](js))
}

func jsStr(s string) string { b, _ := json.Marshal(s); return string(b) }

func transient(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	msg := err.Error()
	for _, c := range []string{"ERR_CONNECTION", "ERR_TIMED_OUT", "ERR_NETWORK_CHANGED", "ERR_INTERNET_DISCONNECTED", "ERR_EMPTY_RESPONSE", "ERR_NAME_NOT_RESOLVED", "execution context was destroyed", "Cannot find context"} {
		if strings.Contains(msg, c) {
			return true
		}
	}
	return false
}

func (e *Browser) browserLost(err error) error {
	debugLog("browser error: %v (ctx: %v)", err, e.ctx.Err())
	if e.ctx.Err() != nil {
		return errors.New("知网浏览器窗口被关掉了，点重试会重新打开")
	}
	return err
}

func (e *Browser) navigate(u string) error {
	var err error
	for attempt := range 4 {
		if attempt > 0 {
			time.Sleep(time.Duration(attempt*3) * time.Second)
		}
		t, c := context.WithTimeout(e.ctx, 45*time.Second)
		_, err = cd.RunResponse(t, cd.Navigate(u))
		c()
		if err == nil || e.ctx.Err() != nil || !transient(err) {
			break
		}
	}
	if err != nil {
		return e.browserLost(fmt.Errorf("知网页面打不开：%v", err))
	}
	return nil
}

const gateJS = `(/验证/.test(document.title)||location.pathname.includes('/verify')||location.hostname.startsWith('login.')||/请完成安全验证|向右滑动完成验证|访问过于频繁|请先登录后继续/.test((document.body?.innerText||'').slice(0,800)))`

// waitFor 等待页面满足条件。遇到人机验证时把窗口提到最前，一直等到用户完成，再继续计时。
// 返回值 gated 表示等待期间出现过验证。
func (e *Browser) waitFor(test string, seconds int) (gated bool, err error) {
	deadline := time.Now().Add(time.Duration(seconds) * time.Second)
	blocked := false
	for {
		if e.stop() {
			return gated, errStopped
		}
		s, err := evalJS[string](e.ctx, "("+gateJS+"?'gate':(("+test+")?'ready':'wait'))")
		switch {
		case err != nil && e.ctx.Err() == nil && transient(err):
			s = "wait"
		case err != nil:
			return gated, e.browserLost(err)
		}
		if s == "gate" {
			if !blocked {
				blocked, gated = true, true
				cd.Call(e.ctx, page.BringToFront, cdp.Empty{})
				e.gate(true)
			}
			time.Sleep(time.Second)
			continue
		}
		if blocked {
			blocked = false
			e.gate(false)
			deadline = time.Now().Add(time.Duration(seconds) * time.Second)
		}
		if s == "ready" {
			return gated, nil
		}
		if time.Now().After(deadline) {
			return gated, errTimeout
		}
		time.Sleep(400 * time.Millisecond)
	}
}

var (
	errStopped = errors.New("已按要求结束")
	errTimeout = errors.New("页面等待超时")
)

const linksJS = `[...document.querySelectorAll('#gridTable td.name a.fz14,#gridTable dd h6 a')]`
const emptyJS = `/暂无数据|未检索到|抱歉，暂无|没有找到/.test(document.querySelector('#gridTable')?.innerText||'')`
const listReadyJS = `(` + linksJS + `.length>0||` + emptyJS + `)`

// signatureJS 记录结果列表的签名，用来判断点击后列表是否发生了变化。
const signatureJS = `JSON.stringify([
 document.querySelector('.pagerTitleCell')?.innerText.trim(),
 document.querySelector('#gridTable td.name a.fz14,#gridTable dd h6 a')?.href,
 document.querySelectorAll('#gridTable td.name a.fz14,#gridTable dd h6 a').length
])`
const changedJS = `(window.__sig!==` + signatureJS + `)`
const resultCountJS = `Number(((document.querySelector('.pagerTitleCell')?.innerText||'').replace(/,/g,'').match(/\d+/)||['0'])[0])`

// act 执行点击并等待这个动作的成功条件成立。
func (e *Browser) act(click, done string) (bool, error) {
	if _, err := evalJS[bool](e.ctx, "(window.__sig="+signatureJS+",true)"); err != nil {
		return false, err
	}
	ok, err := evalJS[bool](e.ctx, click)
	if err != nil || !ok {
		return false, err
	}
	gated, err := e.waitFor(done, 30)
	if err == nil && gated {
		return true, errRestart
	}
	if errors.Is(err, errTimeout) {
		return true, errors.New("知网结果列表没有刷新")
	}
	return true, err
}

func levelBox(level string) string {
	return `document.querySelector('dl[groupid=LYBSM] input[type=checkbox][text=` + jsStr(level) + `]')`
}

// search 打开一个检索词在单个来源类别下的结果页，并切换到带摘要的详细视图。
// 返回 false 表示这个检索词在所选条件下没有结果。
func (e *Browser) search(query, level string) (bool, error) {
	if err := e.navigate(searchURL + url.QueryEscape(query)); err != nil {
		return false, err
	}
	if _, err := e.waitFor(listReadyJS, 40); err != nil {
		if errors.Is(err, errTimeout) {
			return false, errors.New("没有识别到知网结果页，知网页面可能改版了")
		}
		return false, err
	}
	if empty, _ := evalJS[bool](e.ctx, emptyJS); empty {
		return false, nil
	}
	if level != "" {
		if _, err := e.waitFor("document.querySelector('dl[groupid=LYBSM] input')", 15); err != nil {
			if errors.Is(err, errTimeout) {
				return false, nil // 没有来源类别分组，说明结果里没有这个类别的文献
			}
			return false, err
		}
		if exists, _ := evalJS[bool](e.ctx, "!!"+levelBox(level)); !exists {
			return false, nil
		}
		done := `((` + changedJS + `&&` + linksJS + `.length>0)||` + emptyJS + `)`
		if _, err := e.act("(()=>{const b="+levelBox(level)+";if(!b)return false;b.click();return true})()", done); err != nil {
			return false, err
		}
		if empty, _ := evalJS[bool](e.ctx, emptyJS); empty {
			return false, nil
		}
	}
	if has, _ := evalJS[bool](e.ctx, "!!document.querySelector('#gridTable dd h6 a')"); !has {
		done := `!!document.querySelector('#gridTable dd h6 a')`
		if _, err := e.act("(()=>{const i=document.querySelector('.icon-detail');if(!i)return false;i.click();return true})()", done); err != nil {
			return false, err
		}
		if has, _ := evalJS[bool](e.ctx, "!!document.querySelector('#gridTable dd h6 a')"); !has {
			return false, errors.New("没能切换到带摘要的详细视图，知网页面可能改版了")
		}
	}
	total, _ := evalJS[int](e.ctx, resultCountJS)
	if total > 20 {
		if per, _ := evalJS[string](e.ctx, "document.querySelector('#perPageDiv .sort-default span')?.innerText.trim()||''"); per != "50" {
			click := `(()=>{const d=document.querySelector('#perPageDiv .sort-default'),a=document.querySelector('#perPageDiv li[data-val="50"] a');if(!d||!a)return false;d.click();setTimeout(()=>a.click(),300);return true})()`
			done := `document.querySelector('#perPageDiv .sort-default span')?.innerText.trim()==='50'&&` + linksJS + `.length>0`
			if _, err := e.act(click, done); err != nil {
				return false, err
			}
		}
	}
	return true, nil
}

const readJS = `[...document.querySelectorAll('#gridTable dd')].map(d=>{
 const a=d.querySelector('h6 a'),abs=d.querySelector('.abstract'),base=d.querySelector('.baseinfo');
 const txt=el=>(el?.textContent||'').replace(/\s+/g,' ').trim();
 const abstract=abs?txt(abs).replace(/^摘要[：:]\s*/,''):'';
 const id=d.querySelector('[data-filename]');
 return {ID:id?(id.dataset.dbname||'')+'/'+id.dataset.filename:'',Title:txt(a),Link:a?.href||'',
  Authors:[...d.querySelectorAll('.authorinfo a[href*="/author/"]')].map(txt).filter(Boolean).join('; '),
  Journal:txt(base?.querySelector('a')),Kind:txt(base?.querySelector('span')).replace(/[【】]/g,''),
  Date:txt(base?.querySelector('.date')),
  Keywords:[...d.querySelectorAll('.keywords a')].map(x=>txt(x).replace(/[;；]$/,'').trim()).filter(Boolean).join('; '),
  Abstract:abstract}})`

func (e *Browser) read() ([]Paper, error) {
	ps, err := evalJS[[]Paper](e.ctx, readJS)
	if err != nil {
		return nil, e.browserLost(err)
	}
	out := ps[:0]
	for _, p := range ps {
		if p.Title == "" {
			continue
		}
		if p.ID == "" {
			p.ID = p.Title + "|" + p.Journal
		}
		trimmed := strings.TrimRight(p.Abstract, ".…。 ")
		p.Full = p.Abstract != "" && !strings.HasSuffix(p.Abstract, "...") && !strings.HasSuffix(p.Abstract, "…")
		if !p.Full {
			p.Abstract = trimmed
		}
		out = append(out, p)
	}
	return out, nil
}

// next 翻到下一页，没有下一页时返回 false。
func (e *Browser) next() (bool, error) {
	click := `(()=>{const a=document.querySelector('#PageNext');if(!a||!a.getClientRects().length||getComputedStyle(a).visibility==='hidden'||a.classList.contains('disabled'))return false;a.click();return true})()`
	return e.act(click, changedJS)
}

// abstract 打开详情页读取完整摘要，读不到时返回空字符串。
func (e *Browser) abstract(link string) (string, error) {
	if err := e.navigate(link); err != nil {
		return "", err
	}
	const js = `(document.querySelector('#ChDivSummary')?.innerText||document.querySelector('.abstract-text')?.innerText||'').trim()`
	if _, err := e.waitFor(js, 20); err != nil {
		if errors.Is(err, errTimeout) {
			return "", nil
		}
		return "", err
	}
	return evalJS[string](e.ctx, js)
}
