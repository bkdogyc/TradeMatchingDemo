package server_test

import (
	"context"
	"errors"
	"io"
	"maps"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	matchingv1 "tradematching/api/matching/v1"
	"tradematching/internal/matching"
	"tradematching/internal/server"
)

// rawCodec 原樣送出位元組，讓測試能送出無法解碼的訊息。名稱與 protobuf 相同，
// 服務端仍以 protobuf 解碼。
type rawCodec struct{}

func (rawCodec) Name() string                  { return "proto" }
func (rawCodec) Marshal(v any) ([]byte, error) { return v.([]byte), nil }
func (rawCodec) Unmarshal([]byte, any) error   { return nil }

// F261229498-AC001 訊息被服務拒絕時記下實際原因。
func TestStreamRejected(t *testing.T) {
	for _, row := range []struct {
		name   string
		send   func(*testing.T, string) error
		code   codes.Code
		reason string
	}{
		{"超過 4 MB", sendOversized, codes.ResourceExhausted, "訊息超過大小上限"},
		{"無法解碼", sendUndecodable, codes.Internal, "訊息無法解碼"},
	} {
		t.Run(row.name, func(t *testing.T) {
			recorder := &logRecorder{}
			_, address := startWith(t, server.Config{Logger: recorder.logger()})

			if err := row.send(t, address); status.Code(err) != row.code {
				t.Fatalf("客戶端收到 %v，want %v", err, row.code)
			}

			recorder.await(t, logEnded, 1)
			started := recorder.only(t, logStarted, "INFO")
			ended := recorder.only(t, logEnded, "INFO")
			if ended["reason"] != row.reason {
				t.Errorf("結束原因 %v，want %s", ended["reason"], row.reason)
			}
			warning := recorder.only(t, logInterrupted, "WARN")
			if started["stream"] == nil || warning["stream"] != started["stream"] || ended["stream"] != started["stream"] {
				t.Fatalf("串流編號不一致：開始 %v、中斷 %v、結束 %v", started["stream"], warning["stream"], ended["stream"])
			}
			if warning["reason"] != row.reason {
				t.Errorf("中斷原因 %v，want %s", warning["reason"], row.reason)
			}
		})
	}
}

// stallingSink 在收到成交時停住撮合 goroutine，直到 release 關閉。
type stallingSink struct{ accepted, release chan struct{} }

func (s stallingSink) Deliver(_ string, events []matching.Event) {
	for _, event := range events {
		switch event.Kind {
		case matching.Accepted:
			s.accepted <- struct{}{}
		case matching.Trade:
			<-s.release
		}
	}
}

// F261229498-AC002 服務停止時不漏記已回報指令的指標。
func TestStopMetrics(t *testing.T) {
	engine, err := matching.NewEngine([]string{btc})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(engine.Close)
	sink := stallingSink{accepted: make(chan struct{}, 1), release: make(chan struct{})}
	release := sync.OnceFunc(func() { close(sink.release) })
	t.Cleanup(release) // 比 engine.Close 先執行

	// 掛單屬於另一個 Sink，撮合會先送回報給下單串流，再停在這個 Sink。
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
	s := server.New(engine, server.Config{Observe: &server.ObserveConfig{Metrics: metrics}})
	matchingv1.RegisterMatchingServiceServer(grpcServer, s)
	go grpcServer.Serve(listener)
	t.Cleanup(grpcServer.Stop)

	tr := (&service{client: dial(t, listener.Addr().String())}).trader(t)
	tr.send(command(1, btc, buy, 100, 1))
	tr.take(2)

	s.NotifyStop()
	grpcServer.Stop()
	// 撮合仍停住。讓串流有機會在撮合繼續前結束。
	select {
	case <-ended:
	case <-time.After(200 * time.Millisecond):
	}
	release()
	select {
	case <-ended:
	case <-time.After(timeout):
		t.Fatal("串流沒有結束")
	}

	got := collect(t, reader)
	want := map[string]map[string]int64{
		"matching.commands": {"symbol=BTC-USDT,type=limit": 1},
		"matching.trades":   {"symbol=BTC-USDT": 1},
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

// sendOversized 送出一則超過 4 MB 的訊息，回傳串流的結束錯誤。
func sendOversized(t *testing.T, address string) error {
	t.Helper()
	tr := (&service{client: dial(t, address)}).trader(t)
	request := &matchingv1.TradeRequest{Commands: []*matchingv1.Command{
		command(1, strings.Repeat("A", 5<<20), buy, minPrice, 1),
	}}
	// 服務可能在送完前就結束串流，此時 Send 回傳 io.EOF，狀態由 Recv 取得。
	if err := tr.stream.Send(request); err != nil && !errors.Is(err, io.EOF) {
		t.Fatalf("送出訊息：%v", err)
	}
	_, err := tr.stream.Recv()
	return err
}

// sendUndecodable 送出一則長度欄位不完整的訊息，回傳串流的結束錯誤。
func sendUndecodable(t *testing.T, address string) error {
	t.Helper()
	conn, err := grpc.NewClient(address, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	t.Cleanup(cancel)
	stream, err := conn.NewStream(ctx, &grpc.StreamDesc{ClientStreams: true, ServerStreams: true},
		matchingv1.MatchingService_Trade_FullMethodName, grpc.ForceCodec(rawCodec{}))
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.SendMsg([]byte{0x0a, 0xff}); err != nil && !errors.Is(err, io.EOF) {
		t.Fatalf("送出訊息：%v", err)
	}
	return stream.RecvMsg(new(matchingv1.TradeResponse))
}
