package main

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"

	"github.com/lishuangquan/model-proxy/internal/server"
)

// randomAccessTokenReader 可在测试中替换，避免为随机性测试引入额外的生成分支。
var randomAccessTokenReader io.Reader = rand.Reader

func generateAccessToken(random io.Reader) (string, error) {
	if random == nil {
		return "", errors.New("generate access token: nil randomness")
	}
	b := make([]byte, 32)
	if _, err := io.ReadFull(random, b); err != nil {
		return "", fmt.Errorf("generate access token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// initialAccessToken 处理全新配置首次进入非回环监听的令牌生成规则。
// 已有配置的非回环空令牌仍由原启动校验拒绝，不在这里悄悄生成。
func initialAccessToken(fresh bool, listenHost, currentKey string) (string, error) {
	if server.IsLoopback(listenHost) || currentKey != "" {
		return "", nil
	}
	if !fresh {
		return "", errors.New("non-loopback host requires server.apiKey")
	}
	return generateAccessToken(randomAccessTokenReader)
}
