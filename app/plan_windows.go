package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"time"

	"github.com/danieljoos/wincred"
)

func loginPlan() error {
	const key = "chatgpt-registration"
	save := func(r registration) error { b, _ := json.Marshal(r); return storeSecret(key, string(b)) }
	var r registration
	c, err := wincred.GetGenericCredential(credTarget(key))
	if errors.Is(err, wincred.ErrElementNotFound) {
		var b [16]byte
		rand.Read(b[:])
		b[6] = b[6]&15 | 64
		b[8] = b[8]&63 | 128
		r.Host = fmt.Sprintf("urn:uuid:%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
		if err = save(r); err != nil {
			return err
		}
	} else if err != nil || json.Unmarshal(c.CredentialBlob, &r) != nil || r.Host == "" {
		return errors.New("无法读取 ChatGPT 注册信息")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	s, err := authorize(ctx, &r, func(u string) error { return exec.Command("rundll32.exe", "url.dll,FileProtocolHandler", u).Start() }, save)
	if err == nil {
		setSession(s)
	}
	return err
}
