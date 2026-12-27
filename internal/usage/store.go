package usage

import (
	"bufio"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/google/uuid"
)

const dateLayout = "2006-01-02"

// MaxRetentionDays 是保留期的上限，避免极大天数导致日期计算溢出并在 Reload 时误删全部历史。
// 与桌面设置页的可填范围（1–3650）保持一致。
const MaxRetentionDays = 3650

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
	if retentionDays > MaxRetentionDays {
		retentionDays = MaxRetentionDays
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
	if days > MaxRetentionDays {
		days = MaxRetentionDays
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
			// 过期文件删除失败（如 Windows 上被其他进程占用）不应阻断启动或新记录写入；
			// 记录已被排除在内存快照之外，留待后续维护重试删除。
			slog.Warn("remove expired usage file failed", "file", filepath.Base(path), "err", err)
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
			if decodeErr := json.Unmarshal([]byte(text), &r); decodeErr != nil || r == nil || r.Time.IsZero() || r.ID == "" {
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
	// 上游错误正文可能带非法 UTF-8 字节（例如非 UTF-8 编码的 HTML）；在入内存与落盘
	// 前统一替换为 U+FFFD，保证 CSV 的 UTF-8 承诺以及内存/重载后内容一致。
	r.ErrorSummary = strings.ToValidUTF8(r.ErrorSummary, "\uFFFD")
	encoded, err := json.Marshal(r)
	if err != nil {
		return fmt.Errorf("encode usage record: %w", err)
	}
	path := filepath.Join(s.dir, day+".jsonl")
	f, err := openUsageAppendFile(path)
	if err != nil {
		return fmt.Errorf("open usage file: %w", err)
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return fmt.Errorf("stat usage file: %w", err)
	}
	originalSize := info.Size()
	payload := append(append([]byte(nil), encoded...), '\n')
	if originalSize > 0 {
		var last [1]byte
		if _, err := f.ReadAt(last[:], originalSize-1); err != nil {
			_ = f.Close()
			return fmt.Errorf("read usage file tail: %w", err)
		}
		if last[0] != '\n' {
			// Isolate a crashed/truncated tail line before appending the new record; otherwise
			// the next append would glue itself to the partial line and both records would be lost.
			payload = append([]byte{'\n'}, payload...)
		}
	}
	// 不使用 O_APPEND：Windows 上该标志打开的句柄没有 FILE_WRITE_DATA，写失败后的
	// Truncate 回滚会 Access denied。Store 已在 mu 内串行化追加，显式 Seek 到末尾即可。
	if _, err := f.Seek(0, io.SeekEnd); err != nil {
		_ = f.Close()
		return fmt.Errorf("seek usage file end: %w", err)
	}
	n, writeErr := f.Write(payload)
	if writeErr == nil && n != len(payload) {
		writeErr = io.ErrShortWrite
	}
	if writeErr != nil {
		// Roll back the partial bytes so a retry starts at a clean record boundary.
		truncErr := f.Truncate(originalSize)
		closeErr := f.Close()
		return fmt.Errorf("write usage record: %w", errors.Join(writeErr, truncErr, closeErr))
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close usage file: %w", err)
	}
	s.records = append(s.records, r)
	return nil
}

func openUsageAppendFile(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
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
	return pageRecords(out, f)
}

// FilteredWithTotal 在同一把锁内返回当前页明细与过滤后的总数，避免并发写入时
// /api/logs 的 total 与 items 来自不同快照。
func (s *Store) FilteredWithTotal(f Filter) ([]UsageRecord, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	matched := make([]UsageRecord, 0)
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
		matched = append(matched, r)
	}
	return pageRecords(matched, f), len(matched)
}

func pageRecords(out []UsageRecord, f Filter) []UsageRecord {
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
				csvSafeField(bucket.Date), csvSafeField(bucket.Provider), csvSafeField(bucket.Model),
				csvSafeField(bucket.Protocol), csvSafeField(bucket.Counter),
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
				csvSafeField(r.ID), r.Time.UTC().Format(time.RFC3339), csvSafeField(r.Provider), csvSafeField(r.Protocol),
				csvSafeField(r.RequestedModel), csvSafeField(r.Model),
				fmt.Sprint(r.InputTokens), fmt.Sprint(r.OutputTokens), csvSafeField(r.Counter),
				fmt.Sprint(r.Stream), csvSafeField(r.Status), fmt.Sprint(r.HTTPStatus),
				csvSafeField(r.ErrorCode), csvSafeField(r.ErrorSummary),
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

// csvSafeField 防止明细/聚合中的文本字段被表格软件当作公式执行。以 = + - @ 开头
// （包括前面有空白的变体）或直接以制表符/回车开头的单元格前置单引号，让值按文本显示。
// 数值列由调用方直接格式化，不经过这里，避免负数的显示被改变。
func csvSafeField(value string) string {
	if value == "" {
		return value
	}
	if value[0] == '\t' || value[0] == '\r' {
		return "'" + value
	}
	trimmed := strings.TrimLeftFunc(value, unicode.IsSpace)
	if trimmed == "" {
		return value
	}
	switch trimmed[0] {
	case '=', '+', '-', '@':
		return "'" + value
	}
	return value
}
