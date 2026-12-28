package workbuddy

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/lishuangquan/model-proxy/internal/core"
	wire "github.com/lishuangquan/model-proxy/internal/wire/openai"
)

func catalogUserAgent(cliVersion string) string {
	if cliVersion == "" {
		cliVersion = workbuddyDefaultCLIVer
	}
	return "CLI/" + cliVersion + " CodeBuddy/" + cliVersion
}

func chatUserAgent(appVersion, cliVersion string) string {
	if appVersion == "" {
		appVersion = workbuddyDefaultAppVer
	}
	ua := "WorkBuddy/" + appVersion + " WorkBuddy/" + appVersion
	if cliVersion != "" {
		ua += " CLI/" + cliVersion
	}
	return ua
}

func setCommonHeaders(req *http.Request, a *Auth, appVersion, cliVersion, ua string) {
	if appVersion == "" {
		appVersion = workbuddyDefaultAppVer
	}
	if ua == "" {
		ua = chatUserAgent(appVersion, cliVersion)
	}
	if a == nil {
		a = &Auth{}
	}
	req.Header.Set("User-Agent", ua)
	req.Header.Set("Authorization", "Bearer "+a.AccessToken)
	req.Header.Set("X-IDE-Type", "WorkBuddy")
	req.Header.Set("X-IDE-Name", "WorkBuddy")
	req.Header.Set("X-IDE-Version", appVersion)
	req.Header.Set("X-Product", "SaaS")
	if a.UID != "" {
		req.Header.Set("X-User-Id", a.UID)
	} else {
		req.Header.Set("X-No-User-Id", "1")
	}
	if a.EnterpriseID != "" {
		req.Header.Set("X-Enterprise-Id", a.EnterpriseID)
	} else {
		req.Header.Set("X-No-Enterprise-Id", "1")
	}
	if a.Domain != "" {
		req.Header.Set("X-Domain", a.Domain)
	} else {
		req.Header.Set("X-No-Department-Info", "1")
	}
	req.Header.Set("X-Conversation-ID", uuid.NewString())
	req.Header.Set("X-Conversation-Request-ID", uuid.NewString())
	req.Header.Set("X-Conversation-Message-ID", uuid.NewString())
}

func errorSummaryForStatus(status int) (core.ErrorCode, string) {
	switch {
	case status == http.StatusUnauthorized:
		return core.CodeNeedsLogin, "upstream 401: "
	case status == http.StatusForbidden:
		return core.CodePermission, "upstream 403: "
	case status == http.StatusPaymentRequired || status == http.StatusTooManyRequests:
		return core.CodeRateLimited, "upstream quota/rate limit: "
	case status == http.StatusBadRequest:
		return core.CodeInvalidRequest, "upstream 400: "
	default:
		return core.CodeUpstreamUnavailable, fmt.Sprintf("upstream %d: ", status)
	}
}

func mapHTTPError(status int, body []byte, retryAfter string, secrets ...string) *core.Error {
	code, prefix := errorSummaryForStatus(status)
	summary := strings.TrimSpace(sanitizeSummary(string(body), secrets...))
	suffix := ""
	if ra := strings.TrimSpace(sanitizeSummary(retryAfter, secrets...)); ra != "" {
		suffix = " (retry-after: " + truncateSummaryBytes(ra, 40) + ")"
	}
	budget := maxErrorSummaryByteCount - len(prefix) - len(suffix)
	if budget < 0 {
		suffix = truncateSummaryBytes(suffix, maxErrorSummaryByteCount-len(prefix))
		budget = 0
	}
	summary = truncateSummaryBytes(summary, budget)
	message := prefix + summary + suffix
	if len(message) > maxErrorSummaryByteCount {
		message = truncateSummaryBytes(message, maxErrorSummaryByteCount)
	}
	return &core.Error{Code: code, Message: message}
}

var (
	redactBearerPattern        = regexp.MustCompile(`(?i)\bBearer\s+[A-Za-z0-9._~+/=\-]+`)
	redactJSONSecretPattern    = regexp.MustCompile(`(?i)("(?:x-api-key|api[_-]?key|access[_-]?token|refresh[_-]?token|id[_-]?token|auth[_-]?token|token|secret|password|authorization)"\s*:\s*")([^"]*)(")`)
	redactAPIKeyHeaderPattern  = regexp.MustCompile(`(?i)(x[-_]api[-_]key\s*[:=]\s*)("[^"]*"|'[^']*'|[^\s,;]+)`)
	redactQuerySecretPattern   = regexp.MustCompile(`(?i)([?&](?:api[_-]?key|access[_-]?token|refresh[_-]?token|id[_-]?token|token|key|sig|signature|password|secret)=)[^&\s#"']+`)
	redactAuthorizationPattern = regexp.MustCompile(`(?i)(\bauthorization\s*[:=]\s*)(?:Bearer\s+|Basic\s+)?("[^"]*"|'[^']*'|[^\s,;]+)`)
	redactPlainSecretPattern   = regexp.MustCompile(`(?i)(\b(?:access[_-]?token|refresh[_-]?token|id[_-]?token|auth[_-]?token|api[_-]?key|token|secret|password)\b\s*[:=]\s*)("[^"]*"|'[^']*'|[^\s&"',;}\]]+)`)
	redactSKPattern            = regexp.MustCompile(`(?i)\bsk-[A-Za-z0-9._-]+`)
	redactURLUserInfoPattern   = regexp.MustCompile(`(?i)(https?://)[^/\s:@]+:[^@\s]+@`)
	redactPathPattern          = regexp.MustCompile(`(?i)\b[A-Za-z]:[\\/][^\s"']*|\\\\[^\s"']+|/(?:Users|home|root|tmp|var|etc|opt|private|mnt|Volumes|Applications|Library)\b(?:/[^\s"']*)?`)
)

func sanitizeSummary(s string, secrets ...string) string {
	// 上游错误正文可能原样回显当前凭据（未带 Bearer/字段名等标记），先按本轮实际使用的
	// access/refresh token 精确替换，再做通用模式脱敏。长串优先，避免一个 token 是另一个
	// token 前缀时先替换短串而让长串的剩余部分泄漏出来。
	ordered := append([]string(nil), secrets...)
	sort.SliceStable(ordered, func(i, j int) bool { return len(ordered[i]) > len(ordered[j]) })
	for _, secret := range ordered {
		if secret != "" {
			s = strings.ReplaceAll(s, secret, "***")
		}
	}
	s = redactBearerPattern.ReplaceAllString(s, "Bearer ***")
	s = redactJSONSecretPattern.ReplaceAllString(s, `${1}***${3}`)
	s = redactAPIKeyHeaderPattern.ReplaceAllString(s, `${1}***`)
	s = redactQuerySecretPattern.ReplaceAllString(s, `${1}***`)
	s = redactAuthorizationPattern.ReplaceAllString(s, `${1}***`)
	s = redactPlainSecretPattern.ReplaceAllString(s, `${1}***`)
	s = redactSKPattern.ReplaceAllString(s, "sk-***")
	s = redactURLUserInfoPattern.ReplaceAllString(s, `${1}***@`)
	s = redactPathPattern.ReplaceAllString(s, "<path>")
	return s
}

func prefixWithinBytes(s string, max int) string {
	if max <= 0 || len(s) <= max {
		if max <= 0 {
			return ""
		}
		return s
	}
	end := 0
	for i := range s {
		if i > max {
			break
		}
		end = i
	}
	return s[:end]
}

func truncateSummaryBytes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	if len(s) <= max {
		return s
	}
	const ellipsis = "…"
	if max <= len(ellipsis) {
		return prefixWithinBytes(s, max)
	}
	return prefixWithinBytes(s, max-len(ellipsis)) + ellipsis
}

func upstreamError(prefix string, err error) *core.Error {
	message := strings.TrimSpace(sanitizeSummary(prefix + err.Error()))
	message = truncateSummaryBytes(message, maxErrorSummaryByteCount)
	if message == "" {
		message = "WorkBuddy upstream request failed"
	}
	return &core.Error{Code: core.CodeUpstreamUnavailable, Message: message, Cause: err}
}

func authErrorCode(err error) core.ErrorCode {
	if errors.Is(err, errGlobalWorkBuddy) || errors.Is(err, errKeyIDMismatch) {
		return core.CodePermission
	}
	msg := err.Error()
	if strings.Contains(msg, "WORKBUDDY_ELECTRON_BIN") ||
		strings.Contains(msg, "WorkBuddy Electron") ||
		strings.Contains(msg, "at-rest key") ||
		strings.Contains(msg, "decrypt WorkBuddy") {
		return core.CodePermission
	}
	return core.CodeNeedsLogin
}

func authLoadError(err error) *core.Error {
	message := strings.TrimSpace(sanitizeSummary(err.Error()))
	message = truncateSummaryBytes(message, maxErrorSummaryByteCount)
	return &core.Error{Code: authErrorCode(err), Message: message, Cause: err}
}

func needsLoginError(message string, cause error) *core.Error {
	message = strings.TrimSpace(sanitizeSummary(message))
	message = truncateSummaryBytes(message, maxErrorSummaryByteCount)
	return &core.Error{Code: core.CodeNeedsLogin, Message: message, Cause: cause}
}

func refreshFailureError(err error) *core.Error {
	if err == nil {
		err = errors.New("WorkBuddy token refresh returned no credentials")
	}
	message := err.Error()
	if !strings.HasPrefix(message, "WorkBuddy token refresh failed") {
		message = "WorkBuddy token refresh failed: " + message
	}
	return needsLoginError(message, err)
}

func (p *Provider) refreshAuth(ctx context.Context) (*Auth, error) {
	if p.auth == nil {
		return nil, errors.New("WorkBuddy credential store is not initialized")
	}
	next, err := p.auth.Refresh(ctx)
	if next != nil {
		if err != nil {
			// 持久化失败时 AuthStore 仍会把新凭据提交到内存；优先使用已轮换的凭据。
			p.logWarn("WorkBuddy credential refresh persisted with an error; using refreshed credentials", err)
		}
		return next, nil
	}
	if err == nil {
		err = errors.New("WorkBuddy token refresh returned no credentials")
	}
	return nil, err
}

func (p *Provider) modelReasoning(ctx context.Context, a *Auth, model string) ([]string, bool) {
	if p.catalog == nil {
		return nil, false
	}
	appVersion, cliVersion := p.versionSnapshot()
	cat, err := p.catalog.Get(ctx, a, appVersion, cliVersion)
	if err != nil {
		return nil, false
	}
	for _, m := range cat.Models {
		if m.ID == model {
			return m.Capabilities.Efforts, m.Capabilities.Reasoning
		}
	}
	return nil, false
}

func effortForBudget(model string, budget int, supported []string) string {
	if budget <= 0 || len(supported) == 0 {
		return ""
	}
	wanted := "low"
	switch {
	case budget <= 2000:
		wanted = "low"
	case budget <= 8000:
		wanted = "medium"
	case budget <= 24000:
		wanted = "high"
	case budget <= 64000:
		wanted = "xhigh"
	default:
		wanted = "max"
	}
	ladder := []string{"low", "medium", "high", "xhigh", "max"}
	target := -1
	for i, e := range ladder {
		if e == wanted {
			target = i
			break
		}
	}
	best, bestDist := "", 0
	for _, e := range supported {
		for i, level := range ladder {
			if e != level {
				continue
			}
			dist := abs(i - target)
			if best == "" || dist < bestDist {
				best, bestDist = e, dist
			}
		}
	}
	return best
}

func abs(a int) int {
	if a < 0 {
		return -a
	}
	return a
}

// Chat 把统一请求编码为 WorkBuddy 上游的流式 chat completions 请求，并把 SSE 解码为统一事件。
func (p *Provider) Chat(ctx context.Context, req core.ChatRequest, emit core.EventSink) (retErr error) {
	defer func() {
		if retErr != nil {
			p.setLastErr(retErr.Error())
		} else {
			p.clearLastErr()
		}
	}()
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return upstreamError("WorkBuddy upstream request: ", err)
	}
	if emit == nil {
		emit = func(core.StreamEvent) error { return nil }
	}
	if p.auth == nil {
		return &core.Error{Code: core.CodeNeedsLogin, Message: "WorkBuddy credential store is not initialized"}
	}
	a, err := p.auth.Load(ctx)
	if err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return upstreamError("WorkBuddy upstream request: ", cerr)
		}
		return authLoadError(err)
	}
	if a == nil || (a.AccessToken == "" && a.RefreshToken == "") {
		return needsLoginError("WorkBuddy login credentials are missing; log in to the WorkBuddy desktop app", nil)
	}
	nowMs := time.Now().UnixMilli()
	expired := a.ExpiresAt > 0 && nowMs >= a.ExpiresAt
	nearExpiry := a.ExpiresAt > 0 && nowMs > a.ExpiresAt-5*60*1000
	if a.AccessToken == "" || nearExpiry {
		if a.RefreshToken != "" {
			next, rerr := p.refreshAuth(ctx)
			if next != nil {
				a = next
			} else {
				expiredNow := a.ExpiresAt > 0 && time.Now().UnixMilli() >= a.ExpiresAt
				if a.AccessToken == "" || expiredNow {
					if cerr := ctx.Err(); cerr != nil {
						return upstreamError("WorkBuddy upstream request: ", cerr)
					}
					return refreshFailureError(rerr)
				}
				// 仅临近过期但当前 token 仍有效时，刷新失败可继续用当前 token。
				p.logWarn("WorkBuddy credential refresh failed; using current unexpired access token", rerr)
			}
		} else if a.AccessToken == "" || expired {
			return needsLoginError("WorkBuddy login credentials have expired; log in again", nil)
		}
	}
	if a.AccessToken == "" {
		return needsLoginError("WorkBuddy access token is missing; log in again", nil)
	}

	if req.MaxCompletionTokens == nil && req.MaxTokens != nil {
		req.MaxCompletionTokens = req.MaxTokens
	}
	req.MaxTokens = nil
	if req.Reasoning != nil {
		reasoning := *req.Reasoning
		req.Reasoning = &reasoning
		if reasoning.BudgetTokens > 0 {
			efforts, supported := p.modelReasoning(ctx, a, req.Model)
			if supported {
				reasoning.Effort = effortForBudget(req.Model, reasoning.BudgetTokens, efforts)
			} else {
				reasoning.Effort = ""
			}
			// 已按模型支持列表完成预算到 effort 的转换，不能让方言层的通用预算映射再覆盖它。
			reasoning.BudgetTokens = 0
		} else if strings.EqualFold(reasoning.Effort, "off") {
			reasoning.Effort = ""
		}
	}

	request, _ := relocateWorkBuddyInstructions(req)
	baseURL, appVersion, cliVersion := p.settingsSnapshot()
	do := func(auth *Auth, body []byte) (*http.Response, error) {
		base := baseURL
		if base == "" {
			base = workbuddyDefaultBaseURL
		}
		r, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(base, "/")+"/v2/chat/completions", bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		r.Header.Set("Content-Type", "application/json")
		setCommonHeaders(r, auth, appVersion, cliVersion, "")
		return p.httpClient().Do(r)
	}

	refreshed := false
	channelRetried := false
	var resp *http.Response
	for {
		body, err := wire.EncodeChatRequest(request)
		if err != nil {
			return &core.Error{Code: core.CodeInternal, Message: err.Error(), Cause: err}
		}
		resp, err = do(a, body)
		if err != nil {
			return upstreamError("WorkBuddy chat request: ", err)
		}
		if resp.StatusCode == http.StatusUnauthorized && a.RefreshToken != "" && !refreshed {
			_ = resp.Body.Close()
			next, rerr := p.refreshAuth(ctx)
			if next == nil {
				if cerr := ctx.Err(); cerr != nil {
					return upstreamError("WorkBuddy upstream request: ", cerr)
				}
				return refreshFailureError(rerr)
			}
			a = next
			refreshed = true
			continue
		}
		if resp.StatusCode == http.StatusOK {
			break
		}
		limit := int64(4 << 10)
		if resp.StatusCode == http.StatusBadRequest {
			// 渠道拒绝的 400 可能在正文靠后位置才带 code；只为这一种状态扩大检测窗口。
			limit = 64 << 10
		}
		b, _ := io.ReadAll(io.LimitReader(resp.Body, limit))
		retryAfter := resp.Header.Get("Retry-After")
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusBadRequest && !channelRetried && isWorkBuddyChannelRejection(resp.StatusCode, b) {
			escalated, changed := neutralizeWorkBuddyInstructionsEverywhere(request)
			if changed {
				request = escalated
				channelRetried = true
				continue
			}
		}
		return mapHTTPError(resp.StatusCode, b, retryAfter, a.AccessToken, a.RefreshToken)
	}
	defer resp.Body.Close()
	var emitErr error
	decodeErr := wire.DecodeSSE(bufio.NewReader(resp.Body), func(e core.StreamEvent) error {
		if emitErr != nil {
			return emitErr
		}
		if err := emit(e); err != nil {
			emitErr = err
			return err
		}
		return nil
	})
	if emitErr != nil {
		// EventSink 错误是下游/协议层原因，原样返回，不伪装成上游不可用。
		return emitErr
	}
	if decodeErr != nil {
		return upstreamError("WorkBuddy upstream SSE: ", decodeErr)
	}
	return nil
}
