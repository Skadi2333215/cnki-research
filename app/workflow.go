package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
)

// taskStage identifies the next piece of work in the saved task.
type taskStage string

const (
	stageCollect taskStage = "collect"
	stagePreview taskStage = "preview"
	stageScreen  taskStage = "screen"
	stageEnrich  taskStage = "enrich"
	stageExport  taskStage = "export"
	stageDone    taskStage = "done"
)

type taskNode struct {
	run  func(*Runner, context.Context) error
	next taskStage
	skip taskStage
}

// A confirmed plan enters at collect. Completion and "use existing results"
// follow different edges. Pausing and retrying keep the current node.
var taskGraph = map[taskStage]taskNode{
	stageCollect: {run: (*Runner).collect, next: stagePreview, skip: stageScreen},
	stagePreview: {
		run:  func(r *Runner, ctx context.Context) error { return r.export(ctx, true) },
		next: stageScreen,
		skip: stageScreen,
	},
	stageScreen: {run: (*Runner).screen, next: stageEnrich, skip: stageEnrich},
	stageEnrich: {run: (*Runner).enrich, next: stageExport, skip: stageExport},
	stageExport: {
		run:  func(r *Runner, ctx context.Context) error { return r.export(ctx, false) },
		next: stageDone,
	},
}

// Live describes pauses and progress while the task stays on its saved node.
type Live struct {
	Running  bool
	Activity string
	Gate     bool
	Problem  string
	Skipping bool
}

type Runner struct {
	mu     sync.Mutex
	task   *Task
	live   Live
	ai     *AI
	window *Browser
	cancel context.CancelFunc
}

func (r *Runner) set(f func())      { r.mu.Lock(); defer r.mu.Unlock(); f() }
func (r *Runner) activity(s string) { r.set(func() { r.live.Activity = s }) }

func (r *Runner) stopping() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.live.Skipping
}

func (r *Runner) verification(waiting bool) {
	r.set(func() { r.live.Gate = waiting })
}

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
	if err := t.save(); err != nil {
		return fmt.Errorf("任务记录写不进去：%w", err)
	}
	r.task, r.ai = t, newAI(t.Profile, key)
	return r.startLocked()
}

func (r *Runner) startLocked() error {
	if r.task == nil || r.task.Stage == stageDone {
		return errors.New("没有进行中的任务")
	}
	if r.live.Running {
		return nil
	}
	if _, ok := taskGraph[r.task.Stage]; !ok {
		return fmt.Errorf("无法识别任务阶段：%q", r.task.Stage)
	}
	if r.ai == nil {
		r.ai = newAI(r.task.Profile, secret(r.task.Profile))
	}
	ctx, cancel := context.WithCancel(context.Background())
	r.cancel = cancel
	r.live = Live{Running: true, Activity: "准备中"}
	go r.run(ctx)
	return nil
}

func (r *Runner) retry() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.startLocked()
}

func (r *Runner) skipStage(expected taskStage) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.task == nil || r.task.Stage == stageDone {
		return errors.New("没有进行中的任务")
	}
	if expected != "" && r.task.Stage != expected {
		return errors.New("任务已进入下一步，请查看当前进度")
	}
	next := taskGraph[r.task.Stage].skip
	if next == "" {
		return errors.New("当前步骤需要完成后才能交付，请点重试")
	}
	if r.task.Stage == stageCollect && len(r.task.Papers) == 0 {
		return errors.New("还没有采到文献，无法继续")
	}
	if r.live.Running {
		r.live.Skipping = true
		return nil
	}
	if err := r.advanceLocked(next); err != nil {
		return err
	}
	return r.startLocked()
}

func (r *Runner) advanceLocked(next taskStage) error {
	checkpoint := *r.task
	checkpoint.Stage = next
	if err := checkpoint.save(); err != nil {
		return fmt.Errorf("任务记录写不进去：%w", err)
	}
	r.task.Stage = next
	r.live.Gate, r.live.Skipping = false, false
	return nil
}

func (r *Runner) discard() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.live.Running {
		return errors.New("请先等任务停下")
	}
	if err := os.Remove(taskPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("无法删除任务记录：%w", err)
	}
	r.task, r.ai = nil, nil
	r.live = Live{}
	r.window.close()
	r.window = nil
	return nil
}

func (r *Runner) shutdown() {
	r.mu.Lock()
	if r.cancel != nil {
		r.cancel()
	}
	browser := r.window
	r.window = nil
	r.mu.Unlock()
	browser.close()
}

func (r *Runner) run(ctx context.Context) {
	err := r.execute(ctx)
	// Release the browser before making retry available, even if the browser still
	// responds to scripts while its page is stuck.
	r.mu.Lock()
	browser := r.window
	r.window = nil
	r.mu.Unlock()
	browser.close()

	r.mu.Lock()
	defer r.mu.Unlock()
	canceled := ctx.Err() != nil
	r.cancel()
	r.cancel = nil
	r.live.Running, r.live.Gate, r.live.Skipping = false, false, false
	if canceled {
		return
	}
	if err != nil {
		r.live.Problem = err.Error()
		return
	}
	r.live.Activity = "已完成"
	os.Remove(taskPath())
}

func (r *Runner) execute(ctx context.Context) (err error) {
	defer func() {
		if v := recover(); v != nil {
			logCrash(v)
			err = fmt.Errorf("程序内部出错（%v），可以从任务记录重试", v)
		}
	}()
	for r.task.Stage != stageDone {
		if err := ctx.Err(); err != nil {
			return err
		}
		node := taskGraph[r.task.Stage]
		err := node.run(r, ctx)
		if err := r.completeNode(ctx, node, err); err != nil {
			return err
		}
	}
	return nil
}

func (r *Runner) completeNode(ctx context.Context, node taskNode, err error) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if canceled := ctx.Err(); canceled != nil {
		return canceled
	}
	if err != nil && !(r.live.Skipping && errors.Is(err, errStopped)) {
		return err
	}
	next := node.next
	if r.live.Skipping {
		next = node.skip
	}
	return r.advanceLocked(next)
}
