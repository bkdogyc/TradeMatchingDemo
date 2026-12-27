package matching

import (
	"slices"
	"testing"
)

const (
	// 超過每個 Book 的掛單（4,096）與價位（1,024）保留上限。
	churnLevels    = 1500
	churnPerLevel  = 4
	churnRounds    = 3
	finalLevels    = 5
	finalPerLevel  = 4
	finalBasePrice = 100
)

// churnOrders 回傳一輪掛在同一批價位的賣單。
func churnOrders() []Order {
	orders := make([]Order, 0, churnLevels*churnPerLevel)
	for level := range churnLevels {
		for range churnPerLevel {
			orders = append(orders, Order{Side: SideSell, Price: finalBasePrice + int64(level), Quantity: 1})
		}
	}
	return orders
}

// finalQuantity 讓每張最後掛入的賣單數量都不同。
func finalQuantity(i int) int64 { return int64(i + 1) }

func TestReuse(t *testing.T) {
	maker, taker, other := &testSink{"maker"}, &testSink{"taker"}, &testSink{"other"}

	for _, side := range []struct {
		name        string
		maker, take Side
	}{{"賣側", SideSell, SideBuy}, {"買側", SideBuy, SideSell}} {
		for _, leave := range []string{"完全成交", "撤銷"} {
			t.Run("AC002 "+side.name+" "+leave+"後的 ID 不影響之後的掛單", func(t *testing.T) {
				h := &harness{t: t}
				h.submit(maker, side.maker, 100, 5) // A：ID 1
				if leave == "撤銷" {
					expect(t, h.cancel(maker, 1, 9), canceled(t, maker, 9, 1, 5))
				} else {
					h.submit(taker, side.take, 100, 5)
				}
				b := h.nextID + 1
				expect(t, h.submit(other, side.maker, 101, 7), accepted(other, b))
				expect(t, h.cancel(maker, 1, 10), cancelRejected(maker, 10))
				trade := uint64(1)
				if leave == "完全成交" {
					trade = 2
				}
				expect(t, h.submit(taker, side.take, 101, 7),
					accepted(taker, b+1),
					fill(t, taker, b+1, trade, 101, 7, 0),
					fill(t, other, b, trade, 101, 7, 0))
			})
		}
	}

	t.Run("AC003 反覆使用後仍依價格與受理順序成交", func(t *testing.T) {
		h := &harness{t: t}
		trades := uint64(0)
		for range churnRounds {
			first := h.nextID + 1
			orders := churnOrders()
			for _, order := range orders {
				h.submit(maker, order.Side, order.Price, order.Quantity)
			}
			// 前半以成交離開，後半撤銷。
			half := len(orders) / 2
			for range half {
				h.submit(taker, SideBuy, finalBasePrice+churnLevels, 1)
				trades++
			}
			for i := half; i < len(orders); i++ {
				id := first + uint64(i)
				expect(t, h.cancel(maker, id, 1), canceled(t, maker, 1, id, 1))
			}
			if n := len(h.book.bids) + len(h.book.asks) + len(h.book.orders); n != 0 {
				t.Fatalf("委託簿應已清空，剩 %d", n)
			}
		}

		sinks := []Sink{maker, taker, other}
		first := h.nextID + 1
		total := int64(0)
		// 由高價掛到低價，成交順序仍須由低價開始。
		for level := finalLevels - 1; level >= 0; level-- {
			for range finalPerLevel {
				i := int(h.nextID + 1 - first)
				id := h.nextID + 1
				expect(t, h.submit(sinks[i%len(sinks)], SideSell, finalBasePrice+int64(level), finalQuantity(i)),
					accepted(sinks[i%len(sinks)], id))
				total += finalQuantity(i)
			}
		}

		buyer := &testSink{"buyer"}
		buy := h.nextID + 1
		want := []delivery{accepted(buyer, buy)}
		remaining := total
		for level := range finalLevels {
			for n := range finalPerLevel {
				i := (finalLevels-1-level)*finalPerLevel + n
				price, quantity := finalBasePrice+int64(level), finalQuantity(i)
				remaining -= quantity
				trades++
				want = append(want,
					fill(t, buyer, buy, trades, price, quantity, remaining),
					fill(t, sinks[i%len(sinks)], first+uint64(i), trades, price, quantity, 0))
			}
		}
		expect(t, h.submit(buyer, SideBuy, finalBasePrice+finalLevels, total), want...)
	})

	t.Run("AC003 經由 Engine 回報只送給所屬的 sink", func(t *testing.T) {
		e := newTestEngine(t)
		makers := []*recorder{newRecorder(), newRecorder(), newRecorder()}
		buyer := newRecorder()
		const all = 1 << 30

		trades := uint64(0)
		for range churnRounds {
			before := len(makers[0].events())
			orders := churnOrders()
			count := len(orders)
			process(t, e, makers[0], all, orders...)
			var ids []uint64
			for _, event := range makers[0].events()[before:] {
				ids = append(ids, event.OrderID)
			}
			half := count / 2
			buys := make([]Order, half)
			for i := range buys {
				buys[i] = Order{Side: SideBuy, Price: finalBasePrice + churnLevels, Quantity: 1}
			}
			process(t, e, buyer, all, buys...)
			trades += uint64(half)
			var cancels []Order
			for _, id := range ids[half:] {
				cancels = append(cancels, cancelOrder(1, id))
			}
			process(t, e, makers[0], all, cancels...)
		}

		earlier := make([][]Event, len(makers))
		for i, maker := range makers {
			earlier[i] = maker.events()
		}
		earlierBuyer := buyer.events()

		const count = finalLevels * finalPerLevel
		ids := make([]uint64, count)
		prices := make([]int64, count)
		wantMakers := make([][]Event, len(makers))
		total := int64(0)
		for i := range count {
			m := i % len(makers)
			prices[i] = finalBasePrice + int64(finalLevels-1-i/finalPerLevel)
			before := len(makers[m].events())
			process(t, e, makers[m], all, limit(t, uint64(i+1), SideSell, prices[i], finalQuantity(i)))
			got := makers[m].events()[before:]
			if len(got) != 1 || got[0].Kind != Accepted || got[0].ClientRef != uint64(i+1) {
				t.Fatalf("第 %d 張賣單的受理回報不符: %v", i, got)
			}
			ids[i] = got[0].OrderID
			wantMakers[m] = append(wantMakers[m], got[0])
			total += finalQuantity(i)
		}

		process(t, e, buyer, all, limit(t, 999, SideBuy, finalBasePrice+finalLevels, total))
		got := buyer.events()[len(earlierBuyer):]
		if len(got) != count+1 || got[0].Kind != Accepted || got[0].ClientRef != 999 {
			t.Fatalf("買方回報不符: %v", got)
		}
		buy := got[0].OrderID
		want := []Event{got[0]}
		remaining := total
		for level := range finalLevels {
			for n := range finalPerLevel {
				i := (finalLevels-1-level)*finalPerLevel + n
				remaining -= finalQuantity(i)
				trades++
				trade := Event{Kind: Trade, OrderID: buy, TradeID: trades, Price: prices[i], Quantity: finalQuantity(i), Remaining: remaining}
				want = append(want, trade)
				trade.OrderID, trade.Remaining = ids[i], 0
				wantMakers[i%len(makers)] = append(wantMakers[i%len(makers)], trade)
			}
		}
		if !slices.Equal(got, want) {
			t.Fatalf("買方事件不符\n got: %v\nwant: %v", got, want)
		}
		if !slices.Equal(buyer.events()[:len(earlierBuyer)], earlierBuyer) {
			t.Fatal("買方先收到的內容改變了")
		}
		for i, maker := range makers {
			events := maker.events()
			if !slices.Equal(events[:len(earlier[i])], earlier[i]) {
				t.Fatalf("掛單方 %d 先收到的內容改變了", i)
			}
			if !slices.Equal(events[len(earlier[i]):], wantMakers[i]) {
				t.Fatalf("掛單方 %d 事件不符\n got: %v\nwant: %v", i, events[len(earlier[i]):], wantMakers[i])
			}
		}
	})
}
