package main

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestBrowserCandidates(t *testing.T) {
	root := t.TempDir()
	for _, key := range []string{"ProgramFiles(x86)", "ProgramFiles", "LOCALAPPDATA"} {
		t.Setenv(key, root)
	}
	registered := func(exe string) []string { return []string{filepath.Join(root, exe)} }
	check := func(preferred string, want ...string) {
		t.Helper()
		var got []string
		for _, b := range browserCandidates(preferred, registered) {
			got = append(got, b.path)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("preferred %q: got %v, want %v", preferred, got, want)
		}
	}
	install := func(name string) string {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	check("")
	chrome := install("Google/Chrome/Application/chrome.exe")
	check(filepath.Join(root, "missing", "msedge.exe"), chrome)
	edge := install("msedge.exe")
	brave := install("brave.exe")
	check(install("firefox.exe"), edge, chrome, brave)
	check(chrome, chrome, edge, brave)
	custom := install("custom/BRAVE.EXE")
	check(custom, custom, edge, chrome)
}
