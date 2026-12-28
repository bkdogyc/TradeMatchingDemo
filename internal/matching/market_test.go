package matching

import (
	"slices"
	"testing"
)

// typeMarket 是市價單的 OrderType，接在既有的值之後。
const typeMarket = TypeCancel + 1

// market 送出一張市價單，訂單 ID 與對照編號的規則同 submit。
func (h *harness) market(sink Sink, side Side, quantity int64) []delivery {
	h.t.Helper()
	h.nextID++
	order := Order{ClientRef: h.nextID + 100, Type: typeMarket, Side: side, Quantity: quantity}
	var got []delivery
	h.book.Submit(h.nextID, sink, order, func(s Sink, e Event) {
		got = append(got, delivery{s, e})
	})
	return got
}

// unfilled 是市價單剩餘數量的取消回報。
func unfilled(t *testing.T, sink Sink, orderID uint64, quantity int64) delivery {
	t.Helper()
	return canceled(t, sink, orderID+100, orderID, quantity)
}

// expectEmpty 確認委託簿沒有任何掛單。
func expectEmpty(t *testing.T, h *harness) {
	t.Helper()
	if len(h.book.orders) != 0 || len(h.book.bids) != 0 || len(h.book.asks) != 0 {
		t.Fatalf("委託簿應為空: 索引 %d、買方價位 %d、賣方價位 %d",
			len(h.book.orders), len(h.book.bids), len(h.book.asks))
	}
}

func TestMarket(t *testing.T) {
	maker, taker := &testSink{"maker"}, &testSink{"taker"}
	run := func(name string, scenario func(t *testing.T, h *harness)) {
		t.Run(name, func(t *testing.T) { scenario(t, &harness{t: t}) })
	}

	for _, c := range []struct {
		name         string
		maker, taker Side
		next, best   int64
	}{
		{"買單", SideSell, SideBuy, 101, 100},
		{"賣單", SideBuy, SideSell, 99, 100},
	} {
		run("AC001 市價"+c.name+"依最佳價格逐檔成交", func(t *testing.T, h *harness) {
			h.submit(maker, c.maker, c.next, 2)
			h.submit(maker, c.maker, c.best, 2)
			expect(t, h.market(taker, c.taker, 3),
				accepted(taker, 3),
				fill(t, taker, 3, 1, c.best, 2, 1),
				fill(t, maker, 2, 1, c.best, 2, 0),
				fill(t, taker, 3, 2, c.next, 1, 0),
				fill(t, maker, 1, 2, c.next, 1, 1))
		})
	}

	for _, c := range []struct {
		name         string
		maker, taker Side
	}{
		{"買單", SideSell, SideBuy},
		{"賣單", SideBuy, SideSell},
	} {
		run("AC002 市價"+c.name+"同一價位先到先成交", func(t *testing.T, h *harness) {
			h.submit(maker, c.maker, 100, 1)
			h.submit(maker, c.maker, 100, 1)
			expect(t, h.market(taker, c.taker, 1),
				accepted(taker, 3),
				fill(t, taker, 3, 1, 100, 1, 0),
				fill(t, maker, 1, 1, 100, 1, 0))
		})

		run("AC003 市價"+c.name+"對手單不足時取消剩餘且不掛單", func(t *testing.T, h *harness) {
			h.submit(maker, c.maker, 100, 3)
			expect(t, h.market(taker, c.taker, 5),
				accepted(taker, 2),
				fill(t, taker, 2, 1, 100, 3, 2),
				fill(t, maker, 1, 1, 100, 3, 0),
				unfilled(t, taker, 2, 2))
			expectEmpty(t, h)
			expect(t, h.cancel(taker, 2, 9), cancelRejected(taker, 9))
			// 與市價單反向的限價單只會掛入委託簿。
			expect(t, h.submit(maker, c.maker, 100, 2), accepted(maker, 3))
		})

		run("AC004 市價"+c.name+"沒有對手單時全部取消", func(t *testing.T, h *harness) {
			expect(t, h.market(taker, c.taker, 5),
				accepted(taker, 1),
				unfilled(t, taker, 1, 5))
			expectEmpty(t, h)
			expect(t, h.cancel(taker, 1, 9), cancelRejected(taker, 9))
			expect(t, h.submit(maker, c.maker, 100, 5), accepted(maker, 2))
		})

		run("市價"+c.name+"剛好完全成交時沒有取消", func(t *testing.T, h *harness) {
			h.submit(maker, c.maker, 100, 2)
			expect(t, h.market(taker, c.taker, 2),
				accepted(taker, 2),
				fill(t, taker, 2, 1, 100, 2, 0),
				fill(t, maker, 1, 1, 100, 2, 0))
			expectEmpty(t, h)
		})
	}

	run("市價單忽略 Price", func(t *testing.T, h *harness) {
		h.submit(maker, SideSell, 100, 1)
		h.nextID++
		order := Order{ClientRef: 102, Type: typeMarket, Side: SideBuy, Price: 1, Quantity: 1}
		var got []delivery
		h.book.Submit(2, taker, order, func(s Sink, e Event) { got = append(got, delivery{s, e}) })
		expect(t, got,
			accepted(taker, 2),
			fill(t, taker, 2, 1, 100, 1, 0),
			fill(t, maker, 1, 1, 100, 1, 0))
	})

	run("AC006 成交與取消數量精確到 1 個單位", func(t *testing.T, h *harness) {
		const rest = 99999999
		h.submit(maker, SideSell, 100, 1)
		expect(t, h.market(taker, SideBuy, 100000000),
			accepted(taker, 2),
			fill(t, taker, 2, 1, 100, 1, rest),
			fill(t, maker, 1, 1, 100, 1, 0),
			unfilled(t, taker, 2, rest))
	})

	t.Run("經由 Engine 時同一批依序處理", func(t *testing.T) {
		e := newTestEngine(t)
		r := newRecorder()
		marketOrder := func(ref uint64, side Side, quantity int64) Order {
			return Order{ClientRef: ref, Type: typeMarket, Side: side, Quantity: quantity}
		}
		submit(t, e, "BTC-USDT", r,
			marketOrder(1, SideBuy, 1),
			limit(t, 2, SideSell, 100, 1),
			marketOrder(3, SideBuy, 2),
			limit(t, 4, SideSell, 100, 1))
		// 新引擎第一個交易對的 ID 依序為 1、3、5、7。
		want := []Event{
			{Kind: Accepted, ClientRef: 1, OrderID: 1},
			{Kind: Canceled, ClientRef: 1, OrderID: 1, Quantity: 1},
			{Kind: Accepted, ClientRef: 2, OrderID: 3},
			{Kind: Accepted, ClientRef: 3, OrderID: 5},
			{Kind: Trade, OrderID: 5, TradeID: 1, Price: 100, Quantity: 1, Remaining: 1},
			{Kind: Trade, OrderID: 3, TradeID: 1, Price: 100, Quantity: 1, Remaining: 0},
			{Kind: Canceled, ClientRef: 3, OrderID: 5, Quantity: 1},
			{Kind: Accepted, ClientRef: 4, OrderID: 7},
		}
		// 同一批的回報一次交付。
		got := r.wait(t, len(want))
		if !slices.Equal(got, want) {
			t.Fatalf("事件不符\n got: %v\nwant: %v", got, want)
		}
	})
}
