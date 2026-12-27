package server_test

import (
	"context"
	"net"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/protobuf/proto"

	matchingv1 "tradematching/api/matching/v1"
	"tradematching/internal/matching"
	"tradematching/internal/server"
)

const (
	btc = "BTC-USDT"
	eth = "ETH-USDT"

	buy  = matchingv1.Side_SIDE_BUY
	sell = matchingv1.Side_SIDE_SELL

	// minPrice 是最小的有效價格；這個價格的買單不會與本測試的任何賣單成交。
	minPrice = "0.00000000000000000001"
	maxValue = "999999999999999999.99999999999999999999"

	timeout = 10 * time.Second
)

// service 是一個以真實 TCP 連線提供服務的受測 server。
type service struct {
	client matchingv1.MatchingServiceClient
	// ended 在 server 端每條串流的 handler 返回時收到通知。
	ended chan struct{}
}

// start 啟動可交易 BTC-USDT、ETH-USDT 與 extra 所列交易對的服務。
func start(t *testing.T, extra ...string) *service {
	t.Helper()
	engine, err := matching.NewEngine(append([]string{btc, eth}, extra...))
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
	matchingv1.RegisterMatchingServiceServer(grpcServer, server.New(engine, server.Config{}))
	go grpcServer.Serve(listener)
	t.Cleanup(grpcServer.Stop)

	conn, err := grpc.NewClient(listener.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })

	return &service{client: matchingv1.NewMatchingServiceClient(conn), ended: ended}
}

// trader 是一條下單串流。所有接收都受串流的期限限制。
type trader struct {
	t       *testing.T
	stream  matchingv1.MatchingService_TradeClient
	cancel  context.CancelFunc
	pending []*matchingv1.Report
	ref     uint64
}

func (s *service) trader(t *testing.T) *trader {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	t.Cleanup(cancel)
	stream, err := s.client.Trade(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return &trader{t: t, stream: stream, cancel: cancel, ref: 1000}
}

func command(ref uint64, symbol string, side matchingv1.Side, price, quantity string) *matchingv1.Command {
	return &matchingv1.Command{
		ClientRef: ref,
		Symbol:    symbol,
		Action: &matchingv1.Command_NewOrder{
			NewOrder: &matchingv1.NewOrder{Side: side, Price: price, Quantity: quantity},
		},
	}
}

func (tr *trader) send(commands ...*matchingv1.Command) {
	tr.t.Helper()
	if err := tr.stream.Send(&matchingv1.TradeRequest{Commands: commands}); err != nil {
		tr.t.Fatalf("送出訂單：%v", err)
	}
}

func (tr *trader) next() *matchingv1.Report {
	tr.t.Helper()
	for len(tr.pending) == 0 {
		response, err := tr.stream.Recv()
		if err != nil {
			tr.t.Fatalf("接收回報：%v", err)
		}
		tr.pending = response.GetReports()
	}
	report := tr.pending[0]
	tr.pending = tr.pending[1:]
	return report
}

func (tr *trader) take(n int) []*matchingv1.Report {
	tr.t.Helper()
	reports := make([]*matchingv1.Report, n)
	for i := range reports {
		reports[i] = tr.next()
	}
	return reports
}

// accepted 斷言 report 是指定訂單的受理回報，並回傳系統指派的訂單 ID。
func accepted(t *testing.T, report *matchingv1.Report, ref uint64, symbol string) uint64 {
	t.Helper()
	if report.GetOrderId() == 0 {
		t.Fatalf("回報 %v 沒有訂單 ID", report)
	}
	check(t, report, &matchingv1.Report{
		ClientRef: ref,
		Symbol:    symbol,
		OrderId:   report.GetOrderId(),
		Event:     &matchingv1.Report_Accepted{Accepted: &matchingv1.Accepted{}},
	})
	return report.GetOrderId()
}

func rejected(ref uint64, symbol string, reason matchingv1.RejectReason) *matchingv1.Report {
	return &matchingv1.Report{
		ClientRef: ref,
		Symbol:    symbol,
		Event:     &matchingv1.Report_Rejected{Rejected: &matchingv1.Rejected{Reason: reason}},
	}
}

func fill(symbol string, orderID, tradeID uint64, price, quantity, remaining string) *matchingv1.Report {
	return &matchingv1.Report{
		Symbol:  symbol,
		OrderId: orderID,
		Event: &matchingv1.Report_Trade{Trade: &matchingv1.TradeFill{
			TradeId: tradeID, Price: price, Quantity: quantity, Remaining: remaining,
		}},
	}
}

func check(t *testing.T, got, want *matchingv1.Report) {
	t.Helper()
	if !proto.Equal(got, want) {
		t.Fatalf("回報不符\n got: %v\nwant: %v", got, want)
	}
}

func (tr *trader) expect(want ...*matchingv1.Report) {
	tr.t.Helper()
	for _, report := range want {
		check(tr.t, tr.next(), report)
	}
}

// place 送出一張訂單並等到受理回報，回傳訂單 ID。
func (tr *trader) place(symbol string, side matchingv1.Side, price, quantity string) uint64 {
	tr.t.Helper()
	tr.ref++
	tr.send(command(tr.ref, symbol, side, price, quantity))
	return accepted(tr.t, tr.next(), tr.ref, symbol)
}

// noTrade 再送一張不會成交的訂單：下一筆回報必須是它的受理，
// 表示先前的訂單沒有產生其他成交回報。
func (tr *trader) noTrade(symbol string) {
	tr.t.Helper()
	tr.place(symbol, buy, minPrice, "1")
}

func TestTrade(t *testing.T) {
	t.Run("AC001 沒有可成交的對手單時掛入委託簿", func(t *testing.T) {
		s := start(t)
		buyer, seller := s.trader(t), s.trader(t)

		buyer.send(command(7, btc, buy, "100", "5"))
		buyID := accepted(t, buyer.next(), 7, btc)
		buyer.noTrade(btc)

		sellID := seller.place(btc, sell, "100", "5")
		if sellID == buyID {
			t.Fatalf("訂單 ID 重複：%d", sellID)
		}
		seller.expect(fill(btc, sellID, 1, "100", "5", "0"))
		buyer.expect(fill(btc, buyID, 1, "100", "5", "0"))
	})

	t.Run("AC002 價格交叉時以掛單方價格成交並回報雙方", func(t *testing.T) {
		s := start(t)
		seller, buyer := s.trader(t), s.trader(t)

		sellID := seller.place(btc, sell, "100", "5")
		buyID := buyer.place(btc, buy, "105", "5")

		buyer.expect(fill(btc, buyID, 1, "100", "5", "0"))
		seller.expect(fill(btc, sellID, 1, "100", "5", "0"))
	})

	t.Run("AC003 買賣價格沒有交叉時不成交", func(t *testing.T) {
		s := start(t)
		seller, buyer := s.trader(t), s.trader(t)

		seller.place(btc, sell, "101", "5")
		buyer.place(btc, buy, "100", "5")
		buyer.noTrade(btc)
	})

	for _, row := range []struct {
		name                 string
		makerSide, takerSide matchingv1.Side
		first, later, taker  string
	}{
		{"AC004 買單先與最低賣價成交", sell, buy, "102", "101", "102"},
		{"AC004 賣單先與最高買價成交", buy, sell, "99", "100", "99"},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := start(t)
			maker, taker := s.trader(t), s.trader(t)

			firstID := maker.place(btc, row.makerSide, row.first, "1")
			laterID := maker.place(btc, row.makerSide, row.later, "1")
			takerID := taker.place(btc, row.takerSide, row.taker, "2")

			taker.expect(
				fill(btc, takerID, 1, row.later, "1", "1"),
				fill(btc, takerID, 2, row.first, "1", "0"))
			maker.expect(
				fill(btc, laterID, 1, row.later, "1", "0"),
				fill(btc, firstID, 2, row.first, "1", "0"))
		})
	}

	t.Run("AC005 同一價位先到先成交", func(t *testing.T) {
		s := start(t)
		seller, buyer := s.trader(t), s.trader(t)

		a := seller.place(btc, sell, "100", "2")
		b := seller.place(btc, sell, "100", "2")
		c := seller.place(btc, sell, "100", "2")
		buyID := buyer.place(btc, buy, "100", "5")

		buyer.expect(
			fill(btc, buyID, 1, "100", "2", "3"),
			fill(btc, buyID, 2, "100", "2", "1"),
			fill(btc, buyID, 3, "100", "1", "0"))
		seller.expect(
			fill(btc, a, 1, "100", "2", "0"),
			fill(btc, b, 2, "100", "2", "0"),
			fill(btc, c, 3, "100", "1", "1"))
	})

	t.Run("AC006 部分成交的掛單保留原本順位", func(t *testing.T) {
		s := start(t)
		seller, buyer := s.trader(t), s.trader(t)

		a := seller.place(btc, sell, "100", "5")
		b := seller.place(btc, sell, "100", "5")
		firstBuy := buyer.place(btc, buy, "100", "2")
		buyer.expect(fill(btc, firstBuy, 1, "100", "2", "0"))
		seller.expect(fill(btc, a, 1, "100", "2", "3"))

		secondBuy := buyer.place(btc, buy, "100", "4")
		buyer.expect(
			fill(btc, secondBuy, 2, "100", "3", "1"),
			fill(btc, secondBuy, 3, "100", "1", "0"))
		seller.expect(
			fill(btc, a, 2, "100", "3", "0"),
			fill(btc, b, 3, "100", "1", "4"))
	})

	t.Run("AC007 新單部分成交後剩餘數量掛入委託簿", func(t *testing.T) {
		s := start(t)
		seller, buyer, other := s.trader(t), s.trader(t), s.trader(t)

		sellID := seller.place(btc, sell, "100", "3")
		buyID := buyer.place(btc, buy, "101", "10")
		buyer.expect(fill(btc, buyID, 1, "100", "3", "7"))
		seller.expect(fill(btc, sellID, 1, "100", "3", "0"))

		otherID := other.place(btc, sell, "101", "7")
		other.expect(fill(btc, otherID, 2, "101", "7", "0"))
		buyer.expect(fill(btc, buyID, 2, "101", "7", "0"))
	})

	t.Run("AC008 不同交易對互不影響", func(t *testing.T) {
		s := start(t)
		seller, buyer := s.trader(t), s.trader(t)

		seller.place(btc, sell, "100", "5")
		buyer.place(eth, buy, "100", "5")
		buyer.noTrade(eth)
	})

	t.Run("AC009 拒絕無效訂單", testReject)

	t.Run("AC010 同一批次中的訂單各自獨立處理", func(t *testing.T) {
		s := start(t)
		tr := s.trader(t)

		tr.send(
			command(1, btc, sell, "100", "1"),
			command(2, btc, sell, "100", "0"),
			command(3, btc, buy, "100", "1"))

		// 拒絕回報與其他回報之間不保證先後。
		var others []*matchingv1.Report
		rejections := 0
		for _, report := range tr.take(5) {
			if report.GetRejected() == nil {
				others = append(others, report)
				continue
			}
			rejections++
			check(t, report, rejected(2, btc, matchingv1.RejectReason_REJECT_REASON_INVALID_QUANTITY))
		}
		if rejections != 1 {
			t.Fatalf("拒絕回報 %d 筆，want 1", rejections)
		}
		sellID := accepted(t, others[0], 1, btc)
		buyID := accepted(t, others[1], 3, btc)
		check(t, others[2], fill(btc, buyID, 1, "100", "1", "0"))
		check(t, others[3], fill(btc, sellID, 1, "100", "1", "0"))
	})

	t.Run("AC012 下單串流中斷後掛單仍可成交", func(t *testing.T) {
		s := start(t)
		seller, buyer := s.trader(t), s.trader(t)

		seller.place(btc, sell, "100", "5")
		seller.cancel()
		select {
		case <-s.ended:
		case <-time.After(timeout):
			t.Fatal("server 沒有結束已中斷的串流")
		}

		buyID := buyer.place(btc, buy, "100", "5")
		buyer.expect(fill(btc, buyID, 1, "100", "5", "0"))
		buyer.noTrade(btc)
	})

	t.Run("AC014 價格只差在小數第 20 位時正確判斷是否成交", func(t *testing.T) {
		s := start(t)
		seller, buyer := s.trader(t), s.trader(t)

		sellID := seller.place(btc, sell, "0.10000000000000000002", "1")
		buyer.place(btc, buy, "0.10000000000000000001", "1")
		buyer.noTrade(btc)

		buyID := buyer.place(btc, buy, "0.10000000000000000002", "1")
		buyer.expect(fill(btc, buyID, 1, "0.10000000000000000002", "1", "0"))
		seller.expect(fill(btc, sellID, 1, "0.10000000000000000002", "1", "0"))
	})

	t.Run("AC015 價格只差在小數第 20 位時依價格優先成交", func(t *testing.T) {
		s := start(t)
		seller, buyer := s.trader(t), s.trader(t)

		seller.place(btc, sell, "65000.00000000000000000002", "1")
		seller.place(btc, sell, "65000.00000000000000000001", "1")
		buyID := buyer.place(btc, buy, "65000.00000000000000000002", "2")

		buyer.expect(
			fill(btc, buyID, 1, "65000.00000000000000000001", "1", "1"),
			fill(btc, buyID, 2, "65000.00000000000000000002", "1", "0"))
	})

	t.Run("AC016 數量相減精確到小數第 20 位", func(t *testing.T) {
		s := start(t)
		seller, buyer := s.trader(t), s.trader(t)

		sellID := seller.place(btc, sell, "100", "1")
		buyID := buyer.place(btc, buy, "100", "0.00000000000000000001")

		buyer.expect(fill(btc, buyID, 1, "100", "0.00000000000000000001", "0"))
		seller.expect(fill(btc, sellID, 1, "100", "0.00000000000000000001", "0.99999999999999999999"))
	})

	t.Run("AC017 多次小數成交後剛好歸零", func(t *testing.T) {
		s := start(t)
		seller, buyer := s.trader(t), s.trader(t)

		sellID := seller.place(btc, sell, "100", "0.3")
		for i, remaining := range []string{"0.2", "0.1", "0"} {
			tradeID := uint64(i + 1)
			buyID := buyer.place(btc, buy, "100", "0.1")
			buyer.expect(fill(btc, buyID, tradeID, "100", "0.1", "0"))
			seller.expect(fill(btc, sellID, tradeID, "100", "0.1", remaining))
		}
		buyer.place(btc, buy, "100", "0.1")
		buyer.noTrade(btc)
	})

	t.Run("AC018 整數與小數位數同時用滿時仍然精確", func(t *testing.T) {
		s := start(t)
		seller, buyer := s.trader(t), s.trader(t)

		sellID := seller.place(btc, sell, maxValue, maxValue)
		buyID := buyer.place(btc, buy, maxValue, "0.99999999999999999999")

		buyer.expect(fill(btc, buyID, 1, maxValue, "0.99999999999999999999", "0"))
		seller.expect(fill(btc, sellID, 1, maxValue, "0.99999999999999999999", "999999999999999999"))
	})

	t.Run("AC019 寫法不同但數值相同的價格屬於同一價位", func(t *testing.T) {
		s := start(t)
		seller, buyer := s.trader(t), s.trader(t)

		a := seller.place(btc, sell, "100.00", "1")
		b := seller.place(btc, sell, "100", "1")
		buyID := buyer.place(btc, buy, "100.0", "2")

		buyer.expect(
			fill(btc, buyID, 1, "100", "1", "1"),
			fill(btc, buyID, 2, "100", "1", "0"))
		seller.expect(
			fill(btc, a, 1, "100", "1", "0"),
			fill(btc, b, 2, "100", "1", "0"))
	})

	t.Run("同一訊息的多個交易對各自保持順序", func(t *testing.T) {
		s := start(t)
		tr := s.trader(t)

		tr.send(
			command(1, eth, sell, "10", "1"),
			command(2, btc, sell, "100", "1"),
			command(3, eth, buy, "10", "1"),
			command(4, btc, buy, "100", "1"))

		bySymbol := map[string][]*matchingv1.Report{}
		for _, report := range tr.take(8) {
			bySymbol[report.GetSymbol()] = append(bySymbol[report.GetSymbol()], report)
		}
		for _, want := range []struct {
			symbol          string
			sellRef, buyRef uint64
			price           string
		}{{eth, 1, 3, "10"}, {btc, 2, 4, "100"}} {
			reports := bySymbol[want.symbol]
			if len(reports) != 4 {
				t.Fatalf("%s 回報 %d 筆，want 4", want.symbol, len(reports))
			}
			sellID := accepted(t, reports[0], want.sellRef, want.symbol)
			buyID := accepted(t, reports[1], want.buyRef, want.symbol)
			check(t, reports[2], fill(want.symbol, buyID, 1, want.price, "1", "0"))
			check(t, reports[3], fill(want.symbol, sellID, 1, want.price, "1", "0"))
		}
	})

	t.Run("大量回報分成每則最多 1024 筆", func(t *testing.T) {
		s := start(t)
		tr := s.trader(t)

		commands := make([]*matchingv1.Command, 3000)
		for i := range commands {
			commands[i] = command(uint64(i+1), btc, buy, "1", "1")
		}
		tr.send(commands...)

		for received := 0; received < len(commands); {
			response, err := tr.stream.Recv()
			if err != nil {
				t.Fatalf("接收回報：%v", err)
			}
			reports := response.GetReports()
			if len(reports) == 0 || len(reports) > 1024 {
				t.Fatalf("一則訊息有 %d 筆回報", len(reports))
			}
			for _, report := range reports {
				received++
				accepted(t, report, uint64(received), btc)
			}
		}
	})

	t.Run("客戶端半關閉後仍收到回報", func(t *testing.T) {
		s := start(t)
		seller, buyer := s.trader(t), s.trader(t)

		sellID := seller.place(btc, sell, "100", "1")
		if err := seller.stream.CloseSend(); err != nil {
			t.Fatal(err)
		}
		buyer.place(btc, buy, "100", "1")

		seller.expect(fill(btc, sellID, 1, "100", "1", "0"))
	})
}

func testReject(t *testing.T) {
	const (
		unknownSymbol   = matchingv1.RejectReason_REJECT_REASON_UNKNOWN_SYMBOL
		invalidSide     = matchingv1.RejectReason_REJECT_REASON_INVALID_SIDE
		invalidPrice    = matchingv1.RejectReason_REJECT_REASON_INVALID_PRICE
		invalidQuantity = matchingv1.RejectReason_REJECT_REASON_INVALID_QUANTITY
	)
	order := func(side matchingv1.Side, price, quantity string) *matchingv1.Command {
		return command(9, btc, side, price, quantity)
	}
	for _, row := range []struct {
		name    string
		command *matchingv1.Command
		reason  matchingv1.RejectReason
	}{
		{"交易對為 DOGE-USDT", command(9, "DOGE-USDT", buy, "100", "1"), unknownSymbol},
		{"價格為 0", order(buy, "0", "1"), invalidPrice},
		{"價格為 -1", order(buy, "-1", "1"), invalidPrice},
		{"未填價格", order(buy, "", "1"), invalidPrice},
		{"價格為 1e5", order(buy, "1e5", "1"), invalidPrice},
		{"價格為 abc", order(buy, "abc", "1"), invalidPrice},
		{"價格小數 21 位", order(buy, "0.000000000000000000001", "1"), invalidPrice},
		{"價格整數 19 位", order(buy, "1000000000000000000", "1"), invalidPrice},
		{"數量為 0", order(buy, "100", "0"), invalidQuantity},
		{"數量為 -1", order(buy, "100", "-1"), invalidQuantity},
		{"未填數量", order(buy, "100", ""), invalidQuantity},
		{"數量小數 21 位", order(buy, "100", "0.000000000000000000001"), invalidQuantity},
		{"數量整數 19 位", order(buy, "100", "1000000000000000000"), invalidQuantity},
		{"未指定買賣方向", order(matchingv1.Side_SIDE_UNSPECIFIED, "100", "1"), invalidSide},
		{"未知的方向值", order(matchingv1.Side(99), "100", "1"), invalidSide},
		{"沒有 action", &matchingv1.Command{ClientRef: 9, Symbol: btc}, invalidSide},
		{"多個問題只回報交易對", command(9, "DOGE-USDT", 0, "0", "0"), unknownSymbol},
		{"多個問題只回報方向", order(0, "0", "0"), invalidSide},
		{"多個問題只回報價格", order(buy, "0", "0"), invalidPrice},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := start(t)
			tr := s.trader(t)

			tr.send(row.command)
			tr.expect(rejected(9, row.command.GetSymbol(), row.reason))

			// 串流仍可用。若無效訂單被掛入，以下的賣單或買單會先與它成交。
			sellID := tr.place(btc, sell, "100", "1")
			buyID := tr.place(btc, buy, "100", "2")
			tr.expect(
				fill(btc, buyID, 1, "100", "1", "1"),
				fill(btc, sellID, 1, "100", "1", "0"))
			tr.noTrade(btc)
		})
	}
}
