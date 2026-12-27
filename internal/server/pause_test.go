package server_test

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	matchingv1 "tradematching/api/matching/v1"
	"tradematching/internal/decimal"
	"tradematching/internal/matching"
	"tradematching/internal/server"
)

// bulkTimeout 是大量傳輸情境的期限。
const bulkTimeout = time.Minute

// openTrader 開啟一條以 bulkTimeout 為期限的下單串流。
func openTrader(t *testing.T, client matchingv1.MatchingServiceClient) *trader {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), bulkTimeout)
	t.Cleanup(cancel)
	stream, err := client.Trade(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return &trader{t: t, stream: stream, cancel: cancel}
}

// orderBatch 產生 ref 從 first 起、內容相同的 n 張訂單。
func orderBatch(first, n int, symbol string, side matchingv1.Side, price, quantity string) []*matchingv1.Command {
	commands := make([]*matchingv1.Command, n)
	for i := range commands {
		commands[i] = command(uint64(first+i), symbol, side, price, quantity)
	}
	return commands
}

// sendAsync 在背景依序送出各則訊息，讓呼叫端同時讀取回報。
func sendAsync(tr *trader, messages ...[]*matchingv1.Command) <-chan error {
	sent := make(chan error, 1)
	go func() {
		for _, commands := range messages {
			if err := tr.stream.Send(&matchingv1.TradeRequest{Commands: commands}); err != nil {
				sent <- err
				return
			}
		}
		sent <- nil
	}()
	return sent
}

// readOrders 讀取 orders 張訂單的受理回報與 fills 筆成交回報，核對沒有重複或遺漏，
// 回傳以 ref 為鍵的訂單 ID 與以訂單 ID 為鍵的成交回報。
func readOrders(t *testing.T, tr *trader, orders, fills int) (map[uint64]uint64, map[uint64][]*matchingv1.TradeFill) {
	t.Helper()
	ids := make(map[uint64]uint64, orders)
	trades := make(map[uint64][]*matchingv1.TradeFill, orders)
	filled := 0
	for range orders + fills {
		report := tr.next()
		switch {
		case report.GetAccepted() != nil:
			if _, ok := ids[report.GetClientRef()]; ok {
				t.Fatalf("重複的受理回報：%v", report)
			}
			ids[report.GetClientRef()] = report.GetOrderId()
		case report.GetTrade() != nil:
			trades[report.GetOrderId()] = append(trades[report.GetOrderId()], report.GetTrade())
			filled++
		default:
			t.Fatalf("非預期回報：%v", report)
		}
	}
	if len(ids) != orders || filled != fills {
		t.Fatalf("受理 %d 筆、成交 %d 筆，want %d、%d", len(ids), filled, orders, fills)
	}
	return ids, trades
}

// collector 收集直接對引擎下單的事件。只在 Process 返回後讀取。
type collector []matching.Event

func (c *collector) Deliver(_ string, events []matching.Event) { *c = append(*c, events...) }

// process 直接對引擎下一張限價單，回傳下單方收到的事件。
func process(t *testing.T, engine *matching.Engine, side matching.Side, price, quantity string) collector {
	t.Helper()
	order := matching.Order{Type: matching.TypeLimit, Side: side}
	var err error
	if order.Price, err = decimal.Parse(price); err != nil {
		t.Fatal(err)
	}
	if order.Quantity, err = decimal.Parse(quantity); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	var events collector
	if _, err := engine.Process(ctx, btc, &events, []matching.Order{order}, 1); err != nil {
		t.Fatal(err)
	}
	return events
}

// newStallCase 啟動一條停止讀取期限為 stall 的假串流，回傳取消串流的函式。
func newStallCase(t *testing.T, stall time.Duration) (*pendingCase, context.CancelFunc) {
	t.Helper()
	engine, err := matching.NewEngine([]string{btc})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(engine.Close)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	c := &pendingCase{
		t:      t,
		engine: engine,
		stream: &fakeStream{
			ctx:      ctx,
			requests: make(chan *matchingv1.TradeRequest),
			calls:    make(chan *matchingv1.TradeResponse),
			release:  make(chan struct{}),
		},
		done: make(chan error, 1),
	}
	s := server.New(engine, server.Config{MaxPendingReports: pendingLimit, StallTimeout: stall})
	go func() { c.done <- s.Trade(c.stream) }()
	return c, cancel
}

// inSendOrder 斷言 reports 是 ref 1 起依序的受理回報。
func inSendOrder(t *testing.T, reports []*matchingv1.Report) {
	t.Helper()
	for i, report := range reports {
		if report.GetAccepted() == nil || report.GetClientRef() != uint64(i+1) {
			t.Fatalf("第 %d 筆回報不符：%v", i+1, report)
		}
	}
}

func TestPause(t *testing.T) {
	t.Run("AC001 單一訊息的十四萬張訂單互相成交時收到全部回報", func(t *testing.T) {
		const half = 70_000
		s := start(t)
		tr := openTrader(t, s.client)

		sent := sendAsync(tr, append(
			orderBatch(1, half, btc, sell, "1", "1"),
			orderBatch(half+1, half, btc, buy, "1", "1")...))
		ids, trades := readOrders(t, tr, 2*half, 2*half)
		if err := <-sent; err != nil {
			t.Fatalf("送出訂單：%v", err)
		}

		last := uint64(0)
		for ref := uint64(1); ref <= 2*half; ref++ {
			fills := trades[ids[ref]]
			if len(fills) != 1 || fills[0].GetRemaining() != "0" {
				t.Fatalf("訂單 %d 沒有完全成交：%v", ref, fills)
			}
			if ref <= half {
				if fills[0].GetTradeId() <= last {
					t.Fatalf("賣單 %d 沒有依送出順序成交：%v", ref, fills[0])
				}
				last = fills[0].GetTradeId()
			}
		}
		tr.place(btc, buy, minPrice, "1")
	})

	t.Run("AC002 連續送出大量訊息時不中斷", func(t *testing.T) {
		const (
			messages = 100
			half     = 500
		)
		s, _ := startWith(t, server.Config{MaxPendingReports: pendingLimit})
		tr := openTrader(t, s.client)

		requests := make([][]*matchingv1.Command, messages)
		for i := range requests {
			requests[i] = append(
				orderBatch(2*half*i+1, half, btc, sell, "1", "1"),
				orderBatch(2*half*i+half+1, half, btc, buy, "1", "1")...)
		}
		sent := sendAsync(tr, requests...)
		readOrders(t, tr, 2*half*messages, 2*half*messages)
		if err := <-sent; err != nil {
			t.Fatalf("送出訂單：%v", err)
		}
		tr.place(btc, buy, minPrice, "1")
	})

	t.Run("AC003 大量無效訂單的拒絕回報也不會造成中斷", func(t *testing.T) {
		const orders = 50_000
		s, _ := startWith(t, server.Config{MaxPendingReports: pendingLimit})
		tr := openTrader(t, s.client)

		sent := sendAsync(tr, orderBatch(1, orders, "DOGE-USDT", buy, "1", "1"))
		seen := make(map[uint64]bool, orders)
		for range orders {
			report := tr.next()
			ref := report.GetClientRef()
			if ref < 1 || ref > orders || seen[ref] ||
				report.GetRejected().GetReason() != matchingv1.RejectReason_REJECT_REASON_UNKNOWN_SYMBOL {
				t.Fatalf("非預期回報：%v", report)
			}
			seen[ref] = true
		}
		if err := <-sent; err != nil {
			t.Fatalf("送出訂單：%v", err)
		}
		tr.place(btc, buy, minPrice, "1")
	})

	t.Run("AC004 短暫停止讀取後恢復，不遺漏回報也不改變順序", func(t *testing.T) {
		const orders = 50_000
		c, _ := newStallCase(t, 5*time.Second)

		c.send(orderBatch(1, orders, btc, buy, "1", "1")...)
		reports := c.awaitSend()
		c.running(500 * time.Millisecond)
		c.releaseSend()
		reports = append(reports, c.drain(orders-len(reports))...)

		inSendOrder(t, reports)
		c.running(0)
	})

	t.Run("AC005 讀取緩慢但持續的客戶端不中斷", func(t *testing.T) {
		const (
			orders = 50_000
			stall  = time.Second
		)
		c, _ := newStallCase(t, stall)

		c.send(orderBatch(1, orders, btc, buy, "1", "1")...)
		var reports []*matchingv1.Report
		started := time.Now()
		for len(reports) < orders {
			reports = append(reports, c.awaitSend()...)
			c.running(40 * time.Millisecond)
			c.releaseSend()
		}

		if elapsed := time.Since(started); elapsed <= stall {
			t.Fatalf("讀取只花了 %v，沒有超過停止讀取期限 %v", elapsed, stall)
		}
		if len(reports) != orders {
			t.Fatalf("收到 %d 筆回報，want %d", len(reports), orders)
		}
		inSendOrder(t, reports)
		c.running(0)
	})

	t.Run("AC006 停止讀取滿期限時中斷，且不影響其他串流", testStalledStream)

	t.Run("AC007 暫停期間客戶端取消串流", func(t *testing.T) {
		const orders = 50_000
		c, cancel := newStallCase(t, time.Minute)

		c.send(orderBatch(1, orders, btc, buy, "1", "1")...)
		c.awaitSend()
		// 引擎只有一個交易對，訂單 ID 連續，可由標記訂單得知串流已受理幾張。
		// 第一次 Send 一直阻塞，受理數達到暫停門檻（上限的 7/8）後，服務無法再送入訂單。
		deadline := time.Now().Add(timeout)
		for markers := uint64(1); ; markers++ {
			id := process(t, c.engine, matching.SideBuy, minPrice, "1")[0].OrderID
			if id-markers >= pendingLimit-pendingLimit/8 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("串流的待送回報沒有達到暫停門檻")
			}
		}

		cancel()
		select {
		case <-c.done:
		case <-time.After(timeout):
			t.Fatal("取消後 Trade 沒有返回")
		}

		events := process(t, c.engine, matching.SideSell, "1", "50000")
		if accepted := len(events) - 1; accepted <= 0 || accepted > pendingLimit {
			t.Fatalf("已受理的買單 %d 張，want 大於 0 且不超過 %d", accepted, pendingLimit)
		}
		// 剩餘的賣單掛在委託簿，後續買單照常受理與成交。
		if after := process(t, c.engine, matching.SideBuy, "1", "1"); len(after) != 2 ||
			after[0].Kind != matching.Accepted || after[1].Kind != matching.Trade {
			t.Fatalf("後續訂單沒有照常受理與成交：%v", after)
		}
	})

	t.Run("單一訂單掃過大量掛單時依回報數分段", func(t *testing.T) {
		const (
			sells = 20_000
			buys  = 200
			sweep = 100
		)
		s, _ := startWith(t, server.Config{MaxPendingReports: pendingLimit})
		tr := openTrader(t, s.client)

		for placed := 0; placed < sells; placed += 1000 {
			tr.send(orderBatch(placed+1, 1000, btc, sell, "100", "1")...)
			readOrders(t, tr, 1000, 0)
		}
		sent := sendAsync(tr, orderBatch(sells+1, buys, btc, buy, "100", "100"))
		readOrders(t, tr, buys, 2*buys*sweep)
		if err := <-sent; err != nil {
			t.Fatalf("送出訂單：%v", err)
		}
		tr.place(btc, buy, minPrice, "1")
	})
}

func testStalledStream(t *testing.T) {
	const (
		orders = 50_000
		window = 64 << 10
		stall  = time.Second
	)
	s, address := startWith(t, server.Config{MaxPendingReports: pendingLimit, StallTimeout: stall})

	// 慢速串流使用獨立連線與固定的接收視窗，讓流量控制確實生效。
	slow := openTrader(t, dial(t, address,
		grpc.WithInitialWindowSize(window), grpc.WithInitialConnWindowSize(window)))
	other := openTrader(t, s.client)

	started := time.Now()
	sent := sendAsync(slow, orderBatch(1, orders, btc, buy, "1", "1"))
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

	deadline := time.After(timeout)
	for terminated := false; !terminated; {
		trade()
		select {
		case <-s.ended:
			terminated = true
		case <-deadline:
			t.Fatal("停止讀取後，server 沒有中斷慢速串流")
		default:
		}
	}
	if elapsed := time.Since(started); elapsed < stall {
		t.Fatalf("開始下單 %v 後就中斷，want 至少 %v", elapsed, stall)
	}
	trade()
	<-sent

	received := 0
	for {
		response, err := slow.stream.Recv()
		if err != nil {
			if errors.Is(err, io.EOF) || status.Code(err) != codes.ResourceExhausted {
				t.Fatalf("慢速串流結束狀態 %v，want ResourceExhausted", err)
			}
			break
		}
		for _, report := range response.GetReports() {
			if report.GetAccepted() != nil {
				received++
			}
		}
	}

	// 分批吃掉慢速串流已受理的買單。標記訂單受理代表該張賣單的成交已全部回報。
	resting := 0
	for ref := uint64(1); ; ref += 2 {
		other.send(command(ref, btc, sell, "1", "1000"), command(ref+1, btc, buy, minPrice, "1"))
		filled := 0
		for {
			report := other.next()
			if report.GetTrade() != nil {
				filled++
			} else if report.GetClientRef() == ref+1 {
				break
			}
		}
		if filled == 0 {
			break
		}
		resting += filled
	}
	if resting <= 0 || resting >= orders || resting < received {
		t.Fatalf("已受理的買單 %d 張（讀到受理 %d 筆），want 大於 0、小於 %d 且不少於讀到的筆數",
			resting, received, orders)
	}
}
