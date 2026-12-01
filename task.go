package main

// 一次任务：从研究需求到一个结果文件。任务每推进一步都会写入任务记录，程序意外关闭后可以接着做。

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	mrand "math/rand/v2"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Plan 是一次任务的检索条件。
type Plan struct {
	Need     string   // 研究需求
	Criteria string   // 筛选标准
	Queries  []string // 检索词
	Start    int      // 起始年份，0 表示不限
	End      int      // 结束年份，0 表示不限
	Limit    int      // 最多收录篇数
	Levels   []string // 来源类别
}

type Paper struct {
	ID, Title, Authors, Journal, Kind, Date, Keywords, Abstract, Link, Query, Level string
	Full                                                                            bool // 摘要完整
	Checked                                                                         bool // 已经过 AI 筛选（成功或失败）
	Scored                                                                          bool
	Score                                                                           int
	Reason                                                                          string
	Tried                                                                           bool // 已尝试补全摘要
}

func (p *Paper) Year() int {
	y, _ := strconv.Atoi(yearRE.FindString(p.Date))
	return y
}

func (p *Paper) Verdict() string {
	switch {
	case !p.Scored:
		return "待人工审核"
	case p.Score >= 75:
		return "高度相关"
	case p.Score >= 40:
		return "部分相关"
	}
	return "低相关"
}

var yearRE = regexp.MustCompile(`(?:19|20)\d{2}`)

const (
	stageCollect = "collect"
	stageScreen  = "screen"
	stageEnrich  = "enrich"
	stageExport  = "export"
	stageDone    = "done"
)

var nextStage = map[string]string{stageCollect: stageScreen, stageScreen: stageEnrich, stageEnrich: stageExport, stageExport: stageDone}

// enrichScore 以上的文献会打开详情页补全摘要。
const enrichScore = 60

// pagesPerQuery 是每轮检索最多翻的页数。
const pagesPerQuery = 10

type Task struct {
	ID       string
	Created  time.Time
	Plan     Plan
	Profile  Profile
	Pace     Pace
	File     string
	Stage    string
	Finished []string // 已检索完的轮次，标识为 检索词|来源类别
	Notes    []string // 检索过程中的说明，写入结果文件
	Papers   []*Paper
}

func taskPath() string { return filepath.Join(dataDir, "task.json") }

func (t *Task) save() error {
	b, err := json.Marshal(t)
	if err != nil {
		return err
	}
	return writeAtomic(taskPath(), b)
}

func loadTask() *Task {
	b, err := os.ReadFile(taskPath())
	if err != nil {
		return nil
	}
	var t Task
	if json.Unmarshal(b, &t) != nil || t.Stage == "" || t.Stage == stageDone {
		os.Remove(taskPath())
		return nil
	}
	return &t
}

func token() string {
	var b [16]byte
	rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

var unsafeName = regexp.MustCompile(`[<>:"/\\|?*\x00-\x1f\s]+`)

func resultFile(folder, need string) string {
	r := []rune(strings.Trim(unsafeName.ReplaceAllString(need, "_"), "_."))
	if len(r) > 24 {
		r = r[:24]
	}
	if len(r) == 0 {
		r = []rune("检索")
	}
	return filepath.Join(folder, "文献_"+string(r)+"_"+time.Now().Format("20060102_1504")+".xlsx")
}

func cleanPlan(p Plan) (Plan, error) {
	p.Need = strings.TrimSpace(p.Need)
	p.Criteria = strings.TrimSpace(p.Criteria)
	p.Queries = cleanQueries(p.Queries)
	p.Levels = cleanLevels(p.Levels)
	switch {
	case p.Need == "":
		return p, errors.New("请写下研究需求")
	case len(p.Queries) == 0:
		return p, errors.New("请至少填写一个检索词")
	case len(p.Queries) > 12:
		return p, errors.New("检索词最多 12 个")
	case p.Limit < 1 || p.Limit > 2000:
		return p, errors.New("收录篇数请设在 1 到 2000 之间")
	case p.Start != 0 && (p.Start < 1900 || p.Start > 2100), p.End != 0 && (p.End < 1900 || p.End > 2100):
		return p, errors.New("年份不合理")
	case p.Start != 0 && p.End != 0 && p.Start > p.End:
		return p, errors.New("起始年份不能晚于结束年份")
	}
	return p, nil
}

func (t *Task) eligible(p *Paper) bool {
	y := p.Year()
	if y == 0 {
		return true
	}
	return (t.Plan.Start == 0 || y >= t.Plan.Start) && (t.Plan.End == 0 || y <= t.Plan.End)
}

// ---- 运行 ----

// Live 是任务运行时的即时状态，只在内存中。
type Live struct {
	Running  bool
	Activity string
	Gate     bool   // 正在等用户完成知网验证
	Problem  string // 任务停在这里，等用户选择重试或用已有结果完成
	Skipping bool
}

type Runner struct {
	mu     sync.Mutex
	task   *Task
	live   Live
	ai     *AI
	edge   *Edge
	skip   bool
	cancel context.CancelFunc
}

func (r *Runner) set(f func())      { r.mu.Lock(); f(); r.mu.Unlock() }
func (r *Runner) activity(s string) { r.set(func() { r.live.Activity = s }) }
func (r *Runner) stopping() bool    { r.mu.Lock(); defer r.mu.Unlock(); return r.skip }

// persist 在锁内保存任务记录。
func (r *Runner) persist() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.task.save()
}

func (r *Runner) begin(t *Task, key string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.live.Running {
		return errors.New("当前任务还在进行")
	}
	r.task = t
	r.ai = newAI(t.Profile, key)
	return r.startLocked()
}

func (r *Runner) startLocked() error {
	if r.task == nil {
		return errors.New("没有进行中的任务")
	}
	if r.live.Running {
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	r.cancel = cancel
	r.skip = false
	r.live = Live{Running: true, Activity: "准备中"}
	go r.run(ctx)
	return nil
}

func (r *Runner) retry() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.startLocked()
}

// skipStage 结束当前步骤，用已有结果进入下一步。
func (r *Runner) skipStage() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.task == nil {
		return errors.New("没有进行中的任务")
	}
	if r.live.Running {
		r.skip = true
		r.live.Skipping = true
		return nil
	}
	if r.task.Stage == stageCollect && len(r.task.Papers) == 0 {
		return errors.New("还没有采到文献，无法继续")
	}
	if r.task.Stage != stageExport {
		r.task.Stage = nextStage[r.task.Stage]
	}
	return r.startLocked()
}

func (r *Runner) discard() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.live.Running {
		return errors.New("请先等任务停下")
	}
	r.task = nil
	r.live = Live{}
	r.edge.close()
	r.edge = nil
	os.Remove(taskPath())
	return nil
}

func (r *Runner) shutdown() {
	r.mu.Lock()
	if r.cancel != nil {
		r.cancel()
	}
	e := r.edge
	r.mu.Unlock()
	e.close()
}

func (r *Runner) run(ctx context.Context) {
	err := func() (err error) {
		defer func() {
			if v := recover(); v != nil {
				logCrash(v)
				err = fmt.Errorf("程序内部出错（%v），已采到的结果都保存着，可以点重试", v)
			}
		}()
		for {
			r.mu.Lock()
			stage := r.task.Stage
			r.skip, r.live.Skipping = false, false
			r.mu.Unlock()
			if stage == stageDone {
				return nil
			}
			var err error
			switch stage {
			case stageCollect:
				err = r.collect()
				if err == nil {
					err = r.export(true)
				}
			case stageScreen:
				err = r.screen(ctx)
			case stageEnrich:
				err = r.enrich()
			case stageExport:
				err = r.export(false)
			}
			if errors.Is(err, errStopped) {
				err = nil
			}
			if err != nil {
				return err
			}
			r.mu.Lock()
			r.task.Stage = nextStage[stage]
			err = r.task.save()
			r.mu.Unlock()
			if err != nil {
				return fmt.Errorf("任务记录写不进去：%v", err)
			}
		}
	}()
	if ctx.Err() != nil {
		return
	}
	alive := r.edge.alive()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.live.Running, r.live.Gate, r.live.Skipping = false, false, false
	if err != nil {
		r.live.Problem = err.Error()
		if !alive {
			r.edge.close()
			r.edge = nil
		}
		return
	}
	r.live.Problem = ""
	r.live.Activity = "已完成"
	os.Remove(taskPath())
	r.edge.close()
	r.edge = nil
}

func (r *Runner) browser() (*Edge, error) {
	if r.edge.alive() {
		return r.edge, nil
	}
	r.edge.close()
	r.activity("正在打开 Edge")
	e, err := openEdge(func(on bool) { r.set(func() { r.live.Gate = on }) }, r.stopping)
	if err != nil {
		return nil, err
	}
	r.edge = e
	return e, nil
}

// pause 在两次访问之间等待随机秒数，可以被“结束这一步”打断。
func (r *Runner) pause(label string) error {
	n := r.task.Pace.Min + mrand.IntN(r.task.Pace.Max-r.task.Pace.Min+1)
	for ; n > 0; n-- {
		if r.stopping() {
			return errStopped
		}
		r.activity(fmt.Sprintf("%s · 等待 %d 秒", label, n))
		time.Sleep(time.Second)
	}
	return nil
}

func (t *Task) queryCount(q string) int {
	n := 0
	for _, p := range t.Papers {
		if p.Query == q {
			n++
		}
	}
	return n
}

// collect 按“检索词 × 来源类别”分轮读取结果列表。每个检索词的所有类别共用相同篇数份额。
func (r *Runner) collect() error {
	e, err := r.browser()
	if err != nil {
		return err
	}
	t := r.task
	quota := (t.Plan.Limit + len(t.Plan.Queries) - 1) / len(t.Plan.Queries)
	seen := map[string]bool{}
	for _, p := range t.Papers {
		seen[p.ID] = true
	}
	levels := t.Plan.Levels
	if len(levels) == 0 {
		levels = []string{""}
	}
queries:
	for qi, q := range t.Plan.Queries {
		if len(t.Papers) >= t.Plan.Limit {
			break
		}
		for _, level := range levels {
			if t.queryCount(q) >= quota {
				break
			}
			id := q + "|" + level
			if slices.Contains(t.Finished, id) {
				continue
			}
			var note string
			for attempt := 0; ; attempt++ {
				note, err = r.collectQuery(e, q, level, qi, quota, seen)
				if !errors.Is(err, errRestart) || attempt >= 3 {
					break
				}
			}
			if errors.Is(err, errRestart) {
				err = errors.New("知网反复要求验证，请稍等几分钟再点重试")
			}
			if errors.Is(err, errStopped) {
				break queries
			}
			if err != nil {
				return err
			}
			r.mu.Lock()
			t.Finished = append(t.Finished, id)
			if note != "" {
				t.Notes = append(t.Notes, note)
			}
			full := len(t.Papers) >= t.Plan.Limit
			err = t.save()
			r.mu.Unlock()
			if err != nil {
				return err
			}
			if full {
				break queries
			}
		}
	}
	if len(t.Papers) == 0 {
		return errors.New("所有检索词都没有找到符合条件的文献。可以返回修改检索词或放宽条件")
	}
	return nil
}

func (r *Runner) collectQuery(e *Edge, q, level string, qi, quota int, seen map[string]bool) (string, error) {
	t := r.task
	label := fmt.Sprintf("检索词 %d/%d「%s」", qi+1, len(t.Plan.Queries), q)
	scope := fmt.Sprintf("「%s」", q)
	if level != "" {
		label += " · " + level
		scope += "在 " + level + " 下"
	}
	count := t.queryCount(q)
	if count >= quota {
		return "", nil
	}
	if len(t.Finished) > 0 || len(t.Papers) > 0 {
		if err := r.pause(label); err != nil {
			return "", err
		}
	}
	r.activity(label + " · 正在检索")
	found, err := e.search(q, level)
	if err != nil {
		return "", err
	}
	if !found {
		return scope + "没有结果", nil
	}
	for page := 1; ; page++ {
		r.activity(fmt.Sprintf("%s · 读取第 %d 页", label, page))
		items, err := e.read()
		if err != nil {
			return "", err
		}
		r.mu.Lock()
		for i := range items {
			p := items[i]
			if seen[p.ID] || !t.eligible(&p) || count >= quota || len(t.Papers) >= t.Plan.Limit {
				continue
			}
			seen[p.ID] = true
			p.Query, p.Level = q, level
			t.Papers = append(t.Papers, &p)
			count++
		}
		full := count >= quota || len(t.Papers) >= t.Plan.Limit
		err = t.save()
		r.mu.Unlock()
		if err != nil {
			return "", err
		}
		if full {
			return "", nil
		}
		if page >= pagesPerQuery {
			return fmt.Sprintf("%s翻到第 %d 页后停止，收录 %d 篇", scope, page, count), nil
		}
		if err := r.pause(label); err != nil {
			return "", err
		}
		r.activity(fmt.Sprintf("%s · 翻到第 %d 页", label, page+1))
		more, err := e.next()
		if err != nil {
			return "", err
		}
		if !more {
			return "", nil
		}
	}
}

// screen 每 8 篇一批交给 AI 打分，3 批同时进行。
func (r *Runner) screen(ctx context.Context) error {
	t := r.task
	var todo []*Paper
	r.mu.Lock()
	for _, p := range t.Papers {
		if p.Checked {
			continue
		}
		if strings.TrimSpace(p.Abstract) == "" {
			p.Checked, p.Reason = true, "没有摘要"
			continue
		}
		todo = append(todo, p)
	}
	r.mu.Unlock()
	var batches [][]*Paper
	for len(todo) > 0 {
		n := min(8, len(todo))
		batches = append(batches, todo[:n])
		todo = todo[n:]
	}
	r.activity("AI 正在筛选")
	jobs := make(chan []*Paper)
	var wg sync.WaitGroup
	var fatal error
	var once sync.Once
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	for range 3 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for b := range jobs {
				res, err := r.ai.screen(ctx, t.Plan.Need, t.Plan.Criteria, b)
				var ce configError
				if errors.As(err, &ce) {
					once.Do(func() { fatal = err; cancel() })
					return
				}
				if ctx.Err() != nil {
					return
				}
				r.mu.Lock()
				for i, p := range b {
					p.Checked = true
					if v, ok := res[i]; ok {
						p.Scored, p.Score, p.Reason = true, v.Score, v.Reason
					} else if err != nil {
						p.Reason = "AI 调用失败：" + err.Error()
					} else {
						p.Reason = "AI 没有给出这篇的结果"
					}
				}
				t.save()
				r.mu.Unlock()
			}
		}()
	}
	for _, b := range batches {
		if r.stopping() {
			break
		}
		select {
		case jobs <- b:
		case <-ctx.Done():
		}
		if ctx.Err() != nil {
			break
		}
	}
	close(jobs)
	wg.Wait()
	if fatal != nil {
		return fatal
	}
	return r.persist()
}

// enrich 为高分文献打开详情页补全摘要。
func (r *Runner) enrich() error {
	var todo []*Paper
	for _, p := range r.task.Papers {
		if p.Scored && p.Score >= enrichScore && !p.Full && !p.Tried && p.Link != "" {
			todo = append(todo, p)
		}
	}
	if len(todo) == 0 {
		return nil
	}
	e, err := r.browser()
	if err != nil {
		return err
	}
	for i, p := range todo {
		label := fmt.Sprintf("补全摘要 %d/%d", i+1, len(todo))
		if i > 0 {
			if err := r.pause(label); err != nil {
				return err
			}
		}
		r.activity(label + " · " + p.Title)
		text, err := e.abstract(p.Link)
		if err != nil {
			return err
		}
		r.mu.Lock()
		p.Tried = true
		if len([]rune(text)) > len([]rune(p.Abstract)) {
			p.Abstract, p.Full = text, true
		}
		err = r.task.save()
		r.mu.Unlock()
		if err != nil {
			return err
		}
	}
	return nil
}

// export 写结果文件。文件被 Excel 打开时会多等一会儿再报错。
func (r *Runner) export(collectedOnly bool) error {
	r.mu.Lock()
	t := *r.task
	t.Papers = slices.Clone(r.task.Papers)
	r.mu.Unlock()
	if err := os.MkdirAll(filepath.Dir(t.File), 0o755); err != nil {
		return fmt.Errorf("结果文件夹建不了：%v", err)
	}
	var err error
	for i := range 6 {
		if err = writeWorkbook(&t, collectedOnly); err == nil {
			return nil
		}
		if !locked(err) {
			return fmt.Errorf("结果文件写入失败：%v", err)
		}
		r.activity(fmt.Sprintf("结果文件正被其他程序打开，关掉后会自动写入（%d/6）", i+1))
		time.Sleep(3 * time.Second)
	}
	return errors.New("结果文件正被 Excel 等程序打开，请关掉它再点重试")
}

// ---- 给界面看的汇总 ----

type Brief struct {
	Title, Journal, Verdict, Reason, Link string
	Year, Score                           int
}

type Summary struct {
	Stage                       string
	Plan                        Plan
	Profile                     string
	File                        string
	Collected, Checked, ToCheck int
	Enriched, ToEnrich          int
	High, Mid, Low, Review      int
	Recent, Top                 []Brief
}

func brief(p *Paper) Brief {
	return Brief{p.Title, p.Journal, p.Verdict(), p.Reason, p.Link, p.Year(), p.Score}
}

func (t *Task) summary() Summary {
	s := Summary{Stage: t.Stage, Plan: t.Plan, Profile: t.Profile.Name + " · " + t.Profile.Model, File: t.File, Collected: len(t.Papers), ToCheck: len(t.Papers)}
	for _, p := range t.Papers {
		if p.Checked {
			s.Checked++
		}

		if p.Scored && p.Score >= enrichScore && (!p.Full || p.Tried) {
			s.ToEnrich++
			if p.Tried {
				s.Enriched++
			}
		}
		if p.Checked || t.Stage == stageExport || t.Stage == stageDone {
			switch p.Verdict() {
			case "高度相关":
				s.High++
			case "部分相关":
				s.Mid++
			case "低相关":
				s.Low++
			default:
				s.Review++
			}
		}
	}
	for i := len(t.Papers) - 1; i >= 0 && len(s.Recent) < 6; i-- {
		s.Recent = append(s.Recent, brief(t.Papers[i]))
	}
	ranked := rank(t.Papers)
	for _, p := range ranked {
		if !p.Scored || len(s.Top) >= 8 {
			break
		}
		s.Top = append(s.Top, brief(p))
	}
	return s
}

// rank 按分数从高到低排列，未打分的放最后，保持采集顺序。
func rank(ps []*Paper) []*Paper {
	out := slices.Clone(ps)
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Scored != out[j].Scored {
			return out[i].Scored
		}
		return out[i].Score > out[j].Score
	})
	return out
}
