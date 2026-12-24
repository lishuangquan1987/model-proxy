//go:build !js

package ui

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
)

// apiClient 是桌面 UI 访问本进程控制面 /api/* 的最小 HTTP 客户端。
// 访问令牌在每次请求时通过 token 读取当前配置：设置页改令牌后无需重建客户端，
// 同时避免把令牌复制进 UI 状态或日志。
type apiClient struct {
	baseURL string
	token   func() string
	http    *http.Client
}

func newAPIClient(baseURL string, token func() string) *apiClient {
	return &apiClient{
		baseURL: baseURL,
		token:   token,
		http:    &http.Client{Timeout: 10 * time.Second},
	}
}

// doJSON 发送一次 JSON 请求并把成功响应解码到 out；失败时返回控制面错误摘要。
func (c *apiClient) doJSON(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return fmt.Errorf("encode request: %w", err)
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, body)
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.token != nil {
		if key := c.token(); key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	// 控制面响应都很小；限制读取量，避免异常响应把 UI 状态撑爆。
	data, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return fmt.Errorf("read response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return apiResponseError(resp.StatusCode, data)
	}
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
	}
	return nil
}

// apiResponseError 提取统一错误体 {"error":{"code","message"}}；非 JSON 错误只保留状态码，
// 不把可能的 HTML 错误页整段显示到设置页。
func apiResponseError(status int, data []byte) error {
	var env struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(data, &env); err == nil && env.Error.Message != "" {
		if env.Error.Code != "" {
			return fmt.Errorf("%s: %s", env.Error.Code, env.Error.Message)
		}
		return fmt.Errorf("%s", env.Error.Message)
	}
	return fmt.Errorf("HTTP %d", status)
}
