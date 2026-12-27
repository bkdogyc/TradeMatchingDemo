package server_test

import (
	"context"
	"testing"

	"tradematching/internal/matching"
)

// processAll 直接對引擎送單，返回時所有回報都已送達各 Sink。
func processAll(t *testing.T, engine *matching.Engine, sink matching.Sink, orders []matching.Order) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	for len(orders) > 0 {
		n, err := engine.Process(ctx, btc, sink, orders, 1<<30)
		if err != nil {
			t.Fatal(err)
		}
		orders = orders[n:]
	}
}

// TestReportsSurviveReuse 驗證 F261228221-AC004：較晚的批次不會改變已送出的回報。
func TestReportsSurviveReuse(t *testing.T) {
	// fills 超過單一訊息的回報數，讓一部分在送出中、其餘留在佇列。
	const fills = 3000
	quantity := func(i int) int64 { return int64(i%7 + 1) }

	c := newPendingCase(t, 0)
	ids := make([]uint64, fills)
	for placed := 0; placed < fills; placed += 1000 {
		sells := orderBatch(placed, 1000, btc, sell, 100, 1)
		for i, s := range sells {
			s.GetNewOrder().Quantity = quantity(placed + i)
		}
		c.send(sells...)
		for i, report := range c.drain(len(sells)) {
			ids[placed+i] = accepted(t, report, sells[i].GetClientRef(), btc)
		}
	}

	buys := make([]matching.Order, fills)
	for i := range buys {
		buys[i] = matching.Order{Side: matching.SideBuy, Price: 100, Quantity: quantity(i)}
	}
	processAll(t, c.engine, c.marker, buys)
	first := c.awaitSend()

	// 其他串流的價格、數量都不同，若共用的暫存空間被沿用就會看得出來。
	seller, buyer := make(markerSink, 1), make(markerSink, 1)
	for round := range 20 {
		sells := make([]matching.Order, fills)
		takes := make([]matching.Order, fills)
		for i := range sells {
			price := int64(200 + round)
			sells[i] = matching.Order{Side: matching.SideSell, Price: price, Quantity: 1000}
			takes[i] = matching.Order{Side: matching.SideBuy, Price: price, Quantity: 1000}
		}
		processAll(t, c.engine, seller, sells)
		processAll(t, c.engine, buyer, takes)
	}

	c.releaseSend()
	reports := append(first, c.drain(fills-len(first))...)
	for i, report := range reports {
		check(t, report, fill(btc, ids[i], uint64(i+1), 100, quantity(i), 0))
	}
	c.running(0)
}
