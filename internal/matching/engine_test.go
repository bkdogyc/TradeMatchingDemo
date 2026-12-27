package matching

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"tradematching/internal/decimal"
)

const engineWait = 10 * time.Second

type batch struct {
	symbol string
	events []Event
}

// recorder 記錄一條串流收到的回報。
type recorder struct {
	mu      sync.Mutex
	batches []batch
	notify  chan struct{}
}

func newRecorder() *recorder { return &recorder{notify: make(chan struct{}, 1)} }

func (r *recorder) Deliver(symbol string, events []Event) {
	r.mu.Lock()
	r.batches = append(r.batches, batch{symbol, slices.Clone(events)})
	r.mu.Unlock()
	select {
	case r.notify <- struct{}{}:
	default:
	}
}

func (r *recorder) snapshot() []batch {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.batches)
}

func (r *recorder) events() []Event {
	var out []Event
	for _, b := range r.snapshot() {
		out = append(out, b.events...)
	}
	return out
}

// wait 等到至少收到 n 筆事件，逾時即失敗。
func (r *recorder) wait(t *testing.T, n int) []Event {
	t.Helper()
	deadline := time.After(engineWait)
	for {
		if got := r.events(); len(got) >= n {
			return got
		}
		select {
		case <-r.notify:
		case <-deadline:
			t.Fatalf("等待 %d 筆事件逾時，只收到 %d 筆", n, len(r.events()))
		}
	}
}

func newTestEngine(t *testing.T) *Engine {
	t.Helper()
	e, err := NewEngine([]string{"BTC-USDT", "ETH-USDT"})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	t.Cleanup(e.Close)
	return e
}

func limit(t *testing.T, ref uint64, side Side, price, quantity string) Order {
	t.Helper()
	return Order{ClientRef: ref, Side: side, Price: dec(t, price), Quantity: dec(t, quantity)}
}

func submit(t *testing.T, e *Engine, symbol string, sink Sink, orders ...Order) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), engineWait)
	defer cancel()
	if err := e.Submit(ctx, symbol, sink, orders); err != nil {
		t.Fatalf("Submit(%s): %v", symbol, err)
	}
}

// within 執行 f，逾時即失敗。
func within(t *testing.T, what string, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		f()
	}()
	select {
	case <-done:
	case <-time.After(engineWait):
		t.Fatalf("%s 逾時", what)
	}
}

// gate 讓引擎停在 Deliver，用來填滿佇列。正式的 Sink 不得阻塞。
type gate struct {
	entered chan struct{}
	release chan struct{}
}

func (g *gate) Deliver(string, []Event) {
	select {
	case g.entered <- struct{}{}:
	default:
	}
	<-g.release
}

func TestEngine(t *testing.T) {
	t.Run("AC008 不同交易對互不影響", func(t *testing.T) {
		e := newTestEngine(t)
		maker, taker := newRecorder(), newRecorder()
		submit(t, e, "BTC-USDT", maker, limit(t, 1, SideSell, "100", "5"))
		maker.wait(t, 1)

		submit(t, e, "ETH-USDT", taker, limit(t, 2, SideBuy, "100", "5"))
		// 同一交易對的第二張不成交單作為同步點。
		submit(t, e, "ETH-USDT", taker, limit(t, 3, SideBuy, "1", "1"))
		got := taker.wait(t, 2)
		if len(got) != 2 || got[0].Kind != Accepted || got[1].Kind != Accepted {
			t.Fatalf("ETH-USDT 不應成交: %v", got)
		}

		// BTC-USDT 的掛單仍完整保留，成交編號由 1 起算。
		submit(t, e, "BTC-USDT", taker, limit(t, 4, SideBuy, "100", "5"))
		got = taker.wait(t, 4)
		if fill := got[3]; fill.Kind != Trade || fill.TradeID != 1 || fill.Quantity != dec(t, "5") {
			t.Fatalf("BTC-USDT 應成交 5: %v", fill)
		}
		if got := maker.wait(t, 2); got[1].Kind != Trade || got[1].OrderID != got[0].OrderID {
			t.Fatalf("掛單方回報不符: %v", got)
		}
	})

	t.Run("事件依序送到各自的 sink", func(t *testing.T) {
		e := newTestEngine(t)
		maker, taker := newRecorder(), newRecorder()
		submit(t, e, "BTC-USDT", maker,
			limit(t, 1, SideSell, "100", "1"),
			limit(t, 2, SideSell, "101", "1"))
		m := maker.wait(t, 2)
		submit(t, e, "BTC-USDT", taker,
			limit(t, 3, SideBuy, "101", "2"),
			limit(t, 4, SideBuy, "1", "1"))
		got := taker.wait(t, 4)
		m = maker.wait(t, 4)

		first, second := m[0].OrderID, m[1].OrderID
		buy, rest := got[0].OrderID, got[3].OrderID
		one, zero := dec(t, "1"), decimal.Decimal{}
		p100, p101 := dec(t, "100"), dec(t, "101")
		wantTaker := []Event{
			{Kind: Accepted, ClientRef: 3, OrderID: buy},
			{Kind: Trade, OrderID: buy, TradeID: 1, Price: p100, Quantity: one, Remaining: one},
			{Kind: Trade, OrderID: buy, TradeID: 2, Price: p101, Quantity: one, Remaining: zero},
			{Kind: Accepted, ClientRef: 4, OrderID: rest},
		}
		wantMaker := []Event{
			{Kind: Accepted, ClientRef: 1, OrderID: first},
			{Kind: Accepted, ClientRef: 2, OrderID: second},
			{Kind: Trade, OrderID: first, TradeID: 1, Price: p100, Quantity: one, Remaining: zero},
			{Kind: Trade, OrderID: second, TradeID: 2, Price: p101, Quantity: one, Remaining: zero},
		}
		if !slices.Equal(got, wantTaker) {
			t.Fatalf("taker 事件不符\n got: %v\nwant: %v", got, wantTaker)
		}
		if !slices.Equal(m, wantMaker) {
			t.Fatalf("maker 事件不符\n got: %v\nwant: %v", m, wantMaker)
		}
		// 每批每個 sink 只呼叫一次 Deliver。
		for name, r := range map[string]*recorder{"maker": maker, "taker": taker} {
			batches := r.snapshot()
			want := map[string]int{"maker": 2, "taker": 1}[name]
			if len(batches) != want {
				t.Fatalf("%s Deliver 次數 got %d want %d", name, len(batches), want)
			}
			for _, b := range batches {
				if b.symbol != "BTC-USDT" {
					t.Fatalf("%s 交易對 got %q", name, b.symbol)
				}
			}
		}
		seen := map[uint64]bool{first: true, second: true, buy: true, rest: true}
		if len(seen) != 4 || seen[0] {
			t.Fatalf("訂單 ID 重複或為 0: %v", seen)
		}
	})

	t.Run("AC011 併發下單結果一致", func(t *testing.T) {
		const streams, perStream, batchSize = 8, 1250, 7
		e := newTestEngine(t)

		orders := make([][]Order, streams)
		quantities := make(map[uint64]int) // ClientRef -> 委託數量
		sides := make(map[uint64]Side)
		for s := range streams {
			for i := range perStream {
				ref := uint64(s*perStream + i + 1)
				side := SideBuy
				if (s+i)%2 == 1 {
					side = SideSell
				}
				quantity := []string{"1", "2", "3"}[i%3]
				price := []string{"99", "100", "101"}[(s+i/2)%3]
				orders[s] = append(orders[s], limit(t, ref, side, price, quantity))
				quantities[ref], sides[ref] = i%3+1, side
			}
		}

		sinks := make([]*recorder, streams)
		var wg sync.WaitGroup
		ctx, cancel := context.WithTimeout(context.Background(), engineWait)
		defer cancel()
		for s := range streams {
			sinks[s] = newRecorder()
			wg.Add(1)
			go func() {
				defer wg.Done()
				for chunk := range slices.Chunk(orders[s], batchSize) {
					if err := e.Submit(ctx, "BTC-USDT", sinks[s], chunk); err != nil {
						t.Errorf("Submit: %v", err)
						return
					}
				}
			}()
		}
		within(t, "併發送單", wg.Wait)

		// 佇列為 FIFO：最後一張單受理時，先前的批次都已處理完。
		flush := newRecorder()
		submit(t, e, "BTC-USDT", flush, limit(t, 0, SideBuy, "1", "1"))
		flush.wait(t, 1)

		type placed struct {
			sink   int
			ref    uint64
			filled int
		}
		accepted := make(map[uint64]*placed) // OrderID
		refs := make(map[uint64]bool)
		trades := make(map[uint64][]Event)
		units := map[decimal.Decimal]int{dec(t, "1"): 1, dec(t, "2"): 2, dec(t, "3"): 3}
		for s, r := range sinks {
			for _, event := range r.events() {
				switch event.Kind {
				case Accepted:
					if accepted[event.OrderID] != nil || refs[event.ClientRef] {
						t.Fatalf("重複受理: %v", event)
					}
					accepted[event.OrderID] = &placed{sink: s, ref: event.ClientRef}
					refs[event.ClientRef] = true
				case Trade:
					order := accepted[event.OrderID]
					if order == nil || order.sink != s {
						t.Fatalf("成交早於受理或送錯 sink: %v", event)
					}
					n, ok := units[event.Quantity]
					if !ok {
						t.Fatalf("成交數量無效: %v", event)
					}
					order.filled += n
					if order.filled > quantities[order.ref] {
						t.Fatalf("訂單 %d 超量成交", event.OrderID)
					}
					trades[event.TradeID] = append(trades[event.TradeID], event)
				default:
					t.Fatalf("未知事件: %v", event)
				}
			}
		}
		if len(accepted) != streams*perStream || len(refs) != streams*perStream {
			t.Fatalf("受理數 got %d want %d", len(accepted), streams*perStream)
		}
		if len(trades) == 0 {
			t.Fatal("沒有任何成交")
		}
		for id, pair := range trades {
			if len(pair) != 2 {
				t.Fatalf("成交 %d 有 %d 方", id, len(pair))
			}
			a, b := pair[0], pair[1]
			if sides[accepted[a.OrderID].ref] == sides[accepted[b.OrderID].ref] {
				t.Fatalf("成交 %d 兩方同向", id)
			}
			if a.Price != b.Price || a.Quantity != b.Quantity {
				t.Fatalf("成交 %d 價量不一致: %v %v", id, a, b)
			}
		}
	})

	t.Run("HasSymbol 與未知交易對", func(t *testing.T) {
		e := newTestEngine(t)
		if !e.HasSymbol("BTC-USDT") || !e.HasSymbol("ETH-USDT") || e.HasSymbol("DOGE-USDT") {
			t.Fatal("HasSymbol 結果不符")
		}
		err := e.Submit(context.Background(), "DOGE-USDT", newRecorder(), []Order{limit(t, 1, SideBuy, "1", "1")})
		if err == nil {
			t.Fatal("未知交易對應回錯")
		}
	})

	t.Run("佇列已滿時 Submit 隨 ctx 取消或引擎關閉返回", func(t *testing.T) {
		e := newTestEngine(t)
		g := &gate{entered: make(chan struct{}, 1), release: make(chan struct{})}
		release := sync.OnceFunc(func() { close(g.release) })
		t.Cleanup(release) // 比 e.Close 先執行
		order := []Order{limit(t, 1, SideBuy, "1", "1")}
		submit(t, e, "BTC-USDT", g, slices.Clone(order)...)
		within(t, "等待 Deliver", func() { <-g.entered })

		// 填到佇列滿為止，之後的 Submit 只能隨 ctx 返回。
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		within(t, "填滿佇列", func() {
			for range 1 << 20 {
				if err := e.Submit(ctx, "BTC-USDT", g, slices.Clone(order)); err != nil {
					if err != context.DeadlineExceeded {
						t.Errorf("Submit got %v want DeadlineExceeded", err)
					}
					return
				}
			}
			t.Error("佇列沒有容量上限")
		})

		blocked := make(chan error, 1)
		go func() { blocked <- e.Submit(context.Background(), "BTC-USDT", g, slices.Clone(order)) }()
		closed := make(chan struct{})
		go func() {
			defer close(closed)
			e.Close()
		}()
		within(t, "關閉時等待中的 Submit", func() {
			if err := <-blocked; err == nil {
				t.Error("引擎關閉後 Submit 應回錯")
			}
		})
		release()
		within(t, "Close", func() { <-closed })
	})

	t.Run("關閉後 Submit 回錯", func(t *testing.T) {
		e := newTestEngine(t)
		e.Close()
		e.Close() // 可重複呼叫
		within(t, "關閉後的 Submit", func() {
			// 佇列有空位時也必須回錯。
			for range 100 {
				if err := e.Submit(context.Background(), "BTC-USDT", newRecorder(), []Order{limit(t, 1, SideBuy, "1", "1")}); err == nil {
					t.Error("引擎關閉後 Submit 應回錯")
					return
				}
			}
		})
	})

	t.Run("NewEngine 拒絕無效清單", func(t *testing.T) {
		for _, symbols := range [][]string{nil, {}, {""}, {"BTC-USDT", ""}, {"BTC-USDT", "BTC-USDT"}} {
			if e, err := NewEngine(symbols); err == nil {
				e.Close()
				t.Errorf("NewEngine(%q) 應回錯", symbols)
			}
		}
	})
}
