package main

import (
	"context"
	"maps"
	"net"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	collectorpb "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	metricpb "go.opentelemetry.io/proto/otlp/metrics/v1"
	"google.golang.org/grpc"

	matchingv1 "tradematching/api/matching/v1"
)

// TestMain 把收集端指向行程內的接收端，讓開啟觀測的測試不會連到開發機上真正的
// 收集端，停止服務時也不必等待匯出逾時。
func TestMain(m *testing.M) {
	for _, key := range []string{
		"OTEL_EXPORTER_OTLP_METRICS_ENDPOINT",
		"OTEL_SERVICE_NAME",
		"OTEL_RESOURCE_ATTRIBUTES",
		"OTEL_METRIC_EXPORT_INTERVAL",
	} {
		os.Unsetenv(key)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		panic(err)
	}
	server := grpc.NewServer()
	collectorpb.RegisterMetricsServiceServer(server, &collector{})
	go server.Serve(listener)
	os.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://"+listener.Addr().String())

	code := m.Run()
	server.Stop()
	os.Exit(code)
}

// TestExport 驗證 F261229815-AC001、F261229815-AC005、F261229815-AC006、
// F261229815-AC007。
func TestExport(t *testing.T) {
	t.Run("F261229815-AC001 收集端收到各階段耗時與計數", testExportCounts)
	t.Run("F261229815-AC005 關閉觀測時沒有對外連線", testExportDisabled)
	t.Run("F261229815-AC006 收集端無法連線", func(t *testing.T) {
		listener := listen(t)
		address := listener.Addr().String()
		listener.Close()
		testExportBroken(t, address)
	})
	t.Run("F261229815-AC006 收集端接受連線但不回應", func(t *testing.T) {
		address, _ := silent(t)
		testExportBroken(t, address)
	})
	t.Run("F261229815-AC007 預設服務名稱", func(t *testing.T) {
		testExportServiceName(t, "", "tradematching")
	})
	t.Run("F261229815-AC007 覆寫服務名稱", func(t *testing.T) {
		testExportServiceName(t, "matching-dev", "matching-dev")
	})
}

func testExportCounts(t *testing.T) {
	received := startCollector(t)
	s := startService(t, "-observe")
	c := s.open(t)

	market := order(2, matchingv1.Side_SIDE_BUY, 0, 5)
	market.GetNewOrder().Type = matchingv1.OrderType_ORDER_TYPE_MARKET
	// 兩筆受理、兩筆成交。
	c.trade(4, order(1, matchingv1.Side_SIDE_SELL, 100, 5), market)
	// 兩筆拒絕。
	c.trade(2,
		&matchingv1.Command{
			ClientRef: 3,
			Symbol:    "BTC-USDT",
			Action:    &matchingv1.Command_CancelOrder{CancelOrder: &matchingv1.CancelOrder{OrderId: 1 << 40}},
		},
		order(4, matchingv1.Side_SIDE_BUY, 100, 0))
	s.stop(t)

	got := received.points(t)
	want := map[string]map[string]int64{
		"matching.commands": {
			"symbol=BTC-USDT,type=limit":  1,
			"symbol=BTC-USDT,type=market": 1,
			"symbol=BTC-USDT,type=cancel": 1,
		},
		"matching.trades": {"symbol=BTC-USDT": 1},
		"matching.rejections": {
			"reason=order_not_found":  1,
			"reason=invalid_quantity": 1,
		},
		"matching.request.duration": {"": 2},
		"matching.phase.duration": {
			"phase=validate":                2,
			"phase=queue,symbol=BTC-USDT":   2,
			"phase=match,symbol=BTC-USDT":   2,
			"phase=deliver,symbol=BTC-USDT": 2,
			"phase=send":                    2,
		},
	}
	for name, points := range want {
		if !maps.Equal(got[name], points) {
			t.Errorf("%s = %v，want %v", name, got[name], points)
		}
	}
}

func testExportDisabled(t *testing.T) {
	address, accepted := silent(t)
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://"+address)
	t.Setenv("OTEL_METRIC_EXPORT_INTERVAL", "10")

	s := startService(t)
	s.open(t).match()
	s.stop(t)

	// 接受連線的 goroutine 可能稍晚才執行。
	time.Sleep(100 * time.Millisecond)
	if n := accepted.Load(); n != 0 {
		t.Fatalf("收集端收到 %d 個連線，want 0", n)
	}
}

// testExportBroken 以異常的收集端下單成交，再確認服務能在期限內停止。
func testExportBroken(t *testing.T, address string) {
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://"+address)
	// 讓下單期間也有進行中的匯出。
	t.Setenv("OTEL_METRIC_EXPORT_INTERVAL", "10")

	s := startService(t, "-observe")
	c := s.open(t)
	time.Sleep(50 * time.Millisecond)
	c.match()
	// stop 在 10 秒內沒有返回即失敗。
	s.stop(t)

	if !strings.Contains(s.stderr.String(), "匯出失敗") {
		t.Errorf("stderr 缺少匯出失敗記錄：%q", s.stderr.String())
	}
	if want := "listening on " + s.address + "\n"; s.stdout.String() != want {
		t.Errorf("stdout %q，want %q", s.stdout.String(), want)
	}
}

func testExportServiceName(t *testing.T, env, want string) {
	received := startCollector(t)
	if env != "" {
		t.Setenv("OTEL_SERVICE_NAME", env)
	}
	s := startService(t, "-observe")
	s.stop(t)

	if got := received.serviceName(t); got != want {
		t.Errorf("服務名稱 %q，want %q", got, want)
	}
}

func order(ref uint64, side matchingv1.Side, price, quantity int64) *matchingv1.Command {
	return &matchingv1.Command{
		ClientRef: ref,
		Symbol:    "BTC-USDT",
		Action: &matchingv1.Command_NewOrder{
			NewOrder: &matchingv1.NewOrder{Side: side, Price: price, Quantity: quantity},
		},
	}
}

// trade 以一則請求送出 commands，並讀完 reports 筆回報。
func (c *client) trade(reports int, commands ...*matchingv1.Command) {
	c.t.Helper()
	if err := c.stream.Send(&matchingv1.TradeRequest{Commands: commands}); err != nil {
		c.t.Fatalf("送出指令：%v", err)
	}
	for received := 0; received < reports; {
		response, err := c.stream.Recv()
		if err != nil {
			c.t.Fatalf("接收回報：%v", err)
		}
		received += len(response.GetReports())
	}
}

// match 送出可互相成交的賣單與買單，讀完兩筆受理與兩筆成交。
func (c *client) match() {
	c.t.Helper()
	c.trade(4, order(1, matchingv1.Side_SIDE_SELL, 100, 5), order(2, matchingv1.Side_SIDE_BUY, 100, 5))
}

func listen(t *testing.T) net.Listener {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	return listener
}

// silent 啟動接受連線但不回應的監聽，回傳位址與已接受的連線數。
func silent(t *testing.T) (string, *atomic.Int64) {
	t.Helper()
	listener := listen(t)
	accepted := &atomic.Int64{}
	var mu sync.Mutex
	var conns []net.Conn
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			accepted.Add(1)
			mu.Lock()
			conns = append(conns, conn)
			mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		listener.Close()
		<-done
		mu.Lock()
		defer mu.Unlock()
		for _, conn := range conns {
			conn.Close()
		}
	})
	return listener.Addr().String(), accepted
}

// collector 是行程內的 OTLP 接收端。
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

// startCollector 啟動接收端，並把收集端位址指向它直到測試結束。
func startCollector(t *testing.T) *collector {
	t.Helper()
	listener := listen(t)
	c := &collector{}
	server := grpc.NewServer()
	collectorpb.RegisterMetricsServiceServer(server, c)
	go server.Serve(listener)
	t.Cleanup(server.Stop)
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://"+listener.Addr().String())
	return c
}

// last 回傳最後一次收到的資料，指標為累計值。
func (c *collector) last(t *testing.T) []*metricpb.ResourceMetrics {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.requests) == 0 {
		t.Fatal("收集端沒有收到指標")
	}
	return c.requests[len(c.requests)-1].GetResourceMetrics()
}

func (c *collector) serviceName(t *testing.T) string {
	t.Helper()
	for _, resource := range c.last(t) {
		for _, attr := range resource.GetResource().GetAttributes() {
			if attr.GetKey() == "service.name" {
				return attr.GetValue().GetStringValue()
			}
		}
	}
	return ""
}

// points 以指標名稱與屬性為鍵回傳數值。histogram 的值是樣本數。
func (c *collector) points(t *testing.T) map[string]map[string]int64 {
	t.Helper()
	got := map[string]map[string]int64{}
	for _, resource := range c.last(t) {
		for _, scope := range resource.GetScopeMetrics() {
			for _, item := range scope.GetMetrics() {
				points := map[string]int64{}
				got[item.GetName()] = points
				for _, p := range item.GetSum().GetDataPoints() {
					points[attributeText(p.GetAttributes())] = p.GetAsInt()
				}
				for _, p := range item.GetHistogram().GetDataPoints() {
					points[attributeText(p.GetAttributes())] = int64(p.GetCount())
				}
			}
		}
	}
	return got
}

// attributeText 把屬性串成文字，SDK 匯出的屬性已依名稱排序。
func attributeText(list []*commonpb.KeyValue) string {
	parts := make([]string, len(list))
	for i, kv := range list {
		parts[i] = kv.GetKey() + "=" + kv.GetValue().GetStringValue()
	}
	return strings.Join(parts, ",")
}
