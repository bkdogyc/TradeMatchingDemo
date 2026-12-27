package matching

import (
	"math"
	"testing"
	"unsafe"
)

// F261228127：價格與數量是以 0.00000001 為單位的 int64。
func TestInt64Book(t *testing.T) {
	maker, taker := &testSink{"maker"}, &testSink{"taker"}
	run := func(name string, scenario func(t *testing.T, h *harness)) {
		t.Run(name, func(t *testing.T) { scenario(t, &harness{t: t}) })
	}

	run("AC002 價格只差 1 個單位時正確判斷是否成交", func(t *testing.T, h *harness) {
		const low, high, quantity = 6500000000001, 6500000000002, 100000000
		h.submit(maker, SideSell, high, quantity)
		expect(t, h.submit(taker, SideBuy, low, quantity), accepted(taker, 2))
		expect(t, h.submit(taker, SideBuy, high, quantity),
			accepted(taker, 3),
			fill(t, taker, 3, 1, high, quantity, 0),
			fill(t, maker, 1, 1, high, quantity, 0))
	})

	for _, row := range []struct {
		name         string
		maker, taker Side
		worse, best  int64
	}{
		{"賣單", SideSell, SideBuy, 6500000000002, 6500000000001},
		{"買單", SideBuy, SideSell, 6500000000001, 6500000000002},
	} {
		run("AC003 掛單為"+row.name+"時依價格優先成交", func(t *testing.T, h *harness) {
			h.submit(maker, row.maker, row.worse, 1)
			h.submit(maker, row.maker, row.best, 1)
			expect(t, h.submit(taker, row.taker, row.worse, 2),
				accepted(taker, 3),
				fill(t, taker, 3, 1, row.best, 1, 1),
				fill(t, maker, 2, 1, row.best, 1, 0),
				fill(t, taker, 3, 2, row.worse, 1, 0),
				fill(t, maker, 1, 2, row.worse, 1, 0))
		})
	}

	run("AC004 數量相減精確到 1 個單位", func(t *testing.T, h *harness) {
		h.submit(maker, SideSell, 100, 100000000)
		expect(t, h.submit(taker, SideBuy, 100, 1),
			accepted(taker, 2),
			fill(t, taker, 2, 1, 100, 1, 0),
			fill(t, maker, 1, 1, 100, 1, 99999999))
		expect(t, h.cancel(maker, 1, 3), canceled(t, maker, 3, 1, 99999999))
	})

	run("AC005 價格與數量為上限時仍然精確", func(t *testing.T, h *harness) {
		const limit = math.MaxInt64
		h.submit(maker, SideSell, limit, limit)
		expect(t, h.submit(taker, SideBuy, limit, 1),
			accepted(taker, 2),
			fill(t, taker, 2, 1, limit, 1, 0),
			fill(t, maker, 1, 1, limit, 1, limit-1))
		expect(t, h.cancel(maker, 1, 3), canceled(t, maker, 3, 1, limit-1))
		expectEmpty(t, h)
	})

	run("AC007 市價單的成交與取消數量精確到 1 個單位", func(t *testing.T, h *harness) {
		h.submit(maker, SideSell, 100, 1)
		expect(t, h.market(taker, SideBuy, 100000000),
			accepted(taker, 2),
			fill(t, taker, 2, 1, 100, 1, 99999999),
			fill(t, maker, 1, 1, 100, 1, 0),
			unfilled(t, taker, 2, 99999999))
		expectEmpty(t, h)
	})

	t.Run("AC009 訂單指令與成交事件占用較少記憶體", func(t *testing.T) {
		if size := unsafe.Sizeof(Order{}); size > 40 {
			t.Errorf("Order 占 %d 位元組，上限 40", size)
		}
		if size := unsafe.Sizeof(Event{}); size > 56 {
			t.Errorf("Event 占 %d 位元組，上限 56", size)
		}
	})
}
