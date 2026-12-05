package main

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"golang.org/x/mod/semver"
)

// Release builds set appVersion to the same value as the GitHub tag.
var appVersion = "v0.0.0-dev"

const (
	releaseURL    = "https://github.com/Skadi2333215/cnki-research/releases/"
	latestRelease = "https://api.github.com/repos/Skadi2333215/cnki-research/releases/latest"
)

var releaseHTTP = &http.Client{Timeout: 8 * time.Second}

type UpdateView struct {
	Current  string
	Latest   string
	Notes    string
	Message  string
	Checking bool
	download string
}

type updateChecker struct {
	mu     sync.Mutex
	result UpdateView
	lookup func() UpdateView
}

func (u *updateChecker) state() UpdateView {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.result
}

func (u *updateChecker) check() {
	u.mu.Lock()
	if u.result.Checking {
		u.mu.Unlock()
		return
	}
	u.result = UpdateView{Current: appVersion, Checking: true}
	u.mu.Unlock()
	go func() {
		result := u.lookup()
		u.mu.Lock()
		u.result = result
		u.mu.Unlock()
	}()
}

func (u *updateChecker) download() error {
	target := u.state().download
	if target == "" {
		return errors.New("请先检查是否有新版可以下载")
	}
	return openInBrowser(target)
}

func lookupUpdate(client *http.Client, endpoint, current, arch string) UpdateView {
	result := UpdateView{Current: current, Message: "检查更新失败，请稍后重试。"}
	res, err := client.Get(endpoint)
	if err != nil {
		return result
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return result
	}
	var release struct {
		Tag        string `json:"tag_name"`
		Body       string `json:"body"`
		Draft      bool   `json:"draft"`
		Prerelease bool   `json:"prerelease"`
		Assets     []struct {
			Name  string `json:"name"`
			State string `json:"state"`
			URL   string `json:"browser_download_url"`
		} `json:"assets"`
	}
	if json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&release) != nil ||
		release.Draft || release.Prerelease || !semver.IsValid(release.Tag) ||
		semver.Canonical(release.Tag) != release.Tag || semver.Prerelease(release.Tag) != "" {
		return result
	}
	switch semver.Compare(release.Tag, current) {
	case 0:
		result.Message = "当前已是最新版。"
		return result
	case -1:
		result.Message = "没有发现比当前版本更新的正式版。"
		return result
	}
	var name string
	switch arch {
	case "amd64":
		name = "CNKI.Research.exe"
	case "arm64":
		name = "CNKI.Research.ARM64.exe"
	default:
		result.Message = "新版暂未提供适合这台电脑的 Windows 下载包。"
		return result
	}
	target := releaseURL + "download/" + release.Tag + "/" + name
	for _, asset := range release.Assets {
		if asset.Name == name && asset.State == "uploaded" && asset.URL == target {
			notes := []rune(strings.TrimSpace(release.Body))
			return UpdateView{Current: current, Latest: release.Tag, Notes: string(notes[:min(len(notes), 4000)]), download: target}
		}
	}
	result.Message = "新版暂未提供适合这台电脑的 Windows 下载包。"
	return result
}
