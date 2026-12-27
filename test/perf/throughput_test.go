// Package perf_test 量測撮合核心的吞吐量，並驗證高負載下的結果仍然正確。
// 只經由 matching 的公開介面操作，不經過 gRPC。
package perf_test

import (
	"context"
	"fmt"
	"math/big"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tradematching/internal/decimal"
	"tradematching/internal/matching"
)

const (
	symbolCount = 8
	depthLevels = 1000 // 每個交易對每一側的不成交價位數
	batchPairs  = 256  // 每批的賣單數，也是買單數
	priceCount  = 16

	targetRate = 1_000_000
	warmup     = time.Second
	window     = 5 * time.Second

	correctnessBatches = 98 // 每個交易對 98 × 256 = 25,088 組配對

	drainTimeout = 30 * time.Second
)

// workload 是預先解析好的價格與數量，量測中不解析字串。
type workload struct {
	sellPrices         [priceCount]decimal.Decimal
	buyPrice           decimal.Decimal // 等於最高賣價，因此全部交叉
	quantities         []decimal.Decimal
	depthBids, depthAs []decimal.Decimal
}

func newWorkload(t *testing.T) *workload {
	t.Helper()
	parse := func(s string) decimal.Decimal {
		d, err := decimal.Parse(s)
		if err != nil {
			t.Fatalf("Parse(%q): %v", s, err)
		}
		return d
	}
	w := &workload{}
	for i := range w.sellPrices {
		w.sellPrices[i] = parse(fmt.Sprintf("65000.%020d", i+1))
	}
	w.buyPrice = w.sellPrices[priceCount-1]
	for _, s := range []string{
		"0.12345678901234567891",
		"1.00000000000000000001",
		"0.00000000000000000007",
		"123.45678901234567890123",
	} {
		w.quantities = append(w.quantities, parse(s))
	}
	for i := range depthLevels {
		w.depthBids = append(w.depthBids, parse(fmt.Sprintf("64999.%020d", i+1)))
		w.depthAs = append(w.depthAs, parse(fmt.Sprintf("65001.%020d", i+1)))
	}
	return w
}

// batch 建立一批 256 張賣單接 256 張買單。Submit 會取得 slice 的所有權，所以每次新建。
// ClientRef 是訂單在該交易對中的序號。
func (w *workload) batch(number int) []matching.Order {
	quantity := w.quantities[number%len(w.quantities)]
	first := uint64(number) * 2 * batchPairs
	orders := make([]matching.Order, 2*batchPairs)
	for i := range batchPairs {
		orders[i] = matching.Order{
			ClientRef: first + uint64(i),
			Side:      matching.SideSell,
			Price:     w.sellPrices[i%priceCount],
			Quantity:  quantity,
		}
		orders[batchPairs+i] = matching.Order{
			ClientRef: first + uint64(batchPairs+i),
			Side:      matching.SideBuy,
			Price:     w.buyPrice,
			Quantity:  quantity,
		}
	}
	return orders
}

// sink 是單一交易對單一方向的接收端。Deliver 只由該交易對的 goroutine 呼叫；
// 其他 goroutine 讀到 accepted 的數量後，才能安全讀取 events。
type sink struct {
	record bool
	events []matching.Event

	accepted    atomic.Uint64
	trades      atomic.Uint64
	lastTradeID uint64
	outOfOrder  atomic.Bool // 成交編號重複或跳號
}

func (s *sink) Deliver(_ string, events []matching.Event) {
	var accepted, trades uint64
	for i := range events {
		switch events[i].Kind {
		case matching.Accepted:
			accepted++
		case matching.Trade:
			trades++
			if events[i].TradeID != s.lastTradeID+1 {
				s.outOfOrder.Store(true)
			}
			s.lastTradeID = events[i].TradeID
		}
	}
	if s.record {
		s.events = append(s.events, events...)
	}
	s.trades.Add(trades)
	s.accepted.Add(accepted)
}

type market struct {
	symbol        string
	seller, buyer *sink
	depth         *sink
	batches       int // 已成功送出的批次數
	submitErr     error
}

// startMarkets 啟動引擎，並在每個交易對兩側掛好不會成交的深度。
func startMarkets(t *testing.T, w *workload, record bool) (*matching.Engine, []*market) {
	t.Helper()
	markets := make([]*market, symbolCount)
	symbols := make([]string, symbolCount)
	for i := range markets {
		symbols[i] = fmt.Sprintf("SYM%d-USDT", i)
		markets[i] = &market{
			symbol: symbols[i],
			seller: &sink{record: record},
			buyer:  &sink{record: record},
			depth:  &sink{},
		}
	}
	engine, err := matching.NewEngine(symbols)
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	t.Cleanup(engine.Close)

	for _, m := range markets {
		orders := make([]matching.Order, 0, 2*depthLevels)
		for i := range depthLevels {
			orders = append(orders,
				matching.Order{Side: matching.SideBuy, Price: w.depthBids[i], Quantity: w.quantities[0]},
				matching.Order{Side: matching.SideSell, Price: w.depthAs[i], Quantity: w.quantities[0]})
		}
		if err := engine.Submit(context.Background(), m.symbol, m.depth, orders); err != nil {
			t.Fatalf("Submit depth %s: %v", m.symbol, err)
		}
	}
	return engine, markets
}

// produce 為每個交易對啟動一個送單 goroutine，直到 more 回傳 false。
func produce(engine *matching.Engine, w *workload, markets []*market, more func(sent int) bool) *sync.WaitGroup {
	var producers sync.WaitGroup
	for _, m := range markets {
		producers.Go(func() {
			for more(m.batches) {
				// 兩次 Submit 來自同一 goroutine，核心依序先撮合賣單、再撮合買單。
				orders := w.batch(m.batches)
				err := engine.Submit(context.Background(), m.symbol, m.seller, orders[:batchPairs:batchPairs])
				if err == nil {
					err = engine.Submit(context.Background(), m.symbol, m.buyer, orders[batchPairs:])
				}
				if err != nil {
					m.submitErr = err
					return
				}
				m.batches++
			}
		})
	}
	return &producers
}

// drain 等待核心處理完所有已送出的訂單，並確認受理數與雙方成交筆數。
func drain(t *testing.T, markets []*market) {
	t.Helper()
	deadline := time.Now().Add(drainTimeout)
	for _, m := range markets {
		if m.submitErr != nil {
			t.Fatalf("Submit %s: %v", m.symbol, m.submitErr)
		}
		pairs := uint64(m.batches) * batchPairs
		// 同一批的回報送達各 Sink 的順序不固定，所以雙方的受理與成交都要等到。
		for m.seller.accepted.Load() < pairs || m.buyer.accepted.Load() < pairs ||
			m.seller.trades.Load() < pairs || m.buyer.trades.Load() < pairs ||
			m.depth.accepted.Load() < 2*depthLevels {
			if time.Now().After(deadline) {
				t.Fatalf("%s 逾時未處理完：受理賣單 %d、買單 %d，成交賣方 %d、買方 %d，預期各 %d",
					m.symbol, m.seller.accepted.Load(), m.buyer.accepted.Load(),
					m.seller.trades.Load(), m.buyer.trades.Load(), pairs)
			}
			time.Sleep(time.Millisecond)
		}
		for name, s := range map[string]*sink{"賣方": m.seller, "買方": m.buyer} {
			if got := s.accepted.Load(); got != pairs {
				t.Errorf("%s %s受理 %d 張，預期 %d", m.symbol, name, got, pairs)
			}
			if got := s.trades.Load(); got != pairs {
				t.Errorf("%s %s成交 %d 筆，預期 %d", m.symbol, name, got, pairs)
			}
			if s.outOfOrder.Load() {
				t.Errorf("%s %s的成交編號重複或跳號", m.symbol, name)
			}
		}
		if got := m.depth.trades.Load(); got != 0 {
			t.Errorf("%s 深度訂單成交 %d 筆，預期 0", m.symbol, got)
		}
	}
}

// TestThroughput 驗證 F261228900-AC001：所有交易對合計每秒至少 100 萬筆成交。
func TestThroughput(t *testing.T) {
	w := newWorkload(t)
	engine, markets := startMarkets(t, w, false)

	var stop atomic.Bool
	producers := produce(engine, w, markets, func(int) bool { return !stop.Load() })

	// 每筆成交只以買方收到的事件計一次。
	count := func() (total uint64) {
		for _, m := range markets {
			total += m.buyer.trades.Load()
		}
		return total
	}
	time.Sleep(warmup)
	start, before := time.Now(), count()
	time.Sleep(window)
	after, elapsed := count(), time.Since(start)

	stop.Store(true)
	producers.Wait()
	drain(t, markets)

	rate := float64(after-before) / elapsed.Seconds()
	t.Logf("每秒成交 %.0f 筆，量測 %.3f 秒，GOMAXPROCS=%d", rate, elapsed.Seconds(), runtime.GOMAXPROCS(0))
	if rate < targetRate {
		t.Errorf("每秒成交 %.0f 筆，未達 %d 筆", rate, targetRate)
	}
}

// units 把數值換成以 10^-20 為單位的整數，供精確加總。
func units(t *testing.T, d decimal.Decimal) *big.Int {
	t.Helper()
	integer, frac, _ := strings.Cut(d.String(), ".")
	n, ok := new(big.Int).SetString(integer+frac+strings.Repeat("0", 20-len(frac)), 10)
	if !ok {
		t.Fatalf("無法換算 %q", d.String())
	}
	return n
}

// TestLoadCorrectness 驗證 F261228900-AC002：高負載下的成交結果正確。
func TestLoadCorrectness(t *testing.T) {
	w := newWorkload(t)
	engine, markets := startMarkets(t, w, true)
	produce(engine, w, markets, func(sent int) bool { return sent < correctnessBatches }).Wait()
	drain(t, markets)
	if t.Failed() {
		t.FailNow()
	}

	orderIDs := make(map[uint64]bool)
	for _, m := range markets {
		verifyMarket(t, w, m, orderIDs)
		if t.Failed() {
			t.FailNow()
		}
	}
}

// verifyMarket 驗證一個交易對的所有事件。orderIDs 跨交易對累積，檢查訂單 ID 不重複。
func verifyMarket(t *testing.T, w *workload, m *market, orderIDs map[uint64]bool) {
	t.Helper()
	// 依相同的產生方式重建送出的訂單。
	var sent []matching.Order
	for number := range m.batches {
		sent = append(sent, w.batch(number)...)
	}

	type state struct {
		order     matching.Order
		filled    *big.Int
		remaining decimal.Decimal
	}
	orders := make(map[uint64]*state, len(sent)) // 以訂單 ID 為鍵
	accepted := make(map[uint64]bool, len(sent)) // 以 ClientRef 為鍵
	buys := make(map[uint64]matching.Event)      // 以成交編號為鍵
	sells := make(map[uint64]matching.Event)
	buyTotal, sellTotal, tradeTotal := new(big.Int), new(big.Int), new(big.Int)

	for _, side := range []struct {
		side   matching.Side
		events []matching.Event
		trades map[uint64]matching.Event
		total  *big.Int
	}{
		{matching.SideSell, m.seller.events, sells, sellTotal},
		{matching.SideBuy, m.buyer.events, buys, buyTotal},
	} {
		for _, e := range side.events {
			switch e.Kind {
			case matching.Accepted:
				if e.ClientRef >= uint64(len(sent)) || sent[e.ClientRef].Side != side.side {
					t.Fatalf("%s 受理了不屬於此方向的訂單 %d", m.symbol, e.ClientRef)
				}
				if accepted[e.ClientRef] || orderIDs[e.OrderID] {
					t.Fatalf("%s 訂單 %d（ID %d）重複受理", m.symbol, e.ClientRef, e.OrderID)
				}
				accepted[e.ClientRef], orderIDs[e.OrderID] = true, true
				order := sent[e.ClientRef]
				orders[e.OrderID] = &state{order: order, filled: new(big.Int), remaining: order.Quantity}
				side.total.Add(side.total, units(t, order.Quantity))
			case matching.Trade:
				o := orders[e.OrderID]
				if o == nil || o.order.Side != side.side {
					t.Fatalf("%s 成交 %d 指向未受理的訂單 %d", m.symbol, e.TradeID, e.OrderID)
				}
				if _, ok := side.trades[e.TradeID]; ok {
					t.Fatalf("%s 成交 %d 在同一方向重複", m.symbol, e.TradeID)
				}
				side.trades[e.TradeID] = e
				o.filled.Add(o.filled, units(t, e.Quantity))
				o.remaining = e.Remaining
			default:
				t.Fatalf("%s 未知的事件種類 %d", m.symbol, e.Kind)
			}
		}
	}

	if len(accepted) != len(sent) {
		t.Fatalf("%s 受理 %d 張，送出 %d 張", m.symbol, len(accepted), len(sent))
	}
	for id, o := range orders {
		if !o.remaining.IsZero() || o.filled.Cmp(units(t, o.order.Quantity)) != 0 {
			t.Fatalf("%s 訂單 %d 未完全成交：剩餘 %s", m.symbol, id, o.remaining)
		}
	}

	pairs := len(sent) / 2
	if len(buys) != pairs || len(sells) != pairs {
		t.Fatalf("%s 買方 %d 筆、賣方 %d 筆成交，預期各 %d", m.symbol, len(buys), len(sells), pairs)
	}
	lastMaker := make(map[decimal.Decimal]uint64, priceCount) // 各價位最後成交的掛單 ID
	for tradeID := uint64(1); tradeID <= uint64(pairs); tradeID++ {
		buy, okBuy := buys[tradeID]
		sell, okSell := sells[tradeID]
		if !okBuy || !okSell {
			t.Fatalf("%s 成交 %d 缺少一方", m.symbol, tradeID)
		}
		if buy.Price != sell.Price || buy.Quantity != sell.Quantity {
			t.Fatalf("%s 成交 %d 雙方不一致：%v / %v", m.symbol, tradeID, buy, sell)
		}
		// 賣單是掛單方，成交價即其限價。
		if sell.Price != orders[sell.OrderID].order.Price {
			t.Fatalf("%s 成交 %d 的價格 %s 不是掛單價", m.symbol, tradeID, sell.Price)
		}
		if sell.OrderID <= lastMaker[sell.Price] {
			t.Fatalf("%s 價位 %s 未依受理順序成交：%d 晚於 %d",
				m.symbol, sell.Price, sell.OrderID, lastMaker[sell.Price])
		}
		lastMaker[sell.Price] = sell.OrderID
		tradeTotal.Add(tradeTotal, units(t, sell.Quantity))
	}
	if buyTotal.Cmp(tradeTotal) != 0 || sellTotal.Cmp(tradeTotal) != 0 {
		t.Fatalf("%s 數量合計不相等：買 %s、賣 %s、成交 %s", m.symbol, buyTotal, sellTotal, tradeTotal)
	}
}
