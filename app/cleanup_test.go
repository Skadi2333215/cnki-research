package main

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/danieljoos/wincred"
	"golang.org/x/sys/windows/registry"
)

func TestClearLocalData(t *testing.T) {
	isolate(t)
	legacyKey = `Software\` + filepath.Base(filepath.Clean(credPrefix))
	k, _, err := registry.CreateKey(registry.CURRENT_USER, legacyKey, registry.SET_VALUE)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { registry.DeleteKey(registry.CURRENT_USER, legacyKey) })
	for _, name := range []string{"settingsGo", "model", "folder", "catalog"} {
		if err := k.SetStringValue(name, "test"); err != nil {
			k.Close()
			t.Fatal(err)
		}
	}
	k.Close()

	for _, id := range []string{"legacy", "orphan"} {
		if err := storeSecret(id, "test-only"); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { dropSecret(id) })
	}
	unrelated := wincred.NewGenericCredential("OtherApp/" + token())
	unrelated.CredentialBlob = []byte("test-only")
	if err := unrelated.Write(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { unrelated.Delete() })

	cache := filepath.Join(t.TempDir(), "本机缓存 CNKIResearch")
	remove := []string{
		consolePath(), consolePath() + ".tmp", taskPath(), taskPath() + ".tmp", filepath.Join(dataDir, "error.log"),
		filepath.Join(cache, "WebView2", "cache"), filepath.Join(cache, "Edge", "Default", "Cache", "data"),
	}
	keep := []string{
		filepath.Join(dataDir, "已导出.xlsx"),
		filepath.Join(cache, "Edge", "结果", "工作簿.XLSX"),
		filepath.Join(cache, "其他目录", "example.txt"),
	}
	for _, path := range append(append([]string{}, remove...), keep...) {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	for range 2 {
		if err := clearLocalData(cache); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range remove {
		if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("still present: %s (%v)", path, err)
		}
	}
	for _, path := range keep {
		if content, err := os.ReadFile(path); err != nil || string(content) != "keep" {
			t.Fatalf("file changed: %s (%v)", path, err)
		}
	}
	if key, err := registry.OpenKey(registry.CURRENT_USER, legacyKey, registry.QUERY_VALUE); !errors.Is(err, registry.ErrNotExist) {
		if err == nil {
			key.Close()
		}
		t.Fatalf("legacy registry key still present: %v", err)
	}
	if creds, err := wincred.FilteredList(credPrefix + "*"); err != nil || len(creds) != 0 {
		t.Fatalf("app credentials remain: %d (%v)", len(creds), err)
	}
	if _, err := wincred.GetGenericCredential(unrelated.TargetName); err != nil {
		t.Fatalf("unrelated credential was removed: %v", err)
	}
}
