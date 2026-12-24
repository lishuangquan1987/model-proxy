package discovery

import "context"

// Kind 是被发现的 Provider 类别。
type Kind struct {
	ID          string
	Name        string
	Description string
}

// AuthState 是发现的候选 Provider 的登录状态。
type AuthState string

const (
	AuthReady      AuthState = "ready"
	AuthNeedsLogin AuthState = "needs_login"
	AuthUnknown    AuthState = "unknown"
)

// Candidate 是发现流程返回的候选 Provider。
type Candidate struct {
	Kind    string
	ID      string
	Label   string
	Version string
	Auth    AuthState
	Hint    string
	Paths   []string
}

// Detector 发现某一类 Provider 的候选实例。
type Detector interface {
	Kind() Kind
	Detect(ctx context.Context) ([]Candidate, error)
}
