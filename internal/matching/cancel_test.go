package matching

import (
	"context"
	"slices"
	"sync"
	"testing"
)

// cancel 撤銷 target，回傳依序發生的事件。
func (h *harness) cancel(sink Sink, target, clientRef uint64) []delivery {
	h.t.Helper()
	var got []delivery
	h.book.Cancel(target, sink, clientRef, func(s Sink, e Event) {
		got = append(got, delivery{s, e})
	})
	return got
}

func canceled(t *testing.T, sink Sink, clientRef, orderID uint64, quantity string) delivery {
	t.Helper()
	return delivery{sink, Event{Kind: Canceled, ClientRef: clientRef, OrderID: orderID, Quantity: dec(t, quantity)}}
}

func cancelRejected(sink Sink, clientRef uint64) delivery {
	return delivery{sink, Event{Kind: CancelRejected, ClientRef: clientRef}}
}

func cancelOrder(ref, target uint64) Order {
	return Order{ClientRef: ref, Type: TypeCancel, Target: target}
}

func TestCancel(t *testing.T) {
	maker, taker, other := &testSink{"maker"}, &testSink{"taker"}, &testSink{"other"}
	run := func(name string, scenario func(t *testing.T, h *harness)) {
		t.Run(name, func(t *testing.T) { scenario(t, &harness{t: t}) })
	}

	run("AC001 撤銷尚未成交的掛單後不再成交", func(t *testing.T, h *harness) {
		h.submit(maker, SideSell, "100", "5")
		expect(t, h.cancel(maker, 1, 3), canceled(t, maker, 3, 1, "5"))
		expect(t, h.submit(taker, SideBuy, "100", "5"), accepted(taker, 2))
	})

	run("AC002 部分成交的掛單只取消剩餘數量", func(t *testing.T, h *harness) {
		h.submit(maker, SideSell, "100", "5")
		h.submit(taker, SideBuy, "100", "2")
		expect(t, h.cancel(maker, 1, 3), canceled(t, maker, 3, 1, "3"))
		expect(t, h.submit(taker, SideBuy, "100", "5"), accepted(taker, 3))
	})

	run("AC007 取消數量精確到第 20 位", func(t *testing.T, h *harness) {
		h.submit(maker, SideSell, "100", "1")
		h.submit(taker, SideBuy, "100", "0.00000000000000000001")
		expect(t, h.cancel(maker, 1, 3), canceled(t, maker, 3, 1, "0.99999999999999999999"))
	})

	for _, side := range []struct {
		name        string
		maker, take Side
	}{{"賣側", SideSell, SideBuy}, {"買側", SideBuy, SideSell}} {
		// A、B、C 的訂單 ID 為 1、2、3。
		for _, c := range []struct {
			name   string
			target uint64
			rest   []uint64
		}{{"頭", 1, []uint64{2, 3}}, {"中", 2, []uint64{1, 3}}, {"尾", 3, []uint64{1, 2}}} {
			run("AC003 "+side.name+"撤銷"+c.name+"端後其餘順位不變", func(t *testing.T, h *harness) {
				for range 3 {
					h.submit(maker, side.maker, "100", "1")
				}
				expect(t, h.cancel(maker, c.target, 9), canceled(t, maker, 9, c.target, "1"))
				// 撤銷後新掛的單排在最後。
				h.submit(maker, side.maker, "100", "1")
				expect(t, h.submit(taker, side.take, "100", "3"),
					accepted(taker, 5),
					fill(t, taker, 5, 1, "100", "1", "2"),
					fill(t, maker, c.rest[0], 1, "100", "1", "0"),
					fill(t, taker, 5, 2, "100", "1", "1"),
					fill(t, maker, c.rest[1], 2, "100", "1", "0"),
					fill(t, taker, 5, 3, "100", "1", "0"),
					fill(t, maker, 4, 3, "100", "1", "0"))
			})
		}
	}

	for _, side := range []struct {
		name        string
		maker, take Side
		// prices 由最佳價到最差價，cross 能吃掉全部價位。
		prices []string
		cross  string
	}{
		{"賣側", SideSell, SideBuy, []string{"101", "102", "103"}, "103"},
		{"買側", SideBuy, SideSell, []string{"103", "102", "101"}, "101"},
	} {
		for i, name := range []string{"最佳價", "中間價位"} {
			run("AC001 "+side.name+"撤銷"+name+"唯一掛單後價位消失", func(t *testing.T, h *harness) {
				for _, price := range side.prices {
					h.submit(maker, side.maker, price, "1")
				}
				target := uint64(i + 1)
				expect(t, h.cancel(maker, target, 9), canceled(t, maker, 9, target, "1"))
				if n := len(h.book.bids) + len(h.book.asks); n != 2 {
					t.Fatalf("價位數 got %d want 2", n)
				}
				// 同價位重新掛單仍依價格優先成交。
				h.submit(maker, side.maker, side.prices[i], "1")
				var got []string
				for _, d := range h.submit(taker, side.take, side.cross, "3") {
					if d.sink == Sink(taker) && d.event.Kind == Trade {
						got = append(got, d.event.Price.String())
					}
				}
				if !slices.Equal(got, side.prices) {
					t.Fatalf("成交價 got %v want %v", got, side.prices)
				}
			})
		}
	}

	run("AC004 不存在的訂單", func(t *testing.T, h *harness) {
		expect(t, h.cancel(maker, 99, 4), cancelRejected(maker, 4))
		h.submit(maker, SideSell, "100", "1")
		expect(t, h.cancel(maker, 99, 4), cancelRejected(maker, 4))
		expect(t, h.cancel(maker, 0, 4), cancelRejected(maker, 4))
	})

	run("AC004 已完全成交的掛單方與新單方", func(t *testing.T, h *harness) {
		h.submit(maker, SideSell, "100", "1")
		h.submit(taker, SideBuy, "100", "1")
		expect(t, h.cancel(maker, 1, 4), cancelRejected(maker, 4))
		expect(t, h.cancel(taker, 2, 4), cancelRejected(taker, 4))
	})

	run("AC004 已撤銷過的訂單", func(t *testing.T, h *harness) {
		h.submit(maker, SideSell, "100", "1")
		h.cancel(maker, 1, 3)
		expect(t, h.cancel(maker, 1, 4), cancelRejected(maker, 4))
	})

	run("撤單結果只交給撤單的 sink", func(t *testing.T, h *harness) {
		h.submit(maker, SideSell, "100", "1")
		expect(t, h.cancel(other, 1, 3), canceled(t, other, 3, 1, "1"))
		expect(t, h.cancel(other, 1, 4), cancelRejected(other, 4))
	})

	run("全部成交或撤銷後索引為空", func(t *testing.T, h *harness) {
		h.submit(maker, SideSell, "100", "1")
		h.submit(maker, SideSell, "100", "2")
		h.submit(maker, SideBuy, "99", "1")
		if n := len(h.book.orders); n != 3 {
			t.Fatalf("索引筆數 got %d want 3", n)
		}
		h.submit(taker, SideBuy, "100", "2")
		if n := len(h.book.orders); n != 2 {
			t.Fatalf("索引筆數 got %d want 2", n)
		}
		h.cancel(maker, 2, 3)
		h.cancel(maker, 3, 4)
		if n := len(h.book.orders); n != 0 {
			t.Fatalf("索引筆數 got %d want 0", n)
		}
		if n := len(h.book.bids) + len(h.book.asks); n != 0 {
			t.Fatalf("價位數 got %d want 0", n)
		}
	})

	t.Run("AC004 另一交易對的訂單", func(t *testing.T) {
		e := newTestEngine(t)
		r := newRecorder()
		submit(t, e, "BTC-USDT", r, limit(t, 1, SideSell, "100", "1"))
		id := r.wait(t, 1)[0].OrderID
		submit(t, e, "ETH-USDT", r, cancelOrder(4, id))
		if got, want := r.wait(t, 2)[1], (Event{Kind: CancelRejected, ClientRef: 4}); got != want {
			t.Fatalf("got %v want %v", got, want)
		}
		submit(t, e, "BTC-USDT", r, cancelOrder(5, id))
		if got, want := r.wait(t, 3)[2], (Event{Kind: Canceled, ClientRef: 5, OrderID: id, Quantity: dec(t, "1")}); got != want {
			t.Fatalf("got %v want %v", got, want)
		}
	})

	t.Run("同一批依序處理且撤單不使用訂單 ID", func(t *testing.T) {
		e := newTestEngine(t)
		owner, canceller := newRecorder(), newRecorder()
		submit(t, e, "BTC-USDT", owner, limit(t, 1, SideSell, "100", "1"))
		id := owner.wait(t, 1)[0].OrderID
		// 新引擎第一個交易對的 ID 依序為 1、3、5，下一張掛單是 3。
		submit(t, e, "BTC-USDT", canceller,
			cancelOrder(2, id),
			limit(t, 3, SideSell, "100", "1"),
			cancelOrder(4, id+2),
			limit(t, 5, SideBuy, "100", "1"))
		got := canceller.wait(t, 4)
		one := dec(t, "1")
		want := []Event{
			{Kind: Canceled, ClientRef: 2, OrderID: id, Quantity: one},
			{Kind: Accepted, ClientRef: 3, OrderID: id + 2},
			{Kind: Canceled, ClientRef: 4, OrderID: id + 2, Quantity: one},
			{Kind: Accepted, ClientRef: 5, OrderID: id + 4},
		}
		if !slices.Equal(got, want) {
			t.Fatalf("事件不符\n got: %v\nwant: %v", got, want)
		}
		if n := len(owner.events()); n != 1 {
			t.Fatalf("原下單的 sink 不應收到撤單結果: %v", owner.events())
		}
	})

	t.Run("AC006 撤單與成交同時發生時結果一致", func(t *testing.T) {
		const count, batchSize = 1000, 7
		e := newTestEngine(t)
		owner, canceller, buyer := newRecorder(), newRecorder(), newRecorder()

		sells := make([]Order, count)
		for i := range sells {
			sells[i] = limit(t, uint64(i+1), SideSell, "100", "1")
		}
		submit(t, e, "BTC-USDT", owner, sells...)
		var cancels, buys []Order
		for i, event := range owner.wait(t, count) {
			cancels = append(cancels, cancelOrder(uint64(i+1), event.OrderID))
			buys = append(buys, limit(t, uint64(i+1), SideBuy, "100", "1"))
		}

		ctx, stop := context.WithTimeout(context.Background(), engineWait)
		defer stop()
		var wg sync.WaitGroup
		for sink, orders := range map[Sink][]Order{canceller: cancels, buyer: buys} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for chunk := range slices.Chunk(orders, batchSize) {
					if err := e.Submit(ctx, "BTC-USDT", sink, chunk); err != nil {
						t.Errorf("Submit: %v", err)
						return
					}
				}
			}()
		}
		within(t, "併發撤單與下單", wg.Wait)
		// 佇列為 FIFO：最後一張單受理時，先前的批次都已回報。
		flush := newRecorder()
		submit(t, e, "BTC-USDT", flush, limit(t, 0, SideBuy, "1", "1"))
		flush.wait(t, 1)

		one := dec(t, "1")
		outcomes := make(map[uint64]int) // 賣單 ID -> 結果次數
		for _, event := range owner.events()[count:] {
			if event.Kind != Trade || event.Quantity != one {
				t.Fatalf("掛單方事件不符: %v", event)
			}
			outcomes[event.OrderID]++
		}
		results := canceller.events()
		if len(results) != count {
			t.Fatalf("撤單回報數 got %d want %d", len(results), count)
		}
		for i, event := range results {
			switch {
			case event.Kind == Canceled && event.Quantity == one && event.OrderID == cancels[i].Target:
				outcomes[event.OrderID]++
			case event.Kind == CancelRejected && event.ClientRef == cancels[i].ClientRef:
			default:
				t.Fatalf("撤單回報不符: %v", event)
			}
		}
		if len(outcomes) != count {
			t.Fatalf("有結果的賣單數 got %d want %d", len(outcomes), count)
		}
		for id, n := range outcomes {
			if n != 1 {
				t.Fatalf("賣單 %d 有 %d 種結果", id, n)
			}
		}
	})
}
