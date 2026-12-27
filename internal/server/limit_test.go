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

const pendingLimit = 10_000

// fakeStream 是由測試控制的下單串流：每次 Send 都會阻塞到測試放行。
type fakeStream struct {
	grpc.ServerStream // 未用到的方法

	ctx      context.Context
	requests chan *matchingv1.TradeRequest
	// calls 在 Send 被呼叫時交出訊息，release 放行該次 Send。
	calls   chan *matchingv1.TradeResponse
	release chan struct{}
}

func (f *fakeStream) Context() context.Context { return f.ctx }

func (f *fakeStream) Recv() (*matchingv1.TradeRequest, error) {
	select {
	case request := <-f.requests:
		return request, nil
	case <-f.ctx.Done():
		return nil, f.ctx.Err()
	}
}

func (f *fakeStream) Send(response *matchingv1.TradeResponse) error {
	select {
	case f.calls <- response:
	case <-f.ctx.Done():
		return f.ctx.Err()
	}
	select {
	case <-f.release:
		return nil
	case <-f.ctx.Done():
		return f.ctx.Err()
	}
}

// markerSink 是測試直接下單用的 Sink，只在不成交的標記訂單受理時通知。
type markerSink chan struct{}

const markerRef = 1 << 62

func (m markerSink) Deliver(_ string, events []matching.Event) {
	for _, event := range events {
		if event.Kind == matching.Accepted && event.ClientRef == markerRef {
			m <- struct{}{}
		}
	}
}

// pendingCase 是一條掛有賣單的假串流，與直接對引擎下買單的另一方。
type pendingCase struct {
	t      *testing.T
	engine *matching.Engine
	stream *fakeStream
	// done 在 Trade 返回時收到結果。
	done   chan error
	marker markerSink
}

// newPendingCase 啟動一條假串流，掛出 sells 張賣單並收完受理回報。
func newPendingCase(t *testing.T, sells int) *pendingCase {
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
		done:   make(chan error, 1),
		marker: make(markerSink, 1),
	}
	s := server.New(engine, server.Config{MaxPendingReports: pendingLimit})
	go func() { c.done <- s.Trade(c.stream) }()

	for placed := 0; placed < sells; {
		commands := make([]*matchingv1.Command, min(1000, sells-placed))
		for i := range commands {
			commands[i] = command(uint64(placed+i+1), btc, sell, "100", "1")
		}
		c.send(commands...)
		for _, report := range c.drain(len(commands)) {
			if report.GetAccepted() == nil {
				t.Fatalf("want 受理回報，got %v", report)
			}
		}
		placed += len(commands)
	}
	return c
}

func (c *pendingCase) send(commands ...*matchingv1.Command) {
	c.t.Helper()
	select {
	case c.stream.requests <- &matchingv1.TradeRequest{Commands: commands}:
	case <-time.After(timeout):
		c.t.Fatal("server 沒有接收指令")
	}
}

// awaitSend 等到 Send 被呼叫，回傳後該次 Send 仍阻塞中。
func (c *pendingCase) awaitSend() []*matchingv1.Report {
	c.t.Helper()
	select {
	case response := <-c.stream.calls:
		return response.GetReports()
	case err := <-c.done:
		c.t.Fatalf("串流提早結束：%v", err)
	case <-time.After(timeout):
		c.t.Fatal("等不到 Send 被呼叫")
	}
	return nil
}

func (c *pendingCase) releaseSend() {
	c.t.Helper()
	select {
	case c.stream.release <- struct{}{}:
	case <-time.After(timeout):
		c.t.Fatal("沒有阻塞中的 Send 可放行")
	}
}

// drain 放行 Send，直到收滿 n 筆回報。
func (c *pendingCase) drain(n int) []*matchingv1.Report {
	c.t.Helper()
	var reports []*matchingv1.Report
	for len(reports) < n {
		reports = append(reports, c.awaitSend()...)
		c.releaseSend()
	}
	if len(reports) != n {
		c.t.Fatalf("收到 %d 筆回報，want %d", len(reports), n)
	}
	return reports
}

// produce 對引擎送入 n 張各成交 1 張賣單的買單，返回時假串流的 n 筆成交回報已進入佇列。
func (c *pendingCase) produce(n int) {
	c.t.Helper()
	price, err := decimal.Parse("100")
	if err != nil {
		c.t.Fatal(err)
	}
	low, err := decimal.Parse(minPrice)
	if err != nil {
		c.t.Fatal(err)
	}
	quantity, err := decimal.Parse("1")
	if err != nil {
		c.t.Fatal(err)
	}
	orders := make([]matching.Order, n)
	for i := range orders {
		orders[i] = matching.Order{Type: matching.TypeLimit, Side: matching.SideBuy, Price: price, Quantity: quantity}
	}
	// 各 Sink 的送達順序不固定，下一批的受理代表這一批已全部送達。
	marker := matching.Order{ClientRef: markerRef, Type: matching.TypeLimit, Side: matching.SideBuy, Price: low, Quantity: quantity}
	for _, batch := range [][]matching.Order{orders, {marker}} {
		if err := c.engine.Submit(c.stream.ctx, btc, c.marker, batch); err != nil {
			c.t.Fatal(err)
		}
	}
	select {
	case <-c.marker:
	case <-time.After(timeout):
		c.t.Fatal("引擎沒有處理買單")
	}
}

// running 斷言 Trade 尚未返回。
func (c *pendingCase) running(wait time.Duration) {
	c.t.Helper()
	select {
	case err := <-c.done:
		c.t.Fatalf("串流被中斷：%v", err)
	case <-time.After(wait):
	}
}

func TestPendingLimit(t *testing.T) {
	t.Run("AC001 正在等待送出的回報也計入上限", func(t *testing.T) {
		c := newPendingCase(t, pendingLimit+1)

		c.produce(4000)
		c.awaitSend()
		c.produce(6000)
		c.running(100 * time.Millisecond)

		c.produce(1)
		select {
		case err := <-c.done:
			if status.Code(err) != codes.ResourceExhausted {
				t.Fatalf("串流結束狀態 %v，want ResourceExhausted", err)
			}
		case <-time.After(timeout):
			t.Fatal("待送回報超過上限後，串流沒有中斷")
		}
	})

	t.Run("AC002 已送出的回報不再占用額度", func(t *testing.T) {
		c := newPendingCase(t, 2*pendingLimit)

		c.produce(pendingLimit)
		reports := c.drain(pendingLimit)

		// 先產生 1 筆並等到 Send 被呼叫，代表前一批已從計數中扣除。
		c.produce(1)
		first := c.awaitSend()
		c.produce(pendingLimit - 1)
		c.releaseSend()
		reports = append(reports, first...)
		reports = append(reports, c.drain(pendingLimit-len(first))...)

		for i, report := range reports {
			if got := report.GetTrade().GetTradeId(); got != uint64(i+1) {
				t.Fatalf("第 %d 筆回報的成交編號 %d：%v", i+1, got, report)
			}
		}
		// 下一筆回報是新訂單的受理，表示沒有重複的回報。
		c.send(command(1, btc, buy, minPrice, "1"))
		accepted(t, c.drain(1)[0], 1, btc)
		c.running(0)
	})

	t.Run("AC003 掛單被其他串流成交時慢速串流在上限處中斷", testSlowMaker)
}

func testSlowMaker(t *testing.T) {
	const (
		orders    = 30_000
		sellBatch = 1000
		buyBatch  = 100
		window    = 64 << 10
		deadline  = time.Minute
	)
	s, address := startWith(t, server.Config{MaxPendingReports: pendingLimit})

	open := func(client matchingv1.MatchingServiceClient) *trader {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), deadline)
		t.Cleanup(cancel)
		stream, err := client.Trade(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return &trader{t: t, stream: stream, cancel: cancel}
	}
	// 慢速串流使用獨立連線與固定的接收視窗，讓流量控制確實生效。
	slow := open(dial(t, address,
		grpc.WithInitialWindowSize(window), grpc.WithInitialConnWindowSize(window)))
	other := open(s.client)

	// batch 產生 ref 從 first+1 起的一批訂單。
	batch := func(first, n int, side matchingv1.Side) []*matchingv1.Command {
		commands := make([]*matchingv1.Command, n)
		for i := range commands {
			commands[i] = command(uint64(first+i+1), btc, side, "100", "1")
		}
		return commands
	}

	for placed := 0; placed < orders; placed += sellBatch {
		slow.send(batch(placed, sellBatch, sell)...)
		for _, report := range slow.take(sellBatch) {
			if report.GetAccepted() == nil {
				t.Fatalf("want 受理回報，got %v", report)
			}
		}
	}

	// filledAtEnd 是首次發現慢速串流已結束時的累計成交數。
	acceptedCount, filled, filledAtEnd := 0, 0, 0
	for placed := 0; placed < orders; placed += buyBatch {
		other.send(batch(placed, buyBatch, buy)...)
		for _, report := range other.take(2 * buyBatch) {
			switch {
			case report.GetAccepted() != nil:
				acceptedCount++
			case report.GetTrade() != nil:
				filled++
			default:
				t.Fatalf("非預期回報：%v", report)
			}
		}
		if filledAtEnd == 0 {
			select {
			case <-s.ended:
				filledAtEnd = filled
			default:
			}
		}
	}
	if acceptedCount != orders || filled != orders {
		t.Fatalf("送買單的串流收到受理 %d 筆、成交 %d 筆，want 各 %d", acceptedCount, filled, orders)
	}
	if filledAtEnd == 0 {
		t.Fatal("待送回報超過上限後，server 沒有中斷慢速串流")
	}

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
	// 多出的 1,000 筆是一批的大小與偵測結束的延遲。
	if unsent := filledAtEnd - received; unsent <= pendingLimit || unsent > pendingLimit+1000 {
		t.Fatalf("中斷時未送出 %d 筆（成交 %d、收到 %d），want 大於 %d 且不超過 %d",
			unsent, filledAtEnd, received, pendingLimit, pendingLimit+1000)
	}
}
