package gateway

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"sort"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/lishuangquan/model-proxy/internal/core"
	"github.com/lishuangquan/model-proxy/internal/tokens"
	"github.com/lishuangquan/model-proxy/internal/usage"
)

var _ core.Service = (*Service)(nil)
var _ core.PreflightErrorRecorder = (*Service)(nil)

// Service 实现 core.Service：provider 查找、模型策略、能力预检、用量入账与错误映射。
type Service struct {
	cfg       *ConfigStore
	store     *usage.Store
	providers map[string]core.Provider
	mu        sync.RWMutex
	counter   tokens.Counter
}

// NewService 构造数据面服务；counter 固定使用 heuristic-v1。
func NewService(cfg *ConfigStore, store *usage.Store, providers map[string]core.Provider) *Service {
	return &Service{cfg: cfg, store: store, providers: providers, counter: tokens.HeuristicV1{}}
}

// SetProviders 替换进程内的 provider 实例表。
func (s *Service) SetProviders(providers map[string]core.Provider) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.providers = providers
}

func (s *Service) getProvider(id string) (core.Provider, error) {
	cfg := s.cfg.Get()
	raw, ok := cfg.Providers[id]
	if !ok {
		return nil, &core.Error{Code: core.CodeNotFound, Message: "unknown provider: " + id}
	}
	s.mu.RLock()
	p, ok := s.providers[id]
	s.mu.RUnlock()
	if !ok {
		return nil, &core.Error{Code: core.CodeNotFound, Message: "unknown provider: " + id}
	}
	if !CommonOf(raw).Enabled {
		return nil, &core.Error{Code: core.CodeProviderDisabled, Message: "provider disabled: " + id}
	}
	return p, nil
}

type chatMeta struct {
	protocol string
	stream   bool
}

type chatContextKey struct{}

// WithChatMeta 把协议名与是否流式附着到 context，供 Service 记录用量并按协议预检。
func WithChatMeta(ctx context.Context, protocol string, stream bool) context.Context {
	return context.WithValue(ctx, chatContextKey{}, chatMeta{protocol: protocol, stream: stream})
}

const anthropicProtocol = "anthropic"

// normalizeRequest 在已通过入站校验的本地请求副本上执行 Anthropic thinking 强制 temperature=1 的出站规则。
func normalizeRequest(req core.ChatRequest, protocol string) core.ChatRequest {
	if protocol == anthropicProtocol && req.Reasoning != nil && req.Reasoning.BudgetTokens > 0 {
		one := 1.0
		req.Temperature = &one
	}
	return req
}

// ValidateRequest 校验通用请求约束；cat 非空时按真实模型 id 校验 reasoning effort 白名单。
func ValidateRequest(req core.ChatRequest, protocol string, cat *core.Catalog) error {
	a, b := req.MaxTokens, req.MaxCompletionTokens
	if a != nil && b != nil && *a != *b {
		return &core.Error{Code: core.CodeInvalidRequest, Message: "max_tokens and max_completion_tokens conflict"}
	}
	if req.N > 1 {
		return &core.Error{Code: core.CodeUnsupported, Message: "n>1 is not supported in v1"}
	}
	if len(req.Stop) > 4 {
		return &core.Error{Code: core.CodeInvalidRequest, Message: "stop_sequences exceeds 4"}
	}
	for _, st := range req.Stop {
		if st == "" {
			return &core.Error{Code: core.CodeInvalidRequest, Message: "empty stop sequence"}
		}
	}
	maxTemp := 2.0
	if protocol == anthropicProtocol {
		maxTemp = 1.0
	}
	if req.Temperature != nil && (*req.Temperature < 0 || *req.Temperature > maxTemp) {
		return &core.Error{Code: core.CodeInvalidRequest, Message: "temperature out of range"}
	}
	if req.Reasoning != nil && req.Reasoning.BudgetTokens > 0 {
		eff := 0
		if protocol == anthropicProtocol {
			eff = 4096 // Anthropic 出站 max_tokens 缺省 4096
			if req.MaxTokens != nil {
				eff = *req.MaxTokens
			}
		} else {
			if req.MaxTokens != nil {
				eff = *req.MaxTokens
			}
			if req.MaxCompletionTokens != nil {
				eff = *req.MaxCompletionTokens
			}
			if eff == 0 {
				eff = 4096
			}
		}
		if req.Reasoning.BudgetTokens >= eff {
			return &core.Error{Code: core.CodeInvalidRequest, Message: "budget_tokens must be less than max_tokens"}
		}
	}
	if cat != nil && req.Reasoning != nil && req.Reasoning.Effort != "" {
		for _, m := range cat.Models {
			if m.ID == req.Model {
				if err := validateEffort(req.Reasoning.Effort, m.Capabilities); err != nil {
					return err
				}
				break
			}
		}
	}
	return nil
}

func validateEffort(effort string, capabilities core.ModelCapabilities) error {
	if !capabilities.Reasoning || len(capabilities.Efforts) == 0 {
		return nil
	}
	for _, supportedEffort := range capabilities.Efforts {
		if supportedEffort == effort {
			return nil
		}
	}
	return &core.Error{Code: core.CodeInvalidRequest, Message: "unsupported reasoning effort"}
}

func validateCapabilities(req core.ChatRequest, model core.Model) error {
	if req.Reasoning != nil && req.Reasoning.Effort != "" {
		if err := validateEffort(req.Reasoning.Effort, model.Capabilities); err != nil {
			return err
		}
	}
	if !model.Capabilities.Images {
		for _, msg := range req.Messages {
			for _, part := range msg.Parts {
				if part.Type == core.PartImage {
					return &core.Error{Code: core.CodeUnsupported, Message: "model does not support images: " + model.ID}
				}
			}
		}
	}
	if !model.Capabilities.Tools {
		if len(req.Tools) > 0 || req.ToolChoice != nil {
			return &core.Error{Code: core.CodeUnsupported, Message: "model does not support tools: " + model.ID}
		}
		for _, msg := range req.Messages {
			for _, part := range msg.Parts {
				if part.Type == core.PartToolCall || part.Type == core.PartToolResult {
					return &core.Error{Code: core.CodeUnsupported, Message: "model does not support tools: " + model.ID}
				}
			}
		}
	}
	return nil
}

func stripUndeclaredEffort(req *core.ChatRequest, model core.Model) {
	if req.Reasoning == nil {
		return
	}
	reasoning := *req.Reasoning
	req.Reasoning = &reasoning
	if !model.Capabilities.Reasoning || len(model.Capabilities.Efforts) == 0 {
		req.Reasoning.Effort = ""
	}
}

// usableAliases 过滤不能用的一跳别名：真实模型 id 优先，同名 alias key 不再生效，非法链式映射也被忽略。
func usableAliases(policy ModelPolicy, realIDs map[string]bool) map[string]string {
	aliases := make(map[string]string, len(policy.Aliases))
	for alias, target := range policy.Aliases {
		if alias == "" || target == "" || alias == target || realIDs[alias] {
			continue
		}
		if _, chained := policy.Aliases[target]; chained {
			continue
		}
		aliases[alias] = target
	}
	return aliases
}

func (s *Service) resolveModel(providerID, requested string, cat core.Catalog) (string, error) {
	policy := s.cfg.Get().Models[providerID]
	disabled := map[string]bool{}
	for _, id := range policy.Disabled {
		disabled[id] = true
	}
	available := map[string]bool{}
	realIDs := map[string]bool{}
	for _, m := range cat.Models {
		realIDs[m.ID] = true
		if !disabled[m.ID] {
			available[m.ID] = true
		}
	}
	aliases := usableAliases(policy, realIDs)
	target := requested
	if alias, ok := aliases[requested]; ok {
		target = alias // 只解析一跳：别名指向另一个别名时不会继续展开
	}
	if !available[target] {
		return "", &core.Error{Code: core.CodeNotFound, Message: "model not found or disabled: " + requested}
	}
	return target, nil
}

// prepareRequest 统一执行 Chat 与 CountTokens 的 provider/目录/预检/别名/能力检查。
// resolved 仅在别名解析成功后非空，供失败请求的用量记录保留已知的目标模型。
func (s *Service) prepareRequest(ctx context.Context, providerID string, req core.ChatRequest, protocol string) (core.Provider, core.ChatRequest, string, error) {
	p, err := s.getProvider(providerID)
	if err != nil {
		return nil, req, "", err
	}
	cat, err := p.Models(ctx)
	if err != nil {
		return nil, req, "", asCore(err)
	}
	if err := ValidateRequest(req, protocol, &cat); err != nil {
		return nil, req, "", err
	}
	req = normalizeRequest(req, protocol)
	resolved, err := s.resolveModel(providerID, req.Model, cat)
	if err != nil {
		return nil, req, "", err
	}
	req.Model = resolved
	var target *core.Model
	for i := range cat.Models {
		if cat.Models[i].ID == resolved {
			target = &cat.Models[i]
			break
		}
	}
	if target == nil {
		return nil, req, "", &core.Error{Code: core.CodeNotFound, Message: "model not found or disabled: " + req.Model}
	}
	if err := validateCapabilities(req, *target); err != nil {
		return nil, req, resolved, err
	}
	stripUndeclaredEffort(&req, *target)
	return p, req, resolved, nil
}

// Chat 执行一次推理请求并在退出时恰好写入一条用量记录。
func (s *Service) Chat(ctx context.Context, providerID string, req core.ChatRequest, emit core.EventSink) error {
	meta, _ := ctx.Value(chatContextKey{}).(chatMeta)
	rec := usage.UsageRecord{
		ID:             uuid.NewString(),
		Time:           time.Now().UTC(),
		Provider:       providerID,
		Protocol:       meta.protocol,
		RequestedModel: req.Model,
		Counter:        s.counter.Name(),
		Stream:         meta.stream,
		Status:         "ok",
		HTTPStatus:     http.StatusOK,
	}
	started := time.Now()
	var once sync.Once
	finish := func() {
		once.Do(func() {
			rec.DurationMs = int(time.Since(started).Milliseconds())
			if s.cfg.Get().Usage.Enabled && s.store != nil {
				if err := s.store.Append(rec); err != nil {
					slog.Error("append usage record failed", "provider", rec.Provider, "recordID", rec.ID, "err", err)
				}
			}
		})
	}
	defer finish()

	p, prepared, resolved, err := s.prepareRequest(ctx, providerID, req, meta.protocol)
	rec.Model = resolved
	if err != nil {
		return setRecordError(&rec, err)
	}
	rec.InputTokens = tokens.CountInput(prepared)
	var captured []core.StreamEvent
	var sinkErr error
	gotFirstToken := false
	wrapped := func(e core.StreamEvent) error {
		captured = append(captured, e)
		if !gotFirstToken && (e.Kind == core.EventTextDelta || e.Kind == core.EventReasoningDelta || e.Kind == core.EventToolCallStart || e.Kind == core.EventToolCallDelta) {
			gotFirstToken = true
			rec.FirstTokenMs = int(time.Since(started).Milliseconds())
		}
		if emit == nil {
			return nil
		}
		if err := emit(e); err != nil {
			if sinkErr == nil {
				sinkErr = err
			}
			return err
		}
		return nil
	}
	err = p.Chat(ctx, prepared, wrapped)
	rec.OutputTokens = tokens.CountOutput(captured)
	if err == nil && sinkErr != nil {
		err = sinkErr
	}
	if err != nil {
		ce := setRecordError(&rec, err)
		if errors.Is(ctx.Err(), context.Canceled) || errors.Is(err, context.Canceled) || sinkErr != nil {
			rec.Status = "cancelled"
		}
		return ce
	}
	return nil
}

func setRecordError(rec *usage.UsageRecord, err error) *core.Error {
	ce := asCore(err)
	rec.Status = "error"
	rec.ErrorCode = string(ce.Code)
	rec.ErrorSummary = trimSummary(err.Error())
	rec.HTTPStatus = HTTPStatusFor(ce.Code)
	return ce
}

// Catalog 返回过滤禁用项并用别名替换真实模型 id 后的目录。
func (s *Service) Catalog(ctx context.Context, providerID string) (core.Catalog, error) {
	p, err := s.getProvider(providerID)
	if err != nil {
		return core.Catalog{}, err
	}
	cat, err := p.Models(ctx)
	if err != nil {
		return core.Catalog{}, asCore(err)
	}
	policy := s.cfg.Get().Models[providerID]
	disabled := map[string]bool{}
	for _, id := range policy.Disabled {
		disabled[id] = true
	}
	realIDs := map[string]bool{}
	for _, m := range cat.Models {
		realIDs[m.ID] = true
	}
	aliasesByTarget := usableAliases(policy, realIDs)
	out := cat
	out.Models = nil
	aliases := []core.Model{}
	for _, m := range cat.Models {
		if disabled[m.ID] {
			continue
		}
		replaced := false
		for alias, target := range aliasesByTarget {
			if target == m.ID {
				cp := m
				cp.ID = alias
				aliases = append(aliases, cp)
				replaced = true
			}
		}
		if !replaced {
			out.Models = append(out.Models, m)
		}
	}
	sort.Slice(aliases, func(i, j int) bool { return aliases[i].ID < aliases[j].ID })
	out.Models = append(out.Models, aliases...)
	return out, nil
}

// Status 返回 provider 的进程内状态；禁用中的 provider 仍可查询。
func (s *Service) Status(ctx context.Context, providerID string) (core.Status, error) {
	s.mu.RLock()
	p, ok := s.providers[providerID]
	s.mu.RUnlock()
	if !ok {
		return core.Status{}, &core.Error{Code: core.CodeNotFound, Message: "unknown provider: " + providerID}
	}
	return p.Status(ctx), nil
}

// CountTokens 复用与 Chat 相同的预检和别名解析，只计算输入 token，不写用量记录。
func (s *Service) CountTokens(ctx context.Context, providerID string, req core.ChatRequest) (int, error) {
	meta, _ := ctx.Value(chatContextKey{}).(chatMeta)
	_, prepared, _, err := s.prepareRequest(ctx, providerID, req, meta.protocol)
	if err != nil {
		return 0, err
	}
	return tokens.CountInput(prepared), nil
}

// CountOutput 使用 heuristic-v1 统计本次实际发出的事件文本。
func (s *Service) CountOutput(events []core.StreamEvent) int { return tokens.CountOutput(events) }

// CounterName 返回当前计数口径名称。
func (s *Service) CounterName() string { return s.counter.Name() }

// RecordParseError 为协议层 JSON 解析失败记一条零 token 的用量记录；每个失败请求只应调用一次。
func (s *Service) RecordParseError(_ context.Context, providerID, protocol, requestedModel string, err error) {
	s.recordZeroTokenError(providerID, protocol, requestedModel, err, parseErrorAsCore(err), false)
}

// RecordPreflightError 为协议层 CountTokens 预检失败记一条零 token 的用量记录。
// 它只写记录，不重新预检、不调用 provider.Chat；流式标记取自协议层通过 WithChatMeta 附着的 context。
func (s *Service) RecordPreflightError(ctx context.Context, providerID, protocol, requestedModel string, err error) {
	meta, _ := ctx.Value(chatContextKey{}).(chatMeta)
	s.recordZeroTokenError(providerID, protocol, requestedModel, err, asCore(err), meta.stream)
}

func (s *Service) recordZeroTokenError(providerID, protocol, requestedModel string, err error, ce *core.Error, stream bool) {
	if !s.cfg.Get().Usage.Enabled || s.store == nil {
		return
	}
	rec := usage.UsageRecord{
		ID:             uuid.NewString(),
		Time:           time.Now().UTC(),
		Provider:       providerID,
		Protocol:       protocol,
		RequestedModel: requestedModel,
		Counter:        s.counter.Name(),
		Stream:         stream,
		Status:         "error",
		HTTPStatus:     HTTPStatusFor(ce.Code),
		ErrorCode:      string(ce.Code),
		ErrorSummary:   trimSummary(err.Error()),
	}
	if appendErr := s.store.Append(rec); appendErr != nil {
		slog.Error("append usage record failed", "provider", rec.Provider, "recordID", rec.ID, "err", appendErr)
	}
}

func parseErrorAsCore(err error) *core.Error {
	var ce *core.Error
	if errors.As(err, &ce) {
		return ce
	}
	return &core.Error{Code: core.CodeInvalidRequest, Message: err.Error(), Cause: err}
}

func asCore(err error) *core.Error {
	var ce *core.Error
	if errors.As(err, &ce) {
		return ce
	}
	return &core.Error{Code: core.CodeInternal, Message: err.Error(), Cause: err}
}

var (
	bearerPattern       = regexp.MustCompile(`(?i)Bearer\s+[A-Za-z0-9._~+/=\-]+`)
	apiKeyHeaderPattern = regexp.MustCompile(`(?i)(x[-_]api[-_]key\s*[:=]\s*)("[^"]*"|'[^']*'|[^\s,;]+)`)
	querySecretPattern  = regexp.MustCompile(`(?i)([?&](api_key|key|token|access_token)=)[^&\s#"']+`)
	skTokenPattern      = regexp.MustCompile(`(?i)\bsk-[A-Za-z0-9._-]{4,}`)
	pathPattern         = regexp.MustCompile(`(?i)\b[A-Za-z]:[\\/][^\s"']*|\\\\[^\s"']+|/(Users|home|root|tmp|var|etc|opt|private|mnt|Volumes)\b(/[^\s"']*)?`)
)

func trimSummary(s string) string {
	s = bearerPattern.ReplaceAllString(s, "Bearer ***")
	s = apiKeyHeaderPattern.ReplaceAllString(s, "${1}***")
	s = querySecretPattern.ReplaceAllString(s, "${1}***")
	s = skTokenPattern.ReplaceAllString(s, "sk-***")
	s = pathPattern.ReplaceAllString(s, "<path>")
	const maxBytes = 200
	if len(s) <= maxBytes {
		return s
	}
	limit := maxBytes - len("…") // "…" 为 3 字节
	end := 0
	for i := range s {
		if i > limit {
			break
		}
		end = i
	}
	return s[:end] + "…"
}

// HTTPStatusFor 把 core.ErrorCode 映射为对外的 HTTP 状态码。
func HTTPStatusFor(code core.ErrorCode) int {
	switch code {
	case core.CodeInvalidRequest, core.CodeUnsupported:
		return http.StatusBadRequest
	case core.CodeNeedsLogin:
		return http.StatusUnauthorized
	case core.CodePermission:
		return http.StatusForbidden
	case core.CodeNotFound, core.CodeProviderDisabled:
		return http.StatusNotFound
	case core.CodeRateLimited:
		return http.StatusTooManyRequests
	case core.CodeUpstreamUnavailable:
		return http.StatusBadGateway
	default:
		return http.StatusInternalServerError
	}
}
