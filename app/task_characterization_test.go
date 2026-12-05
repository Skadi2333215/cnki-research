package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xuri/excelize/v2"
)

func TestResearchWorkflowFromRequestToWorkbook(t *testing.T) {
	edgeTest(t)
	isolate(t)
	site, gates := fakeCNKI(t)
	previousSearchURL := searchURL
	searchURL = site.URL + "/search?kw="
	t.Cleanup(func() { searchURL = previousSearchURL })
	var fail atomic.Bool
	model := fakeAI(t, &fail)
	useTestAITransport(t, model)

	app := newApp()
	defer app.runner.shutdown()
	call := func(app *App, action string, in Input) any {
		t.Helper()
		out, err := app.handle(action, in)
		if err != nil {
			t.Fatalf("%s: %v", action, err)
		}
		return out
	}
	view := call(app, "profile-save", Input{Profile: Profile{Name: "测试服务", Base: model.URL, Model: "m1"}, Key: "test-key"}).(ConsoleView)
	t.Cleanup(func() { dropSecret(view.Active) })
	folder := t.TempDir()
	call(app, "general", Input{Folder: folder, Pace: Pace{Min: 1, Max: 1}, Defaults: Defaults{Span: 5, Limit: 16, Levels: []string{"CSSCI"}}})

	const need = "平台算法如何改变劳动过程"
	call(app, "plan", Input{Need: need, ID: view.Active})
	var draft Planning
	for deadline := time.Now().Add(8 * time.Second); time.Now().Before(deadline); {
		draft = app.state().Planning
		if !draft.Busy {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if draft.Busy || draft.Error != "" || len(draft.Queries) != 2 || draft.Criteria != "关注平台劳动" {
		t.Fatalf("未生成预期的检索草稿：%+v", draft)
	}
	if app.state().Task != nil || gates.Load() != 0 || loadTask() != nil {
		t.Fatal("只生成草稿时不应开始采集")
	}

	fail.Store(true)
	plan := Plan{
		Need: need, Criteria: draft.Criteria, Queries: []string{"验证词", draft.Queries[1]},
		Start: 2018, End: 2024, Limit: 16, Levels: []string{"CSSCI"},
	}
	call(app, "start", Input{Plan: plan, ID: view.Active})
	var sawGate bool
	for deadline := time.Now().Add(35 * time.Second); time.Now().Before(deadline); {
		state := app.state()
		sawGate = sawGate || state.Live.Gate
		if !state.Live.Running {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	paused := app.state()
	if !sawGate || gates.Load() != 1 || paused.Live.Gate {
		t.Fatalf("验证等待应出现一次并在通过后消失：等待 %v，访问次数 %d", sawGate, gates.Load())
	}
	if paused.Live.Running || !strings.Contains(paused.Live.Problem, "密钥") ||
		paused.Task == nil || paused.Task.Stage != stageScreen || paused.Task.Collected != 16 {
		t.Fatalf("采集后应在筛选阶段暂停：%+v", paused)
	}
	partial, err := excelize.OpenFile(paused.Task.File)
	if err != nil {
		t.Fatal(err)
	}
	sheets := strings.Join(partial.GetSheetList(), ",")
	partial.Close()
	if sheets != "采集结果,检索说明" {
		t.Fatalf("采集结束应交付采集表：%s", sheets)
	}

	app.runner.shutdown()
	reopened := newApp()
	defer reopened.runner.shutdown()
	saved := reopened.state()
	if saved.Task == nil || saved.Task.File != paused.Task.File || saved.Task.Stage != stageScreen {
		t.Fatalf("重启应从同一任务的筛选阶段继续：%+v", saved)
	}
	fail.Store(false)
	call(reopened, "resume", Input{})
	waitLive(t, &reopened.runner, func(l Live, _ *Task) bool { return !l.Running })
	done := reopened.state()
	if done.Live.Problem != "" || done.Task == nil || done.Task.Stage != stageDone || done.Task.File != paused.Task.File ||
		done.Task.Checked != 16 || done.Task.High == 0 || done.Task.Enriched == 0 || done.Task.Review == 0 {
		t.Fatalf("应继续筛选、补全高分摘要并完成任务：%+v", done)
	}
	result, err := excelize.OpenFile(done.Task.File)
	if err != nil {
		t.Fatal(err)
	}
	defer result.Close()
	if sheets := strings.Join(result.GetSheetList(), ","); sheets != "最终筛选结果,采集结果,检索说明" {
		t.Fatalf("最终工作簿缺少工作表：%s", sheets)
	}
	rows, err := result.GetRows("采集结果")
	if err != nil || len(rows) != 17 {
		t.Fatalf("最终采集表应保留全部 16 篇：%d 行，%v", len(rows), err)
	}
	for _, row := range rows[1:] {
		if len(row) < 9 || row[8] != "CSSCI" || row[4] < "2018" || row[4] >= "2025" {
			t.Fatalf("文献未遵循用户确认的来源和年份：%v", row)
		}
	}
	call(reopened, "discard", Input{})
	if reopened.state().Task != nil || loadTask() != nil {
		t.Fatal("结束后应清除当前任务")
	}
	if _, err := os.Stat(done.Task.File); err != nil {
		t.Fatal("结束后应保留交付文件", err)
	}
}

func TestFinishWithCollectedPapers(t *testing.T) {
	isolate(t)
	task := &Task{
		Stage: stageCollect,
		Plan:  Plan{Need: "研究数字劳动", Queries: []string{"数字劳动"}, Limit: 100},
		File:  filepath.Join(t.TempDir(), "结果.xlsx"),
		Papers: []*Paper{
			{ID: "p1", Title: "平台劳动研究", Abstract: "摘要", Full: true},
			{ID: "p2", Title: "另一篇平台劳动研究"},
		},
	}
	if err := task.save(); err != nil {
		t.Fatal(err)
	}
	app := &App{runner: Runner{
		task: task,
		ai:   testAI(fakeAI(t, nil)),
		live: Live{Problem: "知网的 Edge 窗口被关掉了"},
	}}
	if _, err := app.handle("skip", Input{}); err != nil {
		t.Fatal(err)
	}
	waitLive(t, &app.runner, func(l Live, _ *Task) bool { return !l.Running })

	if app.runner.live.Problem != "" || task.Stage != stageDone || len(task.Papers) != 2 {
		t.Fatalf("应使用两篇已有文献完成任务，当前阶段 %s，篇数 %d，错误 %q",
			task.Stage, len(task.Papers), app.runner.live.Problem)
	}
	workbook, err := excelize.OpenFile(task.File)
	if err != nil {
		t.Fatal(err)
	}
	defer workbook.Close()
	rows, err := workbook.GetRows("最终筛选结果")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 || len(rows[1]) < 4 || len(rows[2]) < 4 ||
		rows[1][0] != "90" || rows[1][3] != "平台劳动研究" ||
		rows[2][1] != "待人工审核" || rows[2][3] != "另一篇平台劳动研究" {
		t.Fatalf("表格应包含已打分和待审的已有文献，实际为 %v", rows)
	}
}

func TestFinishWithCollectedPapersRequiresResults(t *testing.T) {
	isolate(t)
	task := &Task{Stage: stageCollect, File: filepath.Join(t.TempDir(), "结果.xlsx")}
	if err := task.save(); err != nil {
		t.Fatal(err)
	}
	app := &App{runner: Runner{task: task, live: Live{Problem: "采集失败"}}}
	if _, err := app.handle("skip", Input{}); err == nil {
		t.Fatal("尚未采到文献时应拒绝继续")
	}
	saved := loadTask()
	if app.runner.live.Running || task.Stage != stageCollect || saved == nil || saved.Stage != stageCollect {
		t.Fatal("拒绝继续后应保留当前采集断点")
	}
	if _, err := os.Stat(task.File); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("不应生成工作簿，文件状态为 %v", err)
	}
}

func TestFinishWithCollectedPapersAfterRestart(t *testing.T) {
	isolate(t)
	model := fakeAI(t, nil)
	useTestAITransport(t, model)
	profile := Profile{ID: "research", Base: model.URL, Model: "m1"}
	if err := storeSecret(profile.ID, "test-key"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { dropSecret(profile.ID) })
	task := &Task{
		Stage:   stageCollect,
		Profile: profile,
		Plan:    Plan{Need: "研究数字劳动", Queries: []string{"数字劳动"}, Limit: 100},
		File:    filepath.Join(t.TempDir(), "结果.xlsx"),
		Papers:  []*Paper{{ID: "p1", Title: "平台劳动研究", Abstract: "摘要", Full: true}},
	}
	if err := task.save(); err != nil {
		t.Fatal(err)
	}
	reopened := newApp()
	if _, err := reopened.handle("skip", Input{Stage: stageCollect}); err != nil {
		t.Fatal(err)
	}
	waitLive(t, &reopened.runner, func(l Live, _ *Task) bool { return !l.Running })
	done := reopened.state()
	if done.Live.Problem != "" || done.Task == nil || done.Task.Stage != stageDone || done.Task.High != 1 {
		t.Fatalf("重启后应按 B 处理已采集的文献：%+v", done)
	}
}

func TestResumeAtExportAfterWriteFailure(t *testing.T) {
	for _, stage := range []taskStage{stagePreview, stageExport} {
		t.Run(string(stage), func(t *testing.T) { testResumeAfterWriteFailure(t, stage) })
	}
}

func testResumeAfterWriteFailure(t *testing.T, stage taskStage) {
	t.Helper()
	isolate(t)
	folder := filepath.Join(t.TempDir(), "结果目录")
	// 同名文件阻止程序创建导出目录，排除浏览器和模型服务的影响。
	if err := os.WriteFile(folder, []byte("占用目录名称"), 0o600); err != nil {
		t.Fatal(err)
	}
	task := &Task{
		Stage: stage,
		File:  filepath.Join(folder, "结果.xlsx"),
		Papers: []*Paper{
			{ID: "p1", Title: "已筛选的论文", Checked: true, Scored: true, Score: 86},
		},
	}
	if err := task.save(); err != nil {
		t.Fatal(err)
	}
	app := newApp()
	if _, err := app.handle("resume", Input{}); err != nil {
		t.Fatal(err)
	}
	waitLive(t, &app.runner, func(l Live, _ *Task) bool { return !l.Running })
	if problem := app.runner.live.Problem; !strings.Contains(problem, "结果文件夹建不了") {
		t.Fatalf("应因导出目录暂停，实际问题为 %q", problem)
	}
	saved := loadTask()
	if saved == nil || saved.Stage != stage || len(saved.Papers) != 1 || saved.Papers[0].Score != 86 {
		t.Fatalf("导出失败后应保留断点和已筛选结果，实际为 %+v", saved)
	}
	if err := os.Remove(folder); err != nil {
		t.Fatal(err)
	}

	reopened := newApp()
	if _, err := reopened.handle("resume", Input{}); err != nil {
		t.Fatal(err)
	}
	waitLive(t, &reopened.runner, func(l Live, _ *Task) bool { return !l.Running })
	if reopened.runner.live.Problem != "" || reopened.runner.task.Stage != stageDone {
		t.Fatalf("应从导出阶段完成任务，当前阶段 %s，错误 %q",
			reopened.runner.task.Stage, reopened.runner.live.Problem)
	}
	workbook, err := excelize.OpenFile(task.File)
	if err != nil {
		t.Fatal(err)
	}
	defer workbook.Close()
	score, err := workbook.GetCellValue("最终筛选结果", "A2")
	if err != nil || score != "86" {
		t.Fatalf("应导出已保存的分数 86，实际为 %q，错误 %v", score, err)
	}
}
