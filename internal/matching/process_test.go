package matching

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"
)

// process 呼叫 Process，預期成功並回傳已處理的張數。
func process(t *testing.T, e *Engine, sink Sink, maxEvents int, orders ...Order) int {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), engineWait)
	defer cancel()
	n, err := e.Process(ctx, "BTC-USDT", sink, orders, maxEvents)
	if err != nil {
		t.Fatalf("Process: %v", err)
	}
	return n
}

// sells 回傳 n 張價格 100、數量 1 的賣單。
func sells(t *testing.T, n int) []Order {
	t.Helper()
	var orders []Order
	for i := range n {
		orders = append(orders, limit(t, uint64(i+1), SideSell, "100", "1"))
	}
	return orders
}

// buys 回傳 n 張價格 100、數量 1 的買單。
func buys(t *testing.T, n int) []Order {
	t.Helper()
	var orders []Order
	for i := range n {
		orders = append(orders, limit(t, uint64(i+101), SideBuy, "100", "1"))
	}
	return orders
}

func TestProcess(t *testing.T) {
	t.Run("AC001 達到事件上限後停止，分段與一次處理結果相同", func(t *testing.T) {
		run := func(maxEvents int) (maker, taker []Event, counts []int) {
			e := newTestEngine(t)
			m, k := newRecorder(), newRecorder()
			submit(t, e, "BTC-USDT", m, sells(t, 10)...)
			m.wait(t, 10)
			for rest := buys(t, 10); len(rest) > 0; {
				n := process(t, e, k, maxEvents, rest...)
				if n <= 0 || n > len(rest) {
					t.Fatalf("處理張數無效: %d（剩餘 %d）", n, len(rest))
				}
				counts = append(counts, n)
				rest = rest[n:]
			}
			return m.events(), k.events(), counts
		}

		wantMaker, wantTaker, counts := run(1000)
		if !slices.Equal(counts, []int{10}) {
			t.Fatalf("未達上限應一次處理完: %v", counts)
		}
		// 每張買單對送單方產生受理與成交 2 筆事件。
		for maxEvents, want := range map[int][]int{
			4: {2, 2, 2, 2, 2}, // 剛好達到上限即停止
			5: {3, 3, 3, 1},    // 超出量只來自最後一張
			0: {1, 1, 1, 1, 1, 1, 1, 1, 1, 1},
		} {
			maker, taker, counts := run(maxEvents)
			if !slices.Equal(counts, want) {
				t.Errorf("上限 %d 各次張數 got %v want %v", maxEvents, counts, want)
			}
			if !slices.Equal(maker, wantMaker) || !slices.Equal(taker, wantTaker) {
				t.Errorf("上限 %d 的事件與一次處理不同", maxEvents)
			}
		}
	})

	t.Run("單一訂單的事件超過上限仍完整處理", func(t *testing.T) {
		e := newTestEngine(t)
		maker, taker := newRecorder(), newRecorder()
		process(t, e, maker, 100, sells(t, 5)...)
		n := process(t, e, taker, 2,
			limit(t, 101, SideBuy, "100", "5"),
			limit(t, 102, SideBuy, "1", "1"))
		if got := len(taker.events()); n != 1 || got != 6 {
			t.Fatalf("got 張數 %d、事件 %d，want 1、6", n, got)
		}
	})

	t.Run("只計算送單方的事件，返回時各 sink 都已收到", func(t *testing.T) {
		e := newTestEngine(t)
		maker, taker := newRecorder(), newRecorder()
		process(t, e, maker, 100, sells(t, 4)...)
		if got := len(maker.events()); got != 4 {
			t.Fatalf("返回時 maker 事件 got %d want 4", got)
		}
		// 送單方 8 筆、掛單方另有 4 筆。
		n := process(t, e, taker, 8, buys(t, 4)...)
		if n != 4 {
			t.Fatalf("處理張數 got %d want 4", n)
		}
		if got := len(taker.events()); got != 8 {
			t.Fatalf("返回時 taker 事件 got %d want 8", got)
		}
		if got := len(maker.events()); got != 8 {
			t.Fatalf("返回時 maker 事件 got %d want 8", got)
		}
	})

	t.Run("撤單依序處理並計入事件數", func(t *testing.T) {
		e := newTestEngine(t)
		r := newRecorder()
		process(t, e, r, 100, sells(t, 2)...)
		placed := r.events()
		cancels := []Order{
			{ClientRef: 11, Type: TypeCancel, Target: placed[0].OrderID},
			{ClientRef: 12, Type: TypeCancel, Target: placed[0].OrderID},
			{ClientRef: 13, Type: TypeCancel, Target: placed[1].OrderID},
		}
		if n := process(t, e, r, 2, cancels...); n != 2 {
			t.Fatalf("處理張數 got %d want 2", n)
		}
		got := r.events()[2:]
		if len(got) != 2 || got[0].Kind != Canceled || got[0].ClientRef != 11 ||
			got[1].Kind != CancelRejected || got[1].ClientRef != 12 {
			t.Fatalf("撤單回報不符: %v", got)
		}
	})

	t.Run("未知交易對、ctx 取消、引擎關閉都回錯", func(t *testing.T) {
		e := newTestEngine(t)
		r := newRecorder()
		ctx := context.Background()
		if _, err := e.Process(ctx, "DOGE-USDT", r, buys(t, 1), 10); err == nil {
			t.Error("未知交易對應回錯")
		}
		canceled, cancel := context.WithCancel(ctx)
		cancel()
		// 佇列有空位時也必須回錯。
		for range 100 {
			if _, err := e.Process(canceled, "BTC-USDT", r, buys(t, 1), 10); !errors.Is(err, context.Canceled) {
				t.Fatalf("ctx 已取消 got %v", err)
			}
		}
		e.Close()
		within(t, "關閉後的 Process", func() {
			for range 100 {
				if _, err := e.Process(ctx, "BTC-USDT", r, buys(t, 1), 10); err == nil {
					t.Error("引擎關閉後 Process 應回錯")
					return
				}
			}
		})
	})

	t.Run("放棄等待後引擎仍能處理後續訂單", func(t *testing.T) {
		e := newTestEngine(t)
		g := &gate{entered: make(chan struct{}, 1), release: make(chan struct{})}
		release := sync.OnceFunc(func() { close(g.release) })
		t.Cleanup(release) // 比 e.Close 先執行

		order := buys(t, 1)
		within(t, "取消等待中的 Process", func() {
			ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
			defer cancel()
			if _, err := e.Process(ctx, "BTC-USDT", g, order, 10); !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("Process got %v want DeadlineExceeded", err)
			}
		})
		release()

		r := newRecorder()
		if n := process(t, e, r, 10, buys(t, 1)...); n != 1 {
			t.Fatalf("處理張數 got %d want 1", n)
		}
	})

	t.Run("等待中引擎關閉即返回", func(t *testing.T) {
		e := newTestEngine(t)
		g := &gate{entered: make(chan struct{}, 1), release: make(chan struct{})}
		release := sync.OnceFunc(func() { close(g.release) })
		t.Cleanup(release)
		submit(t, e, "BTC-USDT", g, buys(t, 1)...)
		within(t, "等待 Deliver", func() { <-g.entered })

		order := buys(t, 1)
		result := make(chan error, 1)
		go func() {
			_, err := e.Process(context.Background(), "BTC-USDT", g, order, 10)
			result <- err
		}()
		closed := make(chan struct{})
		go func() {
			defer close(closed)
			e.Close()
		}()
		within(t, "關閉時等待中的 Process", func() {
			if err := <-result; err == nil {
				t.Error("引擎關閉後 Process 應回錯")
			}
		})
		release()
		within(t, "Close", func() { <-closed })
	})
}
