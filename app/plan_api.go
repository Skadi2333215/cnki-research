package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

var unauthorized = configError{"ChatGPT 未接受当前授权，请重新登录"}

func signedPlanRequest(ctx context.Context, client *http.Client, body any) (io.ReadCloser, error) {
	token, err := session.access(ctx, client, "")
	if err != nil {
		return nil, err
	}
	res, err := planRequest(ctx, client, token, body)
	if !errors.Is(err, unauthorized) {
		return res, err
	}
	token, err = session.access(ctx, client, token)
	if err != nil {
		return nil, err
	}
	return planRequest(ctx, client, token, body)
}

func planRequest(ctx context.Context, client *http.Client, token string, body any) (io.ReadCloser, error) {
	if token == "" {
		return nil, configError{"请在控制台重新登录 ChatGPT"}
	}
	method, path := "GET", "/models"
	var data []byte
	if body != nil {
		method, path = "POST", "/responses"
		var err error
		data, err = json.Marshal(body)
		if err != nil {
			return nil, err
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, resource+path, bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	safe := *client
	safe.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	res, err := safe.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("无法连接 OpenAI")
	}
	if res.StatusCode == 200 {
		return res.Body, nil
	}
	res.Body.Close()
	switch res.StatusCode {
	case 401:
		return nil, unauthorized
	case 403:
		return nil, configError{"请重新登录 ChatGPT 并检查套餐授权"}
	case 402, 429:
		return nil, configError{"ChatGPT 额度不足或已限流，请检查用量并稍后继续"}
	}
	return nil, configError{fmt.Sprintf("ChatGPT 请求失败（HTTP %d）", res.StatusCode)}
}

func planModels(ctx context.Context, client *http.Client) ([]string, error) {
	body, err := signedPlanRequest(ctx, client, nil)
	if err != nil {
		return nil, err
	}
	defer body.Close()
	var catalog struct {
		Models []struct{ Slug, Visibility string }
	}
	if json.NewDecoder(io.LimitReader(body, 4<<20)).Decode(&catalog) != nil {
		return nil, errors.New("无法解析 ChatGPT 模型列表")
	}
	var models []string
	for _, m := range catalog.Models {
		if m.Visibility == "list" && m.Slug != "" {
			models = append(models, m.Slug)
		}
	}
	if len(models) == 0 {
		return nil, errors.New("当前账号没有可用模型")
	}
	return models, nil
}

func planChat(ctx context.Context, client *http.Client, model, system, user string) (string, error) {
	body, err := signedPlanRequest(ctx, client, map[string]any{
		"model": model, "store": false, "stream": true, "instructions": system,
		"input": []map[string]string{{"role": "user", "content": user}},
	})
	if err != nil {
		return "", err
	}
	defer body.Close()
	return readPlanStream(body)
}

func readPlanStream(r io.Reader) (string, error) {
	scanner := bufio.NewScanner(io.LimitReader(r, 16<<20))
	scanner.Buffer(nil, 8<<20)
	var output strings.Builder
	for scanner.Scan() {
		data, ok := strings.CutPrefix(scanner.Text(), "data:")
		if !ok {
			continue
		}
		var event struct{ Type, Delta string }
		if json.Unmarshal([]byte(data), &event) != nil {
			break
		}
		switch event.Type {
		case "response.output_text.delta":
			output.WriteString(event.Delta)
		case "response.completed":
			if output.Len() == 0 {
				return "", errors.New("ChatGPT 回复为空")
			}
			return output.String(), nil
		case "response.failed", "response.incomplete", "error":
			return "", configError{"ChatGPT 未完成请求，请检查账户用量和模型"}
		}
	}
	return "", errors.New("ChatGPT 回复中断，未收到完成事件")
}
