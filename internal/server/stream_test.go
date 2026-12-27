package server_test

import (
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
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

// startWith 以指定設定啟動 server，回傳服務與監聽位址。
func startWith(t *testing.T, config server.Config) (*service, string) {
	t.Helper()
	engine, err := matching.NewEngine([]string{btc, eth})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(engine.Close)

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
	matchingv1.RegisterMatchingServiceServer(grpcServer, server.New(engine, config))
	go grpcServer.Serve(listener)
	t.Cleanup(grpcServer.Stop)

	address := listener.Addr().String()
	return &service{client: dial(t, address), ended: ended}, address
}

func dial(t *testing.T, address string, options ...grpc.DialOption) matchingv1.MatchingServiceClient {
	t.Helper()
	options = append(options, grpc.WithTransportCredentials(insecure.NewCredentials()))
	conn, err := grpc.NewClient(address, options...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return matchingv1.NewMatchingServiceClient(conn)
}

// AC013 接收過慢的串流不影響其他串流。
func TestSlowStreamIsTerminated(t *testing.T) {
	const (
		limit     = 1000
		batches   = 100
		batchSize = 500
		window    = 64 << 10
	)
	// 慢速串流先暫停處理指令，停止讀取滿 StallTimeout 後中斷；縮短期限以配合本測試。
	s, address := startWith(t, server.Config{MaxPendingReports: limit, StallTimeout: time.Second})

	// 慢速串流使用獨立連線與固定的接收視窗，讓流量控制確實生效。
	slowService := &service{client: dial(t, address,
		grpc.WithInitialWindowSize(window), grpc.WithInitialConnWindowSize(window))}
	slow := slowService.trader(t)

	sent := make(chan struct{})
	go func() {
		defer close(sent)
		for range batches {
			commands := make([]*matchingv1.Command, batchSize)
			for i := range commands {
				commands[i] = command(uint64(i+1), btc, buy, "1", "1")
			}
			// 串流被中斷後傳送會失敗，狀態由接收端取得。
			if err := slow.stream.Send(&matchingv1.TradeRequest{Commands: commands}); err != nil {
				return
			}
		}
	}()

	other := s.trader(t)
	trade := func() {
		t.Helper()
		sellID := other.place(btc, sell, "100", "1")
		buyID := other.place(btc, buy, "100", "1")
		for _, want := range []uint64{buyID, sellID} {
			report := other.next()
			if report.GetOrderId() != want || report.GetTrade().GetQuantity() != "1" {
				t.Fatalf("成交回報不符：%v，want 訂單 %d", report, want)
			}
		}
	}

	deadline := time.After(timeout / 2)
	for terminated := false; !terminated; {
		trade()
		select {
		case <-s.ended:
			terminated = true
		case <-deadline:
			t.Fatal("停止讀取後，server 沒有中斷慢速串流")
		case <-time.After(10 * time.Millisecond):
		}
	}
	trade()

	received := 0
	for {
		response, err := slow.stream.Recv()
		if err != nil {
			if errors.Is(err, io.EOF) || status.Code(err) != codes.ResourceExhausted {
				t.Fatalf("慢速串流結束狀態 %v，want ResourceExhausted", err)
			}
			break
		}
		received += len(response.GetReports())
	}
	if received >= batches*batchSize {
		t.Fatalf("慢速串流收到全部 %d 筆回報，佇列沒有被丟棄", received)
	}
	<-sent
}

// AC011 多條串流同時下單時結果一致。
func TestConcurrentStreams(t *testing.T) {
	const (
		streams   = 8
		perStream = 1250
		batchSize = 10
	)
	s, _ := startWith(t, server.Config{})

	type order struct {
		side             matchingv1.Side
		quantity, filled int
		id               uint64
		accepted         int
	}
	traders := make([]*trader, streams)
	orders := make([][]order, streams)
	fills := make([][]*matchingv1.Report, streams)
	for i := range traders {
		traders[i] = s.trader(t)
		orders[i] = make([]order, perStream)
	}

	// 各 goroutine 只碰自己的串流與切片；錯誤回傳到測試 goroutine 再回報。
	parallel := func(work func(i int) error) {
		t.Helper()
		errs := make([]error, streams)
		var wg sync.WaitGroup
		for i := range streams {
			wg.Go(func() { errs[i] = work(i) })
		}
		wg.Wait()
		if err := errors.Join(errs...); err != nil {
			t.Fatal(err)
		}
	}
	// read 接收回報直到 done 回傳 true。
	read := func(i int, done func() bool) error {
		for !done() {
			response, err := traders[i].stream.Recv()
			if err != nil {
				return fmt.Errorf("串流 %d 接收回報：%w", i, err)
			}
			for _, report := range response.GetReports() {
				switch {
				case report.GetTrade() != nil:
					fills[i] = append(fills[i], report)
				case report.GetAccepted() != nil:
					ref := int(report.GetClientRef())
					if ref < 1 || ref > perStream+1 {
						return fmt.Errorf("串流 %d 收到未知的受理回報：%v", i, report)
					}
					if ref <= perStream {
						orders[i][ref-1].id = report.GetOrderId()
						orders[i][ref-1].accepted++
					}
				default:
					return fmt.Errorf("串流 %d 收到非預期回報：%v", i, report)
				}
			}
		}
		return nil
	}

	parallel(func(i int) error {
		var commands []*matchingv1.Command
		for n := range perStream {
			// 買價 100～102、賣價 98～100，任一對買賣單都交叉。
			side, price := buy, 100+n%3
			if (i+n)%2 == 1 {
				side, price = sell, 100-n%3
			}
			quantity := 1 + (i+n/2)%3
			orders[i][n] = order{side: side, quantity: quantity}
			commands = append(commands, command(uint64(n+1), btc, side, strconv.Itoa(price), strconv.Itoa(quantity)))
			if len(commands) == batchSize || n == perStream-1 {
				if err := traders[i].stream.Send(&matchingv1.TradeRequest{Commands: commands}); err != nil {
					return fmt.Errorf("串流 %d 送出訂單：%w", i, err)
				}
				commands = nil
			}
		}
		accepted := func() (n int) {
			for _, o := range orders[i] {
				n += o.accepted
			}
			return n
		}
		return read(i, func() bool { return accepted() >= perStream })
	})

	// 所有訂單都已撮合。再送一張不會成交的訂單，收到其受理代表先前的回報都到齊。
	parallel(func(i int) error {
		marker := command(perStream+1, btc, buy, minPrice, "1")
		if err := traders[i].stream.Send(&matchingv1.TradeRequest{Commands: []*matchingv1.Command{marker}}); err != nil {
			return err
		}
		for {
			response, err := traders[i].stream.Recv()
			if err != nil {
				return fmt.Errorf("串流 %d 接收回報：%w", i, err)
			}
			for _, report := range response.GetReports() {
				if report.GetAccepted() != nil {
					if report.GetClientRef() != perStream+1 {
						return fmt.Errorf("串流 %d 重複的受理回報：%v", i, report)
					}
					return nil
				}
				fills[i] = append(fills[i], report)
			}
		}
	})

	byID := make(map[uint64]*order, streams*perStream)
	for i := range orders {
		for n := range orders[i] {
			o := &orders[i][n]
			if o.accepted != 1 || o.id == 0 || byID[o.id] != nil {
				t.Fatalf("串流 %d 訂單 %d：受理 %d 次，訂單 ID %d（不得重複）", i, n+1, o.accepted, o.id)
			}
			byID[o.id] = o
		}
	}

	type side struct{ price, quantity string }
	trades := make(map[uint64]map[matchingv1.Side]side)
	for i := range fills {
		for _, report := range fills[i] {
			fill := report.GetTrade()
			o := byID[report.GetOrderId()]
			quantity, err := strconv.Atoi(fill.GetQuantity())
			if fill == nil || o == nil || err != nil || quantity <= 0 {
				t.Fatalf("無效的成交回報：%v", report)
			}
			o.filled += quantity
			if o.filled > o.quantity || fill.GetRemaining() != strconv.Itoa(o.quantity-o.filled) {
				t.Fatalf("訂單 %d 委託 %d、累計成交 %d，回報 %v", o.id, o.quantity, o.filled, report)
			}
			sides := trades[fill.GetTradeId()]
			if sides == nil {
				sides = make(map[matchingv1.Side]side)
				trades[fill.GetTradeId()] = sides
			}
			if _, ok := sides[o.side]; ok {
				t.Fatalf("成交 %d 的 %v 回報重複", fill.GetTradeId(), o.side)
			}
			sides[o.side] = side{fill.GetPrice(), fill.GetQuantity()}
		}
	}
	if len(trades) == 0 {
		t.Fatal("沒有任何成交")
	}
	for id, sides := range trades {
		if len(sides) != 2 || sides[buy] != sides[sell] {
			t.Fatalf("成交 %d 的雙方回報不一致：%v", id, sides)
		}
	}
}
