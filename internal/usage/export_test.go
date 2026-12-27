package usage

import (
	"encoding/csv"
	"reflect"
	"strings"
	"testing"
	"time"
)

var detailCSVHeader = []string{
	"id", "time", "provider", "protocol", "requestedModel", "model",
	"inputTokens", "outputTokens", "counter", "stream", "status",
	"httpStatus", "errorCode", "errorSummary", "durationMs", "firstTokenMs",
}

var aggregateCSVHeader = []string{
	"date", "provider", "model", "protocol", "counter", "requests",
	"input_tokens", "output_tokens", "total_tokens", "avg_duration_ms", "avg_first_token_ms",
}

func parseCSV(t *testing.T, text string) [][]string {
	t.Helper()
	rows, err := csv.NewReader(strings.NewReader(text)).ReadAll()
	if err != nil {
		t.Fatalf("parse CSV: %v\n%s", err, text)
	}
	return rows
}

func TestExportDetailCSVColumnsOrderAndUTC(t *testing.T) {
	useTestLocalZone(t, 8*60*60)
	now := time.Date(2026, 5, 10, 12, 0, 0, 0, time.Local)
	s := newTestStore(t, t.TempDir(), 90, now)

	okRec := UsageRecord{
		ID: "ok-1", Time: time.Date(2026, 5, 9, 23, 0, 0, 0, time.Local),
		Provider: "p1", Protocol: "openai", RequestedModel: "alias-a", Model: "m1",
		InputTokens: 11, OutputTokens: 7, Counter: "heuristic-v1",
		Stream: true, Status: "ok", HTTPStatus: 200, DurationMs: 150, FirstTokenMs: 25,
	}
	errRec := UsageRecord{
		ID: "err-2", Time: time.Date(2026, 5, 10, 1, 0, 0, 0, time.Local),
		Provider: "p2", Protocol: "anthropic", RequestedModel: "alias-b", Model: "m2",
		InputTokens: 20, OutputTokens: 0, Counter: "heuristic-v2",
		Stream: false, Status: "error", HTTPStatus: 429,
		ErrorCode: "rate_limited", ErrorSummary: "quota, \"slow\"\nretry",
		DurationMs: 300, FirstTokenMs: 0,
	}
	for _, r := range []UsageRecord{okRec, errRec} {
		if err := s.Append(r); err != nil {
			t.Fatalf("Append %s: %v", r.ID, err)
		}
	}

	text, err := s.ExportCSV(Filter{})
	if err != nil {
		t.Fatalf("ExportCSV: %v", err)
	}
	want := [][]string{
		detailCSVHeader,
		{
			"err-2", "2026-05-09T17:00:00Z", "p2", "anthropic", "alias-b", "m2",
			"20", "0", "heuristic-v2", "false", "error", "429",
			"rate_limited", "quota, \"slow\"\nretry", "300", "0",
		},
		{
			"ok-1", "2026-05-09T15:00:00Z", "p1", "openai", "alias-a", "m1",
			"11", "7", "heuristic-v1", "true", "ok", "200", "", "", "150", "25",
		},
	}
	if got := parseCSV(t, text); !reflect.DeepEqual(got, want) {
		t.Fatalf("detail CSV:\n got %#v\nwant %#v", got, want)
	}

	filteredText, err := s.ExportCSV(Filter{Provider: "p1", Limit: 1})
	if err != nil {
		t.Fatalf("ExportCSV filtered: %v", err)
	}
	wantFiltered := [][]string{detailCSVHeader, want[2]}
	if got := parseCSV(t, filteredText); !reflect.DeepEqual(got, wantFiltered) {
		t.Fatalf("filtered detail CSV:\n got %#v\nwant %#v", got, wantFiltered)
	}
}

func TestExportCSVNeutralizesSpreadsheetFormulas(t *testing.T) {
	now := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	s := newTestStore(t, t.TempDir(), 90, now)
	rec := UsageRecord{
		ID: "=1+1", Time: now, Provider: "=HYPERLINK(\"http://evil\")", Protocol: "\t=2+2",
		RequestedModel: " +SUM(A1:A2)", Model: " @cmd", Counter: "\r+3", Status: "-4",
		ErrorCode: "+5", ErrorSummary: "  =6", HTTPStatus: 200,
	}
	if err := s.Append(rec); err != nil {
		t.Fatal(err)
	}
	detailText, err := s.ExportCSV(Filter{})
	if err != nil {
		t.Fatal(err)
	}
	rows := parseCSV(t, detailText)
	if len(rows) != 2 {
		t.Fatalf("detail rows = %#v", rows)
	}
	row := rows[1]
	for _, idx := range []int{0, 2, 3, 4, 5, 8, 10, 12, 13} {
		if !strings.HasPrefix(row[idx], "'") {
			t.Fatalf("detail column %d was not neutralized: %q", idx, row[idx])
		}
	}
	if row[1] != now.Format(time.RFC3339) {
		t.Fatalf("time column changed: %q", row[1])
	}

	aggText, err := s.ExportCSV(Filter{GroupBy: "provider"})
	if err != nil {
		t.Fatal(err)
	}
	agg := parseCSV(t, aggText)
	if len(agg) != 2 || !strings.HasPrefix(agg[1][1], "'") {
		t.Fatalf("aggregate provider was not neutralized: %#v", agg)
	}
}

func TestExportAggregateCSVRowsAndColumns(t *testing.T) {
	s := newAggregateTestStore(t)
	tests := []struct {
		name    string
		groupBy string
		rows    [][]string
	}{
		{
			name:    "by day",
			groupBy: "day",
			rows: [][]string{
				{"2026-05-09", "*", "*", "*", "*", "2", "30", "15", "45", "150.00", "30.00"},
				{"2026-05-10", "*", "*", "*", "*", "3", "70", "40", "110", "400.00", "80.00"},
			},
		},
		{
			name:    "by provider",
			groupBy: "provider",
			rows: [][]string{
				{"*", "p1", "*", "*", "*", "3", "70", "35", "105", "233.33", "46.67"},
				{"*", "p2", "*", "*", "*", "2", "30", "20", "50", "400.00", "80.00"},
			},
		},
		{
			name:    "by model",
			groupBy: "model",
			rows: [][]string{
				{"*", "*", "m1", "*", "*", "3", "80", "40", "120", "266.67", "53.33"},
				{"*", "*", "m2", "*", "*", "1", "20", "10", "30", "200.00", "40.00"},
				{"*", "*", "m3", "*", "*", "1", "0", "5", "5", "500.00", "100.00"},
			},
		},
		{
			name:    "by protocol",
			groupBy: "protocol",
			rows: [][]string{
				{"*", "*", "*", "anthropic", "*", "2", "20", "15", "35", "350.00", "70.00"},
				{"*", "*", "*", "openai", "*", "3", "80", "40", "120", "266.67", "53.33"},
			},
		},
		{
			name:    "by counter",
			groupBy: "counter",
			rows: [][]string{
				{"*", "*", "*", "*", "heuristic-v1", "3", "70", "35", "105", "233.33", "46.67"},
				{"*", "*", "*", "*", "heuristic-v2", "2", "30", "20", "50", "400.00", "80.00"},
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			text, err := s.ExportCSV(Filter{GroupBy: tc.groupBy})
			if err != nil {
				t.Fatalf("ExportCSV: %v", err)
			}
			want := [][]string{aggregateCSVHeader}
			want = append(want, tc.rows...)
			if got := parseCSV(t, text); !reflect.DeepEqual(got, want) {
				t.Fatalf("aggregate CSV:\n got %#v\nwant %#v", got, want)
			}
		})
	}

	filteredText, err := s.ExportCSV(Filter{GroupBy: "model", From: "2026-05-10", To: "2026-05-10"})
	if err != nil {
		t.Fatalf("ExportCSV filtered aggregate: %v", err)
	}
	wantFiltered := [][]string{
		aggregateCSVHeader,
		{"*", "*", "m1", "*", "*", "2", "70", "35", "105", "350.00", "70.00"},
		{"*", "*", "m3", "*", "*", "1", "0", "5", "5", "500.00", "100.00"},
	}
	if got := parseCSV(t, filteredText); !reflect.DeepEqual(got, wantFiltered) {
		t.Fatalf("filtered aggregate CSV:\n got %#v\nwant %#v", got, wantFiltered)
	}
}

func TestExportCSVWithNoMatchesReturnsHeaderOnly(t *testing.T) {
	s := newAggregateTestStore(t)
	detail, err := s.ExportCSV(Filter{From: "2030-01-01", To: "2030-01-01"})
	if err != nil {
		t.Fatalf("ExportCSV detail: %v", err)
	}
	if got, want := parseCSV(t, detail), [][]string{detailCSVHeader}; !reflect.DeepEqual(got, want) {
		t.Fatalf("empty detail CSV:\n got %#v\nwant %#v", got, want)
	}
	aggregate, err := s.ExportCSV(Filter{From: "2030-01-01", To: "2030-01-01", GroupBy: "day"})
	if err != nil {
		t.Fatalf("ExportCSV aggregate: %v", err)
	}
	if got, want := parseCSV(t, aggregate), [][]string{aggregateCSVHeader}; !reflect.DeepEqual(got, want) {
		t.Fatalf("empty aggregate CSV:\n got %#v\nwant %#v", got, want)
	}
}
