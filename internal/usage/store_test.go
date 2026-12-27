package usage

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

const testDateLayout = "2006-01-02"

func useTestLocalZone(t *testing.T, offsetSeconds int) {
	t.Helper()
	old := time.Local
	time.Local = time.FixedZone("test-local", offsetSeconds)
	t.Cleanup(func() { time.Local = old })
}

func fixedClock(t time.Time) func() time.Time {
	return func() time.Time { return t }
}

func newTestStore(t *testing.T, dataDir string, retentionDays int, now time.Time) *Store {
	t.Helper()
	s, err := openWithClock(dataDir, retentionDays, fixedClock(now))
	if err != nil {
		t.Fatalf("openWithClock: %v", err)
	}
	return s
}

func usageFilePath(dataDir, day string) string {
	return filepath.Join(dataDir, "usage", day+".jsonl")
}

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func recordLine(t *testing.T, r UsageRecord) string {
	t.Helper()
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatalf("marshal record %q: %v", r.ID, err)
	}
	return string(b) + "\n"
}

func fileExists(t *testing.T, path string) bool {
	t.Helper()
	_, err := os.Stat(path)
	if err == nil {
		return true
	}
	if os.IsNotExist(err) {
		return false
	}
	t.Fatalf("stat %s: %v", path, err)
	return false
}

func recordIDs(records []UsageRecord) []string {
	ids := make([]string, len(records))
	for i, r := range records {
		ids[i] = r.ID
	}
	return ids
}

func TestUsageRecordTotalTokens(t *testing.T) {
	r := UsageRecord{InputTokens: 11, OutputTokens: 7}
	if got := r.TotalTokens(); got != 18 {
		t.Fatalf("TotalTokens: got %d, want 18", got)
	}
}

func TestOpenCreatesUsageDirectoryAndDefaultsRetention(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "nested")
	s, err := Open(dataDir, 0)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if s.retDays != 90 {
		t.Fatalf("default retention: got %d, want 90", s.retDays)
	}
	info, err := os.Stat(filepath.Join(dataDir, "usage"))
	if err != nil {
		t.Fatalf("stat usage dir: %v", err)
	}
	if !info.IsDir() {
		t.Fatalf("%s is not a directory", filepath.Join(dataDir, "usage"))
	}
}

func TestAppendReloadPreservesRecordAndWireFields(t *testing.T) {
	useTestLocalZone(t, 8*60*60)
	now := time.Date(2026, 1, 1, 23, 30, 0, 0, time.Local)
	dataDir := t.TempDir()
	s := newTestStore(t, dataDir, 90, now)

	rec := UsageRecord{
		ID:             "r1",
		Time:           now,
		Provider:       "workbuddy",
		Protocol:       "openai",
		RequestedModel: "alias",
		Model:          "hy3",
		InputTokens:    11,
		OutputTokens:   7,
		Counter:        "heuristic-v1",
		Stream:         true,
		Status:         "ok",
		HTTPStatus:     200,
		ErrorCode:      "rate_limit",
		ErrorSummary:   "quota, \"slow\"\nretry",
		DurationMs:     123,
		FirstTokenMs:   45,
	}
	if err := s.Append(rec); err != nil {
		t.Fatalf("Append: %v", err)
	}

	memory := s.Records()
	if len(memory) != 1 {
		t.Fatalf("Records len: got %d, want 1", len(memory))
	}
	if !memory[0].Time.Equal(rec.Time) || memory[0].Time.Location() != time.UTC {
		t.Fatalf("in-memory time: got %s (%s), want %s (UTC)", memory[0].Time, memory[0].Time.Location(), rec.Time.UTC())
	}
	if memory[0].ID != rec.ID || memory[0].Provider != rec.Provider || memory[0].Model != rec.Model {
		t.Fatalf("in-memory record changed: %+v", memory[0])
	}

	path := usageFilePath(dataDir, "2026-01-01")
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read usage file: %v", err)
	}
	lines := strings.Split(strings.TrimSuffix(string(body), "\n"), "\n")
	if len(lines) != 1 {
		t.Fatalf("jsonl lines: got %d, want 1", len(lines))
	}

	var wire map[string]json.RawMessage
	if err := json.Unmarshal([]byte(lines[0]), &wire); err != nil {
		t.Fatalf("unmarshal wire object: %v", err)
	}
	wantKeys := []string{
		"id", "time", "provider", "protocol", "requestedModel", "model",
		"inputTokens", "outputTokens", "counter", "stream", "status",
		"httpStatus", "errorCode", "errorSummary", "durationMs", "firstTokenMs",
	}
	if len(wire) != len(wantKeys) {
		t.Fatalf("wire key count: got %d, want %d: %s", len(wire), len(wantKeys), lines[0])
	}
	for _, key := range wantKeys {
		if _, ok := wire[key]; !ok {
			t.Errorf("wire object missing key %q: %s", key, lines[0])
		}
	}
	var wireTime string
	if err := json.Unmarshal(wire["time"], &wireTime); err != nil {
		t.Fatalf("unmarshal wire time: %v", err)
	}
	if want := now.UTC().Format(time.RFC3339); wireTime != want {
		t.Fatalf("wire time: got %q, want %q", wireTime, want)
	}

	var decoded UsageRecord
	if err := json.Unmarshal([]byte(lines[0]), &decoded); err != nil {
		t.Fatalf("unmarshal record: %v", err)
	}
	if !decoded.Time.Equal(rec.Time) || decoded.Time.Location() != time.UTC {
		t.Fatalf("decoded time: got %s (%s), want UTC %s", decoded.Time, decoded.Time.Location(), rec.Time.UTC())
	}
	decoded.Time = time.Time{}
	wantRecord := rec
	wantRecord.Time = time.Time{}
	if !reflect.DeepEqual(decoded, wantRecord) {
		t.Fatalf("decoded record:\n got %+v\nwant %+v", decoded, wantRecord)
	}

	reloaded := newTestStore(t, dataDir, 90, now)
	if got := reloaded.Records(); !reflect.DeepEqual(got, memory) {
		t.Fatalf("reloaded records:\n got %+v\nwant %+v", got, memory)
	}
	if reloaded.Skipped() != 0 {
		t.Fatalf("Skipped: got %d, want 0", reloaded.Skipped())
	}
}

func TestAppendDefaultsMissingFields(t *testing.T) {
	useTestLocalZone(t, 8*60*60)
	now := time.Date(2026, 2, 3, 4, 5, 6, 0, time.Local)
	dataDir := t.TempDir()
	s := newTestStore(t, dataDir, 90, now)

	if err := s.Append(UsageRecord{Status: "ok", InputTokens: 3}); err != nil {
		t.Fatalf("Append first: %v", err)
	}
	if err := s.Append(UsageRecord{Status: "ok"}); err != nil {
		t.Fatalf("Append second: %v", err)
	}
	records := s.Records()
	if len(records) != 2 {
		t.Fatalf("Records len: got %d, want 2", len(records))
	}
	if records[0].ID == "" || records[1].ID == "" {
		t.Fatalf("default IDs must not be empty: %q, %q", records[0].ID, records[1].ID)
	}
	if records[0].ID == records[1].ID {
		t.Fatalf("generated IDs must differ: %q", records[0].ID)
	}
	for i, r := range records {
		if r.Counter != "heuristic-v1" {
			t.Errorf("record %d counter: got %q, want heuristic-v1", i, r.Counter)
		}
		if !r.Time.Equal(now) {
			t.Errorf("record %d time: got %s, want %s", i, r.Time, now)
		}
		if r.Time.Location() != time.UTC {
			t.Errorf("record %d time location: got %s, want UTC", i, r.Time.Location())
		}
	}
	if !fileExists(t, usageFilePath(dataDir, "2026-02-03")) {
		t.Fatalf("expected rotated file %s", usageFilePath(dataDir, "2026-02-03"))
	}
}

func TestAppendFileUsesWriteTimeLocalDayAndStoresUTCTime(t *testing.T) {
	useTestLocalZone(t, 8*60*60)
	now := time.Date(2026, 1, 1, 23, 30, 0, 0, time.Local)
	recordTime := now.Add(2 * time.Hour) // 本地已是 1 月 2 日，UTC 仍是 1 月 1 日。
	dataDir := t.TempDir()
	s := newTestStore(t, dataDir, 90, now)

	rec := UsageRecord{ID: "future-local-day", Time: recordTime, Status: "ok"}
	if err := s.Append(rec); err != nil {
		t.Fatalf("Append: %v", err)
	}
	if !fileExists(t, usageFilePath(dataDir, "2026-01-01")) {
		t.Fatal("rotation must use the local date at write time")
	}
	if fileExists(t, usageFilePath(dataDir, "2026-01-02")) {
		t.Fatal("rotation must not use the record's local date")
	}
	got := s.Records()[0]
	if !got.Time.Equal(recordTime) || got.Time.Location() != time.UTC {
		t.Fatalf("stored time: got %s (%s), want UTC %s", got.Time, got.Time.Location(), recordTime.UTC())
	}
	if filtered := s.Filtered(Filter{From: "2026-01-02", To: "2026-01-02"}); len(filtered) != 1 {
		t.Fatalf("aggregation/filter day must follow record time local day, got %d records", len(filtered))
	}
	if filtered := s.Filtered(Filter{From: "2026-01-01", To: "2026-01-01"}); len(filtered) != 0 {
		t.Fatalf("record local day is Jan 2, got %d records for Jan 1", len(filtered))
	}
}

func TestReloadSkipsCorruptAndTruncatedLines(t *testing.T) {
	useTestLocalZone(t, 8*60*60)
	now := time.Date(2026, 4, 10, 12, 0, 0, 0, time.Local)
	dataDir := t.TempDir()
	s := newTestStore(t, dataDir, 90, now)

	valid1 := UsageRecord{ID: "v1", Time: now, Status: "ok", Counter: "heuristic-v1"}
	valid2 := UsageRecord{ID: "v2", Time: now.Add(-time.Minute), Status: "error", Counter: "heuristic-v1", ErrorCode: "upstream"}
	// 该行超过原计划 Scanner 的 4 MiB 上限；实现必须跳过损坏行而不中断加载。
	hugeCorruptLine := `{"broken":` + strings.Repeat("x", 4*1024*1024)
	body := strings.Join([]string{
		strings.TrimSuffix(recordLine(t, valid1), "\n"),
		"",
		"{broken",
		`{"id":"cut`,
		"null",
		hugeCorruptLine,
		strings.TrimSuffix(recordLine(t, valid2), "\n"),
	}, "\n")
	writeFile(t, usageFilePath(dataDir, "2026-04-10"), body)

	if err := s.Reload(); err != nil {
		t.Fatalf("Reload: %v", err)
	}
	if got := recordIDs(s.Records()); !reflect.DeepEqual(got, []string{"v1", "v2"}) {
		t.Fatalf("reloaded IDs: got %v, want [v1 v2]", got)
	}
	if got := s.Skipped(); got != 4 {
		t.Fatalf("Skipped: got %d, want 4 corrupt lines", got)
	}
}

func TestAppendCrossingLocalDayCleansExpiredAndReloads(t *testing.T) {
	useTestLocalZone(t, 8*60*60)
	dayOne := time.Date(2026, 4, 10, 23, 59, 0, 0, time.Local)
	clock := dayOne
	dataDir := t.TempDir()

	boundary := UsageRecord{
		ID: "boundary", Time: time.Date(2026, 1, 11, 12, 0, 0, 0, time.Local).UTC(),
		Provider: "p1", Model: "m1", Protocol: "openai", Counter: "heuristic-v1", Status: "ok",
		InputTokens: 7, OutputTokens: 3, DurationMs: 30, FirstTokenMs: 5,
	}
	today := UsageRecord{
		ID: "today", Time: time.Date(2026, 4, 10, 12, 0, 0, 0, time.Local).UTC(),
		Provider: "p1", Model: "m1", Protocol: "openai", Counter: "heuristic-v1", Status: "ok",
		InputTokens: 5, OutputTokens: 2, DurationMs: 50, FirstTokenMs: 10,
	}
	boundaryPath := usageFilePath(dataDir, "2026-01-11")
	writeFile(t, boundaryPath, recordLine(t, boundary))
	writeFile(t, usageFilePath(dataDir, "2026-04-10"), recordLine(t, today))

	s, err := openWithClock(dataDir, 90, func() time.Time { return clock })
	if err != nil {
		t.Fatalf("openWithClock: %v", err)
	}
	if got := recordIDs(s.Records()); !reflect.DeepEqual(got, []string{"boundary", "today"}) {
		t.Fatalf("initial records: got %v, want [boundary today]", got)
	}

	clock = time.Date(2026, 4, 11, 0, 0, 1, 0, time.Local)
	nextDay := UsageRecord{
		ID: "new-day", Time: clock, Provider: "p1", Model: "m1", Protocol: "openai",
		Counter: "heuristic-v1", Status: "ok", InputTokens: 11, OutputTokens: 4,
		DurationMs: 110, FirstTokenMs: 11,
	}
	if err := s.Append(nextDay); err != nil {
		t.Fatalf("Append across local day: %v", err)
	}

	if fileExists(t, boundaryPath) {
		t.Fatal("expired file was not removed when Append crossed the local day")
	}
	if !fileExists(t, usageFilePath(dataDir, "2026-04-11")) {
		t.Fatal("new record was not rotated into the new local day file")
	}
	if got := recordIDs(s.Records()); !reflect.DeepEqual(got, []string{"today", "new-day"}) {
		t.Fatalf("records after rollover: got %v, want [today new-day]", got)
	}
	if got := recordIDs(s.Filtered(Filter{})); !reflect.DeepEqual(got, []string{"new-day", "today"}) {
		t.Fatalf("filtered after rollover: got %v, want [new-day today]", got)
	}
	if got := s.Filtered(Filter{From: "2026-01-11", To: "2026-01-11"}); len(got) != 0 {
		t.Fatalf("expired record still matches Filtered: %+v", got)
	}
	sum := s.Aggregate(Filter{})
	if sum.Total.Requests != 2 || sum.Total.InputTokens != 16 || sum.Total.OutputTokens != 6 || sum.Total.TotalTokens != 22 {
		t.Fatalf("aggregate after rollover: got %+v, want requests=2 inputs=16 outputs=6 total=22", sum.Total)
	}
	if got := s.Aggregate(Filter{From: "2026-01-11", To: "2026-01-11"}); got.Total.Requests != 0 {
		t.Fatalf("expired record still appears in Aggregate: %+v", got.Total)
	}
	for _, bucket := range sum.ByDay {
		if bucket.Date == "2026-01-11" {
			t.Fatalf("expired day still appears in ByDay: %+v", bucket)
		}
	}
	if s.Skipped() != 0 {
		t.Fatalf("Skipped after rollover: got %d, want 0", s.Skipped())
	}

	reloaded := newTestStore(t, dataDir, 90, clock)
	if got := recordIDs(reloaded.Records()); !reflect.DeepEqual(got, []string{"today", "new-day"}) {
		t.Fatalf("reloaded records: got %v, want [today new-day]", got)
	}
	if got := reloaded.Skipped(); got != 0 {
		t.Fatalf("reloaded Skipped: got %d, want 0", got)
	}
}

func TestAppendRolloverReloadFailureKeepsSnapshot(t *testing.T) {
	useTestLocalZone(t, 8*60*60)
	clock := time.Date(2026, 4, 10, 23, 59, 0, 0, time.Local)
	dataDir := t.TempDir()
	s, err := openWithClock(dataDir, 90, func() time.Time { return clock })
	if err != nil {
		t.Fatalf("openWithClock: %v", err)
	}
	existing := UsageRecord{ID: "existing", Time: clock, Status: "ok", InputTokens: 1}
	if err := s.Append(existing); err != nil {
		t.Fatalf("Append existing: %v", err)
	}
	if err := os.RemoveAll(filepath.Join(dataDir, "usage")); err != nil {
		t.Fatalf("RemoveAll: %v", err)
	}

	clock = time.Date(2026, 4, 11, 0, 0, 1, 0, time.Local)
	if err := s.Append(UsageRecord{ID: "new-day", Time: clock, Status: "ok"}); err == nil {
		t.Fatal("Append must return an error when rollover reload fails")
	}
	if got := recordIDs(s.Records()); !reflect.DeepEqual(got, []string{"existing"}) {
		t.Fatalf("records after failed rollover reload: got %v, want [existing]", got)
	}
	if fileExists(t, usageFilePath(dataDir, "2026-04-11")) {
		t.Fatal("new record must not be written when rollover reload fails")
	}
}

func TestConcurrentAppendReadFilterAggregate(t *testing.T) {
	useTestLocalZone(t, 8*60*60)
	now := time.Date(2026, 5, 10, 12, 0, 0, 0, time.Local)
	dataDir := t.TempDir()
	s := newTestStore(t, dataDir, 90, now)

	const writers = 8
	const recordsPerWriter = 25
	wantRecords := writers * recordsPerWriter
	start := make(chan struct{})
	errCh := make(chan error, writers)
	var writerWG sync.WaitGroup
	for w := 0; w < writers; w++ {
		writerWG.Add(1)
		go func(w int) {
			defer writerWG.Done()
			<-start
			for i := 0; i < recordsPerWriter; i++ {
				rec := UsageRecord{
					ID: fmt.Sprintf("w%d-%d", w, i), Time: now,
					Provider: "p1", Model: "m1", Protocol: "openai", Counter: "heuristic-v1",
					Status: "ok", InputTokens: 2, OutputTokens: 1, DurationMs: 10, FirstTokenMs: 2,
				}
				if err := s.Append(rec); err != nil {
					errCh <- fmt.Errorf("writer %d record %d: %w", w, i, err)
					return
				}
			}
		}(w)
	}

	stop := make(chan struct{})
	var readerWG sync.WaitGroup
	for r := 0; r < 4; r++ {
		readerWG.Add(1)
		go func() {
			defer readerWG.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				_ = s.Records()
				_ = s.Filtered(Filter{Provider: "p1", Limit: 10, Offset: 1})
				_ = s.Aggregate(Filter{GroupBy: "model"})
				runtime.Gosched()
			}
		}()
	}

	close(start)
	writerWG.Wait()
	close(stop)
	readerWG.Wait()
	close(errCh)
	for err := range errCh {
		t.Error(err)
	}

	records := s.Records()
	if len(records) != wantRecords {
		t.Fatalf("record count: got %d, want %d", len(records), wantRecords)
	}
	seen := make(map[string]bool, wantRecords)
	for _, r := range records {
		if seen[r.ID] {
			t.Errorf("duplicate record ID %q", r.ID)
		}
		seen[r.ID] = true
	}
	if len(seen) != wantRecords {
		t.Fatalf("unique record count: got %d, want %d", len(seen), wantRecords)
	}
	if got := len(s.Filtered(Filter{})); got != wantRecords {
		t.Fatalf("Filtered count: got %d, want %d", got, wantRecords)
	}
	sum := s.Aggregate(Filter{})
	if sum.Total.Requests != wantRecords ||
		sum.Total.InputTokens != 2*wantRecords ||
		sum.Total.OutputTokens != wantRecords ||
		sum.Total.TotalTokens != 3*wantRecords {
		t.Fatalf("aggregate totals: got %+v, want requests=%d inputs=%d outputs=%d total=%d",
			sum.Total, wantRecords, 2*wantRecords, wantRecords, 3*wantRecords)
	}

	reloaded := newTestStore(t, dataDir, 90, now)
	if got := len(reloaded.Records()); got != wantRecords {
		t.Fatalf("reloaded record count: got %d, want %d", got, wantRecords)
	}
	reloadedSum := reloaded.Aggregate(Filter{})
	if reloadedSum.Total.TotalTokens != 3*wantRecords || reloadedSum.Total.Requests != wantRecords {
		t.Fatalf("reloaded aggregate totals: got %+v", reloadedSum.Total)
	}
}

func TestReloadSkipsZeroTimeAndEmptyRecordsAsCorrupt(t *testing.T) {
	useTestLocalZone(t, 8*60*60)
	now := time.Date(2026, 4, 10, 12, 0, 0, 0, time.Local)
	dataDir := t.TempDir()
	valid := UsageRecord{ID: "v1", Time: now, Status: "ok"}
	body := strings.Join([]string{
		"{}",
		"null",
		`{"id":"no-time","status":"ok"}`,
		strings.TrimSuffix(recordLine(t, valid), "\n"),
	}, "\n")
	writeFile(t, usageFilePath(dataDir, "2026-04-10"), body)
	s := newTestStore(t, dataDir, 90, now)
	if got := recordIDs(s.Records()); !reflect.DeepEqual(got, []string{"v1"}) {
		t.Fatalf("records = %v, want [v1]", got)
	}
	if got := s.Skipped(); got != 3 {
		t.Fatalf("Skipped = %d, want 3", got)
	}
}

func TestAppendSanitizesInvalidUTF8ErrorSummary(t *testing.T) {
	useTestLocalZone(t, 8*60*60)
	now := time.Date(2026, 4, 10, 12, 0, 0, 0, time.Local)
	dataDir := t.TempDir()
	s := newTestStore(t, dataDir, 90, now)
	if err := s.Append(UsageRecord{ID: "bad-utf8", Time: now, Status: "error", ErrorSummary: "upstream error: \xff\xfe bad bytes"}); err != nil {
		t.Fatalf("Append: %v", err)
	}
	recs := s.Records()
	if len(recs) != 1 || !utf8.ValidString(recs[0].ErrorSummary) || !strings.Contains(recs[0].ErrorSummary, "bad bytes") {
		t.Fatalf("in-memory summary = %q", recs[0].ErrorSummary)
	}
	csv, err := s.ExportCSV(Filter{})
	if err != nil {
		t.Fatalf("ExportCSV: %v", err)
	}
	if !utf8.ValidString(csv) {
		t.Fatalf("CSV contains invalid UTF-8: %q", csv)
	}
	reloaded := newTestStore(t, dataDir, 90, now)
	if got := reloaded.Records(); len(got) != 1 || got[0].ErrorSummary != recs[0].ErrorSummary {
		t.Fatalf("reloaded summary = %q, want %q", got[0].ErrorSummary, recs[0].ErrorSummary)
	}
}

func TestReloadReplacesMemoryAndSkippedCount(t *testing.T) {
	useTestLocalZone(t, 8*60*60)
	now := time.Date(2026, 4, 10, 12, 0, 0, 0, time.Local)
	dataDir := t.TempDir()
	s := newTestStore(t, dataDir, 90, now)

	first := UsageRecord{ID: "first", Time: now, Status: "ok"}
	if err := s.Append(first); err != nil {
		t.Fatalf("Append: %v", err)
	}
	path := usageFilePath(dataDir, "2026-04-10")
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read usage file: %v", err)
	}
	writeFile(t, path, string(body)+"{bad\n")
	if err := s.Reload(); err != nil {
		t.Fatalf("Reload with corrupt line: %v", err)
	}
	if got := recordIDs(s.Records()); !reflect.DeepEqual(got, []string{"first"}) {
		t.Fatalf("IDs after first reload: got %v", got)
	}
	if got := s.Skipped(); got != 1 {
		t.Fatalf("Skipped after first reload: got %d, want 1", got)
	}

	second := UsageRecord{ID: "second", Time: now.Add(-time.Minute), Status: "error"}
	writeFile(t, path, recordLine(t, second))
	if err := s.Reload(); err != nil {
		t.Fatalf("Reload replacement: %v", err)
	}
	if got := recordIDs(s.Records()); !reflect.DeepEqual(got, []string{"second"}) {
		t.Fatalf("IDs after replacement reload: got %v, want [second]", got)
	}
	if got := s.Skipped(); got != 0 {
		t.Fatalf("Skipped after clean reload: got %d, want 0", got)
	}
}

func TestStoreReturnsIOErrorsAndKeepsPriorSnapshot(t *testing.T) {
	useTestLocalZone(t, 8*60*60)
	now := time.Date(2026, 4, 10, 12, 0, 0, 0, time.Local)
	dataDir := t.TempDir()
	s := newTestStore(t, dataDir, 90, now)

	existing := UsageRecord{ID: "existing", Time: now, Status: "ok"}
	if err := s.Append(existing); err != nil {
		t.Fatalf("Append: %v", err)
	}
	if err := os.RemoveAll(filepath.Join(dataDir, "usage")); err != nil {
		t.Fatalf("RemoveAll: %v", err)
	}

	if err := s.Reload(); err == nil {
		t.Fatal("Reload must return an I/O error when the usage directory is missing")
	}
	if got := recordIDs(s.Records()); !reflect.DeepEqual(got, []string{"existing"}) {
		t.Fatalf("snapshot after failed Reload: got %v, want [existing]", got)
	}
	if err := s.Append(UsageRecord{ID: "new", Time: now, Status: "ok"}); err == nil {
		t.Fatal("Append must return an I/O error when the usage directory is missing")
	}
	if got := recordIDs(s.Records()); !reflect.DeepEqual(got, []string{"existing"}) {
		t.Fatalf("snapshot after failed Append: got %v, want [existing]", got)
	}
}

func TestRetentionKeepsInclusiveLocalDayWindow(t *testing.T) {
	useTestLocalZone(t, 8*60*60)
	now := time.Date(2026, 4, 10, 12, 0, 0, 0, time.Local)
	tests := []struct {
		name          string
		retentionDays int
		effectiveDays int
	}{
		{name: "default 90 days", retentionDays: 0, effectiveDays: 90},
		{name: "explicit 90 days", retentionDays: 90, effectiveDays: 90},
		{name: "explicit 30 days", retentionDays: 30, effectiveDays: 30},
		{name: "explicit 7 days", retentionDays: 7, effectiveDays: 7},
		{name: "single day", retentionDays: 1, effectiveDays: 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dataDir := t.TempDir()
			today := now.In(time.Local).Format(testDateLayout)
			cutoff := now.In(time.Local).AddDate(0, 0, -(tc.effectiveDays - 1)).Format(testDateLayout)
			expired := now.In(time.Local).AddDate(0, 0, -tc.effectiveDays).Format(testDateLayout)

			writeDayFile := func(day string) {
				dayStart, err := time.ParseInLocation(testDateLayout, day, time.Local)
				if err != nil {
					t.Fatalf("parse day %q: %v", day, err)
				}
				rec := UsageRecord{ID: "rec-" + day, Time: dayStart.Add(12 * time.Hour).UTC(), Status: "ok"}
				writeFile(t, usageFilePath(dataDir, day), recordLine(t, rec))
			}
			writeDayFile(expired)
			keptDays := []string{cutoff}
			if cutoff != today {
				keptDays = append(keptDays, today)
			}
			for _, day := range keptDays {
				writeDayFile(day)
			}

			s := newTestStore(t, dataDir, tc.retentionDays, now)
			if fileExists(t, usageFilePath(dataDir, expired)) {
				t.Errorf("expired file %s was not removed", expired)
			}
			wantIDs := make([]string, len(keptDays))
			for i, day := range keptDays {
				wantIDs[i] = "rec-" + day
				if !fileExists(t, usageFilePath(dataDir, day)) {
					t.Errorf("retained file %s was removed", day)
				}
			}
			if got := recordIDs(s.Records()); !reflect.DeepEqual(got, wantIDs) {
				t.Errorf("retained IDs: got %v, want %v", got, wantIDs)
			}
			if got := s.Skipped(); got != 0 {
				t.Errorf("Skipped: got %d, want 0", got)
			}
		})
	}
}

func TestFilteredFiltersPagingAndSortsByTimeDesc(t *testing.T) {
	useTestLocalZone(t, 8*60*60)
	now := time.Date(2026, 5, 10, 12, 0, 0, 0, time.Local)
	dataDir := t.TempDir()
	s := newTestStore(t, dataDir, 90, now)

	mk := func(id string, at time.Time, provider, model, protocol, status string) UsageRecord {
		return UsageRecord{
			ID: id, Time: at, Provider: provider, Protocol: protocol, Model: model,
			Status: status, Counter: "heuristic-v1",
		}
	}
	records := []UsageRecord{
		mk("r1", time.Date(2026, 5, 8, 9, 0, 0, 0, time.Local), "p1", "m1", "openai", "ok"),
		mk("r2", time.Date(2026, 5, 9, 23, 30, 0, 0, time.Local), "p1", "m2", "anthropic", "error"),
		mk("r3", time.Date(2026, 5, 10, 0, 10, 0, 0, time.Local), "p2", "m1", "openai", "ok"), // UTC 仍是 5 月 9 日。
		mk("r4", time.Date(2026, 5, 10, 11, 0, 0, 0, time.Local), "p1", "m1", "openai", "ok"),
	}
	for _, r := range records {
		if err := s.Append(r); err != nil {
			t.Fatalf("Append %s: %v", r.ID, err)
		}
	}

	tests := []struct {
		name   string
		filter Filter
		want   []string
	}{
		{name: "no filter", filter: Filter{}, want: []string{"r4", "r3", "r2", "r1"}},
		{name: "inclusive from and to", filter: Filter{From: "2026-05-09", To: "2026-05-10"}, want: []string{"r4", "r3", "r2"}},
		{name: "local day of UTC previous day record", filter: Filter{From: "2026-05-10", To: "2026-05-10"}, want: []string{"r4", "r3"}},
		{name: "provider", filter: Filter{Provider: "p1"}, want: []string{"r4", "r2", "r1"}},
		{name: "model", filter: Filter{Model: "m1"}, want: []string{"r4", "r3", "r1"}},
		{name: "protocol", filter: Filter{Protocol: "anthropic"}, want: []string{"r2"}},
		{name: "status", filter: Filter{Status: "error"}, want: []string{"r2"}},
		{name: "combined filters", filter: Filter{Provider: "p1", Model: "m1", Protocol: "openai", Status: "ok"}, want: []string{"r4", "r1"}},
		{name: "offset and limit", filter: Filter{Limit: 2, Offset: 1}, want: []string{"r3", "r2"}},
		{name: "filter before paging", filter: Filter{Provider: "p1", Limit: 1, Offset: 1}, want: []string{"r2"}},
		{name: "offset past end", filter: Filter{Offset: 10}, want: []string{}},
		{name: "no matches", filter: Filter{Provider: "missing"}, want: []string{}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := s.Filtered(tc.filter)
			if got == nil {
				t.Fatal("Filtered must return a non-nil slice")
			}
			if ids := recordIDs(got); !reflect.DeepEqual(ids, tc.want) {
				t.Fatalf("IDs: got %v, want %v", ids, tc.want)
			}
		})
	}
	if got := recordIDs(s.Records()); !reflect.DeepEqual(got, []string{"r1", "r2", "r3", "r4"}) {
		t.Fatalf("Filtered mutated store order: got %v", got)
	}
}

func TestRecordsAndFilteredReturnCopies(t *testing.T) {
	useTestLocalZone(t, 8*60*60)
	now := time.Date(2026, 5, 10, 12, 0, 0, 0, time.Local)
	s := newTestStore(t, t.TempDir(), 90, now)
	if err := s.Append(UsageRecord{ID: "original", Time: now, Status: "ok"}); err != nil {
		t.Fatalf("Append: %v", err)
	}

	records := s.Records()
	records[0].ID = "changed-records"
	if got := s.Records()[0].ID; got != "original" {
		t.Fatalf("mutating Records result changed store: got %q", got)
	}
	filtered := s.Filtered(Filter{})
	filtered[0].ID = "changed-filtered"
	if got := s.Records()[0].ID; got != "original" {
		t.Fatalf("mutating Filtered result changed store: got %q", got)
	}
}

func TestAppendKeepsRecordsAfterTruncatedOrUnterminatedTail(t *testing.T) {
	useTestLocalZone(t, 8*60*60)
	now := time.Date(2026, 1, 2, 12, 0, 0, 0, time.Local)
	day := now.Format(testDateLayout)

	t.Run("crashed partial tail is isolated from next append", func(t *testing.T) {
		dir := t.TempDir()
		s := newTestStore(t, dir, 90, now)
		if err := s.Append(UsageRecord{ID: "first", Time: now, Status: "ok"}); err != nil {
			t.Fatal(err)
		}
		path := usageFilePath(dir, day)
		f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0600)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteString(`{"id":"partial`); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
		reloaded := newTestStore(t, dir, 90, now)
		if got := recordIDs(reloaded.Records()); !reflect.DeepEqual(got, []string{"first"}) || reloaded.Skipped() != 1 {
			t.Fatalf("after crash: ids=%v skipped=%d", got, reloaded.Skipped())
		}
		if err := reloaded.Append(UsageRecord{ID: "second", Time: now, Status: "ok"}); err != nil {
			t.Fatal(err)
		}
		again := newTestStore(t, dir, 90, now)
		if got := recordIDs(again.Records()); !reflect.DeepEqual(got, []string{"first", "second"}) {
			t.Fatalf("records after appending past partial tail = %v, want first+second", got)
		}
		if again.Skipped() != 1 {
			t.Fatalf("skipped = %d, want 1 partial line", again.Skipped())
		}
	})

	t.Run("valid record without trailing newline is preserved", func(t *testing.T) {
		dir := t.TempDir()
		first := UsageRecord{ID: "first", Time: now, Status: "ok"}
		writeFile(t, usageFilePath(dir, day), strings.TrimSuffix(recordLine(t, first), "\n"))
		s := newTestStore(t, dir, 90, now)
		if got := recordIDs(s.Records()); !reflect.DeepEqual(got, []string{"first"}) {
			t.Fatalf("initial records = %v", got)
		}
		if err := s.Append(UsageRecord{ID: "second", Time: now, Status: "ok"}); err != nil {
			t.Fatal(err)
		}
		again := newTestStore(t, dir, 90, now)
		if got := recordIDs(again.Records()); !reflect.DeepEqual(got, []string{"first", "second"}) {
			t.Fatalf("records after appending to unterminated valid line = %v", got)
		}
	})
}

func TestRetentionUpperBoundPreventsOverflowDeletion(t *testing.T) {
	useTestLocalZone(t, 8*60*60)
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.Local)
	dir := t.TempDir()
	oldDay := now.AddDate(0, 0, -50)
	oldPath := usageFilePath(dir, oldDay.Format(testDateLayout))
	writeFile(t, oldPath, recordLine(t, UsageRecord{ID: "old", Time: oldDay, Status: "ok"}))

	huge := int(^uint(0) >> 1)
	s := newTestStore(t, dir, 90, now)
	s.SetRetentionDays(huge)
	if got := s.RetentionDays(); got != MaxRetentionDays {
		t.Fatalf("retention days = %d, want clamped %d", got, MaxRetentionDays)
	}
	if err := s.Reload(); err != nil {
		t.Fatalf("Reload after huge retention: %v", err)
	}
	if !fileExists(t, oldPath) {
		t.Fatal("huge retentionDays deleted an in-range usage file")
	}
	if len(s.Records()) != 1 {
		t.Fatalf("records after reload = %v", recordIDs(s.Records()))
	}

	reopened, err := openWithClock(dir, huge, fixedClock(now))
	if err != nil {
		t.Fatalf("openWithClock huge retention: %v", err)
	}
	if got := reopened.RetentionDays(); got != MaxRetentionDays {
		t.Fatalf("Open retention = %d, want clamped %d", got, MaxRetentionDays)
	}
	if !fileExists(t, oldPath) || len(reopened.Records()) != 1 {
		t.Fatal("Open with huge retentionDays deleted the retained usage file")
	}
}

func TestUsageAppendFileHandleCanRollbackPartialWrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollback.jsonl")
	if err := os.WriteFile(path, []byte("first\n"), 0600); err != nil {
		t.Fatal(err)
	}
	f, err := openUsageAppendFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Seek(int64(len("first\n")), 0); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if _, err := f.Write([]byte("PARTIAL")); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	// Windows 上 O_APPEND 句柄不支持 SetEndOfFile；该回归确保回滚路径确实可用。
	if err := f.Truncate(int64(len("first\n"))); err != nil {
		_ = f.Close()
		t.Fatalf("rollback truncate failed: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "first\n" {
		t.Fatalf("file after rollback = %q", got)
	}
}
