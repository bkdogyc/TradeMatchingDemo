package perf_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	logpb "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	metricpb "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	tracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/grpc"

	"tradematching/internal/matching"
	"tradematching/internal/server"
	"tradematching/internal/telemetry"
	"tradematching/test/perf/load"
)

// observeMode 是一種觀測模式。sampler 為空代表不設定取樣環境變數。
type observeMode struct {
	key, name    string
	observe      bool
	sampler, arg string
}

var observeModes = []observeMode{
	{key: "off", name: "關閉觀測"},
	{key: "sampled0", name: "開啟、取樣 0%", observe: true, sampler: "traceidratio", arg: "0"},
	{key: "sampled1", name: "開啟、預設取樣", observe: true},
	{key: "sampled100", name: "開啟、取樣 100%", observe: true, sampler: "always_on"},
}

var observeLoads = []load.Load{load.Single, load.Batch}

// sink 是行程內的 OTLP 收集端，收下資料後只計數。
type otlpSink struct {
	connections, metrics, spans atomic.Int64
}

type countingListener struct {
	net.Listener
	accepted *atomic.Int64
}

func (l countingListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err == nil {
		l.accepted.Add(1)
	}
	return conn, err
}

type metricSink struct {
	metricpb.UnimplementedMetricsServiceServer
	sink *otlpSink
}

func (s metricSink) Export(_ context.Context, request *metricpb.ExportMetricsServiceRequest) (*metricpb.ExportMetricsServiceResponse, error) {
	s.sink.metrics.Add(int64(len(request.GetResourceMetrics())))
	return &metricpb.ExportMetricsServiceResponse{}, nil
}

type spanSink struct {
	tracepb.UnimplementedTraceServiceServer
	sink *otlpSink
}

func (s spanSink) Export(_ context.Context, request *tracepb.ExportTraceServiceRequest) (*tracepb.ExportTraceServiceResponse, error) {
	for _, resource := range request.GetResourceSpans() {
		for _, scope := range resource.GetScopeSpans() {
			s.sink.spans.Add(int64(len(scope.GetSpans())))
		}
	}
	return &tracepb.ExportTraceServiceResponse{}, nil
}

type discardLogSink struct {
	logpb.UnimplementedLogsServiceServer
}

func (discardLogSink) Export(context.Context, *logpb.ExportLogsServiceRequest) (*logpb.ExportLogsServiceResponse, error) {
	return &logpb.ExportLogsServiceResponse{}, nil
}

// lockedBuffer 收集匯出失敗的訊息。
type lockedBuffer struct {
	mu     sync.Mutex
	buffer bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buffer.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buffer.String()
}

// startMode 依 mode 啟動收集端與服務。stop 停止服務並送出剩餘資料，之後 sink 的計數才完整。
func startMode(tb testing.TB, mode observeMode) (address string, sink *otlpSink, stop func()) {
	tb.Helper()
	for _, key := range []string{
		"OTEL_EXPORTER_OTLP_METRICS_ENDPOINT",
		"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT",
		"OTEL_EXPORTER_OTLP_LOGS_ENDPOINT",
		"OTEL_TRACES_SAMPLER",
		"OTEL_TRACES_SAMPLER_ARG",
	} {
		tb.Setenv(key, "")
		os.Unsetenv(key)
	}
	if mode.sampler != "" {
		tb.Setenv("OTEL_TRACES_SAMPLER", mode.sampler)
		tb.Setenv("OTEL_TRACES_SAMPLER_ARG", mode.arg)
	}
	// 預設 60 秒匯出一次，縮短後量測期間才包含匯出成本。
	tb.Setenv("OTEL_METRIC_EXPORT_INTERVAL", "1000")

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		tb.Fatal(err)
	}
	sink = &otlpSink{}
	collector := grpc.NewServer()
	metricpb.RegisterMetricsServiceServer(collector, metricSink{sink: sink})
	tracepb.RegisterTraceServiceServer(collector, spanSink{sink: sink})
	logpb.RegisterLogsServiceServer(collector, discardLogSink{})
	go collector.Serve(countingListener{listener, &sink.connections})
	tb.Cleanup(collector.Stop)
	tb.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://"+listener.Addr().String())

	var exporting *telemetry.Telemetry
	failures := &lockedBuffer{}
	service, err := load.Start(func(engine *matching.Engine, symbols []string) server.Config {
		if !mode.observe {
			return server.Config{}
		}
		errorLogger := slog.New(slog.NewTextHandler(failures, nil))
		exporting, err = telemetry.Start(context.Background(), symbols, engine.QueueLength, errorLogger)
		if err != nil {
			tb.Fatal(err)
		}
		return server.Config{
			Logger:  exporting.Logger(slog.NewTextHandler(io.Discard, nil)),
			Observe: &server.ObserveConfig{Metrics: exporting.Metrics, Tracer: exporting.Tracer},
		}
	})
	if err != nil {
		tb.Fatal(err)
	}
	stop = sync.OnceFunc(func() {
		service.Stop()
		if exporting != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := exporting.Shutdown(ctx); err != nil {
				tb.Errorf("停止匯出失敗：%v", err)
			}
		}
		if got := failures.String(); got != "" {
			tb.Errorf("匯出失敗：%s", got)
		}
		collector.Stop()
	})
	tb.Cleanup(stop)
	return service.Address(), sink, stop
}

// TestObserveLoad 驗證 F261229847-AC001：每種模式與負載都能量測。
func TestObserveLoad(t *testing.T) {
	for _, l := range observeLoads {
		for _, mode := range observeModes {
			t.Run(l.Name+"/"+mode.key, func(t *testing.T) {
				address, sink, stop := startMode(t, mode)
				client, err := load.Dial(address, l)
				if err != nil {
					t.Fatal(err)
				}
				defer client.Close()

				const commands = 4096
				result, err := client.Run(commands)
				if err != nil {
					t.Fatal(err)
				}
				client.Close()
				stop()

				// 每個指令一筆受理；賣單與買單兩兩成交，雙方各一筆成交回報。
				if result.Commands < commands || result.Accepted != result.Commands || result.Trades != result.Commands {
					t.Errorf("送出 %d 個指令（至少 %d），受理 %d、成交回報 %d",
						result.Commands, commands, result.Accepted, result.Trades)
				}
				for name, value := range map[string]float64{
					"每秒指令數": result.Rate,
					"p50":   float64(result.P50),
					"p99":   float64(result.P99),
					"配置次數":  result.Allocs,
					"位元組":   result.Bytes,
				} {
					if value <= 0 {
						t.Errorf("%s = %v，應大於 0", name, value)
					}
				}
				if result.P99 < result.P50 {
					t.Errorf("p99 %v 小於 p50 %v", result.P99, result.P50)
				}

				connections, metrics, spans := sink.connections.Load(), sink.metrics.Load(), sink.spans.Load()
				if !mode.observe {
					if connections != 0 {
						t.Errorf("收集端收到 %d 個連線，預期 0", connections)
					}
					return
				}
				if metrics == 0 {
					t.Error("收集端沒有收到指標")
				}
				switch mode.key {
				case "sampled0":
					if spans != 0 {
						t.Errorf("收集端收到 %d 個 span，預期 0", spans)
					}
				case "sampled100":
					if spans == 0 {
						t.Error("收集端沒有收到追蹤")
					}
				}
			})
		}
	}
}

// benchmarkWarmup 是量測前先送出、不計入結果的指令數。
const benchmarkWarmup = 8192

// observeResults 以「負載/模式」保存每次 -count 的結果。
var observeResults = map[string][]load.Result{}

// BenchmarkObserve 量測四種觀測模式，一次操作是一個指令。
func BenchmarkObserve(b *testing.B) {
	for _, l := range observeLoads {
		b.Run(l.Name, func(b *testing.B) {
			for _, mode := range observeModes {
				b.Run(mode.key, func(b *testing.B) { benchmarkMode(b, l, mode) })
			}
		})
	}
}

func benchmarkMode(b *testing.B, l load.Load, mode observeMode) {
	address, _, stop := startMode(b, mode)
	defer stop()
	client, err := load.Dial(address, l)
	if err != nil {
		b.Fatal(err)
	}
	defer client.Close()
	if _, err := client.Run(benchmarkWarmup); err != nil {
		b.Fatal(err)
	}

	b.ResetTimer()
	result, err := client.Run(b.N)
	b.StopTimer()
	if err != nil {
		b.Fatal(err)
	}
	b.ReportMetric(result.Rate, "指令/秒")
	b.ReportMetric(float64(result.P50.Nanoseconds()), "p50-ns")
	b.ReportMetric(float64(result.P99.Nanoseconds()), "p99-ns")
	b.ReportMetric(result.Allocs, "配置/指令")
	b.ReportMetric(result.Bytes, "B/指令")

	// 每次 -count 都從 b.N = 1 開始逐步放大，只保留最後一次。
	key := l.Name + "/" + mode.key
	if b.N == 1 || len(observeResults[key]) == 0 {
		observeResults[key] = append(observeResults[key], result)
	} else {
		observeResults[key][len(observeResults[key])-1] = result
	}
}

func TestMain(m *testing.M) {
	code := m.Run()
	printObserveResults(os.Stdout)
	os.Exit(code)
}

// printObserveResults 把量測結果印成 Markdown 表格。沒有量測時不印任何東西。
func printObserveResults(w io.Writer) {
	if len(observeResults) == 0 {
		return
	}
	columns := []struct {
		title, format string
		value         func(load.Result) float64
	}{
		{"每秒指令數", "%.0f", func(r load.Result) float64 { return r.Rate }},
		{"p50（ms）", "%.3f", func(r load.Result) float64 { return r.P50.Seconds() * 1000 }},
		{"p99（ms）", "%.3f", func(r load.Result) float64 { return r.P99.Seconds() * 1000 }},
		{"配置次數／指令", "%.2f", func(r load.Result) float64 { return r.Allocs }},
		{"位元組／指令", "%.1f", func(r load.Result) float64 { return r.Bytes }},
	}
	summarize := func(results []load.Result, value func(load.Result) float64) load.Summary {
		values := make([]float64, len(results))
		for i, r := range results {
			values[i] = value(r)
		}
		return load.Summarize(values)
	}

	for _, l := range observeLoads {
		base := observeResults[l.Name+"/off"]
		var rows strings.Builder
		for _, mode := range observeModes {
			results := observeResults[l.Name+"/"+mode.key]
			if len(results) == 0 {
				continue
			}
			fmt.Fprintf(&rows, "| %s |", mode.name)
			for _, column := range columns {
				s := summarize(results, column.value)
				fmt.Fprintf(&rows, " "+column.format+"（"+column.format+"～"+column.format+"）", s.Median, s.Min, s.Max)
				if mode.key != "off" && len(base) > 0 {
					fmt.Fprintf(&rows, " %+.1f%%", load.Diff(summarize(base, column.value).Median, s.Median))
				}
				rows.WriteString(" |")
			}
			fmt.Fprintf(&rows, " %d |\n", len(results))
		}
		if rows.Len() == 0 {
			continue
		}
		fmt.Fprintf(w, "\n每則請求 %d 個指令：中位數（最小～最大），百分比為中位數相對於關閉觀測的差異\n\n| 模式 |", l.Commands)
		for _, column := range columns {
			fmt.Fprintf(w, " %s |", column.title)
		}
		fmt.Fprintf(w, " 次數 |\n|%s\n%s", strings.Repeat("---|", len(columns)+2), rows.String())
	}
	fmt.Fprintf(w, "\n環境：%s、%s/%s、%d CPU、%s\n",
		runtime.Version(), runtime.GOOS, runtime.GOARCH, runtime.NumCPU(), time.Now().Format(time.DateOnly))
}
