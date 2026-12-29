package main

import (
	"context"
	"encoding/hex"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	logpb "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	metricpb "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	tracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	logdata "go.opentelemetry.io/proto/otlp/logs/v1"
	spandata "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// TestExportTrace 經由服務程式驗證 F261229627-AC005、F261229627-AC006、
// F261229627-AC008、F261229627-AC009。
func TestExportTrace(t *testing.T) {
	for _, row := range []struct {
		name     string
		sampler  string
		min, max int
	}{
		{"F261229627-AC005 未設定", "", 1, 49},
		{"F261229627-AC005 全部取樣", "always_on", 1000, 1000},
		{"F261229627-AC005 不取樣", "always_off", 0, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			received := startSignals(t)
			if row.sampler != "" {
				t.Setenv("OTEL_TRACES_SAMPLER", row.sampler)
			}
			// 佇列滿時 SDK 會丟棄 span，放大佇列讓收到的追蹤數只由取樣決定。
			t.Setenv("OTEL_BSP_MAX_QUEUE_SIZE", "10000")

			s := startService(t, "-observe", "-slow-request", "1ns")
			c := s.open(t)
			for range 1000 {
				c.exchange(1)
			}
			s.stderr.await(t, logSlow)
			s.stop(t)

			traces := map[string]bool{}
			for _, span := range received.spanList() {
				traces[string(span.GetTraceId())] = true
			}
			if n := len(traces); n < row.min || n > row.max {
				t.Errorf("追蹤數 %d，want %d～%d", n, row.min, row.max)
			}
		})
	}

	t.Run("F261229627-AC006 記錄可對應到追蹤", testTraceCorrelation)
	t.Run("F261229627-AC008 匯出失敗的訊息不送往收集端", testTraceRejected)
	t.Run("F261229627-AC009 關閉觀測", testTraceDisabled)
}

func testTraceCorrelation(t *testing.T) {
	received := startSignals(t)
	t.Setenv("OTEL_TRACES_SAMPLER", "always_on")

	s := startService(t, "-observe", "-slow-request", "1ns")
	s.open(t).match()
	s.stderr.await(t, logSlow)
	s.stop(t)

	slow := s.stderr.count(t, logSlow)[0]
	traceID, spanID := slow["trace_id"], slow["span_id"]
	if traceID == "" || spanID == "" {
		t.Fatalf("慢請求記錄缺少追蹤編號：%v", slow)
	}
	records := received.records()
	remote := records[logSlow]
	if got := hex.EncodeToString(remote.GetTraceId()); got != traceID {
		t.Errorf("收集端記錄的 trace_id %q，want %q", got, traceID)
	}
	if got := hex.EncodeToString(remote.GetSpanId()); got != spanID {
		t.Errorf("收集端記錄的 span_id %q，want %q", got, spanID)
	}
	found := false
	for _, span := range received.spanList() {
		if span.GetName() == "trade.request" && hex.EncodeToString(span.GetTraceId()) == traceID &&
			hex.EncodeToString(span.GetSpanId()) == spanID {
			found = true
		}
	}
	if !found {
		t.Errorf("收集端沒有該請求的追蹤 %s/%s", traceID, spanID)
	}
	for _, message := range []string{"服務啟動", "串流開始", "串流結束", "服務停止"} {
		if records[message] == nil {
			t.Errorf("收集端缺少「%s」記錄", message)
		}
	}
}

func testTraceRejected(t *testing.T) {
	received := startSignals(t)
	received.rejectTraces = true
	t.Setenv("OTEL_TRACES_SAMPLER", "always_on")
	// 讓匯出在服務執行中就失敗，這時記錄仍在送往收集端。
	t.Setenv("OTEL_BSP_SCHEDULE_DELAY", "10")

	s := startService(t, "-observe")
	// match 讀完兩筆受理與兩筆成交。
	s.open(t).match()
	s.stderr.await(t, "匯出失敗")
	s.stop(t)

	records := received.records()
	if records["匯出失敗"] != nil {
		t.Error("匯出失敗的訊息送到了收集端")
	}
	if records["串流結束"] == nil {
		t.Errorf("收集端沒有收到記錄：%v", records)
	}
}

func testTraceDisabled(t *testing.T) {
	clearTraceEnv(t)
	address, accepted := silent(t)
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://"+address)
	t.Setenv("OTEL_TRACES_SAMPLER", "always_on")

	s := startService(t)
	s.open(t, grpc.WithStreamInterceptor(withTraceparent)).match()
	s.stop(t)

	// 接受連線的 goroutine 可能稍晚才執行。
	time.Sleep(100 * time.Millisecond)
	if n := accepted.Load(); n != 0 {
		t.Errorf("收集端收到 %d 個連線，want 0", n)
	}
	for _, message := range []string{"服務啟動", "串流開始", "串流結束", "服務停止"} {
		if len(s.stderr.count(t, message)) != 1 {
			t.Errorf("stderr 缺少「%s」記錄：%s", message, s.stderr.String())
		}
	}
	if strings.Contains(s.stderr.String(), "trace_id") {
		t.Errorf("stderr 不應含 trace_id：%s", s.stderr.String())
	}
}

// withTraceparent 在開啟串流時帶上客戶端的 traceparent。
func withTraceparent(ctx context.Context, desc *grpc.StreamDesc, conn *grpc.ClientConn, method string,
	streamer grpc.Streamer, options ...grpc.CallOption) (grpc.ClientStream, error) {
	ctx = metadata.AppendToOutgoingContext(ctx, "traceparent", "00-0102030405060708090a0b0c0d0e0f10-0102030405060708-01")
	return streamer(ctx, desc, conn, method, options...)
}

// clearTraceEnv 移除 TestMain 沒有清除、會影響追蹤與記錄匯出的環境變數。
func clearTraceEnv(t *testing.T) {
	t.Helper()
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

// signals 是接收三種訊號的行程內 OTLP 接收端，指標只接收不檢查。
type signals struct {
	rejectTraces bool

	mu    sync.Mutex
	spans []*spandata.Span
	logs  []*logdata.LogRecord
}

type traceReceiver struct {
	tracepb.UnimplementedTraceServiceServer
	*signals
}

func (r traceReceiver) Export(_ context.Context, request *tracepb.ExportTraceServiceRequest) (*tracepb.ExportTraceServiceResponse, error) {
	if r.rejectTraces {
		return nil, status.Error(codes.InvalidArgument, "拒絕追蹤")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, resource := range request.GetResourceSpans() {
		for _, scope := range resource.GetScopeSpans() {
			r.spans = append(r.spans, scope.GetSpans()...)
		}
	}
	return &tracepb.ExportTraceServiceResponse{}, nil
}

type logReceiver struct {
	logpb.UnimplementedLogsServiceServer
	*signals
}

func (r logReceiver) Export(_ context.Context, request *logpb.ExportLogsServiceRequest) (*logpb.ExportLogsServiceResponse, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, resource := range request.GetResourceLogs() {
		for _, scope := range resource.GetScopeLogs() {
			r.logs = append(r.logs, scope.GetLogRecords()...)
		}
	}
	return &logpb.ExportLogsServiceResponse{}, nil
}

// startSignals 啟動接收端，並把收集端位址指向它直到測試結束。
// rejectTraces 須在服務啟動前設定。
func startSignals(t *testing.T) *signals {
	t.Helper()
	clearTraceEnv(t)
	listener := listen(t)
	received := &signals{}
	server := grpc.NewServer()
	tracepb.RegisterTraceServiceServer(server, traceReceiver{signals: received})
	logpb.RegisterLogsServiceServer(server, logReceiver{signals: received})
	metricpb.RegisterMetricsServiceServer(server, &collector{})
	go server.Serve(listener)
	t.Cleanup(server.Stop)
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://"+listener.Addr().String())
	return received
}

func (s *signals) spanList() []*spandata.Span {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.spans
}

// records 依訊息內容回傳收到的記錄。
func (s *signals) records() map[string]*logdata.LogRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	records := map[string]*logdata.LogRecord{}
	for _, record := range s.logs {
		records[record.GetBody().GetStringValue()] = record
	}
	return records
}
