package usage

import (
	"fmt"
	"math"
	"testing"
	"time"
)

// newAggregateTestStore 用固定时区、固定时钟和固定数据集，避免测试受系统时间影响。
func newAggregateTestStore(t *testing.T) *Store {
	t.Helper()
	useTestLocalZone(t, 8*60*60)
	now := time.Date(2026, 5, 10, 12, 0, 0, 0, time.Local)
	s := newTestStore(t, t.TempDir(), 90, now)
	records := []UsageRecord{
		{
			ID: "a", Time: time.Date(2026, 5, 9, 10, 0, 0, 0, time.Local),
			Provider: "p1", Protocol: "openai", Model: "m1", Counter: "heuristic-v1",
			Status: "ok", InputTokens: 10, OutputTokens: 5, DurationMs: 100, FirstTokenMs: 20,
		},
		{
			ID: "b", Time: time.Date(2026, 5, 9, 11, 0, 0, 0, time.Local),
			Provider: "p1", Protocol: "anthropic", Model: "m2", Counter: "heuristic-v1",
			Status: "error", InputTokens: 20, OutputTokens: 10, DurationMs: 200, FirstTokenMs: 40,
		},
		{
			ID: "c", Time: time.Date(2026, 5, 10, 0, 10, 0, 0, time.Local), // UTC 仍是 5 月 9 日。
			Provider: "p2", Protocol: "openai", Model: "m1", Counter: "heuristic-v2",
			Status: "ok", InputTokens: 30, OutputTokens: 15, DurationMs: 300, FirstTokenMs: 60,
		},
		{
			ID: "d", Time: time.Date(2026, 5, 10, 12, 0, 0, 0, time.Local),
			Provider: "p1", Protocol: "openai", Model: "m1", Counter: "heuristic-v1",
			Status: "ok", InputTokens: 40, OutputTokens: 20, DurationMs: 400, FirstTokenMs: 80,
		},
		{
			ID: "e", Time: time.Date(2026, 5, 10, 13, 0, 0, 0, time.Local),
			Provider: "p2", Protocol: "anthropic", Model: "m3", Counter: "heuristic-v2",
			Status: "cancelled", InputTokens: 0, OutputTokens: 5, DurationMs: 500, FirstTokenMs: 100,
		},
	}
	for _, r := range records {
		if err := s.Append(r); err != nil {
			t.Fatalf("Append %s: %v", r.ID, err)
		}
	}
	return s
}

func assertAggregateEqual(t *testing.T, label string, got, want UsageAggregate) {
	t.Helper()
	if got.Requests != want.Requests ||
		got.Errors != want.Errors ||
		got.Cancelled != want.Cancelled ||
		got.InputTokens != want.InputTokens ||
		got.OutputTokens != want.OutputTokens ||
		got.TotalTokens != want.TotalTokens {
		t.Errorf("%s aggregate: got %+v, want %+v", label, got, want)
	}
	if math.Abs(got.AvgDurationMs-want.AvgDurationMs) > 1e-9 ||
		math.Abs(got.AvgFirstTokenMs-want.AvgFirstTokenMs) > 1e-9 {
		t.Errorf("%s averages: got %+v, want %+v", label, got, want)
	}
}

func assertBucketEqual(t *testing.T, label string, got, want UsageBucket) {
	t.Helper()
	if got.Date != want.Date ||
		got.Provider != want.Provider ||
		got.Model != want.Model ||
		got.Protocol != want.Protocol ||
		got.Counter != want.Counter {
		t.Errorf("%s dimensions: got %+v, want %+v", label, got, want)
	}
	assertAggregateEqual(t, label, got.UsageAggregate, want.UsageAggregate)
}

func assertBucketsEqual(t *testing.T, label string, got, want []UsageBucket) {
	t.Helper()
	if len(got) != len(want) {
		t.Errorf("%s length: got %d, want %d; got=%+v", label, len(got), len(want), got)
	}
	for i := 0; i < len(got) && i < len(want); i++ {
		assertBucketEqual(t, fmt.Sprintf("%s[%d]", label, i), got[i], want[i])
	}
}

func TestAggregateTotalsAndAllDimensions(t *testing.T) {
	s := newAggregateTestStore(t)
	sum := s.Aggregate(Filter{})

	assertAggregateEqual(t, "total", sum.Total, UsageAggregate{
		Requests: 5, Errors: 1, Cancelled: 1,
		InputTokens: 100, OutputTokens: 55, TotalTokens: 155,
		AvgDurationMs: 300, AvgFirstTokenMs: 60,
	})

	assertBucketsEqual(t, "byDay", sum.ByDay, []UsageBucket{
		{
			Date: "2026-05-09", Provider: "*", Model: "*", Protocol: "*", Counter: "*",
			UsageAggregate: UsageAggregate{
				Requests: 2, Errors: 1, InputTokens: 30, OutputTokens: 15, TotalTokens: 45,
				AvgDurationMs: 150, AvgFirstTokenMs: 30,
			},
		},
		{
			Date: "2026-05-10", Provider: "*", Model: "*", Protocol: "*", Counter: "*",
			UsageAggregate: UsageAggregate{
				Requests: 3, Cancelled: 1, InputTokens: 70, OutputTokens: 40, TotalTokens: 110,
				AvgDurationMs: 400, AvgFirstTokenMs: 80,
			},
		},
	})

	assertBucketsEqual(t, "byProvider", sum.ByProvider, []UsageBucket{
		{
			Date: "*", Provider: "p1", Model: "*", Protocol: "*", Counter: "*",
			UsageAggregate: UsageAggregate{
				Requests: 3, Errors: 1, InputTokens: 70, OutputTokens: 35, TotalTokens: 105,
				AvgDurationMs: 700.0 / 3.0, AvgFirstTokenMs: 140.0 / 3.0,
			},
		},
		{
			Date: "*", Provider: "p2", Model: "*", Protocol: "*", Counter: "*",
			UsageAggregate: UsageAggregate{
				Requests: 2, Cancelled: 1, InputTokens: 30, OutputTokens: 20, TotalTokens: 50,
				AvgDurationMs: 400, AvgFirstTokenMs: 80,
			},
		},
	})

	assertBucketsEqual(t, "byModel", sum.ByModel, []UsageBucket{
		{
			Date: "*", Provider: "*", Model: "m1", Protocol: "*", Counter: "*",
			UsageAggregate: UsageAggregate{
				Requests: 3, InputTokens: 80, OutputTokens: 40, TotalTokens: 120,
				AvgDurationMs: 800.0 / 3.0, AvgFirstTokenMs: 160.0 / 3.0,
			},
		},
		{
			Date: "*", Provider: "*", Model: "m2", Protocol: "*", Counter: "*",
			UsageAggregate: UsageAggregate{
				Requests: 1, Errors: 1, InputTokens: 20, OutputTokens: 10, TotalTokens: 30,
				AvgDurationMs: 200, AvgFirstTokenMs: 40,
			},
		},
		{
			Date: "*", Provider: "*", Model: "m3", Protocol: "*", Counter: "*",
			UsageAggregate: UsageAggregate{
				Requests: 1, Cancelled: 1, InputTokens: 0, OutputTokens: 5, TotalTokens: 5,
				AvgDurationMs: 500, AvgFirstTokenMs: 100,
			},
		},
	})

	assertBucketsEqual(t, "byProtocol", sum.ByProtocol, []UsageBucket{
		{
			Date: "*", Provider: "*", Model: "*", Protocol: "anthropic", Counter: "*",
			UsageAggregate: UsageAggregate{
				Requests: 2, Errors: 1, Cancelled: 1, InputTokens: 20, OutputTokens: 15, TotalTokens: 35,
				AvgDurationMs: 350, AvgFirstTokenMs: 70,
			},
		},
		{
			Date: "*", Provider: "*", Model: "*", Protocol: "openai", Counter: "*",
			UsageAggregate: UsageAggregate{
				Requests: 3, InputTokens: 80, OutputTokens: 40, TotalTokens: 120,
				AvgDurationMs: 800.0 / 3.0, AvgFirstTokenMs: 160.0 / 3.0,
			},
		},
	})
}

func TestAggregateGroupByOnlySelectsItems(t *testing.T) {
	s := newAggregateTestStore(t)
	all := s.Aggregate(Filter{})
	byCounter := []UsageBucket{
		{
			Date: "*", Provider: "*", Model: "*", Protocol: "*", Counter: "heuristic-v1",
			UsageAggregate: UsageAggregate{
				Requests: 3, Errors: 1, InputTokens: 70, OutputTokens: 35, TotalTokens: 105,
				AvgDurationMs: 700.0 / 3.0, AvgFirstTokenMs: 140.0 / 3.0,
			},
		},
		{
			Date: "*", Provider: "*", Model: "*", Protocol: "*", Counter: "heuristic-v2",
			UsageAggregate: UsageAggregate{
				Requests: 2, Cancelled: 1, InputTokens: 30, OutputTokens: 20, TotalTokens: 50,
				AvgDurationMs: 400, AvgFirstTokenMs: 80,
			},
		},
	}

	tests := []struct {
		name    string
		groupBy string
		want    []UsageBucket
	}{
		{name: "default is day", groupBy: "", want: all.ByDay},
		{name: "day", groupBy: "day", want: all.ByDay},
		{name: "provider", groupBy: "provider", want: all.ByProvider},
		{name: "model", groupBy: "model", want: all.ByModel},
		{name: "protocol", groupBy: "protocol", want: all.ByProtocol},
		{name: "counter", groupBy: "counter", want: byCounter},
		{name: "unknown falls back to day", groupBy: "bogus", want: all.ByDay},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := s.Aggregate(Filter{GroupBy: tc.groupBy})
			assertAggregateEqual(t, "total", got.Total, all.Total)
			assertBucketsEqual(t, "byDay", got.ByDay, all.ByDay)
			assertBucketsEqual(t, "byProvider", got.ByProvider, all.ByProvider)
			assertBucketsEqual(t, "byModel", got.ByModel, all.ByModel)
			assertBucketsEqual(t, "byProtocol", got.ByProtocol, all.ByProtocol)
			assertBucketsEqual(t, "items", got.Items, tc.want)
		})
	}
}

func TestAggregateAppliesFiltersAndIgnoresPaging(t *testing.T) {
	s := newAggregateTestStore(t)

	byProvider := s.Aggregate(Filter{Provider: "p1"})
	assertAggregateEqual(t, "provider-filtered total", byProvider.Total, UsageAggregate{
		Requests: 3, Errors: 1, InputTokens: 70, OutputTokens: 35, TotalTokens: 105,
		AvgDurationMs: 700.0 / 3.0, AvgFirstTokenMs: 140.0 / 3.0,
	})
	assertBucketsEqual(t, "provider-filtered byDay", byProvider.ByDay, []UsageBucket{
		{
			Date: "2026-05-09", Provider: "*", Model: "*", Protocol: "*", Counter: "*",
			UsageAggregate: UsageAggregate{
				Requests: 2, Errors: 1, InputTokens: 30, OutputTokens: 15, TotalTokens: 45,
				AvgDurationMs: 150, AvgFirstTokenMs: 30,
			},
		},
		{
			Date: "2026-05-10", Provider: "*", Model: "*", Protocol: "*", Counter: "*",
			UsageAggregate: UsageAggregate{
				Requests: 1, InputTokens: 40, OutputTokens: 20, TotalTokens: 60,
				AvgDurationMs: 400, AvgFirstTokenMs: 80,
			},
		},
	})
	assertBucketsEqual(t, "provider-filtered byProvider", byProvider.ByProvider, []UsageBucket{
		{
			Date: "*", Provider: "p1", Model: "*", Protocol: "*", Counter: "*",
			UsageAggregate: UsageAggregate{
				Requests: 3, Errors: 1, InputTokens: 70, OutputTokens: 35, TotalTokens: 105,
				AvgDurationMs: 700.0 / 3.0, AvgFirstTokenMs: 140.0 / 3.0,
			},
		},
	})

	byDate := s.Aggregate(Filter{From: "2026-05-10", To: "2026-05-10"})
	assertAggregateEqual(t, "date-filtered total", byDate.Total, UsageAggregate{
		Requests: 3, Cancelled: 1, InputTokens: 70, OutputTokens: 40, TotalTokens: 110,
		AvgDurationMs: 400, AvgFirstTokenMs: 80,
	})
	assertBucketsEqual(t, "date-filtered byDay", byDate.ByDay, []UsageBucket{
		{
			Date: "2026-05-10", Provider: "*", Model: "*", Protocol: "*", Counter: "*",
			UsageAggregate: UsageAggregate{
				Requests: 3, Cancelled: 1, InputTokens: 70, OutputTokens: 40, TotalTokens: 110,
				AvgDurationMs: 400, AvgFirstTokenMs: 80,
			},
		},
	})

	full := s.Aggregate(Filter{})
	paged := s.Aggregate(Filter{Limit: 1, Offset: 2})
	assertAggregateEqual(t, "paged total", paged.Total, full.Total)
	assertBucketsEqual(t, "paged byDay", paged.ByDay, full.ByDay)
	assertBucketsEqual(t, "paged byProvider", paged.ByProvider, full.ByProvider)
	assertBucketsEqual(t, "paged byModel", paged.ByModel, full.ByModel)
	assertBucketsEqual(t, "paged byProtocol", paged.ByProtocol, full.ByProtocol)
	assertBucketsEqual(t, "paged items", paged.Items, full.Items)
}

func TestAggregateEmptyResultUsesEmptySlices(t *testing.T) {
	s := newAggregateTestStore(t)
	sum := s.Aggregate(Filter{From: "2030-01-01", To: "2030-01-01"})
	assertAggregateEqual(t, "empty total", sum.Total, UsageAggregate{})
	buckets := map[string][]UsageBucket{
		"byDay":      sum.ByDay,
		"byProvider": sum.ByProvider,
		"byModel":    sum.ByModel,
		"byProtocol": sum.ByProtocol,
		"items":      sum.Items,
	}
	for name, got := range buckets {
		if got == nil {
			t.Errorf("%s must be a non-nil empty slice", name)
		}
		if len(got) != 0 {
			t.Errorf("%s: got %d buckets, want 0", name, len(got))
		}
	}
}
