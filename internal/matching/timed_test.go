package matching

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"
)

// processTimed 呼叫 ProcessTimed，預期成功且四個時間依序不遞減。
func processTimed(t *testing.T, e *Engine, sink Sink, maxEvents int, orders ...Order) Result {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), engineWait)
	defer cancel()
	before := time.Now()
	r, err := e.ProcessTimed(ctx, "BTC-USDT", sink, orders, maxEvents)
	after := time.Now()
	if err != nil {
		t.Fatalf("ProcessTimed: %v", err)
	}
	times := []time.Time{before, r.Enqueued, r.Started, r.Matched, r.Delivered, after}
	if !slices.IsSortedFunc(times, time.Time.Compare) {
		t.Fatalf("時間未依序: %v", times)
	}
	return r
}

// slowSink 讓 Deliver 至少花費 delay。
type slowSink struct {
	*recorder
	delay time.Duration
}

func (s slowSink) Deliver(symbol string, events []Event) {
	time.Sleep(s.delay)
	s.recorder.Deliver(symbol, events)
}

// F261229890-AC001 核心回傳每批訂單的張數、成交筆數與各階段的時間。
func TestProcessTimed(t *testing.T) {
	t.Run("張數、成交筆數與分段結果正確，事件與 Process 相同", func(t *testing.T) {
		run := func(timed bool) (maker, taker []Event, counts, trades []int) {
			e := newTestEngine(t)
			m, k := newRecorder(), newRecorder()
			process(t, e, m, 100, sells(t, 10)...)
			for rest := buys(t, 10); len(rest) > 0; {
				var n int
				if timed {
					r := processTimed(t, e, k, 8, rest...)
					n = r.Processed
					trades = append(trades, r.Trades)
				} else {
					n = process(t, e, k, 8, rest...)
				}
				if n <= 0 || n > len(rest) {
					t.Fatalf("處理張數無效: %d（剩餘 %d）", n, len(rest))
				}
				counts = append(counts, n)
				rest = rest[n:]
			}
			return m.events(), k.events(), counts, trades
		}

		wantMaker, wantTaker, wantCounts, _ := run(false)
		maker, taker, counts, trades := run(true)
		if !slices.Equal(counts, wantCounts) || !slices.Equal(counts, []int{4, 4, 2}) {
			t.Errorf("各次張數 got %v，Process 為 %v", counts, wantCounts)
		}
		// 成交筆數只計該批，不累計先前批次。
		if !slices.Equal(trades, []int{4, 4, 2}) {
			t.Errorf("各次成交筆數 got %v want [4 4 2]", trades)
		}
		if !slices.Equal(maker, wantMaker) || !slices.Equal(taker, wantTaker) {
			t.Error("事件與 Process 不同")
		}
	})

	t.Run("撤單計入張數，不計成交", func(t *testing.T) {
		e := newTestEngine(t)
		r := newRecorder()
		if got := processTimed(t, e, r, 100, sells(t, 1)...); got.Processed != 1 || got.Trades != 0 {
			t.Fatalf("掛單 got 張數 %d、成交 %d，want 1、0", got.Processed, got.Trades)
		}
		id := r.events()[0].OrderID
		got := processTimed(t, e, r, 100,
			Order{ClientRef: 11, Type: TypeCancel, Target: id},
			Order{ClientRef: 12, Type: TypeCancel, Target: id})
		if got.Processed != 2 || got.Trades != 0 {
			t.Fatalf("撤單 got 張數 %d、成交 %d，want 2、0", got.Processed, got.Trades)
		}
		events := r.events()[1:]
		if len(events) != 2 || events[0].Kind != Canceled || events[1].Kind != CancelRejected {
			t.Fatalf("撤單回報不符: %v", events)
		}
	})

	t.Run("排隊與送達時間各自反映等待", func(t *testing.T) {
		const delay = 50 * time.Millisecond
		e := newTestEngine(t)
		g := &gate{entered: make(chan struct{}, 1), release: make(chan struct{})}
		release := sync.OnceFunc(func() { close(g.release) })
		t.Cleanup(release) // 比 e.Close 先執行
		submit(t, e, "BTC-USDT", g, buys(t, 1)...)
		within(t, "等待 Deliver", func() { <-g.entered })

		sink := slowSink{newRecorder(), delay}
		order := buys(t, 1)
		type outcome struct {
			r   Result
			err error
		}
		done := make(chan outcome, 1)
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), engineWait)
			defer cancel()
			r, err := e.ProcessTimed(ctx, "BTC-USDT", sink, order, 10)
			done <- outcome{r, err}
		}()
		within(t, "等待排入佇列", func() {
			for len(e.queues["BTC-USDT"]) == 0 {
				time.Sleep(time.Millisecond)
			}
		})
		time.Sleep(delay)
		release()

		var got outcome
		within(t, "ProcessTimed", func() { got = <-done })
		if got.err != nil {
			t.Fatalf("ProcessTimed: %v", got.err)
		}
		if d := got.r.Started.Sub(got.r.Enqueued); d < delay {
			t.Errorf("排隊時間 got %v，至少應為 %v", d, delay)
		}
		if d := got.r.Delivered.Sub(got.r.Matched); d < delay {
			t.Errorf("送達時間 got %v，至少應為 %v", d, delay)
		}
	})

	t.Run("ctx 取消、未知交易對、引擎關閉都回傳零值", func(t *testing.T) {
		e := newTestEngine(t)
		g := &gate{entered: make(chan struct{}, 1), release: make(chan struct{})}
		release := sync.OnceFunc(func() { close(g.release) })
		t.Cleanup(release)
		ctx := context.Background()
		zero := func(what string, r Result, err error) {
			t.Helper()
			if err == nil || r != (Result{}) {
				t.Errorf("%s got %+v、%v，want 零值與錯誤", what, r, err)
			}
		}

		r, err := e.ProcessTimed(ctx, "DOGE-USDT", g, buys(t, 1), 10)
		zero("未知交易對", r, err)

		canceled, cancel := context.WithCancel(ctx)
		cancel()
		r, err = e.ProcessTimed(canceled, "BTC-USDT", g, buys(t, 1), 10)
		zero("ctx 已取消", r, err)

		// 撮合 goroutine 停在 Deliver 時放棄等待，之後它仍會寫入結果。
		order := buys(t, 1)
		within(t, "取消等待中的 ProcessTimed", func() {
			short, stop := context.WithTimeout(ctx, 200*time.Millisecond)
			defer stop()
			r, err := e.ProcessTimed(short, "BTC-USDT", g, order, 10)
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("got %v want DeadlineExceeded", err)
			}
			zero("等待中 ctx 取消", r, err)
		})
		release()
		if got := processTimed(t, e, newRecorder(), 10, buys(t, 1)...); got.Processed != 1 {
			t.Errorf("放棄等待後 got 張數 %d want 1", got.Processed)
		}

		e.Close()
		r, err = e.ProcessTimed(ctx, "BTC-USDT", g, buys(t, 1), 10)
		zero("引擎已關閉", r, err)
	})
}
