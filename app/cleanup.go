package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/danieljoos/wincred"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// Copies of the EXE share the current user's settings and browser data.
func lockDesktop() (func(), error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, fmt.Errorf("无法识别当前 Windows 用户：%w", err)
	}
	name := windows.StringToUTF16Ptr(`Global\CNKIResearch-` + user.User.Sid.String())
	handle, err := windows.CreateMutex(nil, false, name)
	if errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		windows.CloseHandle(handle)
		return nil, errors.New("知网文献检索已打开或正在清理数据，请稍后再试")
	}
	if err != nil {
		return nil, fmt.Errorf("无法锁定本机数据：%w", err)
	}
	return func() { windows.CloseHandle(handle) }, nil
}

func (a *App) requestCleanup() error {
	if a.closeForCleanup == nil {
		return errors.New("当前窗口无法清理本机数据")
	}
	a.mu.Lock()
	planning := a.plan.Busy
	a.mu.Unlock()
	a.runner.mu.Lock()
	running := a.runner.live.Running
	a.runner.mu.Unlock()
	if planning || running {
		return errors.New("请等当前操作结束后再清除本机数据")
	}
	a.cleanupPending.Store(true)
	a.closeForCleanup()
	return nil
}

func clearLocalData(cache string) error {
	return errors.Join(clearCredentials(), clearLegacySettings(), clearSettingsFiles(), clearBrowserCaches(cache))
}

func clearCredentials() error {
	// Enumerate the app's namespace, including credentials left by deleted profiles.
	creds, err := wincred.FilteredList(credPrefix + "*")
	if err != nil {
		return fmt.Errorf("无法读取已保存的 API Key：%w", err)
	}
	var failures error
	for _, cred := range creds {
		if err := wincred.NewGenericCredential(cred.TargetName).Delete(); err != nil && !errors.Is(err, wincred.ErrElementNotFound) {
			failures = errors.Join(failures, fmt.Errorf("无法删除已保存的 API Key：%w", err))
		}
	}
	return failures
}

func clearLegacySettings() error {
	key, err := registry.OpenKey(registry.CURRENT_USER, legacyKey, registry.QUERY_VALUE|registry.SET_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("无法打开旧版注册表设置：%w", err)
	}
	var failures error
	for _, name := range []string{"settingsGo", "model", "folder", "catalog"} {
		if err := key.DeleteValue(name); err != nil && !errors.Is(err, registry.ErrNotExist) {
			failures = errors.Join(failures, err)
		}
	}
	info, statErr := key.Stat()
	key.Close()
	if statErr == nil && info.ValueCount == 0 && info.SubKeyCount == 0 {
		if err := registry.DeleteKey(registry.CURRENT_USER, legacyKey); err != nil && !errors.Is(err, registry.ErrNotExist) {
			failures = errors.Join(failures, err)
		}
	}
	if err := errors.Join(failures, statErr); err != nil {
		return fmt.Errorf("无法清除旧版注册表设置：%w", err)
	}
	return nil
}

func clearSettingsFiles() error {
	if err := checkDataDir(dataDir); err != nil {
		return err
	}
	var failures error
	for _, path := range []string{consolePath(), consolePath() + ".tmp", taskPath(), taskPath() + ".tmp", filepath.Join(dataDir, "error.log")} {
		failures = errors.Join(failures, removeIfPresent(path))
	}
	return errors.Join(failures, removeEmptyDir(dataDir))
}

func clearBrowserCaches(cache string) error {
	if err := checkDataDir(cache); err != nil {
		return err
	}
	// Browser processes can briefly keep their profile files open after closing.
	var err error
	for attempt := 0; attempt < 20; attempt++ {
		if attempt > 0 {
			time.Sleep(250 * time.Millisecond)
		}
		err = clearCacheDir(filepath.Join(cache, "WebView2"))
		for _, b := range browsers {
			err = errors.Join(err, clearCacheDir(filepath.Join(cache, b.name)))
		}
		if err == nil {
			return removeEmptyDir(cache)
		}
	}
	return fmt.Errorf("无法清除浏览器缓存：%w", err)
}

// The results folder is user-configurable, so preserve workbooks even inside a cache.
// Lstat and ReadDir avoid traversing links or junctions in these directories.
func clearCacheDir(path string) error {
	if err := checkDataDir(path); err != nil {
		return err
	}
	entries, err := os.ReadDir(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var failures error
	for _, entry := range entries {
		child := filepath.Join(path, entry.Name())
		if entry.IsDir() {
			failures = errors.Join(failures, clearCacheDir(child))
		} else if entry.Type().IsRegular() && !strings.EqualFold(filepath.Ext(entry.Name()), ".xlsx") {
			failures = errors.Join(failures, removeIfPresent(child))
		}
	}
	return errors.Join(failures, removeEmptyDir(path))
}

func checkDataDir(path string) error {
	if !filepath.IsAbs(path) {
		return fmt.Errorf("无法确定完整的本机数据路径：%q", path)
	}
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("本机数据路径不是普通文件夹：%q", path)
	}
	return nil
}

func removeIfPresent(path string) error {
	err := os.Remove(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

func removeEmptyDir(path string) error {
	err := removeIfPresent(path)
	if errors.Is(err, windows.ERROR_DIR_NOT_EMPTY) {
		return nil
	}
	return err
}
