package telemetry

import (
	"bytes"
	"context"
	"encoding/hex"
	"log/slog"
	"net"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel/trace"
	logpb "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	metricpb "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	tracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	logdata "go.opentelemetry.io/proto/otlp/logs/v1"
	spandata "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// F261229627-AC005、F261229627-AC006、F261229627-AC008：追蹤與記錄的匯出、取樣與關聯。
func TestTraceAndLog(t *testing.T) {
	// F261229627-AC005：取樣比例可設定。
	t.Run("取樣", func(t *testing.T) {
		const total = 2000
		for name, test := range map[string]struct {
			sampler  string
			min, max int
		}{
			"未設定":  {"", 1, 99},
			"全部取樣": {"always_on", total, total},
			"不取樣":  {"always_off", 0, 0},
		} {
			t.Run(name, func(t *testing.T) {
				clearSignalEnv(t)
				sink, address := startSink(t, "127.0.0.1:0")
				t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://"+address)
				if test.sampler != "" {
					t.Setenv("OTEL_TRACES_SAMPLER", test.sampler)
				}
				var stderr syncBuffer
				telemetry := start(t, &stderr)
				sampled := 0
				for range total {
					_, span := telemetry.Tracer.Start(context.Background(), "trade.request")
					if span.SpanContext().IsSampled() {
						sampled++
					}
					span.End()
				}
				stop(t, telemetry, 5*time.Second)
				if sampled < test.min || sampled > test.max {
					t.Errorf("取樣數 = %d，要 %d～%d", sampled, test.min, test.max)
				}
				if got := len(sink.spanList()); got != sampled {
					t.Errorf("收到的 span = %d，要 %d", got, sampled)
				}
				if text := stderr.String(); text != "" {
					t.Errorf("不應有記錄：%s", text)
				}
			})
		}
	})

	// F261229627-AC006：記錄可對應到追蹤。
	t.Run("記錄關聯", func(t *testing.T) {
		clearSignalEnv(t)
		sink, address := startSink(t, "127.0.0.1:0")
		t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://"+address)
		t.Setenv("OTEL_TRACES_SAMPLER", "always_on")
		var stderr, own syncBuffer
		telemetry := start(t, &own)
		logger := telemetry.Logger(slog.NewTextHandler(&stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))

		ctx, span := telemetry.Tracer.Start(context.Background(), "trade.request")
		logger.With("stream", 7).InfoContext(ctx, "慢請求")
		logger.With("stream", 7).WithGroup("detail").Info("分組", "trades", 3)
		logger.DebugContext(ctx, "除錯")
		logger.Info("一般")
		unsampled := trace.ContextWithSpanContext(context.Background(), trace.NewSpanContext(trace.SpanContextConfig{
			TraceID: trace.TraceID{1}, SpanID: trace.SpanID{1},
		}))
		logger.InfoContext(unsampled, "未取樣")
		span.End()
		stop(t, telemetry, 5*time.Second)

		traceID, spanID := span.SpanContext().TraceID().String(), span.SpanContext().SpanID().String()
		lines := map[string]string{}
		for _, line := range strings.Split(strings.TrimSpace(stderr.String()), "\n") {
			for _, message := range []string{"慢請求", "分組", "除錯", "一般", "未取樣"} {
				if strings.Contains(line, "msg="+message) {
					lines[message] = line
				}
			}
		}
		if line := lines["慢請求"]; !strings.Contains(line, "trace_id="+traceID) ||
			!strings.Contains(line, "span_id="+spanID) || !strings.Contains(line, "stream=7") {
			t.Errorf("stderr 的慢請求 = %q", line)
		}
		if line := lines["分組"]; !strings.Contains(line, "stream=7") || !strings.Contains(line, "detail.trades=3") {
			t.Errorf("stderr 的分組記錄 = %q", line)
		}
		for _, message := range []string{"分組", "一般", "未取樣"} {
			if line := lines[message]; line == "" || strings.Contains(line, "trace_id") || strings.Contains(line, "span_id") {
				t.Errorf("stderr 的%s = %q", message, line)
			}
		}
		if _, ok := lines["除錯"]; ok {
			t.Error("低於層級的記錄寫到了 stderr")
		}

		records := sink.records()
		if len(records) != 4 {
			t.Errorf("收集端的記錄 = %v，要 4 筆", records)
		}
		if _, ok := records["除錯"]; ok {
			t.Error("低於層級的記錄送到了收集端")
		}
		slow := records["慢請求"]
		if hex.EncodeToString(slow.GetTraceId()) != traceID || hex.EncodeToString(slow.GetSpanId()) != spanID {
			t.Errorf("收集端的追蹤編號 = %x/%x，要 %s/%s", slow.GetTraceId(), slow.GetSpanId(), traceID, spanID)
		}
		// 關聯由記錄本身的欄位表示，不重複加屬性。
		if keys := recordKeys(slow); keys != "stream" {
			t.Errorf("慢請求的屬性 = %q", keys)
		}
		if keys := recordKeys(records["分組"]); keys != "detail,stream" {
			t.Errorf("分組記錄的屬性 = %q", keys)
		}
		if len(records["一般"].GetTraceId()) != 0 {
			t.Error("沒有 span 的記錄不應有追蹤編號")
		}
		if len(sink.spanList()) != 1 {
			t.Errorf("收到的 span = %v", sink.spanList())
		}
		if text := own.String(); text != "" {
			t.Errorf("不應有匯出錯誤：%s", text)
		}
	})

	// F261229627-AC008：匯出失敗的訊息不會再送往收集端。
	t.Run("追蹤被拒絕", func(t *testing.T) {
		clearSignalEnv(t)
		sink, address := startSink(t, "127.0.0.1:0")
		sink.rejectTraces = true
		t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://"+address)
		t.Setenv("OTEL_TRACES_SAMPLER", "always_on")
		var stderr syncBuffer
		telemetry := start(t, &stderr)
		logger := telemetry.Logger(slog.NewTextHandler(&stderr, nil))
		_, span := telemetry.Tracer.Start(context.Background(), "trade.request")
		span.End()
		logger.Info("串流結束")
		stop(t, telemetry, 5*time.Second)

		if text := stderr.String(); !strings.Contains(text, "匯出失敗") || !strings.Contains(text, "signal=traces") {
			t.Errorf("缺少追蹤匯出失敗記錄：%q", text)
		}
		records := sink.records()
		if len(records) != 1 || records["串流結束"] == nil {
			t.Errorf("收集端的記錄 = %v", records)
		}
	})

	t.Run("各訊號的專用位址", func(t *testing.T) {
		clearSignalEnv(t)
		sink, address := startSink(t, "127.0.0.1:0")
		for _, key := range []string{"METRICS", "TRACES", "LOGS"} {
			t.Setenv("OTEL_EXPORTER_OTLP_"+key+"_ENDPOINT", "http://"+address)
		}
		sendOne(t, sink)
	})

	t.Run("未設定位址時送到本機", func(t *testing.T) {
		clearSignalEnv(t)
		sink, _ := startSink(t, "127.0.0.1:4317")
		sendOne(t, sink)
	})

	t.Run("接收端不回應", func(t *testing.T) {
		clearSignalEnv(t)
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		var mu sync.Mutex
		var conns []net.Conn
		t.Cleanup(func() {
			listener.Close()
			mu.Lock()
			defer mu.Unlock()
			for _, conn := range conns {
				conn.Close()
			}
		})
		go func() {
			for {
				conn, err := listener.Accept()
				if err != nil {
					return
				}
				mu.Lock()
				conns = append(conns, conn)
				mu.Unlock()
			}
		}()
		t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://"+listener.Addr().String())
		t.Setenv("OTEL_TRACES_SAMPLER", "always_on")
		var stderr syncBuffer
		telemetry := start(t, &stderr)
		_, span := telemetry.Tracer.Start(context.Background(), "trade.request")
		span.End()
		telemetry.Logger(slog.NewTextHandler(&stderr, nil)).Info("服務停止")

		started := time.Now()
		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		defer cancel()
		telemetry.Shutdown(ctx)
		if elapsed := time.Since(started); elapsed > 3*time.Second {
			t.Errorf("Shutdown 花了 %v", elapsed)
		}
	})
}

// sendOne 各送出一個 span 與一筆記錄，確認 sink 有收到。
func sendOne(t *testing.T, sink *sink) {
	t.Helper()
	t.Setenv("OTEL_TRACES_SAMPLER", "always_on")
	var stderr, own syncBuffer
	telemetry := start(t, &own)
	_, span := telemetry.Tracer.Start(context.Background(), "trade.request")
	span.End()
	telemetry.Logger(slog.NewTextHandler(&stderr, nil)).Info("服務啟動")
	stop(t, telemetry, 5*time.Second)
	if len(sink.spanList()) != 1 || sink.records()["服務啟動"] == nil {
		t.Errorf("span = %v，記錄 = %v", sink.spanList(), sink.records())
	}
	if text := own.String(); text != "" {
		t.Errorf("不應有匯出錯誤：%s", text)
	}
}

// start 啟動匯出，匯出錯誤寫到 stderr。
func start(t *testing.T, stderr *syncBuffer) *Telemetry {
	t.Helper()
	telemetry, err := Start(context.Background(), []string{"BTC-USDT"}, func(string) int { return 0 },
		slog.New(slog.NewTextHandler(stderr, nil)))
	if err != nil {
		t.Fatal(err)
	}
	return telemetry
}

func stop(t *testing.T, telemetry *Telemetry, timeout time.Duration) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	if err := telemetry.Shutdown(ctx); err != nil {
		t.Errorf("Shutdown: %v", err)
	}
}

// clearSignalEnv 移除會影響匯出目的地與取樣的環境變數，測試結束後還原。
func clearSignalEnv(t *testing.T) {
	t.Helper()
	clearEnv(t)
	for _, key := range []string{
		"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT",
		"OTEL_EXPORTER_OTLP_LOGS_ENDPOINT",
		"OTEL_TRACES_SAMPLER",
		"OTEL_TRACES_SAMPLER_ARG",
	} {
		t.Setenv(key, "")
		os.Unsetenv(key)
	}
}

type syncBuffer struct {
	mu     sync.Mutex
	buffer bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buffer.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buffer.String()
}

// sink 是接收三種訊號的行程內 OTLP 接收端。
type sink struct {
	rejectTraces bool

	mu    sync.Mutex
	spans []*spandata.Span
	logs  []*logdata.LogRecord
}

type traceSink struct {
	tracepb.UnimplementedTraceServiceServer
	*sink
}

func (s traceSink) Export(_ context.Context, r *tracepb.ExportTraceServiceRequest) (*tracepb.ExportTraceServiceResponse, error) {
	if s.rejectTraces {
		return nil, status.Error(codes.InvalidArgument, "拒絕追蹤")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, resource := range r.ResourceSpans {
		for _, scope := range resource.ScopeSpans {
			s.spans = append(s.spans, scope.Spans...)
		}
	}
	return &tracepb.ExportTraceServiceResponse{}, nil
}

type logSink struct {
	logpb.UnimplementedLogsServiceServer
	*sink
}

func (s logSink) Export(_ context.Context, r *logpb.ExportLogsServiceRequest) (*logpb.ExportLogsServiceResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, resource := range r.ResourceLogs {
		for _, scope := range resource.ScopeLogs {
			s.logs = append(s.logs, scope.LogRecords...)
		}
	}
	return &logpb.ExportLogsServiceResponse{}, nil
}

func (s *sink) spanList() []*spandata.Span {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.spans
}

// records 依訊息內容回傳收到的記錄。
func (s *sink) records() map[string]*logdata.LogRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	records := map[string]*logdata.LogRecord{}
	for _, record := range s.logs {
		records[record.Body.GetStringValue()] = record
	}
	return records
}

// recordKeys 把記錄的屬性名稱排序後串成文字。
func recordKeys(record *logdata.LogRecord) string {
	keys := []string{}
	for _, attr := range record.GetAttributes() {
		keys = append(keys, attr.Key)
	}
	slices.Sort(keys)
	return strings.Join(keys, ",")
}

// startSink 在 address 啟動接收端。固定埠被占用時略過測試。
func startSink(t *testing.T, address string) (*sink, string) {
	t.Helper()
	listener, err := net.Listen("tcp", address)
	if err != nil {
		if !strings.HasSuffix(address, ":0") {
			t.Skipf("%s 無法監聽：%v", address, err)
		}
		t.Fatal(err)
	}
	s := &sink{}
	server := grpc.NewServer()
	tracepb.RegisterTraceServiceServer(server, traceSink{sink: s})
	logpb.RegisterLogsServiceServer(server, logSink{sink: s})
	metricpb.RegisterMetricsServiceServer(server, &collector{})
	go server.Serve(listener)
	t.Cleanup(server.Stop)
	return s, listener.Addr().String()
}
