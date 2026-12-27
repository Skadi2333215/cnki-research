package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os/exec"
	"time"

	"github.com/danieljoos/wincred"
)

const registrationKey = "chatgpt-registration"

func readRegistration() (planSession, error) {
	var r planSession
	c, err := wincred.GetGenericCredential(credTarget(registrationKey))
	if errors.Is(err, wincred.ErrElementNotFound) {
		return r, nil
	}
	if err != nil || json.Unmarshal(c.CredentialBlob, &r) != nil || r.Host == "" {
		return planSession{}, errors.New("无法读取 ChatGPT 注册信息，请检查 Windows 凭据管理器")
	}
	return r, nil
}

func saveRegistration(r registration) error {
	return saveSession(planSession{registration: r})
}

func saveSession(p planSession) error {
	b, err := json.Marshal(p)
	// Windows 单条凭据上限为 2560 字节。若访问令牌太长，重启后按需续期。
	if len(b) > 2560 {
		b, err = json.Marshal(p.registration)
	}
	if err != nil || storeSecret(registrationKey, string(b)) != nil {
		return errors.New("无法保存 ChatGPT 登录信息，请检查 Windows 凭据管理器")
	}
	return nil
}

func restorePlan() error {
	r, err := readRegistration()
	if err != nil {
		return err
	}
	if r.Refresh != "" && r.Subject != "" && r.Client != "" && r.Client != dynamicClient {
		session.set(r)
	}
	return nil
}

func loginPlan() error {
	r, err := readRegistration()
	if err != nil {
		return err
	}
	if r.Host == "" {
		var b [16]byte
		rand.Read(b[:])
		b[6] = b[6]&15 | 64
		b[8] = b[8]&63 | 128
		r.Host = fmt.Sprintf("urn:uuid:%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
		if err = saveRegistration(r.registration); err != nil {
			return err
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	s, err := authorize(ctx, &r.registration, func(u string) error { return exec.Command("rundll32.exe", "url.dll,FileProtocolHandler", u).Start() }, saveRegistration)
	if err != nil {
		return err
	}
	session.mu.Lock()
	defer session.mu.Unlock()
	if err := saveSession(s); err != nil {
		return err
	}
	session.set(s)
	return nil
}

// 退出后保留设备和账户的绑定，避免下次登录重复注册。
func logoutPlan(client *http.Client) error {
	session.mu.Lock()
	r := session.current.registration
	err := session.forget()
	session.mu.Unlock()
	if err != nil {
		return err
	}
	if r.Refresh != "" && !revokePlan(client, r) {
		return errors.New("本机已退出，未能确认远端注销。可在 ChatGPT 设置中撤销授权。")
	}
	return nil
}

func deleteRegistration() error {
	err := wincred.NewGenericCredential(credTarget(registrationKey)).Delete()
	if err != nil && !errors.Is(err, wincred.ErrElementNotFound) {
		return errors.New("未能删除本机登录凭据，请在 Windows 凭据管理器中清除 ChatGPT 注册信息")
	}
	return nil
}
