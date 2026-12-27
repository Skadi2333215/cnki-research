package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type planSession struct {
	registration
	Token   string
	Expires time.Time
}

// lockDesktop 已保证同一 Windows 用户只有一个进程。三批并发筛选
// 共享一次刷新，界面只读取 ready，不等待网络。
type planLogin struct {
	mu      sync.Mutex
	current planSession
	unsaved bool
	ready   atomic.Bool
}

var session planLogin

// 启动时或持有 mu 时调用。
func (s *planLogin) set(p planSession) {
	s.current = p
	s.unsaved = false
	s.ready.Store(p.Refresh != "")
}

func (s *planLogin) forget() error {
	r := s.current.registration
	s.set(planSession{})
	if r.Refresh == "" {
		return nil
	}
	r.Refresh = ""
	if err := saveRegistration(r); err != nil {
		// 若无法覆写，尝试删掉整条记录，避免重启恢复已退出的会话。
		return deleteRegistration()
	}
	return nil
}

func authPost(ctx context.Context, client *http.Client, path string, form url.Values) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, issuer+"/api/accounts/oauth/"+path, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	c := &http.Client{Transport: client.Transport, Timeout: 12 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return c.Do(req)
}

func revoked(body []byte) bool {
	var e struct {
		Error json.RawMessage
		Code  string
	}
	if json.Unmarshal(body, &e) != nil {
		return false
	}
	var code string
	if json.Unmarshal(e.Error, &code) != nil {
		var nested struct{ Code string }
		json.Unmarshal(e.Error, &nested)
		code = nested.Code
	}
	if code == "" {
		code = e.Code
	}
	switch code {
	case "invalid_grant", "invalid_refresh_token", "token_expired", "refresh_token_expired", "refresh_token_invalidated", "refresh_token_reused":
		return true
	}
	return false
}

func (s *planLogin) access(ctx context.Context, client *http.Client, rejected string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	p := s.current
	if p.Refresh == "" {
		return "", configError{"请在控制台重新登录 ChatGPT"}
	}
	if s.unsaved {
		if err := saveSession(p); err != nil {
			return "", configError{err.Error()}
		}
		s.unsaved = false
	}
	if p.Token != "" && p.Token != rejected && time.Until(p.Expires) > time.Minute {
		return p.Token, nil
	}
	// 请求一旦发出就必须收好轮换后的凭据，即使用户中途暂停筛选。
	res, err := authPost(context.WithoutCancel(ctx), client, "token", url.Values{
		"grant_type": {"refresh_token"}, "client_id": {p.Client}, "refresh_token": {p.Refresh}, "resource": {resource},
	})
	retry := configError{"ChatGPT 自动续期暂时失败，请检查网络后重试"}
	if err != nil {
		return "", retry
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return "", retry
	}
	var t tokenReply
	if res.StatusCode != 200 {
		if (res.StatusCode == 400 || res.StatusCode == 401) && revoked(body) {
			if err := s.forget(); err != nil {
				return "", configError{err.Error()}
			}
			return "", configError{"ChatGPT 授权已失效，请在控制台重新登录"}
		}
		return "", retry
	}
	if json.Unmarshal(body, &t) != nil || t.Access == "" || t.TTL <= 30 {
		return "", retry
	}
	if t.Scope != "" && !slices.Contains(strings.Fields(t.Scope), planScope) {
		if err := s.forget(); err != nil {
			return "", configError{err.Error()}
		}
		return "", configError{"ChatGPT 套餐授权已取消，请重新登录"}
	}
	if t.Refresh != "" {
		p.Refresh = t.Refresh
	}
	p.Token = t.Access
	p.Expires = time.Now().Add(time.Duration(t.TTL) * time.Second)
	s.set(p)
	if err := saveSession(p); err != nil {
		s.unsaved = true
		return "", configError{err.Error()}
	}
	return p.Token, nil
}

func revokePlan(client *http.Client, r registration) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	for attempt := 0; attempt < 2; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return false
			case <-time.After(350 * time.Millisecond):
			}
		}
		res, err := authPost(ctx, client, "revoke", url.Values{"token": {r.Refresh}, "token_type_hint": {"refresh_token"}, "client_id": {r.Client}})
		if err != nil {
			continue
		}
		res.Body.Close()
		if res.StatusCode < 500 {
			return res.StatusCode == 200
		}
	}
	return false
}
