package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func storedPlan(t *testing.T) planSession {
	t.Helper()
	isolate(t)
	t.Cleanup(func() { session.set(planSession{}); dropSecret(registrationKey) })
	p := planSession{registration{"test-host", "issued", "alice", "refresh-1"}, "old", time.Now().Add(10 * time.Second)}
	if err := saveSession(p); err != nil {
		t.Fatal(err)
	}
	if err := restorePlan(); err != nil {
		t.Fatal(err)
	}
	return p
}
func replyPlan(code int, body string) (*http.Response, error) {
	return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func TestPlanRestartAndRotate(t *testing.T) {
	if prefix := os.Getenv("CNKI_TEST_RESTART_PREFIX"); strings.HasPrefix(prefix, "CNKIResearch-Test-") {
		credPrefix = prefix
		if err := restorePlan(); err != nil {
			t.Fatal(err)
		}
		client := &http.Client{Transport: planTransport(func(*http.Request) (*http.Response, error) {
			t.Fatal("valid login should not contact token endpoint")
			return nil, nil
		})}
		if got, err := session.access(t.Context(), client, ""); got != "new" || err != nil || session.current.Refresh != "refresh-2" {
			t.Fatal("restart failed", err)
		}
		return
	}
	storedPlan(t)
	var calls atomic.Int32
	client := &http.Client{Transport: planTransport(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		if r.URL.String() != issuer+"/api/accounts/oauth/token" || r.Method != "POST" || r.FormValue("resource") != resource || r.FormValue("client_id") != "issued" || r.FormValue("grant_type") != "refresh_token" || r.FormValue("refresh_token") != "refresh-1" || r.Form.Has("scope") || r.Header.Get("Authorization") != "" {
			t.Error("unexpected refresh request")
		}
		return replyPlan(200, `{"access_token":"new","expires_in":3600,"refresh_token":"refresh-2"}`)
	})}
	var wg sync.WaitGroup
	for range 12 {
		wg.Go(func() {
			if got, err := session.access(t.Context(), client, ""); err != nil || got != "new" {
				t.Error("refresh failed", err)
			}
		})
	}
	wg.Wait()
	if calls.Load() != 1 {
		t.Fatal("duplicate renewals", calls.Load())
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestPlanRestartAndRotate$")
	cmd.Env = append(os.Environ(), "CNKI_TEST_RESTART_PREFIX="+credPrefix)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("restart: %v %s", err, out)
	}
}

func TestPlanRefreshRecovery(t *testing.T) {
	storedPlan(t)
	status, body := 503, "unavailable"
	client := &http.Client{Transport: planTransport(func(*http.Request) (*http.Response, error) { return replyPlan(status, body) })}
	var ce configError
	if _, err := session.access(t.Context(), client, ""); !errors.As(err, &ce) || !session.ready.Load() {
		t.Fatal("temporary failure must pause and retain session")
	}
	status, body = 200, `{"access_token":"new","expires_in":3600}`
	if got, err := session.access(t.Context(), client, ""); got != "new" || err != nil || session.current.Refresh != "refresh-1" {
		t.Fatal("retry failed", err)
	}
	status, body = 400, `{"error":{"code":"invalid_grant"}}`
	if _, err := session.access(t.Context(), client, "new"); !errors.As(err, &ce) || session.ready.Load() {
		t.Fatal("expired session accepted")
	}
	p, err := readRegistration()
	if err != nil || p.Refresh != "" || p.Token != "" || p.Subject != "alice" || p.Client != "issued" {
		t.Fatal("invalidated credentials retained")
	}
}

func TestPlanUnauthorizedAndLogout(t *testing.T) {
	p := storedPlan(t)
	p.Expires = time.Now().Add(time.Hour)
	session.set(p)
	var models, renewals, revocations int
	client := &http.Client{Transport: planTransport(func(r *http.Request) (*http.Response, error) {
		switch r.URL.String() {
		case resource + "/models":
			models++
			if models == 1 {
				return replyPlan(401, "")
			}
			if r.Header.Get("Authorization") != "Bearer new" {
				t.Error("stale access")
			}
			return replyPlan(200, `{"models":[{"slug":"test","visibility":"list"}]}`)
		case issuer + "/api/accounts/oauth/token":
			renewals++
			return replyPlan(200, `{"access_token":"new","refresh_token":"refresh-2","expires_in":3600}`)
		case issuer + "/api/accounts/oauth/revoke":
			revocations++
			if r.FormValue("token") != "refresh-2" || r.FormValue("client_id") != "issued" {
				t.Error("wrong token revoked")
			}
			return replyPlan(200, "")
		}
		t.Fatal("unexpected endpoint")
		return nil, nil
	})}
	if _, err := planModels(t.Context(), client); err != nil || models != 2 || renewals != 1 {
		t.Fatal("401 recovery", err)
	}
	if err := logoutPlan(client); err != nil || revocations != 1 {
		t.Fatal("logout", err)
	}
	if err := restorePlan(); err != nil || session.ready.Load() {
		t.Fatal("logout did not persist")
	}
	if _, err := session.access(context.Background(), client, ""); err == nil || renewals != 1 {
		t.Fatal("logged out session renewed")
	}
}

func TestPlanLongAccessAndCleanup(t *testing.T) {
	p := storedPlan(t)
	p.Token = strings.Repeat("x", 3000)
	if err := saveSession(p); err != nil {
		t.Fatal(err)
	}
	r, err := readRegistration()
	if err != nil || r.Refresh != p.Refresh || r.Token != "" {
		t.Fatal("long access token lost renewable login")
	}
	if err := clearCredentials(); err != nil {
		t.Fatal(err)
	}
	session.set(planSession{})
	if err := restorePlan(); err != nil || session.ready.Load() {
		t.Fatal("restored after cleanup")
	}
}
