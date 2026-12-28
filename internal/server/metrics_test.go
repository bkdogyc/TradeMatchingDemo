package server_test

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"google.golang.org/grpc"

	matchingv1 "tradematching/api/matching/v1"
	"tradematching/internal/matching"
	"tradematching/internal/server"
	"tradematching/internal/telemetry"
)

// TestServerMetrics 驗證 F261229815-AC001、F261229815-AC002、F261229815-AC003。
func TestServerMetrics(t *testing.T) {
	t.Run("F261229815-AC001 各階段耗時與計數", testMetricsCounts)
	t.Run("F261229815-AC001 跨交易對的請求各自記錄耗時", testMetricsPerSymbol)
	t.Run("F261229815-AC002 串流數與佇列長度", testMetricsStreamsAndQueue)
	t.Run("F261229815-AC003 未知交易對的名稱不成為屬性", testMetricsUnknownSymbol)
	t.Run("中斷的請求也計入指標", testMetricsInterrupted)
	t.Run("串流結束前等待進行中的記錄寫入", testMetricsWaitForWrite)
}

func testMetricsCounts(t *testing.T) {
	s, _, reader := startMetrics(t, btc)
	tr := s.trader(t)

	market := command(2, btc, buy, 0, 5)
	market.GetNewOrder().Type = matchingv1.OrderType_ORDER_TYPE_MARKET
	tr.send(
		command(1, btc, sell, 100, 5),
		market,
		cancelCommand(3, btc, 1<<40),
		command(4, btc, buy, 100, 0))
	// 兩筆受理、兩筆成交、兩筆拒絕。
	tr.take(6)

	got := awaitRequests(t, reader, 1)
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
		"matching.phase.duration": {
			"phase=validate":                1,
			"phase=queue,symbol=BTC-USDT":   1,
			"phase=match,symbol=BTC-USDT":   1,
			"phase=deliver,symbol=BTC-USDT": 1,
			"phase=send":                    1,
		},
		"matching.request.duration": {"": 1},
	}
	for name, points := range want {
		if !maps.Equal(got[name], points) {
			t.Errorf("%s = %v，want %v", name, got[name], points)
		}
	}
}

func testMetricsPerSymbol(t *testing.T) {
	s, _, reader := startMetrics(t, btc, eth)
	tr := s.trader(t)

	// 單一交易對超過一段的回報上限，分段處理仍只記一個樣本。
	commands := orderBatch(1, 5000, btc, buy, minPrice, 1)
	tr.send(append(commands, command(5001, eth, buy, minPrice, 1))...)
	tr.take(5001)

	got := awaitRequests(t, reader, 1)
	phases := got["matching.phase.duration"]
	for _, symbol := range []string{btc, eth} {
		for _, phase := range []string{"queue", "match", "deliver"} {
			key := "phase=" + phase + ",symbol=" + symbol
			if phases[key] != 1 {
				t.Errorf("%s 樣本數 %d，want 1：%v", key, phases[key], phases)
			}
		}
	}
	want := map[string]int64{"symbol=BTC-USDT,type=limit": 5000, "symbol=ETH-USDT,type=limit": 1}
	if !maps.Equal(got["matching.commands"], want) {
		t.Errorf("指令數 %v，want %v", got["matching.commands"], want)
	}
}

// blockingSink 在 Deliver 停住撮合 goroutine，直到 release 關閉。
type blockingSink struct{ entered, release chan struct{} }

func (s blockingSink) Deliver(string, []matching.Event) {
	select {
	case s.entered <- struct{}{}:
	default:
	}
	<-s.release
}

func testMetricsStreamsAndQueue(t *testing.T) {
	s, engine, reader := startMetrics(t, btc, eth)
	traders := []*trader{s.trader(t), s.trader(t), s.trader(t)}
	for _, tr := range traders {
		tr.place(btc, buy, minPrice, 1)
	}
	traders[0].cancel()
	select {
	case <-s.ended:
	case <-time.After(timeout):
		t.Fatal("串流沒有結束")
	}

	got := collect(t, reader)
	if active := got["matching.streams.active"][""]; active != 2 {
		t.Errorf("開啟中的串流數 %d，want 2", active)
	}
	want := map[string]int64{"symbol=BTC-USDT": 0, "symbol=ETH-USDT": 0}
	if !maps.Equal(got["matching.queue.length"], want) {
		t.Errorf("佇列長度 %v，want %v", got["matching.queue.length"], want)
	}

	sink := blockingSink{entered: make(chan struct{}, 1), release: make(chan struct{})}
	t.Cleanup(func() { close(sink.release) })
	submit := func() {
		t.Helper()
		order := matching.Order{Type: matching.TypeLimit, Side: matching.SideBuy, Price: minPrice, Quantity: 1}
		if err := engine.Submit(context.Background(), btc, sink, []matching.Order{order}); err != nil {
			t.Fatal(err)
		}
	}
	submit()
	select {
	case <-sink.entered:
	case <-time.After(timeout):
		t.Fatal("撮合 goroutine 沒有呼叫 Deliver")
	}
	for range 3 {
		submit()
	}
	want = map[string]int64{"symbol=BTC-USDT": 3, "symbol=ETH-USDT": 0}
	if got := collect(t, reader)["matching.queue.length"]; !maps.Equal(got, want) {
		t.Errorf("佇列長度 %v，want %v", got, want)
	}
}

func testMetricsUnknownSymbol(t *testing.T) {
	const orders = 100
	s, _, reader := startMetrics(t, btc)
	tr := s.trader(t)

	commands := make([]*matchingv1.Command, orders)
	for i := range commands {
		commands[i] = command(uint64(i+1), fmt.Sprintf("DOGE%d-USDT", i), buy, 100, 1)
	}
	tr.send(commands...)
	tr.take(orders)

	got := awaitRequests(t, reader, 1)
	want := map[string]int64{"reason=unknown_symbol": orders}
	if !maps.Equal(got["matching.rejections"], want) {
		t.Errorf("拒絕數 %v，want %v", got["matching.rejections"], want)
	}
	for name, points := range got {
		for attrs := range points {
			if strings.Contains(attrs, "DOGE") {
				t.Errorf("%s 的屬性包含未知交易對的名稱：%s", name, attrs)
			}
		}
	}
}

func testMetricsInterrupted(t *testing.T) {
	const orders = 50_000
	reader, metrics := newMetrics(t, []string{btc}, func(string) int { return 0 })
	c, cancel := newFakeCase(t, server.Config{
		MaxPendingReports: pendingLimit,
		StallTimeout:      time.Minute,
		Observe:           &server.ObserveConfig{Metrics: metrics},
	})

	c.send(orderBatch(1, orders, btc, buy, 2, 1)...)
	c.awaitSend()
	c.running(100 * time.Millisecond)
	cancel()
	select {
	case <-c.done:
	case <-time.After(timeout):
		t.Fatal("取消後 Trade 沒有返回")
	}

	// Trade 返回時指標已記錄完畢，不需等待。
	got := collect(t, reader)
	if count := got["matching.request.duration"][""]; count != 1 {
		t.Errorf("請求總時間樣本數 %d，want 1", count)
	}
	if processed := got["matching.commands"]["symbol=BTC-USDT,type=limit"]; processed <= 0 || processed >= orders {
		t.Errorf("有效指令數 %d，want 只計已處理的張數", processed)
	}
	phases := slices.Sorted(maps.Keys(got["matching.phase.duration"]))
	want := []string{
		"phase=backpressure",
		"phase=deliver,symbol=BTC-USDT",
		"phase=match,symbol=BTC-USDT",
		"phase=queue,symbol=BTC-USDT",
		"phase=validate",
	}
	if !slices.Equal(phases, want) {
		t.Errorf("階段樣本 %v，want %v", phases, want)
	}
}

// blockingHandler 在寫入「請求完成」前停住，直到 release 關閉。不持有 slog 的鎖，
// 其他記錄照常寫出。
type blockingHandler struct {
	slog.Handler
	entered, release chan struct{}
	once             *sync.Once
}

func (h blockingHandler) Handle(ctx context.Context, record slog.Record) error {
	if record.Message == logRequest {
		h.once.Do(func() { close(h.entered) })
		<-h.release
	}
	return h.Handler.Handle(ctx, record)
}

func (h blockingHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	h.Handler = h.Handler.WithAttrs(attrs)
	return h
}

func testMetricsWaitForWrite(t *testing.T) {
	recorder := &logRecorder{}
	handler := blockingHandler{
		Handler: recorder.debugLogger().Handler(),
		entered: make(chan struct{}),
		release: make(chan struct{}),
		once:    &sync.Once{},
	}
	release := sync.OnceFunc(func() { close(handler.release) })
	t.Cleanup(release)
	reader, metrics := newMetrics(t, []string{btc}, func(string) int { return 0 })
	c, cancel := newFakeCase(t, server.Config{
		Logger:  slog.New(handler),
		Observe: &server.ObserveConfig{SlowRequest: time.Hour, Metrics: metrics},
	})

	c.send(command(1, btc, buy, minPrice, 1))
	c.drain(1)
	select {
	case <-handler.entered:
	case <-time.After(timeout):
		t.Fatal("沒有寫請求記錄")
	}
	cancel()
	c.running(200 * time.Millisecond)
	release()
	select {
	case <-c.done:
	case <-time.After(timeout):
		t.Fatal("放行後 Trade 沒有返回")
	}

	messages := recorder.messages(t)
	request, ended := slices.Index(messages, logRequest), slices.Index(messages, logEnded)
	if request < 0 || request > ended {
		t.Errorf("「請求完成」要早於「串流結束」：%v", messages)
	}
	if count := collect(t, reader)["matching.request.duration"][""]; count != 1 {
		t.Errorf("請求總時間樣本數 %d，want 1", count)
	}
}

// newMetrics 建立可手動讀取的指標。
func newMetrics(t *testing.T, symbols []string, queueLength func(string) int) (*sdkmetric.ManualReader, *telemetry.Metrics) {
	t.Helper()
	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() { provider.Shutdown(context.Background()) })
	metrics, err := telemetry.NewMetrics(provider, symbols, queueLength)
	if err != nil {
		t.Fatal(err)
	}
	return reader, metrics
}

// startMetrics 啟動可交易 symbols、開啟觀測並記錄指標的服務。
func startMetrics(t *testing.T, symbols ...string) (*service, *matching.Engine, *sdkmetric.ManualReader) {
	t.Helper()
	engine, err := matching.NewEngine(symbols)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(engine.Close)
	reader, metrics := newMetrics(t, symbols, engine.QueueLength)

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ended := make(chan struct{}, 64)
	grpcServer := grpc.NewServer(grpc.StreamInterceptor(
		func(srv any, stream grpc.ServerStream, _ *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
			defer func() { ended <- struct{}{} }()
			return handler(srv, stream)
		}))
	matchingv1.RegisterMatchingServiceServer(grpcServer,
		server.New(engine, server.Config{Observe: &server.ObserveConfig{Metrics: metrics}}))
	go grpcServer.Serve(listener)
	t.Cleanup(grpcServer.Stop)

	return &service{client: dial(t, listener.Addr().String()), ended: ended}, engine, reader
}

// collect 讀取所有指標，以指標名稱與屬性為鍵。histogram 的值是樣本數。
func collect(t *testing.T, reader *sdkmetric.ManualReader) map[string]map[string]int64 {
	t.Helper()
	var data metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &data); err != nil {
		t.Fatal(err)
	}
	got := map[string]map[string]int64{}
	for _, scope := range data.ScopeMetrics {
		for _, item := range scope.Metrics {
			points := map[string]int64{}
			got[item.Name] = points
			switch d := item.Data.(type) {
			case metricdata.Sum[int64]:
				for _, p := range d.DataPoints {
					points[attributeText(p.Attributes)] = p.Value
				}
			case metricdata.Gauge[int64]:
				for _, p := range d.DataPoints {
					points[attributeText(p.Attributes)] = p.Value
				}
			case metricdata.Histogram[float64]:
				for _, p := range d.DataPoints {
					points[attributeText(p.Attributes)] = int64(p.Count)
				}
			default:
				t.Fatalf("%s 的類型不符：%T", item.Name, item.Data)
			}
		}
	}
	return got
}

// attributeText 把屬性串成依名稱排序的文字。
func attributeText(set attribute.Set) string {
	var parts []string
	for _, kv := range set.ToSlice() {
		parts = append(parts, string(kv.Key)+"="+kv.Value.String())
	}
	return strings.Join(parts, ",")
}

// awaitRequests 等到請求總時間的樣本數達到 n。指標在回報送出後才記錄。
func awaitRequests(t *testing.T, reader *sdkmetric.ManualReader, n int64) map[string]map[string]int64 {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		got := collect(t, reader)
		if got["matching.request.duration"][""] >= n {
			return got
		}
		if time.Now().After(deadline) {
			t.Fatalf("請求總時間樣本數 %d，want %d", got["matching.request.duration"][""], n)
		}
		time.Sleep(time.Millisecond)
	}
}
