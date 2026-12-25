package main

import (
	"os"
	"path/filepath"
	"strings"
)

type browserSpec struct{ name, exe, folder string }

var browsers = []browserSpec{
	{"Edge", "msedge.exe", "Microsoft/Edge/Application"},
	{"Chrome", "chrome.exe", "Google/Chrome/Application"},
	{"Brave", "brave.exe", "BraveSoftware/Brave-Browser/Application"},
}

type installation struct {
	browserSpec
	path string
}

func (b browserSpec) installed(path string) bool {
	if !filepath.IsAbs(path) || !strings.EqualFold(filepath.Base(path), b.exe) {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

func browserCandidates(preferred string, registered func(string) []string) []installation {
	var found []installation
	for _, b := range browsers {
		if b.installed(preferred) {
			found = append(found, installation{b, preferred})
			break
		}
	}
	for _, b := range browsers {
		if len(found) > 0 && found[0].exe == b.exe {
			continue
		}
		paths := registered(b.exe)
		for _, key := range []string{"ProgramFiles(x86)", "ProgramFiles", "LOCALAPPDATA"} {
			paths = append(paths, filepath.Join(os.Getenv(key), b.folder, b.exe))
		}
		for _, path := range paths {
			if b.installed(path) {
				found = append(found, installation{b, path})
				break
			}
		}
	}
	return found
}
