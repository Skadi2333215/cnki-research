package main

import (
	"context"
	"errors"
	"github.com/coreos/go-oidc/v3/oidc"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

type planTransport func(*http.Request) (*http.Response, error)

func (f planTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func TestPlanIdentity(t *testing.T) {
	q := url.Values{"state": {"s"}, "code": {"abc"}, "client_id": {"issued"}}
	if _, e := callbackClient(q, "other", ""); e == nil {
		t.Fatal("state")
	}
	if _, e := callbackClient(q, "s", "another"); e == nil {
		t.Fatal("client")
	}
	if id, e := callbackClient(q, "s", ""); id != "issued" || e != nil {
		t.Fatal("registration")
	}
	q.Del("client_id")
	if _, e := callbackClient(q, "s", ""); e == nil {
		t.Fatal("missing client")
	}
	id := &oidc.IDToken{Subject: "alice", Nonce: "nonce"}
	if matchesIdentity(id, "wrong", "alice") || matchesIdentity(id, "nonce", "bob") || !matchesIdentity(id, "nonce", "alice") {
		t.Fatal("identity")
	}
}
func TestPlanNoLeak(t *testing.T) {
	for _, code := range []int{307, 401, 429} {
		calls := 0
		c := &http.Client{Transport: planTransport(func(r *http.Request) (*http.Response, error) {
			calls++
			if calls > 1 || r.URL.String() != resource+"/responses" || r.Header.Get("Authorization") != "Bearer dummy" || r.Header.Get("Cookie") != "" {
				t.Fatal("credential routing")
			}
			return &http.Response{StatusCode: code, Header: http.Header{"Location": {"https://example.invalid/"}}, Body: io.NopCloser(strings.NewReader("dummy"))}, nil
		})}
		_, err := planRequest(context.Background(), c, "dummy", struct{}{})
		var ce configError
		if calls != 1 || !errors.As(err, &ce) || strings.Contains(err.Error(), "dummy") {
			t.Fatal(err)
		}
	}
}
func TestPlanComplete(t *testing.T) {
	defer setSession(planSession{})
	setSession(planSession{"dummy", time.Now().Add(time.Hour)})
	const delta = `data: {"type":"response.output_text.delta","delta":"ok"}` + "\n\n"
	if _, err := readPlanStream(strings.NewReader(delta)); err == nil {
		t.Fatal("accepted partial output")
	}
	c := &http.Client{Transport: planTransport(func(r *http.Request) (*http.Response, error) {
		data, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(data), `"store":false`) || !strings.Contains(string(data), `"stream":true`) {
			t.Fatal("request flags")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(delta + `data: {"type":"response.completed"}`))}, nil
	})}
	s, e := planChat(context.Background(), c, "test", "sys", "user")
	if s != "ok" || e != nil {
		t.Fatal(s, e)
	}
	setSession(planSession{"dummy", time.Now()})
	if access() != "" {
		t.Fatal("expired")
	}
}

func TestPlanLoopback(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	open := func(raw string) error {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		q := u.Query()
		if u.Scheme != "https" || u.Host != "auth.openai.com" || q.Get("client_id") != dynamicClient || q.Get("code_challenge_method") != "S256" || q.Get("nonce") == "" || q.Get("state") == "" || !strings.HasPrefix(q.Get("redirect_uri"), "http://127.0.0.1:") {
			t.Fatal("bad authorization URL")
		}
		for _, state := range []string{"forged", q.Get("state")} {
			resp, err := http.Get(q.Get("redirect_uri") + "?error=access_denied&state=" + state)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if (state == "forged") != (resp.StatusCode == 400) {
				t.Fatal(resp.StatusCode)
			}
		}
		return nil
	}
	s, err := authorize(ctx, &registration{Host: "test"}, open, func(registration) error { t.Fatal("unexpected persistence"); return nil })
	if err == nil || s.token != "" || ctx.Err() != nil {
		t.Fatal("denied login")
	}
}
