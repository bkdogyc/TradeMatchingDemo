package matching

import (
	"slices"
	"testing"

	"tradematching/internal/decimal"
)

// testSink 代表一條下單串流。Book 只記住擁有者，不呼叫 Deliver。
type testSink struct{ name string }

func (*testSink) Deliver(string, []Event) {}

type delivery struct {
	sink  Sink
	event Event
}

type harness struct {
	t      *testing.T
	book   Book
	nextID uint64
}

func dec(t *testing.T, s string) decimal.Decimal {
	t.Helper()
	d, err := decimal.Parse(s)
	if err != nil {
		t.Fatalf("Parse(%q): %v", s, err)
	}
	return d
}

// submit 下一張單，訂單 ID 依送出順序從 1 起算，對照編號為訂單 ID + 100。
func (h *harness) submit(sink Sink, side Side, price, quantity string) []delivery {
	h.t.Helper()
	h.nextID++
	order := Order{ClientRef: h.nextID + 100, Side: side, Price: dec(h.t, price), Quantity: dec(h.t, quantity)}
	var got []delivery
	h.book.Submit(h.nextID, sink, order, func(s Sink, e Event) {
		got = append(got, delivery{s, e})
	})
	return got
}

func accepted(sink Sink, id uint64) delivery {
	return delivery{sink, Event{Kind: Accepted, ClientRef: id + 100, OrderID: id}}
}

func fill(t *testing.T, sink Sink, orderID, tradeID uint64, price, quantity, remaining string) delivery {
	t.Helper()
	return delivery{sink, Event{
		Kind: Trade, OrderID: orderID, TradeID: tradeID,
		Price: dec(t, price), Quantity: dec(t, quantity), Remaining: dec(t, remaining),
	}}
}

func expect(t *testing.T, got []delivery, want ...delivery) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("事件不符\n got: %v\nwant: %v", got, want)
	}
}

func TestBook(t *testing.T) {
	maker, taker := &testSink{"maker"}, &testSink{"taker"}
	run := func(name string, scenario func(t *testing.T, h *harness)) {
		t.Run(name, func(t *testing.T) { scenario(t, &harness{t: t}) })
	}

	run("AC001 沒有對手單時掛入委託簿", func(t *testing.T, h *harness) {
		expect(t, h.submit(maker, SideBuy, "100", "5"), accepted(maker, 1))
		expect(t, h.submit(taker, SideSell, "100", "5"),
			accepted(taker, 2),
			fill(t, taker, 2, 1, "100", "5", "0"),
			fill(t, maker, 1, 1, "100", "5", "0"))
	})

	run("AC002 價格交叉時以掛單方價格成交", func(t *testing.T, h *harness) {
		h.submit(maker, SideSell, "100", "5")
		expect(t, h.submit(taker, SideBuy, "105", "5"),
			accepted(taker, 2),
			fill(t, taker, 2, 1, "100", "5", "0"),
			fill(t, maker, 1, 1, "100", "5", "0"))
	})

	run("AC002 賣單交叉時以掛單買價成交", func(t *testing.T, h *harness) {
		h.submit(maker, SideBuy, "105", "5")
		expect(t, h.submit(taker, SideSell, "100", "5"),
			accepted(taker, 2),
			fill(t, taker, 2, 1, "105", "5", "0"),
			fill(t, maker, 1, 1, "105", "5", "0"))
	})

	run("AC003 價格沒有交叉時不成交", func(t *testing.T, h *harness) {
		h.submit(maker, SideSell, "101", "5")
		expect(t, h.submit(taker, SideBuy, "100", "5"), accepted(taker, 2))
	})

	run("AC004 買單先與最低賣價成交", func(t *testing.T, h *harness) {
		h.submit(maker, SideSell, "102", "1")
		h.submit(maker, SideSell, "101", "1")
		expect(t, h.submit(taker, SideBuy, "102", "2"),
			accepted(taker, 3),
			fill(t, taker, 3, 1, "101", "1", "1"),
			fill(t, maker, 2, 1, "101", "1", "0"),
			fill(t, taker, 3, 2, "102", "1", "0"),
			fill(t, maker, 1, 2, "102", "1", "0"))
	})

	run("AC004 賣單先與最高買價成交", func(t *testing.T, h *harness) {
		h.submit(maker, SideBuy, "99", "1")
		h.submit(maker, SideBuy, "100", "1")
		expect(t, h.submit(taker, SideSell, "99", "2"),
			accepted(taker, 3),
			fill(t, taker, 3, 1, "100", "1", "1"),
			fill(t, maker, 2, 1, "100", "1", "0"),
			fill(t, taker, 3, 2, "99", "1", "0"),
			fill(t, maker, 1, 2, "99", "1", "0"))
	})

	run("AC004 多個價位亂序掛入仍由最佳價開始", func(t *testing.T, h *harness) {
		for _, price := range []string{"103", "101", "105", "102", "104"} {
			h.submit(maker, SideSell, price, "1")
		}
		for _, price := range []string{"97", "99", "95", "98", "96"} {
			h.submit(maker, SideBuy, price, "1")
		}
		prices := func(events []delivery) []string {
			var out []string
			for _, d := range events {
				// 只取本次新單的成交；taker 也可能是掛單方。
				if d.event.Kind == Trade && d.event.OrderID == h.nextID {
					out = append(out, d.event.Price.String())
				}
			}
			return out
		}
		if got, want := prices(h.submit(taker, SideBuy, "104", "5")), []string{"101", "102", "103", "104"}; !slices.Equal(got, want) {
			t.Fatalf("買單成交價 got %v want %v", got, want)
		}
		// 上一張買單剩 1 掛在 104，成為最高買價。
		if got, want := prices(h.submit(taker, SideSell, "96", "6")), []string{"104", "99", "98", "97", "96"}; !slices.Equal(got, want) {
			t.Fatalf("賣單成交價 got %v want %v", got, want)
		}
	})

	run("AC005 同一價位先到先成交", func(t *testing.T, h *harness) {
		h.submit(maker, SideSell, "100", "2")
		h.submit(maker, SideSell, "100", "2")
		h.submit(maker, SideSell, "100", "2")
		expect(t, h.submit(taker, SideBuy, "100", "5"),
			accepted(taker, 4),
			fill(t, taker, 4, 1, "100", "2", "3"),
			fill(t, maker, 1, 1, "100", "2", "0"),
			fill(t, taker, 4, 2, "100", "2", "1"),
			fill(t, maker, 2, 2, "100", "2", "0"),
			fill(t, taker, 4, 3, "100", "1", "0"),
			fill(t, maker, 3, 3, "100", "1", "1"))
	})

	run("AC006 部分成交的掛單保留原本順位", func(t *testing.T, h *harness) {
		h.submit(maker, SideSell, "100", "5")
		h.submit(maker, SideSell, "100", "5")
		h.submit(taker, SideBuy, "100", "2")
		expect(t, h.submit(taker, SideBuy, "100", "4"),
			accepted(taker, 4),
			fill(t, taker, 4, 2, "100", "3", "1"),
			fill(t, maker, 1, 2, "100", "3", "0"),
			fill(t, taker, 4, 3, "100", "1", "0"),
			fill(t, maker, 2, 3, "100", "1", "4"))
	})

	run("AC007 新單剩餘數量掛入委託簿", func(t *testing.T, h *harness) {
		h.submit(maker, SideSell, "100", "3")
		expect(t, h.submit(taker, SideBuy, "101", "10"),
			accepted(taker, 2),
			fill(t, taker, 2, 1, "100", "3", "7"),
			fill(t, maker, 1, 1, "100", "3", "0"))
		expect(t, h.submit(maker, SideSell, "101", "7"),
			accepted(maker, 3),
			fill(t, maker, 3, 2, "101", "7", "0"),
			fill(t, taker, 2, 2, "101", "7", "0"))
	})

	run("AC014 價格只差第 20 位時正確判斷是否成交", func(t *testing.T, h *harness) {
		const low, high = "0.10000000000000000001", "0.10000000000000000002"
		h.submit(maker, SideSell, high, "1")
		expect(t, h.submit(taker, SideBuy, low, "1"), accepted(taker, 2))
		expect(t, h.submit(taker, SideBuy, high, "1"),
			accepted(taker, 3),
			fill(t, taker, 3, 1, high, "1", "0"),
			fill(t, maker, 1, 1, high, "1", "0"))
	})

	run("AC015 價格只差第 20 位時仍依價格優先", func(t *testing.T, h *harness) {
		const low, high = "65000.00000000000000000001", "65000.00000000000000000002"
		h.submit(maker, SideSell, high, "1")
		h.submit(maker, SideSell, low, "1")
		expect(t, h.submit(taker, SideBuy, high, "2"),
			accepted(taker, 3),
			fill(t, taker, 3, 1, low, "1", "1"),
			fill(t, maker, 2, 1, low, "1", "0"),
			fill(t, taker, 3, 2, high, "1", "0"),
			fill(t, maker, 1, 2, high, "1", "0"))
	})

	run("AC016 數量相減精確到第 20 位", func(t *testing.T, h *harness) {
		const tiny = "0.00000000000000000001"
		h.submit(maker, SideSell, "100", "1")
		expect(t, h.submit(taker, SideBuy, "100", tiny),
			accepted(taker, 2),
			fill(t, taker, 2, 1, "100", tiny, "0"),
			fill(t, maker, 1, 1, "100", tiny, "0.99999999999999999999"))
	})

	run("AC017 多次小數成交後剛好歸零", func(t *testing.T, h *harness) {
		h.submit(maker, SideSell, "100", "0.3")
		for i, remaining := range []string{"0.2", "0.1", "0"} {
			id, tradeID := uint64(i+2), uint64(i+1)
			expect(t, h.submit(taker, SideBuy, "100", "0.1"),
				accepted(taker, id),
				fill(t, taker, id, tradeID, "100", "0.1", "0"),
				fill(t, maker, 1, tradeID, "100", "0.1", remaining))
		}
		expect(t, h.submit(taker, SideBuy, "100", "0.1"), accepted(taker, 5))
	})

	run("AC018 整數與小數位數同時用滿", func(t *testing.T, h *harness) {
		const full = "999999999999999999.99999999999999999999"
		const part = "0.99999999999999999999"
		h.submit(maker, SideSell, full, full)
		expect(t, h.submit(taker, SideBuy, full, part),
			accepted(taker, 2),
			fill(t, taker, 2, 1, full, part, "0"),
			fill(t, maker, 1, 1, full, part, "999999999999999999"))
	})

	run("AC019 寫法不同但數值相同屬於同一價位", func(t *testing.T, h *harness) {
		h.submit(maker, SideSell, "100.00", "1")
		h.submit(maker, SideSell, "100", "1")
		got := h.submit(taker, SideBuy, "100.0", "2")
		expect(t, got,
			accepted(taker, 3),
			fill(t, taker, 3, 1, "100", "1", "1"),
			fill(t, maker, 1, 1, "100", "1", "0"),
			fill(t, taker, 3, 2, "100", "1", "0"),
			fill(t, maker, 2, 2, "100", "1", "0"))
		if price := got[1].event.Price.String(); price != "100" {
			t.Fatalf("成交價格字串 got %q want 100", price)
		}
	})
}
