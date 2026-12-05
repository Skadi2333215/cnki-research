package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestLookupUpdate(t *testing.T) {
	const tag = "v0.10.0"
	const x64 = "CNKI.Research.exe"
	const arm64 = "CNKI.Research.ARM64.exe"
	base := releaseURL + "download/" + tag + "/"
	for _, tc := range []struct {
		name, current, arch, asset, url, message string
	}{
		{"new version", "v0.9.0", "amd64", x64, base + x64, ""},
		{"arm download", "v0.9.0", "arm64", arm64, base + arm64, ""},
		{"upgrade from trial", "v0.10.0-dev", "amd64", x64, base + x64, ""},
		{"same version", tag, "amd64", x64, base + x64, "当前已是最新版。"},
		{"no downgrade", "v0.11.0", "amd64", x64, base + x64, "没有发现比当前版本更新的正式版。"},
		{"wrong architecture", "v0.9.0", "arm64", x64, base + x64, "新版暂未提供适合这台电脑的 Windows 下载包。"},
		{"unexpected URL", "v0.9.0", "amd64", x64, "https://example.invalid/" + x64, "新版暂未提供适合这台电脑的 Windows 下载包。"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				json.NewEncoder(w).Encode(map[string]any{
					"tag_name": tag,
					"body":     "更新说明",
					"assets": []map[string]string{
						{"name": tc.asset, "state": "uploaded", "browser_download_url": tc.url},
					},
				})
			}))
			defer server.Close()
			got := lookupUpdate(server.Client(), server.URL, tc.current, tc.arch)
			if tc.message == "" {
				if got.Latest != tag || got.Notes != "更新说明" || got.download != tc.url {
					t.Fatalf("未识别新版：%+v", got)
				}
			} else if got.Latest != "" || got.download != "" || got.Message != tc.message {
				t.Fatalf("更新结果不符：%+v", got)
			}
		})
	}
}
