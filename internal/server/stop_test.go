package server_test

import (
	"context"
	"net"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	matchingv1 "tradematching/api/matching/v1"
	"tradematching/internal/matching"
	"tradematching/internal/server"
)

const (
	// stopWithin 遠早於行程的 10 秒停止期限。
	stopWithin = 5 * time.Second
	// settle 讓服務端有機會收到已送出的訊息或取消通知。
	settle = 200 * time.Millisecond
)

// stopCase 是可以走停止流程的服務。
type stopCase struct {
	*service
	server  *server.Server
	grpc    *grpc.Server
	engine  *matching.Engine
	address string
	// stopped 在 GracefulStop 返回時關閉。
	stopped chan struct{}
}

func newStopCase(t *testing.T, config server.Config) *stopCase {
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
	c := &stopCase{
		server:  server.New(engine, config),
		grpc:    grpc.NewServer(),
		engine:  engine,
		address: listener.Addr().String(),
		stopped: make(chan struct{}),
	}
	matchingv1.RegisterMatchingServiceServer(c.grpc, c.server)
	go c.grpc.Serve(listener)
	t.Cleanup(c.grpc.Stop)
	c.service = &service{client: dial(t, c.address)}
	return c
}

// stall 直接對引擎送入 BTC-USDT 的訂單。該 Sink 收到成交時撮合 goroutine 停住，
// 直到呼叫回傳的函式。返回時第一張訂單已受理。
func (c *stopCase) stall(t *testing.T, orders ...matching.Order) (release func()) {
	t.Helper()
	sink := stallingSink{accepted: make(chan struct{}, 8), release: make(chan struct{})}
	release = sync.OnceFunc(func() { close(sink.release) })
	t.Cleanup(release) // 比 engine.Close 先執行
	if err := c.engine.Submit(context.Background(), btc, sink, orders); err != nil {
		t.Fatal(err)
	}
	select {
	case <-sink.accepted:
	case <-time.After(timeout):
		t.Fatal("訂單沒有受理")
	}
	return release
}

// stop 依行程的停止流程通知服務並在背景執行 GracefulStop。
func (c *stopCase) stop() {
	c.server.NotifyStop()
	go func() {
		c.grpc.GracefulStop()
		close(c.stopped)
	}()
}

func (c *stopCase) awaitStopped(t *testing.T) {
	t.Helper()
	select {
	case <-c.stopped:
	case <-time.After(stopWithin):
		t.Fatalf("%v 內沒有正常停止", stopWithin)
	}
}

// expectStopped 斷言沒有其他回報，且串流以服務停止結束。
func (tr *trader) expectStopped() {
	tr.t.Helper()
	if len(tr.pending) != 0 {
		tr.t.Fatalf("多出的回報：%v", tr.pending)
	}
	response, err := tr.stream.Recv()
	if err == nil {
		tr.t.Fatalf("多出的回報：%v", response.GetReports())
	}
	if status.Code(err) != codes.Unavailable || status.Convert(err).Message() != "服務停止" {
		tr.t.Fatalf("串流結束狀態 %v，want Unavailable「服務停止」", err)
	}
}

func limitOrder(side matching.Side, price int64) matching.Order {
	return matching.Order{Type: matching.TypeLimit, Side: side, Price: price, Quantity: 1}
}

// restingSell 讓甲串流掛一張賣單並停住撮合，乙串流的可成交買單排在佇列中。
func restingSell(t *testing.T) (c *stopCase, maker, taker *trader, sellID uint64, release func()) {
	t.Helper()
	c = newStopCase(t, server.Config{})
	maker, taker = c.trader(t), c.trader(t)
	sellID = maker.place(btc, sell, 200, 1)
	// 這一對訂單彼此成交而停住撮合，價格低於甲的賣單。
	release = c.stall(t, limitOrder(matching.SideSell, 100), limitOrder(matching.SideBuy, 100))

	taker.send(command(1, btc, buy, 200, 1))
	deadline := time.Now().Add(timeout)
	for c.engine.QueueLength(btc) != 1 {
		if time.Now().After(deadline) {
			t.Fatal("乙的買單沒有排入佇列")
		}
		time.Sleep(time.Millisecond)
	}
	return c, maker, taker, sellID, release
}

func TestStop(t *testing.T) {
	t.Run("F261229300-AC001 停止時處理完已收到的訊息並送出所有回報", func(t *testing.T) {
		c := newStopCase(t, server.Config{})
		release := c.stall(t, limitOrder(matching.SideSell, 100))
		tr := c.trader(t)
		tr.send(
			command(1, btc, buy, 100, 1),
			command(2, btc, buy, minPrice, 1),
			command(3, eth, sell, 100, 1),
			command(4, eth, buy, 100, 1),
			command(5, eth, buy, 100, 0),
		)

		// 拒絕回報與 BTC 回報送達後，撮合停在掛單方，ETH 尚未送入引擎。
		tr.expect(rejected(5, eth, matchingv1.RejectReason_REJECT_REASON_INVALID_QUANTITY))
		first := accepted(t, tr.next(), 1, btc)
		tr.expect(fill(btc, first, 1, 100, 1, 0))
		accepted(t, tr.next(), 2, btc)

		c.stop()
		release()

		sellID := accepted(t, tr.next(), 3, eth)
		buyID := accepted(t, tr.next(), 4, eth)
		fills := map[uint64]*matchingv1.Report{}
		for _, report := range tr.take(2) {
			fills[report.GetOrderId()] = report
		}
		for _, id := range []uint64{sellID, buyID} {
			if fills[id] == nil {
				t.Fatalf("訂單 %d 沒有成交回報：%v", id, fills)
			}
			check(t, fills[id], fill(eth, id, 1, 100, 1, 0))
		}
		tr.expectStopped()
		c.awaitStopped(t)
	})

	t.Run("F261229300-AC002 停止期間的被動成交仍回報給掛單方", func(t *testing.T) {
		c, maker, taker, sellID, release := restingSell(t)

		c.stop()
		release()

		buyID := accepted(t, taker.next(), 1, btc)
		taker.expect(fill(btc, buyID, 2, 200, 1, 0))
		maker.expect(fill(btc, sellID, 2, 200, 1, 0))
		taker.expectStopped()
		maker.expectStopped()
		c.awaitStopped(t)
	})

	t.Run("F261229300-AC002 下單方在停止後取消，掛單方仍收到成交回報", func(t *testing.T) {
		c, maker, taker, sellID, release := restingSell(t)

		c.stop()
		taker.cancel()
		time.Sleep(settle)
		release()

		maker.expect(fill(btc, sellID, 2, 200, 1, 0))
		maker.expectStopped()
		c.awaitStopped(t)
	})

	t.Run("F261229300-AC003 停止開始後才送出的訊息不受理", func(t *testing.T) {
		c := newStopCase(t, server.Config{})
		release := c.stall(t, limitOrder(matching.SideSell, 100))
		busy, idle := c.trader(t), c.trader(t)
		idle.place(eth, buy, minPrice, 1)

		busy.send(command(1, btc, buy, 100, 1), command(2, eth, buy, minPrice, 1))
		first := accepted(t, busy.next(), 1, btc)
		busy.expect(fill(btc, first, 1, 100, 1, 0))

		c.stop()
		busy.send(command(3, eth, buy, minPrice, 1))
		idle.send(command(4, eth, buy, minPrice, 1), command(5, eth, buy, minPrice, 0))
		time.Sleep(settle)
		release()

		accepted(t, busy.next(), 2, eth)
		busy.expectStopped()
		idle.expectStopped()
		c.awaitStopped(t)
	})

	t.Run("F261229300-AC006 讀取較慢的客戶端在期限內仍收到全部回報", func(t *testing.T) {
		const (
			orders = 50_000
			window = 64 << 10
		)
		recorder := &logRecorder{}
		c := newStopCase(t, server.Config{MaxPendingReports: pendingLimit, Logger: recorder.logger()})
		tr := openTrader(t, dial(t, c.address,
			grpc.WithInitialWindowSize(window), grpc.WithInitialConnWindowSize(window)))

		sent := sendAsync(tr, orderBatch(1, orders, btc, buy, 2, 1))
		recorder.await(t, logPaused, 1)

		c.stop()
		inSendOrder(t, tr.take(orders))
		tr.expectStopped()
		if err := <-sent; err != nil {
			t.Fatalf("送出訂單：%v", err)
		}
		c.awaitStopped(t)
	})
}
