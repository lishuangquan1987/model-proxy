// Package providers 定义 provider 插件的注册项与构造依赖。
package providers

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"sort"
	"strings"

	"github.com/lishuangquan/model-proxy/internal/core"
	"github.com/lishuangquan/model-proxy/internal/discovery"
)

// Deps 是构造单个 provider 所需的进程级依赖。
type Deps struct {
	Logger     *slog.Logger
	HTTPClient *http.Client
	DataDir    string // <dataDir>/providers/<id>，本 provider 私有目录
	// CurrentConfig 可选：读取该 provider 当前配置块（已去掉 enabled）的最新值。
	// 为 nil 时使用 New 收到的那份 raw；配置可在运行中热更新的 provider 用它读取最新配置。
	CurrentConfig func() json.RawMessage
}

// Plugin 是 provider 的注册项；New 为 nil 表示只发现、暂不可用。
type Plugin struct {
	Kind   discovery.Kind
	New    func(deps Deps, raw json.RawMessage) (core.Provider, error) // raw 为去掉 enabled 后的 config.providers[id]
	Detect discovery.Detector                                          // 可为 nil
}

// Driver 是可由配置声明实例化的 provider 实现（例如某种上游协议的适配器）。
// 固定内置来源使用 Plugin；providers.<id>.type 选择 Driver，由 Driver.New 构造该实例。
type Driver interface {
	Type() string
	New(id string, deps Deps, config json.RawMessage) (core.Provider, error)
}

// Definition 是配置声明型 provider 的通用外壳：type 选择实现，config 是该实现的配置块。
type Definition struct {
	Type   string          `json:"type"`
	Config json.RawMessage `json:"config"`
}

// DynamicInstance 是从 providers 配置解析出的一个配置声明型 provider 实例。
type DynamicInstance struct {
	ID     string
	Driver Driver
	Config json.RawMessage
}

// DriverMap 把 Driver 按 Type 建索引；空类型或重复类型返回错误。
func DriverMap(drivers ...Driver) (map[string]Driver, error) {
	out := make(map[string]Driver, len(drivers))
	for _, driver := range drivers {
		if driver == nil {
			continue
		}
		typ := strings.TrimSpace(driver.Type())
		if typ == "" {
			return nil, errors.New("provider driver has empty type")
		}
		if _, exists := out[typ]; exists {
			return nil, fmt.Errorf("duplicate provider driver type %q", typ)
		}
		out[typ] = driver
	}
	return out, nil
}

// DecodeDefinition 解析 providers.<id> 的 type/config 外壳。
// ok=false 表示该配置块不是配置声明实例（没有非空 type，包括固定内置与旧未知配置）。
func DecodeDefinition(raw json.RawMessage) (Definition, bool, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return Definition{}, false, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &fields); err != nil || fields == nil {
		return Definition{}, false, nil
	}
	typeRaw, hasType, err := foldField(fields, "type")
	if err != nil {
		return Definition{}, false, err
	}
	if !hasType {
		return Definition{}, false, nil
	}
	trimmedType := bytes.TrimSpace(typeRaw)
	if len(trimmedType) == 0 || bytes.Equal(trimmedType, []byte("null")) {
		return Definition{}, false, nil
	}
	var typ string
	if err := json.Unmarshal(typeRaw, &typ); err != nil {
		return Definition{}, false, errors.New("provider type must be a string")
	}
	typ = strings.TrimSpace(typ)
	if typ == "" {
		return Definition{}, false, nil
	}
	configRaw, hasConfig, err := foldField(fields, "config")
	if err != nil {
		return Definition{}, false, err
	}
	if !hasConfig {
		configRaw = json.RawMessage(`{}`)
	}
	return Definition{Type: typ, Config: append(json.RawMessage(nil), configRaw...)}, true, nil
}

var instanceIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,62}$`)

// reservedInstanceIDs 是不能用作配置声明型 Provider ID 的保留路径段。
var reservedInstanceIDs = map[string]struct{}{
	"api": {}, "healthz": {}, "assets": {}, "static": {}, "v1": {},
}

// ValidInstanceID 约束配置声明的 provider ID 可用于 URL 路径段与同一实例空间。
func ValidInstanceID(id string) bool { return instanceIDPattern.MatchString(id) }

// ReservedInstanceID reports whether id 是保留路径段（大小写不敏感），不能用作 Provider ID。
func ReservedInstanceID(id string) bool {
	_, ok := reservedInstanceIDs[strings.ToLower(strings.TrimSpace(id))]
	return ok
}

// foldField 从 JSON 对象字段中按大小写不敏感取键。精确小写键优先；若只有大小写变体且
// 存在多个（例如 "type" 与 "TYPE" 同时出现），返回歧义错误而不是随机命中某个值。
func foldField(fields map[string]json.RawMessage, name string) (json.RawMessage, bool, error) {
	if value, ok := fields[name]; ok {
		return value, true, nil
	}
	var foundKey string
	var foundValue json.RawMessage
	for key, value := range fields {
		if !strings.EqualFold(key, name) {
			continue
		}
		if foundKey != "" {
			return nil, false, fmt.Errorf("ambiguous case-variant keys %q and %q", foundKey, key)
		}
		foundKey = key
		foundValue = value
	}
	if foundKey == "" {
		return nil, false, nil
	}
	return foundValue, true, nil
}

// ResolveDynamic 返回 providers 中非内置、带 type 的配置声明实例（按 ID 排序）。
// 非内置但没有 type 的未知配置块被忽略；非法 ID、保留路径 ID、与内置 Provider 仅大小写不同的 ID、
// 未知 type 或类型字段非法返回错误。
func ResolveDynamic(providersConfig map[string]json.RawMessage, builtinIDs map[string]struct{}, drivers map[string]Driver) ([]DynamicInstance, error) {
	builtinFold := make(map[string]string, len(builtinIDs))
	for id := range builtinIDs {
		builtinFold[strings.ToLower(id)] = id
	}
	ids := make([]string, 0, len(providersConfig))
	for id := range providersConfig {
		if _, builtin := builtinIDs[id]; builtin {
			continue
		}
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := make([]DynamicInstance, 0, len(ids))
	for _, id := range ids {
		def, ok, err := DecodeDefinition(providersConfig[id])
		if err != nil {
			return nil, fmt.Errorf("providers.%s: %w", id, err)
		}
		if !ok {
			continue
		}
		if !ValidInstanceID(id) {
			return nil, fmt.Errorf("providers.%s: provider id must match [A-Za-z0-9][A-Za-z0-9._-]{0,62}", id)
		}
		if ReservedInstanceID(id) {
			return nil, fmt.Errorf("providers.%s: provider id is a reserved path", id)
		}
		if builtin, ok := builtinFold[strings.ToLower(id)]; ok {
			return nil, fmt.Errorf("providers.%s: provider id conflicts with builtin provider %q (ids are case-insensitive for builtins)", id, builtin)
		}
		driver, exists := drivers[def.Type]
		if !exists {
			return nil, fmt.Errorf("providers.%s: unknown provider type %q", id, def.Type)
		}
		out = append(out, DynamicInstance{ID: id, Driver: driver, Config: def.Config})
	}
	return out, nil
}
