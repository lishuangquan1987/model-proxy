package usage

import (
	"sort"
	"time"
)

// UsageAggregate 是请求、token 与耗时指标汇总。
type UsageAggregate struct {
	Requests        int     `json:"requests"`
	Errors          int     `json:"errors"`
	Cancelled       int     `json:"cancelled"`
	InputTokens     int     `json:"inputTokens"`
	OutputTokens    int     `json:"outputTokens"`
	TotalTokens     int     `json:"totalTokens"`
	AvgDurationMs   float64 `json:"avgDurationMs"`
	AvgFirstTokenMs float64 `json:"avgFirstTokenMs"`
}

// UsageBucket 是带分组维度的汇总；未参与分组的维度为 "*"。
type UsageBucket struct {
	Date     string `json:"date"`
	Provider string `json:"provider"`
	Model    string `json:"model"`
	Protocol string `json:"protocol"`
	Counter  string `json:"counter"`
	UsageAggregate
}

// UsageSummaryView 是用量接口的固定响应结构。
type UsageSummaryView struct {
	Total      UsageAggregate `json:"total"`
	ByDay      []UsageBucket  `json:"byDay"`
	ByProvider []UsageBucket  `json:"byProvider"`
	ByModel    []UsageBucket  `json:"byModel"`
	ByProtocol []UsageBucket  `json:"byProtocol"`
	Items      []UsageBucket  `json:"items"`
}

func addTo(a *UsageAggregate, r UsageRecord) {
	a.Requests++
	if r.Status == "error" {
		a.Errors++
	}
	if r.Status == "cancelled" {
		a.Cancelled++
	}
	a.InputTokens += r.InputTokens
	a.OutputTokens += r.OutputTokens
	a.AvgDurationMs += float64(r.DurationMs)
	a.AvgFirstTokenMs += float64(r.FirstTokenMs)
}

func finalize(a *UsageAggregate) {
	a.TotalTokens = a.InputTokens + a.OutputTokens
	if a.Requests > 0 {
		a.AvgDurationMs /= float64(a.Requests)
		a.AvgFirstTokenMs /= float64(a.Requests)
	}
}

// Aggregate 汇总所有符合过滤条件的记录；Limit/Offset 只用于明细分页，不影响汇总或分组。
func (s *Store) Aggregate(f Filter) UsageSummaryView {
	records := s.matching(f)
	var sum UsageSummaryView
	byDay, byProvider, byModel, byProtocol := map[string]*UsageBucket{}, map[string]*UsageBucket{}, map[string]*UsageBucket{}, map[string]*UsageBucket{}
	bucket := func(m map[string]*UsageBucket, key string, initial UsageBucket) *UsageBucket {
		if b, ok := m[key]; ok {
			return b
		}
		b := initial
		m[key] = &b
		return &b
	}
	for _, r := range records {
		addTo(&sum.Total, r)
		day := r.Time.In(time.Local).Format(dateLayout)
		b := bucket(byDay, day, UsageBucket{Date: day, Provider: "*", Model: "*", Protocol: "*", Counter: "*"})
		addTo(&b.UsageAggregate, r)
		b = bucket(byProvider, r.Provider, UsageBucket{Date: "*", Provider: r.Provider, Model: "*", Protocol: "*", Counter: "*"})
		addTo(&b.UsageAggregate, r)
		b = bucket(byModel, r.Model, UsageBucket{Date: "*", Provider: "*", Model: r.Model, Protocol: "*", Counter: "*"})
		addTo(&b.UsageAggregate, r)
		b = bucket(byProtocol, r.Protocol, UsageBucket{Date: "*", Provider: "*", Model: "*", Protocol: r.Protocol, Counter: "*"})
		addTo(&b.UsageAggregate, r)
	}
	finalize(&sum.Total)
	sum.ByDay = sortedBuckets(byDay)
	sum.ByProvider = sortedBuckets(byProvider)
	sum.ByModel = sortedBuckets(byModel)
	sum.ByProtocol = sortedBuckets(byProtocol)

	switch f.GroupBy {
	case "provider":
		sum.Items = sum.ByProvider
	case "model":
		sum.Items = sum.ByModel
	case "protocol":
		sum.Items = sum.ByProtocol
	case "counter":
		byCounter := map[string]*UsageBucket{}
		for _, r := range records {
			b := bucket(byCounter, r.Counter, UsageBucket{Date: "*", Provider: "*", Model: "*", Protocol: "*", Counter: r.Counter})
			addTo(&b.UsageAggregate, r)
		}
		sum.Items = sortedBuckets(byCounter)
	default:
		// 未指定或未知的 GroupBy 按 day 处理，与接口默认分组一致。
		sum.Items = sum.ByDay
	}
	return sum
}

func sortedBuckets(m map[string]*UsageBucket) []UsageBucket {
	out := make([]UsageBucket, 0, len(m))
	for _, b := range m {
		finalize(&b.UsageAggregate)
		out = append(out, *b)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Date != b.Date {
			return a.Date < b.Date
		}
		if a.Provider != b.Provider {
			return a.Provider < b.Provider
		}
		if a.Model != b.Model {
			return a.Model < b.Model
		}
		if a.Protocol != b.Protocol {
			return a.Protocol < b.Protocol
		}
		return a.Counter < b.Counter
	})
	return out
}
