// Package server 提供 Gin 路由、鉴权、最小管理 API 与数据面协议入口。
package server

import (
	"bytes"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/lishuangquan/model-proxy/internal/core"
	"github.com/lishuangquan/model-proxy/internal/gateway"
	anthropic "github.com/lishuangquan/model-proxy/internal/protocol/anthropic"
	openai "github.com/lishuangquan/model-proxy/internal/protocol/openai"
	"github.com/lishuangquan/model-proxy/internal/usage"
)

// Version 是服务版本，/healthz 与 CLI --version 共用；发布构建用
// `MYGO_LDFLAGS=-X github.com/lishuangquan/model-proxy/internal/server.Version=<version>` 覆盖。
var Version = "0.2.4"

const (
	maskedAPIKey = "****"
	clearAPIKey  = "__clear__"

	dateLayout = "2006-01-02"

	defaultLogsLimit = 200
	maxLogsLimit     = 1000

	maxDataPlaneBodyBytes int64 = 32 << 20
	maxConfigBodyBytes    int64 = 1 << 20
)

// NewRouter 构造完整的 Gin 引擎：控制面最小管理 API、每个 provider 的数据面协议入口与 NoRoute 兜底。
func NewRouter(cfg *gateway.ConfigStore, store *usage.Store, svc core.Service, providerIDs []string) *gin.Engine {
	cfgNow := cfg.Get()
	return NewRouterWithAddress(cfg, store, svc, providerIDs, cfgNow.Server.Host, cfgNow.Server.Port)
}

// NewRouterWithAddress 与 NewRouter 相同，但 /api/state 报告 boundHost:boundPort 这一实际
// 监听地址：桌面设置页可以把新的 host/port 持久化到配置，而运行中的监听要到重启后才变；
// 状态接口不能把尚未绑定的新端口显示成“正在运行”。
func NewRouterWithAddress(cfg *gateway.ConfigStore, store *usage.Store, svc core.Service, providerIDs []string, boundHost string, boundPort int) *gin.Engine {
	return NewRouterWithAddressAndAdmin(cfg, store, svc, providerIDs, boundHost, boundPort, nil)
}

// NewRouterWithAddressAndAdmin 与 NewRouterWithAddress 相同，并启用界面化 Provider 管理。
// admin 为 nil 时保持只读路由（兼容旧测试/嵌入式调用）。
func NewRouterWithAddressAndAdmin(cfg *gateway.ConfigStore, store *usage.Store, svc core.Service, providerIDs []string, boundHost string, boundPort int, admin ProviderAdmin) *gin.Engine {
	gin.SetMode(gin.ReleaseMode)
	initialIDs := append([]string{}, providerIDs...)
	if admin != nil {
		// 启动时已加载的自定义实例仍可被删除；只有内置项是不可移除的固定路由。
		fixed := make([]string, 0, len(initialIDs))
		for _, id := range initialIDs {
			if !admin.IsCustom(id) {
				fixed = append(fixed, id)
			}
		}
		initialIDs = fixed
	}
	listIDs := func() []string {
		out := append([]string(nil), initialIDs...)
		seen := make(map[string]struct{}, len(out))
		for _, id := range out {
			seen[id] = struct{}{}
		}
		if admin != nil {
			for _, id := range admin.DynamicIDs() {
				if _, ok := seen[id]; !ok {
					seen[id] = struct{}{}
					out = append(out, id)
				}
			}
		}
		return out
	}
	known := func(id string) bool {
		for _, candidate := range listIDs() {
			if candidate == id {
				return true
			}
		}
		return false
	}

	r := gin.New()
	// 关闭尾斜杠自动重定向：gin 在中间件之前执行 301，会使带尾斜杠的受保护路径绕过鉴权。
	r.RedirectTrailingSlash = false
	// 鉴权先于请求体限制：未授权的请求不应触发读取大请求体。
	r.Use(gin.Recovery(), authMiddleware(cfg), bodyLimitMiddleware())

	r.GET("/healthz", healthzHandler)
	r.GET("/api/state", stateHandler(cfg, store, svc, initialIDs, admin, boundHost, boundPort))
	r.GET("/api/config", configGetHandler(cfg))
	r.PUT("/api/config", configPutHandler(cfg, store))
	r.GET("/api/logs", logsHandler(store))
	r.GET("/api/usage", usageHandler(store))
	r.POST("/api/usage/reload", usageReloadHandler(store))
	r.GET("/api/usage/export", usageExportHandler(store))
	registerUpdatesRoutes(r)

	// Provider ID 是动态路径参数：配置声明型 Provider 新增后无需重启即可使用同一组标准入口。
	r.GET("/api/providers/:id/models", func(c *gin.Context) {
		id := c.Param("id")
		if !known(id) {
			unknownRoute(c, listIDs())
			return
		}
		providerModelsHandler(cfg, svc, id)(c)
	})
	r.GET("/:provider/v1/models", func(c *gin.Context) {
		id := c.Param("provider")
		if !known(id) {
			unknownRoute(c, listIDs())
			return
		}
		modelsHandler(svc, id)(c)
	})
	r.POST("/:provider/v1/chat/completions", func(c *gin.Context) {
		id := c.Param("provider")
		if !known(id) {
			unknownRoute(c, listIDs())
			return
		}
		ginHandler(openai.NewChatCompletionsHandler(svc, id))(c)
	})
	r.POST("/:provider/v1/messages", func(c *gin.Context) {
		id := c.Param("provider")
		if !known(id) {
			unknownRoute(c, listIDs())
			return
		}
		ginHandler(anthropic.NewMessagesHandler(svc, id))(c)
	})
	r.POST("/:provider/v1/messages/count_tokens", func(c *gin.Context) {
		id := c.Param("provider")
		if !known(id) {
			unknownRoute(c, listIDs())
			return
		}
		ginHandler(anthropic.NewCountTokensHandler(svc, id))(c)
	})

	if admin != nil {
		r.GET("/api/providers/:id/definition", providerAdminDefinitionHandler(admin))
		r.POST("/api/providers", providerAdminCreateHandler(admin))
		r.PUT("/api/providers/:id", providerAdminUpdateHandler(admin))
		r.DELETE("/api/providers/:id", providerAdminDeleteHandler(admin))
	}

	r.NoRoute(func(c *gin.Context) {
		unknownRoute(c, listIDs())
	})
	return r
}

func unknownRoute(c *gin.Context, providers []string) {
	c.JSON(http.StatusNotFound, gin.H{"error": gin.H{
		"code":      string(core.CodeNotFound),
		"message":   "unknown route",
		"providers": providers,
	}})
}

// ginHandler 把只依赖 net/http 的协议适配器接入 Gin 路由。
// Gin 的 responseWriter 实现了 http.Flusher 但没有 FlushError 方法，ResponseController.Flush
// 会直接调用 Flush 并返回 nil，丢失写失败。这里包装一层，让 sled/SSE 的 Flush 错误能回传。
func ginHandler(h http.Handler) gin.HandlerFunc {
	return func(c *gin.Context) {
		h.ServeHTTP(&flushErrorWriter{ResponseWriter: c.Writer}, c.Request)
	}
}

// flushErrorWriter 暴露 FlushError，使 http.ResponseController.Flush 走错误分支。
type flushErrorWriter struct {
	gin.ResponseWriter
}

func (w *flushErrorWriter) FlushError() error {
	// gin 的 responseWriter.Flush 直接调用底层 Flush 并忽略错误；解包到底层
	// http.ResponseWriter 后，ResponseController 才能观察真实的写失败。
	if u, ok := w.ResponseWriter.(interface{ Unwrap() http.ResponseWriter }); ok {
		return http.NewResponseController(u.Unwrap()).Flush()
	}
	return http.NewResponseController(w.ResponseWriter).Flush()
}

func healthzHandler(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{
		"status":  "ok",
		"version": Version,
		"time":    time.Now().UTC().Format(time.RFC3339),
	})
}

func stateHandler(cfg *gateway.ConfigStore, store *usage.Store, svc core.Service, providerIDs []string, admin ProviderAdmin, boundHost string, boundPort int) gin.HandlerFunc {
	return func(c *gin.Context) {
		var dynamicIDs []string
		if admin != nil {
			dynamicIDs = admin.DynamicIDs()
		}
		cfgNow := cfg.Get()
		ids := append([]string(nil), providerIDs...)
		dynamicSet := make(map[string]struct{}, len(dynamicIDs))
		if len(dynamicIDs) > 0 {
			seen := make(map[string]struct{}, len(ids))
			for _, id := range ids {
				seen[id] = struct{}{}
			}
			for _, id := range dynamicIDs {
				if _, configured := cfgNow.Providers[id]; !configured {
					continue
				}
				dynamicSet[id] = struct{}{}
				if _, ok := seen[id]; !ok {
					seen[id] = struct{}{}
					ids = append(ids, id)
				}
			}
		}
		today := time.Now().In(time.Local).Format(dateLayout)
		sum := store.Aggregate(usage.Filter{From: today, To: today})
		views := make([]gin.H, 0, len(ids))
		for _, id := range ids {
			// Status 是只读内存快照；单个 provider 未构造（例如凭据/构造失败）时以零值展示，不能拖垮整个状态接口。
			st, _ := svc.Status(c.Request.Context(), id)
			view := gin.H{
				"id":      id,
				"enabled": gateway.CommonOf(cfgNow.Providers[id]).Enabled,
				"status":  st,
			}
			if _, ok := dynamicSet[id]; ok {
				view["custom"] = true
			}
			// 非敏感标记：该 Provider 是否配置了专属数据面 apiKey（不返回密钥本身）。
			// 界面接入片段据此选择占位符；提供它可让会话内新建/编辑/删除后的指引即时准确。
			if gateway.CommonOf(cfgNow.Providers[id]).APIKey != "" {
				view["hasRouteAPIKey"] = true
			}
			views = append(views, view)
		}
		c.JSON(http.StatusOK, gin.H{
			"gateway": gin.H{
				"running": true,
				"host":    boundHost,
				"port":    boundPort,
				"state":   "running",
			},
			"providers": views,
			"today": gin.H{
				"inputTokens":  sum.Total.InputTokens,
				"outputTokens": sum.Total.OutputTokens,
				"totalTokens":  sum.Total.TotalTokens,
				"requests":     sum.Total.Requests,
				"errors":       sum.Total.Errors,
				"counter":      svc.CounterName(),
			},
		})
	}
}

func configGetHandler(cfg *gateway.ConfigStore) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.JSON(http.StatusOK, maskedConfig(cfg.Get()))
	}
}

// serverPatch 是 PUT /api/config 的 server 部分。host 为空、port 为 0、shutdownGraceMs <= 0 均视为未提供。
type serverPatch struct {
	Host            string `json:"host"`
	Port            int    `json:"port"`
	APIKey          string `json:"apiKey"`
	ShutdownGraceMs int    `json:"shutdownGraceMs"`
}

// usagePatch 用指针区分「未提供」与显式的 false/0，保证 PUT 是逐字段合并而不是整块覆盖。
type usagePatch struct {
	Enabled       *bool `json:"enabled"`
	RetentionDays *int  `json:"retentionDays"`
	DebugDetails  *bool `json:"debugDetails"`
}

// uiPatch 用指针区分「未提供」与显式值。当前只应用 ui.theme；ui.autoCheckUpdates 是
// 保留字段，实际自动检查偏好由 MyGo updater 插件的 updater.json 维护（见 updates.md）。
type uiPatch struct {
	Theme *string `json:"theme"`
}

func configPutHandler(cfg *gateway.ConfigStore, store *usage.Store) gin.HandlerFunc {
	return func(c *gin.Context) {
		body, err := io.ReadAll(c.Request.Body)
		if err != nil {
			var maxErr *http.MaxBytesError
			if errors.As(err, &maxErr) {
				c.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": gin.H{
					"code":    string(core.CodeInvalidRequest),
					"message": "request body too large (limit 1 MiB)",
				}})
				return
			}
			writeAPIError(c, &core.Error{Code: core.CodeInvalidRequest, Message: "read request body: " + err.Error()})
			return
		}
		trimmed := bytes.TrimSpace(body)
		if len(trimmed) == 0 || trimmed[0] != '{' {
			c.JSON(http.StatusBadRequest, gin.H{"error": gin.H{
				"code":    string(core.CodeInvalidRequest),
				"message": "request body must be a JSON object",
			}})
			return
		}
		var patch struct {
			Server *serverPatch `json:"server"`
			Usage  *usagePatch  `json:"usage"`
			UI     *uiPatch     `json:"ui"`
		}
		if err := json.Unmarshal(trimmed, &patch); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": gin.H{
				"code":    string(core.CodeInvalidRequest),
				"message": "invalid request body: " + err.Error(),
			}})
			return
		}
		err = cfg.Update(func(next *gateway.Config) error {
			if patch.Server != nil {
				if patch.Server.Host != "" {
					host := NormalizeHost(patch.Server.Host)
					if !gateway.ValidListenHost(host) {
						return &core.Error{Code: core.CodeInvalidRequest, Message: "server.host must be a single hostname or IP address without a port"}
					}
					next.Server.Host = host
				}
				if patch.Server.Port != 0 {
					if patch.Server.Port < 1 || patch.Server.Port > 65535 {
						return &core.Error{Code: core.CodeInvalidRequest, Message: "server.port must be between 1 and 65535"}
					}
					next.Server.Port = patch.Server.Port
				}
				if patch.Server.ShutdownGraceMs > 0 {
					if patch.Server.ShutdownGraceMs > 3600000 {
						return &core.Error{Code: core.CodeInvalidRequest, Message: "server.shutdownGraceMs must not exceed 3600000"}
					}
					next.Server.ShutdownGraceMs = patch.Server.ShutdownGraceMs
				}
				switch patch.Server.APIKey {
				case "", maskedAPIKey:
					// 缺省、空串与脱敏占位符都表示不改，允许整份配置回写。
				case clearAPIKey:
					next.Server.APIKey = ""
				default:
					if !gateway.ValidAPIKey(patch.Server.APIKey) {
						return &core.Error{Code: core.CodeInvalidRequest, Message: "server.apiKey must not contain whitespace or control characters"}
					}
					next.Server.APIKey = patch.Server.APIKey
				}
			}
			if patch.Usage != nil {
				if patch.Usage.Enabled != nil {
					next.Usage.Enabled = *patch.Usage.Enabled
				}
				if patch.Usage.RetentionDays != nil {
					next.Usage.RetentionDays = *patch.Usage.RetentionDays
				}
				if patch.Usage.DebugDetails != nil {
					next.Usage.DebugDetails = *patch.Usage.DebugDetails
				}
			}
			if patch.UI != nil {
				if patch.UI.Theme != nil {
					switch *patch.UI.Theme {
					case "system", "light", "dark":
						next.UI.Theme = *patch.UI.Theme
					default:
						return &core.Error{Code: core.CodeInvalidRequest, Message: "ui.theme must be system, light, or dark"}
					}
				}
			}
			// 统一按最终值校验：无论本次请求改了哪些字段，都不允许落盘「非回环且无 apiKey」的配置。
			if !IsLoopback(next.Server.Host) && next.Server.APIKey == "" {
				return &core.Error{Code: core.CodeInvalidRequest, Message: "non-loopback host requires server.apiKey"}
			}
			return nil
		})
		if err != nil {
			writeAPIError(c, err)
			return
		}
		// usage.retentionDays 立即应用到 Store 的内存保留期；下一次 Reload 或跨日维护起生效。
		if patch.Usage != nil && patch.Usage.RetentionDays != nil {
			store.SetRetentionDays(cfg.Get().Usage.RetentionDays)
		}
		c.JSON(http.StatusOK, maskedConfig(cfg.Get()))
	}
}

// maskedConfig 返回配置副本：非空 apiKey 固定脱敏为 "****"（含 providers.<id>.apiKey 与任意嵌套
// 的 apiKey，例如配置声明型 provider 的 providers.<id>.config.apiKey），空值与缺省保持原样。
func maskedConfig(cfg gateway.Config) gateway.Config {
	if cfg.Server.APIKey != "" {
		cfg.Server.APIKey = maskedAPIKey
	}
	for id, raw := range cfg.Providers {
		if masked, ok := maskProviderAPIKey(raw); ok {
			cfg.Providers[id] = masked
		}
	}
	return cfg
}

func maskProviderAPIKey(raw json.RawMessage) (json.RawMessage, bool) {
	return maskNestedAPIKeys(raw)
}

// maskNestedAPIKeys 递归脱敏 JSON 对象/数组里所有名为 apiKey（大小写不敏感）的非空字符串值。
// encoding/json 解到结构体时对字段名大小写不敏感，CommonOf 会把 "APIKey"/"apikey" 也当成 apiKey
// 用于鉴权；脱敏必须同样大小写不敏感，否则大小写变体会明文回显。空值、非字符串与缺省保持原样，
// 不把未设置伪装成已设置。用 token 流重写而不是 map，避免重复的同名 key 被合并掉导致较早的密钥
// 未经脱敏就出现在响应里；只构造新的 JSON 副本，不改内存配置。
func maskNestedAPIKeys(raw json.RawMessage) (json.RawMessage, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || (trimmed[0] != '{' && trimmed[0] != '[') {
		return nil, false
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	tok, err := dec.Token()
	if err != nil {
		return nil, false
	}
	var out bytes.Buffer
	changed := false
	if err := writeMaskedJSONValue(dec, &out, tok, &changed); err != nil {
		return nil, false
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, false
	}
	if !changed {
		return nil, false
	}
	return json.RawMessage(out.Bytes()), true
}

func writeMaskedJSONValue(dec *json.Decoder, out *bytes.Buffer, tok json.Token, changed *bool) error {
	switch value := tok.(type) {
	case json.Delim:
		switch value {
		case '{':
			return writeMaskedJSONObject(dec, out, changed)
		case '[':
			return writeMaskedJSONArray(dec, out, changed)
		default:
			return fmt.Errorf("unexpected JSON delimiter %q", value)
		}
	case string:
		encoded, err := json.Marshal(value)
		if err != nil {
			return err
		}
		out.Write(encoded)
		return nil
	case json.Number:
		out.WriteString(string(value))
		return nil
	case bool:
		if value {
			out.WriteString("true")
		} else {
			out.WriteString("false")
		}
		return nil
	case nil:
		out.WriteString("null")
		return nil
	default:
		return fmt.Errorf("unexpected JSON token %T", tok)
	}
}

func writeMaskedJSONObject(dec *json.Decoder, out *bytes.Buffer, changed *bool) error {
	out.WriteByte('{')
	first := true
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return err
		}
		key, ok := keyTok.(string)
		if !ok {
			return errors.New("JSON object key is not a string")
		}
		valueTok, err := dec.Token()
		if err != nil {
			return err
		}
		encodedKey, err := json.Marshal(key)
		if err != nil {
			return err
		}
		if !first {
			out.WriteByte(',')
		}
		first = false
		out.Write(encodedKey)
		out.WriteByte(':')
		if strings.EqualFold(key, "apiKey") {
			if secret, ok := valueTok.(string); ok && secret != "" {
				out.WriteString(`"` + maskedAPIKey + `"`)
				*changed = true
				continue
			}
		}
		if err := writeMaskedJSONValue(dec, out, valueTok, changed); err != nil {
			return err
		}
	}
	endTok, err := dec.Token()
	if err != nil {
		return err
	}
	if end, ok := endTok.(json.Delim); !ok || end != '}' {
		return errors.New("JSON object is not closed")
	}
	out.WriteByte('}')
	return nil
}

func writeMaskedJSONArray(dec *json.Decoder, out *bytes.Buffer, changed *bool) error {
	out.WriteByte('[')
	first := true
	for dec.More() {
		valueTok, err := dec.Token()
		if err != nil {
			return err
		}
		if !first {
			out.WriteByte(',')
		}
		first = false
		if err := writeMaskedJSONValue(dec, out, valueTok, changed); err != nil {
			return err
		}
	}
	endTok, err := dec.Token()
	if err != nil {
		return err
	}
	if end, ok := endTok.(json.Delim); !ok || end != ']' {
		return errors.New("JSON array is not closed")
	}
	out.WriteByte(']')
	return nil
}

func logsHandler(store *usage.Store) gin.HandlerFunc {
	return func(c *gin.Context) {
		f := usage.Filter{
			Provider: c.Query("provider"),
			Model:    c.Query("model"),
			Protocol: c.Query("protocol"),
			Status:   c.Query("status"),
			Limit:    parseLogsLimit(c.Query("limit")),
			Offset:   parseLogsOffset(c.Query("offset")),
		}
		// 单次加锁取得过滤总数与当前页，避免并发 Append/Reload 夹在两次读取之间。
		items, total := store.FilteredWithTotal(f)
		c.JSON(http.StatusOK, gin.H{"items": items, "total": total})
	}
}

// parseLogsLimit 把 limit 收敛到 [1, maxLogsLimit]；缺省、非法或非正数回落到默认值，避免变成不限量。
func parseLogsLimit(raw string) int {
	if raw == "" {
		return defaultLogsLimit
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		return defaultLogsLimit
	}
	if n > maxLogsLimit {
		return maxLogsLimit
	}
	return n
}

// parseLogsOffset 缺省、非法或负数一律按 0 处理。
func parseLogsOffset(raw string) int {
	if raw == "" {
		return 0
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 {
		return 0
	}
	return n
}

func usageHandler(store *usage.Store) gin.HandlerFunc {
	return func(c *gin.Context) {
		from, to, err := parseDateRange(c.Query("from"), c.Query("to"))
		if err != nil {
			writeAPIError(c, err)
			return
		}
		// 仅当 from/to 都未提供时才按 range 取预设；只给单边时保留开区间语义。
		if from == "" && to == "" {
			now := time.Now().In(time.Local)
			today := now.Format(dateLayout)
			switch c.Query("range") {
			case "", "today":
				from, to = today, today
			case "7d":
				from, to = now.AddDate(0, 0, -6).Format(dateLayout), today
			case "30d":
				from, to = now.AddDate(0, 0, -29).Format(dateLayout), today
			default:
				writeAPIError(c, &core.Error{Code: core.CodeInvalidRequest, Message: "range must be today, 7d, or 30d"})
				return
			}
		}
		groupBy := c.Query("groupBy")
		if groupBy == "" {
			groupBy = "day"
		}
		if !validGroupBy(groupBy) {
			writeAPIError(c, &core.Error{Code: core.CodeInvalidRequest, Message: "groupBy must be day, provider, model, protocol, or counter"})
			return
		}
		c.JSON(http.StatusOK, store.Aggregate(usage.Filter{From: from, To: to, GroupBy: groupBy}))
	}
}

func usageReloadHandler(store *usage.Store) gin.HandlerFunc {
	return func(c *gin.Context) {
		if err := store.Reload(); err != nil {
			writeAPIError(c, err)
			return
		}
		c.JSON(http.StatusOK, gin.H{"status": "ok"})
	}
}

func usageExportHandler(store *usage.Store) gin.HandlerFunc {
	return func(c *gin.Context) {
		from, to, err := parseDateRange(c.Query("from"), c.Query("to"))
		if err != nil {
			writeAPIError(c, err)
			return
		}
		// 与 /api/usage 不同：无 groupBy 导出明细，有才聚合。
		groupBy := c.Query("groupBy")
		if groupBy != "" && !validGroupBy(groupBy) {
			writeAPIError(c, &core.Error{Code: core.CodeInvalidRequest, Message: "groupBy must be day, provider, model, protocol, or counter"})
			return
		}
		out, err := store.ExportCSV(usage.Filter{From: from, To: to, GroupBy: groupBy})
		if err != nil {
			writeAPIError(c, err)
			return
		}
		c.Data(http.StatusOK, "text/csv; charset=utf-8", []byte(out))
	}
}

func validGroupBy(groupBy string) bool {
	switch groupBy {
	case "day", "provider", "model", "protocol", "counter":
		return true
	default:
		return false
	}
}

// parseDateRange 严格校验并规范化 from/to；只允许空值或 YYYY-MM-DD，且 from 不得晚于 to。
func parseDateRange(fromRaw, toRaw string) (string, string, error) {
	from, err := normalizeDate("from", fromRaw)
	if err != nil {
		return "", "", err
	}
	to, err := normalizeDate("to", toRaw)
	if err != nil {
		return "", "", err
	}
	// 规范化后的 YYYY-MM-DD 可直接按字典序比较。
	if from != "" && to != "" && from > to {
		return "", "", &core.Error{Code: core.CodeInvalidRequest, Message: "from must not be after to"}
	}
	return from, to, nil
}

func normalizeDate(name, raw string) (string, error) {
	if raw == "" {
		return "", nil
	}
	t, err := time.Parse(dateLayout, raw)
	if err != nil {
		return "", &core.Error{Code: core.CodeInvalidRequest, Message: fmt.Sprintf("%s must be a valid YYYY-MM-DD date", name)}
	}
	return t.Format(dateLayout), nil
}

func modelsHandler(svc core.Service, id string) gin.HandlerFunc {
	return func(c *gin.Context) {
		cat, err := svc.Catalog(c.Request.Context(), id)
		anthropicShape := c.GetHeader("anthropic-version") != ""
		if err != nil {
			ce := normalizeCoreError(err)
			status := gateway.HTTPStatusFor(ce.Code)
			if anthropicShape {
				c.JSON(status, gin.H{"type": "error", "error": gin.H{
					"type":    protocolErrorType(ce.Code),
					"message": ce.Message,
				}})
			} else {
				c.JSON(status, gin.H{"error": gin.H{
					"message": ce.Message,
					"type":    protocolErrorType(ce.Code),
					"code":    string(ce.Code),
				}})
			}
			return
		}
		created := cat.FetchedAt.Unix()
		if anthropicShape {
			data := make([]gin.H, 0, len(cat.Models))
			for _, m := range cat.Models {
				data = append(data, gin.H{
					"id":           m.ID,
					"type":         "model",
					"display_name": m.Name,
					"created_at":   created,
				})
			}
			first, last := "", ""
			if len(cat.Models) > 0 {
				first, last = cat.Models[0].ID, cat.Models[len(cat.Models)-1].ID
			}
			c.JSON(http.StatusOK, gin.H{
				"object":   "list",
				"data":     data,
				"first_id": first,
				"last_id":  last,
				"has_more": false,
			})
			return
		}
		data := make([]gin.H, 0, len(cat.Models))
		for _, m := range cat.Models {
			data = append(data, gin.H{
				"id":       m.ID,
				"object":   "model",
				"created":  created,
				"owned_by": "local",
			})
		}
		c.JSON(http.StatusOK, gin.H{"object": "list", "data": data})
	}
}

// protocolErrorType 与 protocol 适配器的错误类型映射保持一致（interfaces.md §5.1）。
func protocolErrorType(code core.ErrorCode) string {
	switch code {
	case core.CodeInvalidRequest, core.CodeUnsupported:
		return "invalid_request_error"
	case core.CodeNotFound, core.CodeProviderDisabled:
		return "not_found_error"
	case core.CodeNeedsLogin:
		return "authentication_error"
	case core.CodePermission:
		return "permission_error"
	case core.CodeRateLimited:
		return "rate_limit_error"
	default:
		return "api_error"
	}
}

// normalizeCoreError 把非 core.Error 与表外错误码收敛为 internal，避免泄露底层实现。
// 所有 internal 500 对外统一使用固定文案，不把底层错误文本（可能含本机路径）回显给客户端。
func normalizeCoreError(err error) *core.Error {
	var ce *core.Error
	if !errors.As(err, &ce) || ce == nil {
		return &core.Error{Code: core.CodeInternal, Message: "internal server error"}
	}
	switch ce.Code {
	case core.CodeInternal:
		return &core.Error{Code: core.CodeInternal, Message: "internal server error"}
	case core.CodeInvalidRequest, core.CodeUnsupported, core.CodeNotFound, core.CodeProviderDisabled,
		core.CodeNeedsLogin, core.CodePermission, core.CodeRateLimited, core.CodeUpstreamUnavailable:
		return ce
	default:
		return &core.Error{Code: core.CodeInternal, Message: "internal server error"}
	}
}

// writeAPIError 按 core.Code 映射状态码写出管理 API 的统一错误体。
func writeAPIError(c *gin.Context, err error) {
	ce := normalizeCoreError(err)
	c.JSON(gateway.HTTPStatusFor(ce.Code), gin.H{"error": gin.H{
		"code":    string(ce.Code),
		"message": ce.Message,
	}})
}

// authMiddleware 统一处理控制面与数据面鉴权：
//   - 数据面 /{provider}/v1/* 且该 provider 配置了 apiKey 时，用 provider key 覆盖 server.apiKey（其他路径不受影响）；
//   - 否则使用 server.apiKey；
//   - 有效 key 非空时只校验 key、不再校验 Host；有效 key 为空时仅允许回环 Host。
func authMiddleware(cfg *gateway.ConfigStore) gin.HandlerFunc {
	return func(c *gin.Context) {
		current := cfg.Get()
		key := current.Server.APIKey
		if providerID := providerIDFromPath(c.Request.URL.Path); providerID != "" {
			if override := gateway.CommonOf(current.Providers[providerID]).APIKey; override != "" {
				key = override
			}
		}
		if key != "" {
			if !requestHasAPIKey(c.Request, key) {
				c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": gin.H{
					"code":    string(core.CodeNeedsLogin),
					"message": "invalid access token",
				}})
				return
			}
			c.Next()
			return
		}
		if !IsLoopback(hostWithoutPort(c.Request.Host)) {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": gin.H{
				"code":    string(core.CodePermission),
				"message": "invalid Host header",
			}})
			return
		}
		if !loopbackOriginAllowed(c.Request) {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": gin.H{
				"code":    string(core.CodePermission),
				"message": "invalid Origin header",
			}})
			return
		}
		c.Next()
	}
}

// bodyLimitMiddleware 为数据面与 PUT /api/config 包装 MaxBytesReader；协议层会把读取超限映射为 400 invalid_request。
func bodyLimitMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		var limit int64
		switch {
		case providerIDFromPath(c.Request.URL.Path) != "":
			limit = maxDataPlaneBodyBytes
		case c.Request.Method == http.MethodPut && c.Request.URL.Path == "/api/config",
			c.Request.Method == http.MethodPost && c.Request.URL.Path == "/api/providers",
			c.Request.Method == http.MethodPut && strings.HasPrefix(c.Request.URL.Path, "/api/providers/"):
			limit = maxConfigBodyBytes
		}
		if limit > 0 && c.Request.Body != nil {
			c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, limit)
		}
		c.Next()
	}
}

// providerIDFromPath 提取 /{provider}/v1/... 中的 provider id；是否已注册由调用方/路由决定。
func providerIDFromPath(path string) string {
	parts := strings.SplitN(strings.TrimPrefix(path, "/"), "/", 3)
	if len(parts) < 2 || parts[1] != "v1" {
		return ""
	}
	return parts[0]
}

func requestHasAPIKey(r *http.Request, key string) bool {
	const bearerPrefix = "Bearer "
	if auth := r.Header.Get("Authorization"); len(auth) > len(bearerPrefix) && strings.EqualFold(auth[:len(bearerPrefix)], bearerPrefix) {
		if subtle.ConstantTimeCompare([]byte(auth[len(bearerPrefix):]), []byte(key)) == 1 {
			return true
		}
	}
	if provided := r.Header.Get("X-Api-Key"); provided != "" && subtle.ConstantTimeCompare([]byte(provided), []byte(key)) == 1 {
		return true
	}
	return false
}

// loopbackOriginAllowed protects the no-token loopback mode from cross-site browser requests:
// the Host header check alone allows a page on another origin to POST with a simple request.
// Non-browser clients normally send no Origin; when one is present it must match this loopback host
// and port exactly (same-origin), including the absence of opaque origins such as "null".
func loopbackOriginAllowed(r *http.Request) bool {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil || u.User != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	if !strings.EqualFold(u.Host, r.Host) {
		return false
	}
	return IsLoopback(hostWithoutPort(u.Host))
}

func hostWithoutPort(raw string) string {
	if host, _, err := net.SplitHostPort(raw); err == nil {
		return host
	}
	return raw
}

// IsLoopback 判断监听地址或 Host 头是否属于允许的回环主机：localhost、127.0.0.1、::1。
// 比较前去掉 IPv6 方括号并忽略大小写，调用方需自行去掉端口（见 hostWithoutPort）。
func IsLoopback(host string) bool {
	host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	switch strings.ToLower(host) {
	case "localhost", "127.0.0.1", "::1":
		return true
	default:
		return false
	}
}

// NormalizeHost 把配置/CLI 里的监听主机归一化为 net.JoinHostPort 可接受的形式：
// 去掉一层成对的 IPv6 方括号（"[::1]" → "::1"），避免拼出 "[[::1]]:5678" 这类非法地址。
// 只有最外层是成对方括号且内部不再含方括号时才剥离；"[[::1]]" 这类畸形输入保持原样，
// 交由 ValidListenHost 拒绝。
func NormalizeHost(host string) string {
	host = strings.TrimSpace(host)
	if len(host) >= 2 && host[0] == '[' && host[len(host)-1] == ']' {
		inner := host[1 : len(host)-1]
		if !strings.ContainsAny(inner, "[]") {
			return inner
		}
	}
	return host
}
