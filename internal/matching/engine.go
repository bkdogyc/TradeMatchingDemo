package matching

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"
)

// queueCapacity 是每個交易對可排隊等待撮合的批次數。
const queueCapacity = 1024

// maxRetainedEvents 是每個交易對在批次之間留用的事件容量合計上限。
const maxRetainedEvents = 16384

var (
	errClosed        = errors.New("matching: 引擎已關閉")
	errUnknownSymbol = errors.New("matching: 未知的交易對")
)

// submission 是同一串流對同一交易對送出的一批訂單。
type submission struct {
	sink      Sink
	orders    []Order
	maxEvents int      // done 非 nil 時，sink 的事件數達到此值即停止
	done      chan int // 容量 1，回傳已處理的張數；nil 代表整批處理且不通知
	result    *Result  // 非 nil 時記錄成交筆數與各階段時間，須在送出 done 之前寫入
}

// Result 是 ProcessTimed 處理一批訂單的結果。
type Result struct {
	Processed int // 已處理的張數
	Trades    int // 成交筆數

	Enqueued  time.Time // 排入佇列之前
	Started   time.Time // 撮合 goroutine 取出該批
	Matched   time.Time // 撮合完成
	Delivered time.Time // 事件都已呼叫 Deliver
}

// outbox 依 sink 收集一批訂單的事件，事件暫存空間在批次之間重複使用。
// 只能由單一 goroutine 使用。
type outbox struct {
	index   map[Sink]int // sink 在 pending 中的位置
	pending []sinkEvents // 依首次出現順序排列
	free    [][]Event    // 可再使用的空 slice
}

type sinkEvents struct {
	sink   Sink
	events []Event
}

func (o *outbox) add(sink Sink, event Event) {
	i, ok := o.index[sink]
	if !ok {
		i = len(o.pending)
		o.index[sink] = i
		var events []Event
		if n := len(o.free); n > 0 {
			events, o.free[n-1] = o.free[n-1], nil
			o.free = o.free[:n-1]
		}
		o.pending = append(o.pending, sinkEvents{sink, events})
	}
	o.pending[i].events = append(o.pending[i].events, event)
}

// count 回傳目前為 sink 收集的事件數。
func (o *outbox) count(sink Sink) int {
	if i, ok := o.index[sink]; ok {
		return len(o.pending[i].events)
	}
	return 0
}

// flush 把事件交給各 sink，之後清除所有 sink 參照並收回暫存空間。
func (o *outbox) flush(symbol string) {
	for _, p := range o.pending {
		p.sink.Deliver(symbol, p.events)
	}
	retained := 0
	for _, events := range o.free {
		retained += cap(events)
	}
	// 反向收回，下一批依相同順序取得同樣的 slice。
	for _, p := range slices.Backward(o.pending) {
		if retained+cap(p.events) <= maxRetainedEvents {
			retained += cap(p.events)
			o.free = append(o.free, p.events[:0])
		}
	}
	clear(o.pending)
	o.pending = o.pending[:0]
	clear(o.index)
}

// Engine 管理多個交易對。每個交易對由專屬的 goroutine 擁有其 Book，
// 因此同一交易對依序撮合，不同交易對可平行執行。
type Engine struct {
	queues    map[string]chan submission // 建立後唯讀
	quit      chan struct{}
	closeOnce sync.Once
	workers   sync.WaitGroup
}

// NewEngine 建立引擎並啟動各交易對的 goroutine。使用完須呼叫 Close。
func NewEngine(symbols []string) (*Engine, error) {
	if len(symbols) == 0 {
		return nil, errors.New("matching: 沒有交易對")
	}
	e := &Engine{
		queues: make(map[string]chan submission, len(symbols)),
		quit:   make(chan struct{}),
	}
	for _, symbol := range symbols {
		if symbol == "" {
			return nil, errors.New("matching: 交易對名稱不可為空")
		}
		if _, ok := e.queues[symbol]; ok {
			return nil, fmt.Errorf("matching: 交易對 %q 重複", symbol)
		}
		e.queues[symbol] = make(chan submission, queueCapacity)
	}
	// 清單全部有效後才啟動 goroutine。
	for i, symbol := range symbols {
		queue := e.queues[symbol]
		e.workers.Go(func() { e.run(symbol, uint64(i), uint64(len(symbols)), queue) })
	}
	return e, nil
}

// HasSymbol 回報 symbol 是否為可交易的交易對。
func (e *Engine) HasSymbol(symbol string) bool {
	_, ok := e.queues[symbol]
	return ok
}

// QueueLength 回傳 symbol 佇列中等待撮合的批次數，未知的交易對為 0。
func (e *Engine) QueueLength(symbol string) int {
	return len(e.queues[symbol])
}

// Submit 把一批訂單排入 symbol 的佇列，佇列已滿時等待，直到 ctx 取消或引擎關閉。
// 呼叫後 orders 的所有權交給引擎。結果由 sink 接收；與 Close 同時呼叫時，
// 已排入的訂單可能不會被處理。
func (e *Engine) Submit(ctx context.Context, symbol string, sink Sink, orders []Order) error {
	return e.enqueue(ctx, symbol, submission{sink: sink, orders: orders})
}

// Process 依序撮合 orders，交給 sink 的事件數達到 maxEvents 時停在下一張訂單之前
// （至少處理一張），待該批事件都已呼叫 Deliver 後回傳已處理的張數。
// 呼叫端以 orders[n:] 繼續處理剩餘訂單。ctx 取消或引擎關閉時回錯，
// 已排入佇列的部分仍可能被處理。
func (e *Engine) Process(ctx context.Context, symbol string, sink Sink, orders []Order, maxEvents int) (int, error) {
	return e.process(ctx, symbol, submission{sink: sink, orders: orders, maxEvents: maxEvents})
}

// ProcessTimed 的行為與 Process 相同，另外回傳成交筆數與各階段的時間。
// 回錯時回傳零值 Result。
func (e *Engine) ProcessTimed(ctx context.Context, symbol string, sink Sink, orders []Order, maxEvents int) (Result, error) {
	result := &Result{Enqueued: time.Now()}
	_, err := e.process(ctx, symbol, submission{sink: sink, orders: orders, maxEvents: maxEvents, result: result})
	if err != nil {
		return Result{}, err // 撮合 goroutine 可能仍在寫入 result，不可讀取
	}
	return *result, nil
}

// process 排入 s 並等待撮合 goroutine 回傳已處理的張數。
func (e *Engine) process(ctx context.Context, symbol string, s submission) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	done := make(chan int, 1)
	s.done = done
	if err := e.enqueue(ctx, symbol, s); err != nil {
		return 0, err
	}
	select {
	case n := <-done:
		return n, nil
	case <-ctx.Done():
		return 0, ctx.Err()
	case <-e.quit:
		return 0, errClosed
	}
}

// enqueue 把一批訂單排入 symbol 的佇列。
func (e *Engine) enqueue(ctx context.Context, symbol string, s submission) error {
	queue, ok := e.queues[symbol]
	if !ok {
		return errUnknownSymbol
	}
	// 佇列有空位時 select 會隨機挑選，所以先確認尚未關閉。
	select {
	case <-e.quit:
		return errClosed
	default:
	}
	select {
	case queue <- s:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-e.quit:
		return errClosed
	}
}

// Close 停止所有 goroutine 並等待結束，尚未處理的批次直接丟棄。可重複呼叫。
func (e *Engine) Close() {
	e.closeOnce.Do(func() { close(e.quit) })
	e.workers.Wait()
}

// run 依序撮合一個交易對的批次。index 是該交易對在 count 個交易對中的位置。
func (e *Engine) run(symbol string, index, count uint64, queue <-chan submission) {
	var book Book
	var sequence uint64
	out := outbox{index: make(map[Sink]int)}
	emit := out.add
	for {
		select {
		case <-e.quit:
			return
		case s := <-queue:
			if s.result != nil {
				s.result.Started = time.Now()
			}
			processed, trades := 0, book.trades
			for _, order := range s.orders {
				if s.done != nil && processed > 0 && out.count(s.sink) >= s.maxEvents {
					break
				}
				processed++
				if order.Type == TypeCancel {
					book.Cancel(order.Target, s.sink, order.ClientRef, emit)
					continue
				}
				// 各交易對的 ID 交錯配置，不需跨 goroutine 同步即全服務不重複。
				book.Submit(sequence*count+index+1, s.sink, order, emit)
				sequence++
			}
			if s.result != nil {
				s.result.Processed = processed
				s.result.Trades = int(book.trades - trades)
				s.result.Matched = time.Now()
			}
			out.flush(symbol)
			if s.result != nil {
				s.result.Delivered = time.Now()
			}
			if s.done != nil {
				s.done <- processed // 容量 1 且只寫一次，不會阻塞
			}
		}
	}
}
