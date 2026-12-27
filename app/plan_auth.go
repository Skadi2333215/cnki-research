package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

const (
	planBase      = "chatgpt://subscription"
	resource      = "https://api.openai.com/v1"
	issuer        = "https://auth.openai.com"
	dynamicClient = "dynamic_agent_client"
	planScope     = "chatgpt.tokens.use.direct"
)

type registration struct{ Host, Client, Subject string }
type planSession struct {
	token   string
	expires time.Time
}

var session struct {
	sync.Mutex
	planSession
}

func access() string {
	session.Lock()
	defer session.Unlock()
	if time.Until(session.expires) < 30*time.Second {
		return ""
	}
	return session.token
}
func setSession(s planSession) { session.Lock(); session.planSession = s; session.Unlock() }

func callbackClient(q url.Values, state, client string) (string, error) {
	if len(q["state"]) != 1 || len(q["code"]) != 1 || len(q["client_id"]) > 1 || q.Get("state") != state || q.Has("error") || q.Get("code") == "" {
		return "", errors.New("ChatGPT 授权已取消或回调无效")
	}
	id := q.Get("client_id")
	if id == "" {
		id = client
	}
	if id == "" || id == dynamicClient || client != "" && client != id {
		return "", errors.New("ChatGPT 注册标识无效")
	}
	return id, nil
}

func authorize(ctx context.Context, r *registration, open func(string) error, save func(registration) error) (planSession, error) {
	var empty planSession
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return empty, err
	}
	defer ln.Close()
	redirect := "http://" + ln.Addr().String() + "/auth/callback"
	state, nonce, verifier := rand.Text(), rand.Text(), oauth2.GenerateVerifier()
	result := make(chan url.Values, 1)
	srv := http.Server{ReadHeaderTimeout: 5 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		q := req.URL.Query()
		if req.Method != "GET" || req.Host != ln.Addr().String() || req.URL.Path != "/auth/callback" || q.Get("state") != state {
			http.Error(w, "Invalid callback", 400)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		fmt.Fprint(w, "请返回知网文献检索查看登录结果，可关闭此页面。")
		http.NewResponseController(w).Flush()
		select {
		case result <- q:
		default:
		}
	})}
	go srv.Serve(ln)
	defer srv.Close()
	params := url.Values{"client_id": {r.Client}, "ext_agent_host_id": {r.Host}, "response_type": {"code"}, "redirect_uri": {redirect}, "scope": {"openid profile email offline_access resource.invoke " + planScope}, "resource": {resource}, "state": {state}, "nonce": {nonce}, "code_challenge_method": {"S256"}, "code_challenge": {oauth2.S256ChallengeFromVerifier(verifier)}}
	if r.Client == "" {
		params.Set("client_id", dynamicClient)
		params.Set("agent_name_hint", "CNKI Research")
	}
	if open(issuer+"/api/accounts/authorize?"+params.Encode()) != nil {
		return empty, errors.New("无法打开默认浏览器")
	}
	var q url.Values
	select {
	case q = <-result:
	case <-ctx.Done():
		return empty, errors.New("ChatGPT 登录超时，请重试")
	}
	id, err := callbackClient(q, state, r.Client)
	if err != nil {
		return empty, err
	}
	r.Client = id
	if err = save(*r); err != nil {
		return empty, err
	}
	client := &http.Client{Timeout: 25 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	form := url.Values{"grant_type": {"authorization_code"}, "client_id": {id}, "code": {q.Get("code")}, "code_verifier": {verifier}, "redirect_uri": {redirect}, "resource": {resource}}
	req, _ := http.NewRequestWithContext(ctx, "POST", issuer+"/api/accounts/oauth/token", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := client.Do(req)
	if err != nil {
		return empty, errors.New("无法连接 OpenAI 授权服务")
	}
	defer res.Body.Close()
	var t struct {
		Access string `json:"access_token"`
		ID     string `json:"id_token"`
		TTL    int    `json:"expires_in"`
		Scope  string
	}
	if res.StatusCode != 200 || json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&t) != nil || t.Access == "" || t.TTL <= 30 {
		return empty, errors.New("未能获取 ChatGPT 授权，请重新登录")
	}
	if !slices.Contains(strings.Fields(t.Scope), planScope) {
		return empty, errors.New("未获得 ChatGPT 套餐使用权限，请检查账户资格和授权")
	}
	ctx = oidc.ClientContext(ctx, client)
	provider, err := oidc.NewProvider(ctx, issuer)
	if err != nil {
		return empty, errors.New("无法获取 OpenAI 身份验证信息")
	}
	identity, err := provider.VerifierContext(ctx, &oidc.Config{ClientID: id}).Verify(ctx, t.ID)
	if err != nil || !matchesIdentity(identity, nonce, r.Subject) {
		return empty, errors.New("ChatGPT 身份验证失败，请使用原账号")
	}
	r.Subject = identity.Subject
	if err = save(*r); err != nil {
		return empty, err
	}
	return planSession{t.Access, time.Now().Add(time.Duration(t.TTL) * time.Second)}, nil
}

func matchesIdentity(id *oidc.IDToken, nonce, subject string) bool {
	return id != nil && id.Nonce == nonce && id.Subject != "" && (subject == "" || subject == id.Subject)
}
