package usage

import (
	"bufio"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

const dateLayout = "2006-01-02"

// Store 将用量记录追加到按本地日期轮转的 JSONL 文件，并在内存中缓存保留期内记录。
type Store struct {
	mu        sync.Mutex
	dir       string
	retDays   int
	now       func() time.Time
	records   []UsageRecord
	skipped   int
	reloadDay string // 最近一次成功加载的本地日期，用于在 Append 时检测跨日
}

// Open 打开 dataDir/usage。retentionDays 是含今日在内的最近本地自然日数；<=0 时使用 90 天。
func Open(dataDir string, retentionDays int) (*Store, error) {
	return openWithClock(dataDir, retentionDays, time.Now)
}

func openWithClock(dataDir string, retentionDays int, now func() time.Time) (*Store, error) {
	if retentionDays <= 0 {
		retentionDays = 90
	}
	dir := filepath.Join(dataDir, "usage")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, fmt.Errorf("create usage directory: %w", err)
	}
	s := &Store{dir: dir, retDays: retentionDays, now: now}
	if err := s.Reload(); err != nil {
		return nil, fmt.Errorf("load usage records: %w", err)
	}
	return s, nil
}

// Reload 重新读取保留期内的 JSONL 文件并替换内存缓存；损坏行会被跳过，真实 I/O 错误会返回。
func (s *Store) Reload() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reloadLocked(s.now())
}

// SetRetentionDays 更新内存中的保留天数（含今日）；<=0 时按 90 天。新的保留期在下一次
// Reload 或跨日维护时生效，用于让配置热更新后的 usage.retentionDays 立即被采用。
func (s *Store) SetRetentionDays(days int) {
	if days <= 0 {
		days = 90
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.retDays = days
}

// RetentionDays 返回当前内存保留天数。
func (s *Store) RetentionDays() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.retDays
}

func (s *Store) reloadLocked(now time.Time) error {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return fmt.Errorf("read usage directory: %w", err)
	}
	now = now.In(time.Local)
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.Local)
	cutoff := today.AddDate(0, 0, -(s.retDays - 1)).Format(dateLayout)

	var expired, active []string
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".jsonl") {
			continue
		}
		name := strings.TrimSuffix(entry.Name(), ".jsonl")
		day, err := time.ParseInLocation(dateLayout, name, time.Local)
		if err != nil || day.Format(dateLayout) != name {
			// 无法识别为本地日期的文件不是本存储生成的，保持原样。
			continue
		}
		path := filepath.Join(s.dir, entry.Name())
		if name < cutoff {
			expired = append(expired, path)
			continue
		}
		active = append(active, path)
	}

	records := make([]UsageRecord, 0)
	skipped := 0
	for _, path := range active {
		fileRecords, fileSkipped, err := readUsageFile(path)
		if err != nil {
			return fmt.Errorf("read %s: %w", filepath.Base(path), err)
		}
		records = append(records, fileRecords...)
		skipped += fileSkipped
	}
	for _, path := range expired {
		if err := os.Remove(path); err != nil {
			return fmt.Errorf("remove expired %s: %w", filepath.Base(path), err)
		}
	}
	s.records = records
	s.skipped = skipped
	s.reloadDay = now.Format(dateLayout)
	return nil
}

func readUsageFile(path string) (records []UsageRecord, skipped int, err error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, 0, err
	}
	defer func() {
		if closeErr := f.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("close usage file: %w", closeErr))
		}
	}()

	reader := bufio.NewReader(f)
	for {
		line, readErr := reader.ReadBytes('\n')
		if readErr != nil && readErr != io.EOF {
			return records, skipped, fmt.Errorf("read usage file: %w", readErr)
		}
		if text := strings.TrimSpace(string(line)); text != "" {
			var r *UsageRecord
			if decodeErr := json.Unmarshal([]byte(text), &r); decodeErr != nil || r == nil {
				skipped++
			} else {
				r.Time = r.Time.UTC()
				records = append(records, *r)
			}
		}
		if readErr == io.EOF {
			return records, skipped, nil
		}
	}
}

// Append 追加一条记录；空 ID、Time、Counter 分别使用 UUID、当前时刻、heuristic-v1。
func (s *Store) Append(r UsageRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	now := s.now()
	day := now.In(time.Local).Format(dateLayout)
	if day != s.reloadDay {
		// 跨日时先清理过期文件并重建内存快照；维护失败则不写新记录。
		if err := s.reloadLocked(now); err != nil {
			return fmt.Errorf("maintain usage for %s: %w", day, err)
		}
	}
	if r.ID == "" {
		r.ID = uuid.NewString()
	}
	if r.Time.IsZero() {
		r.Time = now
	}
	r.Time = r.Time.UTC()
	if r.Counter == "" {
		r.Counter = "heuristic-v1"
	}
	encoded, err := json.Marshal(r)
	if err != nil {
		return fmt.Errorf("encode usage record: %w", err)
	}
	path := filepath.Join(s.dir, day+".jsonl")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return fmt.Errorf("open usage file: %w", err)
	}
	if _, err := f.Write(append(encoded, '\n')); err != nil {
		if closeErr := f.Close(); closeErr != nil {
			return fmt.Errorf("write usage record: %w", errors.Join(err, closeErr))
		}
		return fmt.Errorf("write usage record: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close usage file: %w", err)
	}
	s.records = append(s.records, r)
	return nil
}

// Records 返回内存记录的副本，保持加载及追加顺序。
func (s *Store) Records() []UsageRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]UsageRecord, len(s.records))
	copy(out, s.records)
	return out
}

// Skipped 返回最近一次加载时跳过的损坏或截断行数。
func (s *Store) Skipped() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.skipped
}

// Filter 选择记录并决定聚合方式。From/To 是闭区间的本地日期；GroupBy 只决定 Items 分组，
// 为空时按 day；Limit/Offset 仅用于明细分页。
type Filter struct {
	From     string
	To       string
	Provider string
	Model    string
	Protocol string
	Status   string
	GroupBy  string // day | provider | model | protocol | counter
	Limit    int
	Offset   int
}

func (s *Store) matching(f Filter) []UsageRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]UsageRecord, 0)
	for _, r := range s.records {
		day := r.Time.In(time.Local).Format(dateLayout)
		if f.From != "" && day < f.From {
			continue
		}
		if f.To != "" && day > f.To {
			continue
		}
		if f.Provider != "" && r.Provider != f.Provider {
			continue
		}
		if f.Model != "" && r.Model != f.Model {
			continue
		}
		if f.Protocol != "" && r.Protocol != f.Protocol {
			continue
		}
		if f.Status != "" && r.Status != f.Status {
			continue
		}
		out = append(out, r)
	}
	return out
}

// Filtered 返回符合过滤条件的明细，按时间倒序后应用 Offset/Limit。
func (s *Store) Filtered(f Filter) []UsageRecord {
	out := s.matching(f)
	sort.SliceStable(out, func(i, j int) bool { return out[i].Time.After(out[j].Time) })
	if f.Offset > 0 {
		if f.Offset >= len(out) {
			return out[:0]
		}
		out = out[f.Offset:]
	}
	if f.Limit > 0 && len(out) > f.Limit {
		out = out[:f.Limit]
	}
	return out
}

// ExportCSV 生成 UTF-8 CSV。GroupBy 为空导出明细，否则导出聚合；明细 Time 保持 UTC RFC3339。
func (s *Store) ExportCSV(f Filter) (string, error) {
	var b strings.Builder
	w := csv.NewWriter(&b)
	if f.GroupBy != "" {
		if err := w.Write([]string{
			"date", "provider", "model", "protocol", "counter", "requests",
			"input_tokens", "output_tokens", "total_tokens", "avg_duration_ms", "avg_first_token_ms",
		}); err != nil {
			return "", fmt.Errorf("write aggregate CSV header: %w", err)
		}
		for _, bucket := range s.Aggregate(f).Items {
			if err := w.Write([]string{
				bucket.Date, bucket.Provider, bucket.Model, bucket.Protocol, bucket.Counter,
				fmt.Sprint(bucket.Requests), fmt.Sprint(bucket.InputTokens), fmt.Sprint(bucket.OutputTokens),
				fmt.Sprint(bucket.TotalTokens),
				fmt.Sprintf("%.2f", bucket.AvgDurationMs), fmt.Sprintf("%.2f", bucket.AvgFirstTokenMs),
			}); err != nil {
				return "", fmt.Errorf("write aggregate CSV row: %w", err)
			}
		}
	} else {
		if err := w.Write([]string{
			"id", "time", "provider", "protocol", "requestedModel", "model",
			"inputTokens", "outputTokens", "counter", "stream", "status",
			"httpStatus", "errorCode", "errorSummary", "durationMs", "firstTokenMs",
		}); err != nil {
			return "", fmt.Errorf("write detail CSV header: %w", err)
		}
		for _, r := range s.Filtered(f) {
			if err := w.Write([]string{
				r.ID, r.Time.UTC().Format(time.RFC3339), r.Provider, r.Protocol,
				r.RequestedModel, r.Model,
				fmt.Sprint(r.InputTokens), fmt.Sprint(r.OutputTokens), r.Counter,
				fmt.Sprint(r.Stream), r.Status, fmt.Sprint(r.HTTPStatus),
				r.ErrorCode, r.ErrorSummary,
				fmt.Sprint(r.DurationMs), fmt.Sprint(r.FirstTokenMs),
			}); err != nil {
				return "", fmt.Errorf("write detail CSV row: %w", err)
			}
		}
	}
	w.Flush()
	if err := w.Error(); err != nil {
		return "", fmt.Errorf("write usage CSV: %w", err)
	}
	return b.String(), nil
}
