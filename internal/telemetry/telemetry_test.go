package telemetry

import (
	"bytes"
	"context"
	"log/slog"
	"net"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	collectorpb "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	"google.golang.org/grpc"
)

// F261229815-AC004：耗時分布能分辨微秒到秒。
func TestMetrics(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() { provider.Shutdown(context.Background()) })

	lengths := map[string]int{"BTC-USDT": 3, "ETH-USDT": 0}
	m, err := NewMetrics(provider, []string{"BTC-USDT", "ETH-USDT"}, func(symbol string) int { return lengths[symbol] })
	if err != nil {
		t.Fatal(err)
	}

	for _, d := range []time.Duration{2 * time.Microsecond, 200 * time.Microsecond, 20 * time.Millisecond, 2 * time.Second} {
		m.SymbolPhase("match", "BTC-USDT", d)
	}
	m.Phase("validate", time.Millisecond)
	m.Request(time.Millisecond)
	m.Commands("limit", "BTC-USDT", 2)
	m.Rejections("unknown_symbol", 4)
	m.Trades("BTC-USDT", 5)
	m.StreamStarted()
	m.StreamStarted()
	m.StreamEnded()
	// 未知交易對不得成為屬性。
	m.SymbolPhase("match", "XXX", time.Millisecond)
	m.Commands("limit", "XXX", 1)
	m.Trades("XXX", 1)

	var data metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &data); err != nil {
		t.Fatal(err)
	}
	got := map[string]metricdata.Metrics{}
	for _, scope := range data.ScopeMetrics {
		for _, item := range scope.Metrics {
			got[item.Name] = item
		}
	}
	if len(got) != 7 {
		t.Fatalf("指標數 = %d，要 7：%v", len(got), got)
	}

	histogram := func(name string) []metricdata.HistogramDataPoint[float64] {
		t.Helper()
		h, ok := got[name].Data.(metricdata.Histogram[float64])
		if !ok || got[name].Unit != "s" {
			t.Fatalf("%s 要是單位為秒的 histogram：%+v", name, got[name])
		}
		return h.DataPoints
	}
	phases := map[string]metricdata.HistogramDataPoint[float64]{}
	for _, point := range histogram("matching.phase.duration") {
		phases[attributes(point.Attributes.ToSlice())] = point
	}
	if len(phases) != 2 {
		t.Fatalf("階段耗時的屬性組合 = %v", phases)
	}
	if point := phases["phase=validate"]; point.Count != 1 {
		t.Errorf("validate 樣本數 = %d", point.Count)
	}
	match := phases["phase=match,symbol=BTC-USDT"]
	if match.Count != 4 {
		t.Fatalf("match 樣本數 = %d，要 4", match.Count)
	}
	occupied := 0
	for _, count := range match.BucketCounts {
		if count > 1 {
			t.Errorf("四個樣本要落在不同區間：%v", match.BucketCounts)
		}
		if count > 0 {
			occupied++
		}
	}
	if occupied != 4 {
		t.Errorf("有樣本的區間數 = %d，要 4", occupied)
	}
	for _, name := range []string{"matching.phase.duration", "matching.request.duration"} {
		bounds := histogram(name)[0].Bounds
		if bounds[0] != 0.000001 || bounds[len(bounds)-1] != 10 {
			t.Errorf("%s 分界 = %v", name, bounds)
		}
	}
	if points := histogram("matching.request.duration"); len(points) != 1 || points[0].Count != 1 || points[0].Attributes.Len() != 0 {
		t.Errorf("請求總時間 = %+v", points)
	}

	sum := func(name string, monotonic bool, attrs string, want int64) {
		t.Helper()
		s, ok := got[name].Data.(metricdata.Sum[int64])
		if !ok || s.IsMonotonic != monotonic {
			t.Fatalf("%s 類型不符：%+v", name, got[name].Data)
		}
		if len(s.DataPoints) != 1 {
			t.Fatalf("%s 要只有一組時間序列：%+v", name, s.DataPoints)
		}
		point := s.DataPoints[0]
		if a := attributes(point.Attributes.ToSlice()); a != attrs || point.Value != want {
			t.Errorf("%s = %d {%s}，要 %d {%s}", name, point.Value, a, want, attrs)
		}
	}
	sum("matching.commands", true, "symbol=BTC-USDT,type=limit", 2)
	sum("matching.rejections", true, "reason=unknown_symbol", 4)
	sum("matching.trades", true, "symbol=BTC-USDT", 5)
	sum("matching.streams.active", false, "", 1)

	gauge, ok := got["matching.queue.length"].Data.(metricdata.Gauge[int64])
	if !ok {
		t.Fatalf("佇列長度要是 gauge：%+v", got["matching.queue.length"].Data)
	}
	queue := map[string]int64{}
	for _, point := range gauge.DataPoints {
		queue[attributes(point.Attributes.ToSlice())] = point.Value
	}
	if len(queue) != 2 || queue["symbol=BTC-USDT"] != 3 || queue["symbol=ETH-USDT"] != 0 {
		t.Errorf("佇列長度 = %v", queue)
	}
}

// attributes 把屬性串成依名稱排序的文字（attribute.Set 本身已排序）。
func attributes(list []attribute.KeyValue) string {
	parts := make([]string, len(list))
	for i, kv := range list {
		parts[i] = string(kv.Key) + "=" + kv.Value.String()
	}
	return strings.Join(parts, ",")
}

// F261229815-AC007：服務名稱可設定。
func TestStart(t *testing.T) {
	for name, test := range map[string]struct{ env, want string }{
		"預設名稱": {"", "tradematching"},
		"覆寫名稱": {"matching-dev", "matching-dev"},
	} {
		t.Run(name, func(t *testing.T) {
			clearEnv(t)
			collector, address := startCollector(t, "127.0.0.1:0")
			t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://"+address)
			if test.env != "" {
				t.Setenv("OTEL_SERVICE_NAME", test.env)
			}
			logs := export(t, 5*time.Second)
			collector.check(t, test.want)
			if logs != "" {
				t.Errorf("不應有記錄：%s", logs)
			}
		})
	}

	t.Run("未設定位址時送到本機", func(t *testing.T) {
		clearEnv(t)
		collector, _ := startCollector(t, "127.0.0.1:4317")
		export(t, 5*time.Second)
		collector.check(t, "tradematching")
	})

	t.Run("接收端不回應", func(t *testing.T) {
		clearEnv(t)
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

		started := time.Now()
		logs := export(t, 500*time.Millisecond)
		if elapsed := time.Since(started); elapsed > 3*time.Second {
			t.Errorf("Shutdown 花了 %v", elapsed)
		}
		if !strings.Contains(logs, "匯出失敗") || !strings.Contains(logs, "level=ERROR") {
			t.Errorf("缺少匯出失敗記錄：%q", logs)
		}
	})
}

// export 啟動匯出、記一筆成交後停止，回傳期間的記錄。
func export(t *testing.T, timeout time.Duration) string {
	t.Helper()
	var logs bytes.Buffer
	telemetry, err := Start(context.Background(), []string{"BTC-USDT"}, func(string) int { return 0 },
		slog.New(slog.NewTextHandler(&logs, nil)))
	if err != nil {
		t.Fatal(err)
	}
	telemetry.Metrics.Trades("BTC-USDT", 1)
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	// 接收端不回應時 Shutdown 可能回傳逾時錯誤，由呼叫端決定是否在意。
	if err := telemetry.Shutdown(ctx); err != nil && ctx.Err() == nil {
		t.Errorf("Shutdown: %v", err)
	}
	return logs.String()
}

// clearEnv 移除會影響匯出目的地與服務名稱的環境變數，測試結束後還原。
func clearEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{
		"OTEL_EXPORTER_OTLP_ENDPOINT",
		"OTEL_EXPORTER_OTLP_METRICS_ENDPOINT",
		"OTEL_SERVICE_NAME",
		"OTEL_RESOURCE_ATTRIBUTES",
	} {
		t.Setenv(key, "")
		os.Unsetenv(key)
	}
}

type collector struct {
	collectorpb.UnimplementedMetricsServiceServer

	mu       sync.Mutex
	requests []*collectorpb.ExportMetricsServiceRequest
}

func (c *collector) Export(_ context.Context, r *collectorpb.ExportMetricsServiceRequest) (*collectorpb.ExportMetricsServiceResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.requests = append(c.requests, r)
	return &collectorpb.ExportMetricsServiceResponse{}, nil
}

// check 確認收到的資料含成交筆數，且服務名稱為 service。
func (c *collector) check(t *testing.T, service string) {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	var names []string
	trades := false
	for _, request := range c.requests {
		for _, resource := range request.ResourceMetrics {
			for _, attr := range resource.Resource.Attributes {
				if attr.Key == "service.name" {
					names = append(names, attr.Value.GetStringValue())
				}
			}
			for _, scope := range resource.ScopeMetrics {
				for _, item := range scope.Metrics {
					trades = trades || item.Name == "matching.trades"
				}
			}
		}
	}
	if len(names) == 0 || names[len(names)-1] != service {
		t.Errorf("服務名稱 = %v，要 %s", names, service)
	}
	if !trades {
		t.Error("沒有收到停止前記錄的指標")
	}
}

// startCollector 在 address 啟動行程內的 OTLP 接收端。固定埠被占用時略過測試。
func startCollector(t *testing.T, address string) (*collector, string) {
	t.Helper()
	listener, err := net.Listen("tcp", address)
	if err != nil {
		if !strings.HasSuffix(address, ":0") {
			t.Skipf("%s 無法監聽：%v", address, err)
		}
		t.Fatal(err)
	}
	c := &collector{}
	server := grpc.NewServer()
	collectorpb.RegisterMetricsServiceServer(server, c)
	go server.Serve(listener)
	t.Cleanup(server.Stop)
	return c, listener.Addr().String()
}
