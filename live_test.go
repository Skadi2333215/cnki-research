package main

import (
	"os"
	"path/filepath"
	"testing"
)

// TestLiveCNKI 用真实知网和控制台里的默认 AI 配置跑一次小任务。设置 CNKI_LIVE=1 运行，可能需要手动完成验证。
func TestLiveCNKI(t *testing.T) {
	if os.Getenv("CNKI_LIVE") == "" {
		t.Skip("设置 CNKI_LIVE=1 运行真实知网测试")
	}
	c, err := loadConsole()
	if err != nil {
		t.Fatal(err)
	}
	p, ok := c.profile(c.Active)
	if !ok {
		t.Fatal("控制台没有默认 AI 配置")
	}
	dataDir = t.TempDir()
	task := &Task{ID: "live", Plan: Plan{Need: "数字劳动中的平台算法控制与劳动者主体性", Criteria: "关注平台算法对劳动过程的控制", Queries: []string{"数字劳动", "平台劳动 算法"}, Limit: 30, Start: 2020, Levels: []string{"CSSCI"}},
		Profile: p, Pace: Pace{3, 6}, File: filepath.Join(os.TempDir(), "知网实测.xlsx"), Stage: stageCollect}
	r := &Runner{}
	if err := r.begin(task, secret(p)); err != nil {
		t.Fatal(err)
	}
	defer r.shutdown()
	waitLive(t, r, func(l Live, tk *Task) bool {
		if l.Activity != "" {
			t.Log(l.Activity, l.Gate)
		}
		return !l.Running && (l.Problem != "" || tk.Stage == stageDone)
	})
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.live.Problem != "" {
		t.Fatal(r.live.Problem)
	}
	s := task.summary()
	t.Logf("收录 %d，高 %d 中 %d 低 %d 待审 %d，补全 %d/%d，说明 %v", s.Collected, s.High, s.Mid, s.Low, s.Review, s.Enriched, s.ToEnrich, task.Notes)
	for _, b := range s.Top {
		t.Log(b.Score, b.Title, b.Journal, b.Year, b.Reason)
	}
}
