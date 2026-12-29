package server_test

import (
	"context"
	"maps"
	"net"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	matchingv1 "tradematching/api/matching/v1"
	"tradematching/internal/matching"
	"tradematching/internal/server"
)

// makerSink 是掛單方。收到成交時通知 entered，並停住撮合 goroutine 直到 release 關閉。
type makerSink struct{ accepted, entered, release chan struct{} }

func (s makerSink) Deliver(_ string, events []matching.Event) {
	for _, event := range events {
		switch event.Kind {
		case matching.Accepted:
			s.accepted <- struct{}{}
		case matching.Trade:
			s.entered <- struct{}{}
			<-s.release
		}
	}
}

func TestOverflowMetrics(t *testing.T) {
	t.Run("F261229291-AC001 處理中的批次在中斷後仍計入指標", func(t *testing.T) {
		testOverflowMetrics(t, 1, map[string]int64{
			"phase=validate":                1,
			"phase=queue,symbol=BTC-USDT":   1,
			"phase=match,symbol=BTC-USDT":   1,
			"phase=deliver,symbol=BTC-USDT": 1,
			"phase=send":                    1,
		})
	})
	t.Run("F261229291-AC002 中斷後尚未處理的訂單不計入", func(t *testing.T) {
		testOverflowMetrics(t, 2, map[string]int64{
			"phase=validate":                1,
			"phase=queue,symbol=BTC-USDT":   1,
			"phase=match,symbol=BTC-USDT":   1,
			"phase=deliver,symbol=BTC-USDT": 1,
		})
	})
}

// testOverflowMetrics 讓下單方在一則訊息送出 orders 張買單。第 1 張成交的受理與
// 成交回報超過上限 1 筆，串流在撮合仍停住時中斷。phases 是預期的耗時樣本數。
func testOverflowMetrics(t *testing.T, orders int, phases map[string]int64) {
	engine, err := matching.NewEngine([]string{btc})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(engine.Close)
	sink := makerSink{accepted: make(chan struct{}, 1), entered: make(chan struct{}, 1), release: make(chan struct{})}
	released := false
	release := func() {
		if !released {
			released = true
			close(sink.release)
		}
	}
	t.Cleanup(release) // 比 engine.Close 先執行

	order := matching.Order{Type: matching.TypeLimit, Side: matching.SideSell, Price: 100, Quantity: 1}
	if err := engine.Submit(context.Background(), btc, sink, []matching.Order{order}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-sink.accepted:
	case <-time.After(timeout):
		t.Fatal("賣單沒有受理")
	}

	reader, metrics := newMetrics(t, []string{btc}, engine.QueueLength)
	recorder := &logRecorder{}
	config := observed(recorder, time.Hour)
	config.MaxPendingReports = 1
	config.Observe.Metrics = metrics
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ended := make(chan struct{})
	grpcServer := grpc.NewServer(grpc.StreamInterceptor(
		func(srv any, stream grpc.ServerStream, _ *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
			defer close(ended)
			return handler(srv, stream)
		}))
	matchingv1.RegisterMatchingServiceServer(grpcServer, server.New(engine, config))
	go grpcServer.Serve(listener)
	t.Cleanup(grpcServer.Stop)

	tr := (&service{client: dial(t, listener.Addr().String())}).trader(t)
	commands := make([]*matchingv1.Command, orders)
	for i := range commands {
		commands[i] = command(uint64(i+1), btc, buy, 100, 1)
	}
	tr.send(commands...)
	select {
	case <-sink.entered:
	case <-time.After(timeout):
		t.Fatal("撮合沒有停在掛單方")
	}
	// 讓串流有機會在撮合繼續前結束。
	select {
	case <-ended:
	case <-time.After(200 * time.Millisecond):
	}
	release()

	if _, err := tr.stream.Recv(); status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("下單方收到 %v，want ResourceExhausted", err)
	}
	select {
	case <-ended:
	case <-time.After(timeout):
		t.Fatal("串流沒有結束")
	}

	got := collect(t, reader)
	want := map[string]map[string]int64{
		"matching.commands":         {"symbol=BTC-USDT,type=limit": 1},
		"matching.trades":           {"symbol=BTC-USDT": 1},
		"matching.phase.duration":   phases,
		"matching.request.duration": {"": 1},
	}
	for name, points := range want {
		if !maps.Equal(got[name], points) {
			t.Errorf("%s = %v，want %v", name, got[name], points)
		}
	}
	record := recorder.only(t, logRequest, "DEBUG")
	if record["incomplete"] != true || record["trades"] != float64(1) {
		t.Errorf("請求記錄未完成 %v、成交筆數 %v，want true、1", record["incomplete"], record["trades"])
	}
}
