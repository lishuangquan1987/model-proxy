// Package localagent shares the model-call lifecycle for providers backed by another local agent's
// explicit model configuration. Source packages own config loading; this package owns status,
// catalogue, upstream dispatch and error mapping.
package localagent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/lishuangquan/model-proxy/internal/core"
	anthropicwire "github.com/lishuangquan/model-proxy/internal/wire/anthropic"
	openaiwire "github.com/lishuangquan/model-proxy/internal/wire/openai"
	responseswire "github.com/lishuangquan/model-proxy/internal/wire/responses"
)

// Protocol 是上游模型端点的协议类型。
type Protocol string

const (
	// ProtocolOpenAIChat 是 OpenAI Chat Completions 兼容协议。
	ProtocolOpenAIChat Protocol = "openai-completions"
	// ProtocolAnthropic 是 Anthropic Messages 协议。
	ProtocolAnthropic Protocol = "anthropic-messages"
	// ProtocolResponses 是 OpenAI Responses 协议。
	ProtocolResponses Protocol = "responses"
)

// AuthMode 是显式 API 凭据发送到端点的鉴权方式。
type AuthMode string

const (
	// AuthBearer 把凭据放在 Authorization: Bearer 头。
	AuthBearer AuthMode = "bearer"
	// AuthXAPIKey 把凭据放在 x-api-key 头。
	AuthXAPIKey AuthMode = "x-api-key"
)

// Endpoint 是成功读取的本地配置所指向的上游端点。APIKey 只保存在内存，不写入日志或状态。
type Endpoint struct {
	Protocol Protocol
	BaseURL  string
	APIKey   string
	Auth     AuthMode
}

// Route 把一个对外模型 ID 映射到服务它的上游端点与线上使用的模型 ID。
type Route struct {
	Endpoint      Endpoint
	UpstreamModel string
}

// Snapshot 是一次完整配置读取的结果；Models、Routes 与 Details 在提交后不可变。
type Snapshot struct {
	Models   []core.Model
	Endpoint Endpoint
	// Routes 按对外模型 ID 提供路由；非空时优先于单端点 Endpoint。
	Routes  map[string]Route
	Account string
	Details []core.Detail
}

// secrets 返回快照中出现的全部凭据值，供状态与错误文本统一脱敏。
func (s *Snapshot) secrets() []string {
	var out []string
	add := func(key string) {
		if key == "" {
			return
		}
		for _, existing := range out {
			if existing == key {
				return
			}
		}
		out = append(out, key)
	}
	add(s.Endpoint.APIKey)
	ids := make([]string, 0, len(s.Routes))
	for id := range s.Routes {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		add(s.Routes[id].Endpoint.APIKey)
	}
	return out
}

// routeFor 返回对外模型 ID 对应的端点与上游模型 ID；没有多站点路由表时沿用单端点。
func (s *Snapshot) routeFor(modelID string) (Endpoint, string, error) {
	if len(s.Routes) == 0 {
		// 单端点配置同样只能调用本地目录中声明的模型，不能把任意模型名转发给上游。
		for _, model := range s.Models {
			if model.ID == modelID {
				return s.Endpoint, modelID, nil
			}
		}
		return Endpoint{}, "", &core.Error{Code: core.CodeNotFound, Message: fmt.Sprintf("model not found in local configuration: %s", modelID)}
	}
	route, ok := s.Routes[modelID]
	if !ok {
		return Endpoint{}, "", &core.Error{Code: core.CodeNotFound, Message: fmt.Sprintf("model not found in local configuration: %s", modelID)}
	}
	return route.Endpoint, route.UpstreamModel, nil
}

// Source 读取和管理一个本地应用的模型配置，并负责解释其状态错误。
type Source interface {
	Load(context.Context) (Snapshot, error)
	ConfigFields() []core.ConfigField
	GetConfig() json.RawMessage
	SetConfig(context.Context, json.RawMessage) error
}

// LoadError 把本地配置的缺失、损坏或不支持映射为 Provider 状态和稳定错误码。
type LoadError struct {
	State   core.State
	Code    core.ErrorCode
	Message string
	Details []core.Detail
	Cause   error
}

// Error 返回可展示给状态的脱敏消息；用于 state 的 Detail 不包含凭据。
func (e *LoadError) Error() string { return e.Message }

// Unwrap 暴露底层原因供 errors.Is / errors.As 检查。
func (e *LoadError) Unwrap() error { return e.Cause }

// LoadErrorf 构造默认错误码由状态决定的本地配置错误。
func LoadErrorf(state core.State, format string, args ...any) error {
	code := core.CodeUpstreamUnavailable
	switch state {
	case core.StateNeedsLogin:
		code = core.CodeNeedsLogin
	case core.StateDegraded, core.StateUnavailable:
		code = core.CodeUpstreamUnavailable
	}
	return &LoadError{State: state, Code: code, Message: fmt.Sprintf(format, args...)}
}

const (
	maxStatusMessageBytes = 300
	maxUpstreamBodyBytes  = 16 << 10
)

var (
	bearerPattern        = regexp.MustCompile(`(?i)\bBearer\s+[A-Za-z0-9._~+/=\-]+`)
	apiKeyHeaderPattern  = regexp.MustCompile(`(?i)(x[-_]api[-_]key\s*[:=]\s*)("[^"]*"|'[^']*'|[^\s,;]+)`)
	querySecretPattern   = regexp.MustCompile(`(?i)([?&][^=\s&"']+=)[^&\s#"']+`)
	skTokenPattern       = regexp.MustCompile(`(?i)\bsk-[A-Za-z0-9._-]+`)
	jsonSecretPattern    = regexp.MustCompile(`(?i)("(?:x-api-key|api[_-]?key|api[_-]?secret|access[_-]?token|refresh[_-]?token|id[_-]?token|auth[_-]?token|session[_-]?token|client[_-]?secret|private[_-]?key|secret[_-]?key|token|secret|password|authorization)"\s*:\s*")([^"]*)(")`)
	authorizationPattern = regexp.MustCompile(`(?i)(\b(?:proxy-)?authorization\s*[:=]\s*)(?:"[^"]*"|'[^']*'|[^\r\n]+)`)
	plainSecretPattern   = regexp.MustCompile(`(?i)(\b(?:access[_-]?token|refresh[_-]?token|id[_-]?token|auth[_-]?token|session[_-]?token|api[_-]?key|api[_-]?secret|client[_-]?secret|private[_-]?key|secret[_-]?key|token|secret|password)\b\s*[:=]\s*)("[^"]*"|'[^']*'|[^\s&"',;}\]]+)`)
	urlUserInfoPattern   = regexp.MustCompile(`(?i)(https?://)[^/\s@]+@`)
)

// Provider 实现一个由本地配置驱动的 core.Provider。
type Provider struct {
	meta   core.Meta
	client *http.Client
	source Source

	reloadMu sync.Mutex
	mu       sync.RWMutex
	snapshot *Snapshot
	state    core.State
	message  string
	account  string
	details  []core.Detail
	closed   bool
}

// New 构造本地配置 provider；Source 的配置读取由调用方负责隔离到本机文件。
func New(meta core.Meta, client *http.Client, source Source) *Provider {
	if client == nil {
		client = http.DefaultClient
	}
	return &Provider{
		meta: meta, client: client, source: source,
		state: core.StateUnavailable, message: "尚未读取本地配置",
	}
}

// Meta 返回 provider 的静态标识。
func (p *Provider) Meta() core.Meta { return p.meta }

// Status 只读内存中的最近加载结果，不读盘也不联网。
func (p *Provider) Status(ctx context.Context) core.Status {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return core.Status{
		State: p.state, Account: p.account, Message: p.message,
		Details: append([]core.Detail(nil), p.details...),
	}
}

// Warm 重新读取本地配置；失败时会留下可供 Status 展示的安全错误。
func (p *Provider) Warm(ctx context.Context) error {
	_, err := p.reload(ctx)
	return err
}

// Refresh 重新读取本地配置；它不请求上游模型目录。
func (p *Provider) Refresh(ctx context.Context) error { return p.Warm(ctx) }

// Models 读取最新本地配置并返回真实可调用的模型目录。
func (p *Provider) Models(ctx context.Context) (core.Catalog, error) {
	snap, err := p.reload(ctx)
	if err != nil {
		return core.Catalog{}, err
	}
	return core.Catalog{Models: cloneModels(snap.Models), Source: core.SourceLive, FetchedAt: time.Now().UTC()}, nil
}

// Diagnose 返回最近一次成功加载的诊断明细和当前错误；不含凭据。
func (p *Provider) Diagnose(ctx context.Context) []core.Detail {
	st := p.Status(ctx)
	out := st.Details
	if st.State != core.StateReady && st.Message != "" {
		out = append(out, core.Detail{Label: "最近错误", Value: st.Message})
	}
	return out
}

// ConfigFields 返回可覆盖本地配置位置的字段。
func (p *Provider) ConfigFields() []core.ConfigField { return p.source.ConfigFields() }

// GetConfig 返回当前 provider 配置值；其中不含上游 token。
func (p *Provider) GetConfig() json.RawMessage { return p.source.GetConfig() }

// SetConfig 更新配置位置后立即重新读取本地配置；错误通过返回值和 Status 同时可见。
func (p *Provider) SetConfig(ctx context.Context, raw json.RawMessage) error {
	p.mu.RLock()
	closed := p.closed
	p.mu.RUnlock()
	if closed {
		return &core.Error{Code: core.CodeProviderDisabled, Message: "provider closed"}
	}
	if err := p.source.SetConfig(ctx, raw); err != nil {
		return err
	}
	_, err := p.reload(ctx)
	return err
}

// Close 释放最近一次快照中的内存凭据；无后台资源需要停止。
func (p *Provider) Close() error {
	p.mu.Lock()
	p.closed = true
	p.snapshot = nil
	p.state = core.StateUnavailable
	p.message = "provider closed"
	p.account = ""
	p.details = nil
	p.mu.Unlock()
	return nil
}

func (p *Provider) reload(ctx context.Context) (*Snapshot, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	p.reloadMu.Lock()
	defer p.reloadMu.Unlock()
	p.mu.RLock()
	closed := p.closed
	p.mu.RUnlock()
	if closed {
		return nil, &core.Error{Code: core.CodeProviderDisabled, Message: "provider closed"}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	snap, err := p.source.Load(ctx)
	snapSecrets := snap.secrets()
	if err != nil {
		// A canceled caller must not turn an otherwise healthy status into degraded.
		if ctx.Err() != nil {
			return nil, err
		}
		return nil, p.recordLoadError(err, snap.Details, snapSecrets...)
	}
	if err := validateSnapshot(snap); err != nil {
		message := sanitizeKeys(err.Error(), append(p.currentSecrets(), snapSecrets...)...)
		p.recordFailure(core.StateDegraded, message, snap.Details, snapSecrets...)
		return nil, &core.Error{Code: core.CodeUnsupported, Message: message, Cause: err}
	}
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil, &core.Error{Code: core.CodeProviderDisabled, Message: "provider closed"}
	}
	copySnap := snap
	copySnap.Models = cloneModels(snap.Models)
	cleanDetails := sanitizeDetails(snap.Details, snapSecrets...)
	copySnap.Details = cleanDetails
	p.snapshot = &copySnap
	p.state = core.StateReady
	p.message = ""
	p.account = sanitizeText(snap.Account, snapSecrets...)
	p.details = append([]core.Detail(nil), cleanDetails...)
	p.mu.Unlock()
	return &copySnap, nil
}

func (p *Provider) recordLoadError(err error, fallbackDetails []core.Detail, newSecrets ...string) error {
	state := core.StateDegraded
	message := err.Error()
	details := fallbackDetails
	var le *LoadError
	if errors.As(err, &le) {
		if le.State != "" {
			state = le.State
		}
		if le.Message != "" {
			message = le.Message
		}
		if le.Details != nil {
			details = le.Details
		}
	}
	message = sanitizeKeys(message, append(p.currentSecrets(), newSecrets...)...)
	p.recordFailure(state, message, details, newSecrets...)
	code := core.CodeUpstreamUnavailable
	if le != nil && le.Code != "" {
		code = le.Code
	} else {
		switch state {
		case core.StateNeedsLogin:
			code = core.CodeNeedsLogin
		case core.StateDegraded, core.StateUnavailable:
			code = core.CodeUpstreamUnavailable
		}
	}
	cause := err
	if le != nil && le.Cause != nil {
		cause = le.Cause
	}
	return &core.Error{Code: code, Message: message, Cause: cause}
}

func (p *Provider) recordFailure(state core.State, message string, details []core.Detail, newSecrets ...string) {
	if state == "" {
		state = core.StateDegraded
	}
	if state != core.StateNeedsLogin && state != core.StateDegraded && state != core.StateUnavailable {
		state = core.StateDegraded
	}
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	secrets := append([]string(nil), newSecrets...)
	if p.snapshot != nil {
		secrets = append(secrets, p.snapshot.secrets()...)
	}
	message = sanitizeKeys(message, secrets...)
	p.snapshot = nil
	p.state = state
	p.message = truncateText(message)
	p.account = ""
	p.details = append([]core.Detail(nil), sanitizeDetails(details, secrets...)...)
	p.mu.Unlock()
}

func (p *Provider) currentSecrets() []string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if p.snapshot == nil {
		return nil
	}
	return p.snapshot.secrets()
}

func validateEndpoint(endpoint Endpoint) error {
	switch endpoint.Protocol {
	case ProtocolOpenAIChat, ProtocolAnthropic, ProtocolResponses:
	default:
		return fmt.Errorf("unsupported upstream protocol %q", endpoint.Protocol)
	}
	if strings.TrimSpace(endpoint.BaseURL) == "" {
		return errors.New("upstream base URL is empty")
	}
	if _, err := upstreamURL(endpoint.Protocol, endpoint.BaseURL); err != nil {
		return err
	}
	return nil
}

func validateModelIDs(models []core.Model) error {
	seen := make(map[string]bool, len(models))
	for _, m := range models {
		if strings.TrimSpace(m.ID) == "" {
			return errors.New("local configuration contains a model with an empty id")
		}
		if seen[m.ID] {
			return fmt.Errorf("local configuration contains duplicate model %q", m.ID)
		}
		seen[m.ID] = true
	}
	return nil
}

func validateSnapshot(snap Snapshot) error {
	if len(snap.Models) == 0 {
		return errors.New("local configuration has no chat models")
	}
	if len(snap.Routes) == 0 {
		if err := validateEndpoint(snap.Endpoint); err != nil {
			return err
		}
		return validateModelIDs(snap.Models)
	}
	if err := validateModelIDs(snap.Models); err != nil {
		return err
	}
	seen := make(map[string]bool, len(snap.Models))
	for _, m := range snap.Models {
		seen[m.ID] = true
		route, ok := snap.Routes[m.ID]
		if !ok {
			return fmt.Errorf("local configuration has no route for model %q", m.ID)
		}
		if strings.TrimSpace(route.UpstreamModel) == "" {
			return fmt.Errorf("local configuration has an empty upstream model for %q", m.ID)
		}
		if err := validateEndpoint(route.Endpoint); err != nil {
			return fmt.Errorf("model %q: %w", m.ID, err)
		}
	}
	if len(snap.Routes) != len(seen) {
		return errors.New("local configuration has routes for unknown models")
	}
	return nil
}

// Chat 调用快照所指向的本地配置上游，并把 SSE 解码成统一流式事件。
func (p *Provider) Chat(ctx context.Context, req core.ChatRequest, emit core.EventSink) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if emit == nil {
		emit = func(core.StreamEvent) error { return nil }
	}
	p.mu.RLock()
	snap := p.snapshot
	p.mu.RUnlock()
	if snap == nil {
		var err error
		snap, err = p.reload(ctx)
		if err != nil {
			return err
		}
	}
	endpoint, upstreamModel, err := snap.routeFor(req.Model)
	if err != nil {
		return err
	}
	req.Model = upstreamModel
	target, err := upstreamURL(endpoint.Protocol, endpoint.BaseURL)
	if err != nil {
		return &core.Error{Code: core.CodeInvalidRequest, Message: err.Error(), Cause: err}
	}
	var body []byte
	var decode func(*bufio.Reader, func(core.StreamEvent) error) error
	switch endpoint.Protocol {
	case ProtocolOpenAIChat:
		body, err = openaiwire.EncodeChatRequest(req)
		decode = openaiwire.DecodeSSE
	case ProtocolAnthropic:
		body, err = anthropicwire.EncodeChatRequest(req)
		decode = anthropicwire.DecodeSSE
	case ProtocolResponses:
		body, err = responseswire.EncodeChatRequest(req)
		decode = responseswire.DecodeSSE
	default:
		err = fmt.Errorf("unsupported upstream protocol %q", endpoint.Protocol)
	}
	if err != nil {
		if _, ok := err.(*core.Error); ok {
			return err
		}
		return &core.Error{Code: core.CodeInvalidRequest, Message: err.Error(), Cause: err}
	}

	request, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return &core.Error{Code: core.CodeInvalidRequest, Message: "build upstream request", Cause: err}
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "text/event-stream")
	setAuthHeader(request, endpoint)
	if endpoint.Protocol == ProtocolAnthropic {
		request.Header.Set("anthropic-version", "2023-06-01")
	}
	response, err := p.client.Do(request)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return upstreamRequestError(endpoint, err, snap.secrets()...)
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return upstreamHTTPError(endpoint, response, snap.secrets()...)
	}
	mediaType, _, mediaErr := mime.ParseMediaType(response.Header.Get("Content-Type"))
	if mediaErr != nil || !strings.EqualFold(mediaType, "text/event-stream") {
		return &core.Error{
			Code:    core.CodeUpstreamUnavailable,
			Message: sanitizeText(fmt.Sprintf("%s upstream returned Content-Type %q instead of text/event-stream", endpoint.Protocol, response.Header.Get("Content-Type")), snap.secrets()...),
		}
	}
	var emitErr error
	sink := func(e core.StreamEvent) error {
		err := emit(e)
		if err != nil && emitErr == nil {
			emitErr = err
		}
		return err
	}
	if err := decode(bufio.NewReader(response.Body), sink); err != nil {
		if emitErr != nil {
			return emitErr
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return normalizeDecodeError(err, endpoint, snap.secrets()...)
	}
	if emitErr != nil {
		return emitErr
	}
	return nil
}

func normalizeDecodeError(err error, endpoint Endpoint, secrets ...string) error {
	var ce *core.Error
	if errors.As(err, &ce) {
		clean := *ce
		clean.Message = sanitizeText(ce.Message, secrets...)
		clean.Cause = ce
		return &clean
	}
	return &core.Error{
		Code:    core.CodeUpstreamUnavailable,
		Message: sanitizeText(string(endpoint.Protocol)+" upstream stream failed: "+err.Error(), secrets...),
		Cause:   err,
	}
}

func upstreamRequestError(endpoint Endpoint, err error, secrets ...string) error {
	root := err
	for root != nil {
		var urlErr *url.Error
		if !errors.As(root, &urlErr) || urlErr.Err == nil {
			break
		}
		// net/http errors embed the full request URL, which may contain query secrets.
		root = urlErr.Err
	}
	message := err.Error()
	if root != nil {
		message = root.Error()
	}
	return &core.Error{
		Code:    core.CodeUpstreamUnavailable,
		Message: sanitizeText(string(endpoint.Protocol)+" upstream request failed: "+message, secrets...),
		Cause:   err,
	}
}

func setAuthHeader(request *http.Request, endpoint Endpoint) {
	if endpoint.APIKey == "" {
		return
	}
	if endpoint.Auth == AuthXAPIKey {
		request.Header.Set("x-api-key", endpoint.APIKey)
		return
	}
	request.Header.Set("Authorization", "Bearer "+endpoint.APIKey)
}

func upstreamURL(protocol Protocol, base string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(base))
	if err != nil {
		return "", fmt.Errorf("invalid upstream base URL: %w", err)
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", errors.New("upstream base URL must be an absolute http(s) URL")
	}
	// 凭据只能放 APIKey 字段；URL 内嵌 userinfo 会被 Go 自动编码为 Basic 并可能出现在
	// 配置/日志里，按各协议驱动一致的 fail-closed 原则拒绝。
	if u.User != nil {
		return "", errors.New("upstream base URL must not contain user info")
	}
	path := strings.TrimRight(u.Path, "/")
	switch protocol {
	case ProtocolOpenAIChat:
		// OpenAI-compatible SDKs append /chat/completions to the configured base URL as given.
		u.Path = path + "/chat/completions"
	case ProtocolAnthropic:
		if strings.HasSuffix(path, "/v1") {
			u.Path = path + "/messages"
		} else {
			u.Path = path + "/v1/messages"
		}
	case ProtocolResponses:
		u.Path = path + "/responses"
	default:
		return "", fmt.Errorf("unsupported upstream protocol %q", protocol)
	}
	return u.String(), nil
}

func upstreamHTTPError(endpoint Endpoint, response *http.Response, secrets ...string) error {
	data, _ := io.ReadAll(io.LimitReader(response.Body, maxUpstreamBodyBytes))
	message := extractErrorMessage(data)
	if message == "" {
		message = http.StatusText(response.StatusCode)
	}
	message = sanitizeText(message, secrets...)
	return &core.Error{
		Code:    httpStatusErrorCode(response.StatusCode),
		Message: fmt.Sprintf("%s upstream returned HTTP %d: %s", endpoint.Protocol, response.StatusCode, message),
	}
}

func extractErrorMessage(data []byte) string {
	var envelope struct {
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
		Message string `json:"message"`
	}
	if json.Unmarshal(data, &envelope) == nil {
		if envelope.Error != nil && strings.TrimSpace(envelope.Error.Message) != "" {
			return strings.TrimSpace(envelope.Error.Message)
		}
		if strings.TrimSpace(envelope.Message) != "" {
			return strings.TrimSpace(envelope.Message)
		}
	}
	return strings.TrimSpace(string(data))
}

func httpStatusErrorCode(status int) core.ErrorCode {
	switch {
	case status == http.StatusUnauthorized:
		return core.CodeNeedsLogin
	case status == http.StatusPaymentRequired || status == http.StatusTooManyRequests:
		return core.CodeRateLimited
	case status == http.StatusForbidden:
		return core.CodePermission
	case status == http.StatusNotFound:
		return core.CodeNotFound
	case status == http.StatusBadRequest || status == http.StatusRequestEntityTooLarge ||
		status == http.StatusUnsupportedMediaType || status == http.StatusUnprocessableEntity:
		return core.CodeInvalidRequest
	default:
		return core.CodeUpstreamUnavailable
	}
}

func sanitizeDetails(details []core.Detail, secrets ...string) []core.Detail {
	out := make([]core.Detail, len(details))
	for i, d := range details {
		out[i] = core.Detail{Label: sanitizeKeys(d.Label, secrets...), Value: sanitizeKeys(d.Value, secrets...)}
	}
	return out
}

func sanitizeText(s string, secrets ...string) string {
	return sanitizeKeys(s, secrets...)
}

func sanitizeKeys(s string, secrets ...string) string {
	for _, secret := range secrets {
		if secret != "" {
			s = strings.ReplaceAll(s, secret, "[redacted]")
		}
	}
	s = bearerPattern.ReplaceAllString(s, "Bearer [redacted]")
	s = jsonSecretPattern.ReplaceAllString(s, `${1}[redacted]${3}`)
	s = apiKeyHeaderPattern.ReplaceAllString(s, "${1}[redacted]")
	s = querySecretPattern.ReplaceAllString(s, "${1}[redacted]")
	s = authorizationPattern.ReplaceAllString(s, "${1}[redacted]")
	s = plainSecretPattern.ReplaceAllString(s, "${1}[redacted]")
	s = skTokenPattern.ReplaceAllString(s, "sk-[redacted]")
	s = urlUserInfoPattern.ReplaceAllString(s, "${1}[redacted]@")
	return truncateText(strings.TrimSpace(s))
}

func cloneModels(models []core.Model) []core.Model {
	out := make([]core.Model, len(models))
	for i, m := range models {
		clean := m
		clean.Capabilities.Efforts = append([]string(nil), m.Capabilities.Efforts...)
		out[i] = clean
	}
	return out
}

func truncateText(s string) string {
	s = strings.TrimSpace(s)
	if len(s) <= maxStatusMessageBytes {
		return s
	}
	limit := maxStatusMessageBytes
	for limit > 0 && !utf8.RuneStart(s[limit]) {
		limit--
	}
	return s[:limit] + "…"
}

var (
	_ core.Provider     = (*Provider)(nil)
	_ core.Refresher    = (*Provider)(nil)
	_ core.Diagnoser    = (*Provider)(nil)
	_ core.Configurable = (*Provider)(nil)
)
