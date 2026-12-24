package workbuddy

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"time"

	"github.com/lishuangquan/model-proxy/internal/discovery"
)

// Kind 是 WorkBuddy 的发现类别与 Provider 标识。
var Kind = discovery.Kind{ID: "workbuddy", Name: "WorkBuddy", Description: "WorkBuddy 国内版桌面端"}

// Detector 只读探测本机 WorkBuddy 凭据，不启动 Electron、不发网络请求。
type Detector struct{}

// Kind 返回 WorkBuddy 的发现类别。
func (Detector) Kind() discovery.Kind { return Kind }

// Detect 返回国内版候选及凭据状态；自动探测不到凭据不算错误，显式路径无效则返回配置错误。
func (Detector) Detect(ctx context.Context) ([]discovery.Candidate, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	path, err := pickAuthFileWithOverride("")
	if err != nil {
		if errors.Is(err, errAuthFileAutoNotFound) {
			return nil, nil
		}
		return nil, err
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, nil
	}
	var doc map[string]any
	if err := json.Unmarshal(b, &doc); err != nil {
		return nil, nil
	}
	authObj, _ := authSections(doc)
	accessValue := authObj["accessToken"]
	refreshValue := authObj["refreshToken"]

	var state discovery.AuthState
	if fieldIsEncrypted(accessValue) || fieldIsEncrypted(refreshValue) {
		state = discovery.AuthUnknown
	} else {
		access, _ := accessValue.(string)
		refresh, _ := refreshValue.(string)
		expired := time.Now().UnixMilli() >= normMillis(authObj["expiresAt"])
		if refresh != "" || (access != "" && !expired) {
			state = discovery.AuthReady
		} else {
			state = discovery.AuthNeedsLogin
		}
	}

	return []discovery.Candidate{{
		Kind:  Kind.ID,
		ID:    "cn",
		Label: "WorkBuddy（国内版）",
		Auth:  state,
		Paths: []string{path},
	}}, nil
}
