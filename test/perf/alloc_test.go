package perf_test

import (
	"context"
	"runtime"
	"testing"
	"time"
	"weak"

	"tradematching/internal/matching"
)

const (
	allocWarmupBatches   = 50 // 每個交易對
	allocMeasuredBatches = 98 // 每個交易對，合計 200,704 筆成交
	maxMallocsPerTrade   = 0.05
	maxBytesPerTrade     = 64

	releaseOrders = 1_000_000
	releaseLevels = 1000
	releaseChunk  = 1000

	allEvents = 1 << 30
)

// TestAllocation 驗證 F261228221-AC001：穩定撮合時幾乎不配置記憶體。
func TestAllocation(t *testing.T) {
	w := newWorkload()
	engine, markets := startMarkets(t, w, false)

	// 訂單全部事先建立，量測期間只有撮合核心在配置記憶體。
	batches := make([][][]matching.Order, len(markets))
	for i := range batches {
		for number := range allocWarmupBatches + allocMeasuredBatches {
			batches[i] = append(batches[i], w.batch(number))
		}
	}
	run := func(from, to int) {
		t.Helper()
		for number := from; number < to; number++ {
			for i, m := range markets {
				orders := batches[i][number]
				if err := engine.Submit(context.Background(), m.symbol, m.seller, orders[:batchPairs:batchPairs]); err != nil {
					t.Fatalf("Submit %s: %v", m.symbol, err)
				}
				if err := engine.Submit(context.Background(), m.symbol, m.buyer, orders[batchPairs:]); err != nil {
					t.Fatalf("Submit %s: %v", m.symbol, err)
				}
			}
		}
		pairs := uint64(to) * batchPairs
		deadline := time.Now().Add(drainTimeout)
		for _, m := range markets {
			for m.seller.trades.Load() < pairs || m.buyer.trades.Load() < pairs {
				if time.Now().After(deadline) {
					t.Fatalf("%s 逾時未處理完", m.symbol)
				}
				time.Sleep(time.Millisecond)
			}
		}
	}
	trades := func() (total uint64) {
		for _, m := range markets {
			total += m.buyer.trades.Load()
		}
		return total
	}

	run(0, allocWarmupBatches)
	runtime.GC()
	var before, after runtime.MemStats
	tradesBefore := trades()
	runtime.ReadMemStats(&before)
	run(allocWarmupBatches, allocWarmupBatches+allocMeasuredBatches)
	runtime.ReadMemStats(&after)
	count := trades() - tradesBefore

	for _, m := range markets {
		m.batches = allocWarmupBatches + allocMeasuredBatches
	}
	drain(t, markets)

	if want := uint64(allocMeasuredBatches * batchPairs * symbolCount); count != want || count < 100_000 {
		t.Fatalf("量測期間成交 %d 筆，want %d", count, want)
	}
	mallocs := float64(after.Mallocs-before.Mallocs) / float64(count)
	bytes := float64(after.TotalAlloc-before.TotalAlloc) / float64(count)
	t.Logf("成交 %d 筆，每筆配置 %.4f 次、%.1f 位元組", count, mallocs, bytes)
	if mallocs > maxMallocsPerTrade {
		t.Errorf("每筆成交配置 %.4f 次，超過 %v", mallocs, maxMallocsPerTrade)
	}
	if bytes > maxBytesPerTrade {
		t.Errorf("每筆成交配置 %.1f 位元組，超過 %d", bytes, maxBytesPerTrade)
	}
}

// tally 只統計事件，不保存訂單清單。
type tally struct {
	accepted, canceled, trades int
	firstID, lastID            uint64
	gap                        bool // 受理的訂單 ID 不連續
}

func (s *tally) Deliver(_ string, events []matching.Event) {
	for i := range events {
		switch events[i].Kind {
		case matching.Accepted:
			if s.accepted == 0 {
				s.firstID = events[i].OrderID
			} else if events[i].OrderID != s.lastID+1 {
				s.gap = true
			}
			s.lastID = events[i].OrderID
			s.accepted++
		case matching.Canceled:
			s.canceled++
		case matching.Trade:
			s.trades++
		}
	}
}

func newEngine(t *testing.T) *matching.Engine {
	t.Helper()
	engine, err := matching.NewEngine([]string{"BTC-USDT"})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	t.Cleanup(engine.Close)
	return engine
}

// process 送出訂單，返回時回報都已送達。
func process(t *testing.T, engine *matching.Engine, sink matching.Sink, orders []matching.Order) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), drainTimeout)
	defer cancel()
	for len(orders) > 0 {
		n, err := engine.Process(ctx, "BTC-USDT", sink, orders, allEvents)
		if err != nil {
			t.Fatalf("Process: %v", err)
		}
		orders = orders[n:]
	}
}

func heapAlloc() uint64 {
	runtime.GC()
	var stats runtime.MemStats
	runtime.ReadMemStats(&stats)
	return stats.HeapAlloc
}

// TestReleaseAfterCancel 驗證 F261228221-AC005：大量掛單撤銷後釋放記憶體。
func TestReleaseAfterCancel(t *testing.T) {
	engine := newEngine(t)
	sink := &tally{}
	start := heapAlloc()

	for placed := 0; placed < releaseOrders; placed += releaseChunk {
		orders := make([]matching.Order, releaseChunk)
		for i := range orders {
			price := int64((placed+i)%releaseLevels + 1)
			orders[i] = matching.Order{Side: matching.SideBuy, Price: price, Quantity: 1}
		}
		process(t, engine, sink, orders)
	}
	if sink.accepted != releaseOrders || sink.gap {
		t.Fatalf("受理 %d 筆（ID 不連續：%t），want %d", sink.accepted, sink.gap, releaseOrders)
	}
	held := heapAlloc()

	for canceled := 0; canceled < releaseOrders; canceled += releaseChunk {
		orders := make([]matching.Order, releaseChunk)
		for i := range orders {
			orders[i] = matching.Order{Type: matching.TypeCancel, Target: sink.firstID + uint64(canceled+i)}
		}
		process(t, engine, sink, orders)
	}
	if sink.canceled != releaseOrders {
		t.Fatalf("撤銷 %d 筆，want %d", sink.canceled, releaseOrders)
	}
	released := heapAlloc()

	heldBytes, leftBytes := int64(held)-int64(start), int64(released)-int64(start)
	t.Logf("掛單時新增 %d 位元組，撤銷後仍有 %d 位元組", heldBytes, leftBytes)
	if leftBytes > heldBytes/2 {
		t.Errorf("撤銷後仍占用 %d 位元組，超過掛單時 %d 的一半", leftBytes, heldBytes)
	}
}

// endedStream 掛出訂單並讓它們經由成交與撤銷全部離開委託簿，回傳指向它的弱參照。
//
//go:noinline
func endedStream(t *testing.T, engine *matching.Engine) weak.Pointer[tally] {
	t.Helper()
	ended, taker := &tally{}, &tally{}
	const count = 20
	sells := make([]matching.Order, count)
	for i := range sells {
		sells[i] = matching.Order{Side: matching.SideSell, Price: int64(100 + i%4), Quantity: 1}
	}
	process(t, engine, ended, sells)

	buys := make([]matching.Order, count/2)
	for i := range buys {
		buys[i] = matching.Order{Side: matching.SideBuy, Price: 103, Quantity: 1}
	}
	// 送單方是 taker，ended 在同一批中是第二個收到回報的 sink。
	process(t, engine, taker, buys)

	var cancels []matching.Order
	// 只有一個交易對，訂單 ID 連續。價位 100、101 已成交，撤銷 102、103。
	for i := range count {
		if i%4 >= 2 {
			cancels = append(cancels, matching.Order{Type: matching.TypeCancel, Target: ended.firstID + uint64(i)})
		}
	}
	process(t, engine, ended, cancels)
	if ended.gap || ended.trades != count/2 || ended.canceled != count/2 {
		t.Fatalf("成交 %d、撤銷 %d 筆，want 各 %d", ended.trades, ended.canceled, count/2)
	}
	// 再成交一次，讓 ended 以掛單方的身分出現在最後一批。
	process(t, engine, ended, []matching.Order{{Side: matching.SideSell, Price: 100, Quantity: 1}})
	process(t, engine, taker, []matching.Order{{Side: matching.SideBuy, Price: 100, Quantity: 1}})
	return weak.Make(ended)
}

// TestReleaseSink 驗證 F261228221-AC006：已結束的串流不會留在記憶體中。
func TestReleaseSink(t *testing.T) {
	engine := newEngine(t)
	ref := endedStream(t, engine)

	process(t, engine, &tally{}, []matching.Order{{Side: matching.SideBuy, Price: 1, Quantity: 1}})
	runtime.GC()
	if ref.Value() != nil {
		t.Error("已結束串流的 sink 仍被撮合核心持有")
	}
}
