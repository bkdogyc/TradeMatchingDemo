package server

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"time"

	matchingv1 "tradematching/api/matching/v1"
	"tradematching/internal/matching"
	"tradematching/internal/telemetry"
)

// defaultSlowRequest 是慢請求的預設門檻。
const defaultSlowRequest = 100 * time.Millisecond

// slowLogInterval 是同一條串流兩行慢請求記錄的最短間隔。
const slowLogInterval = time.Second

// observeNow 是所有觀測用時間的來源，讓測試能確認關閉觀測時沒有量測。
var observeNow = time.Now

// ObserveConfig 是觀測的設定。
type ObserveConfig struct {
	// SlowRequest 是慢請求的門檻。0 代表預設值。
	SlowRequest time.Duration
	// Metrics 記錄每則請求與串流的指標。nil 代表不記錄。
	Metrics *telemetry.Metrics
}

// phase 是一則請求的處理階段。
type phase int

const (
	phaseValidate phase = iota
	phaseBackpressure
	phaseQueue
	phaseMatch
	phaseDeliver
	phaseSend
	phaseCount
)

var phaseNames = [phaseCount]string{"validate", "backpressure", "queue", "match", "deliver", "send"}

// rejectReasons 是各拒絕原因在指標中的名稱：列舉名稱去掉前綴並轉小寫。
var rejectReasons = func() map[matchingv1.RejectReason]string {
	names := make(map[matchingv1.RejectReason]string, len(matchingv1.RejectReason_name))
	for value, name := range matchingv1.RejectReason_name {
		names[matchingv1.RejectReason(value)] = strings.ToLower(strings.TrimPrefix(name, "REJECT_REASON_"))
	}
	return names
}()

// symbolStats 是一則請求在一個交易對上累計的指標。
type symbolStats struct {
	symbol string
	// 三種指令數只計核心已處理的張數。
	limits, markets, cancels int
	trades                   int
	queue, match, deliver    time.Duration
}

// request 是一則請求的觀測狀態。完成或中斷前由 session.mu 保護，之後只由寫記錄的一方讀取。
type request struct {
	started  time.Time
	commands int
	rejected int
	trades   int
	symbols  []string
	phases   [phaseCount]time.Duration

	// stats 與 rejections 只在記錄指標時累計。
	stats      []symbolStats
	rejections map[matchingv1.RejectReason]int
	// isValidated 表示格式檢查與分組已完成。
	isValidated bool

	// waiting 是正在進行的額度等待起點，零值代表沒有等待。
	waiting time.Time
	// handled 是全部交給核心處理完的時間，零值代表尚未處理完。
	handled time.Time
	// target 是處理完時已排入的回報數，送出數達到此值即完成。
	target uint64

	total      time.Duration
	incomplete bool
	// slow 表示要寫慢請求記錄，suppressed 是先前略過的筆數。
	slow       bool
	suppressed int
}

// observer 是一條串流的觀測狀態。slow、logger 與 metrics 建立後唯讀，
// 其餘欄位除 writing 外由 session.mu 保護。
type observer struct {
	slow   time.Duration
	logger *slog.Logger
	// metrics 為 nil 代表不記錄指標。
	metrics *telemetry.Metrics

	// writing 是已取出、記錄與指標尚未寫完的批次數。Add 只在持有 session.mu 時呼叫。
	writing sync.WaitGroup

	// queued 與 sent 是累計已排入與已送出的回報數。
	queued, sent uint64

	// current 是接收端處理中的請求，unsent 依序是處理完但回報尚未送完的請求。
	current *request
	unsent  []*request

	// warned 是上一行慢請求記錄的時間，suppressed 是之後略過的筆數。
	warned     time.Time
	suppressed int
}

// finish 結算 r 的總時間，並決定是否寫慢請求記錄。呼叫時須持有 session.mu。
func (o *observer) finish(r *request, now time.Time) {
	if !r.handled.IsZero() {
		r.phases[phaseSend] = now.Sub(r.handled)
	}
	r.total = now.Sub(r.started)
	if r.total < o.slow {
		return
	}
	if now.Sub(o.warned) < slowLogInterval {
		o.suppressed++
		return
	}
	r.slow, r.suppressed = true, o.suppressed
	o.warned, o.suppressed = now, 0
}

// advance 累計剛送出的 n 筆回報，取出回報已送完的請求。呼叫時須持有 session.mu，
// 取出的請求須交給 write。
func (o *observer) advance(n int) []*request {
	o.sent += uint64(n)
	count := 0
	for count < len(o.unsent) && o.unsent[count].target <= o.sent {
		count++
	}
	if count == 0 {
		return nil
	}
	o.writing.Add(1)
	completed := o.unsent[:count]
	o.unsent = o.unsent[count:]
	now := observeNow()
	for _, r := range completed {
		o.finish(r, now)
	}
	return completed
}

// interrupt 取出所有尚未完成的請求並標示未完成。呼叫時須持有 session.mu，
// 取出的請求須交給 write。
func (o *observer) interrupt() []*request {
	requests := o.unsent
	if o.current != nil {
		requests = append(requests, o.current)
	}
	o.unsent, o.current = nil, nil
	if len(requests) == 0 {
		return nil
	}
	o.writing.Add(1)
	now := observeNow()
	for _, r := range requests {
		if !r.waiting.IsZero() {
			r.phases[phaseBackpressure] += now.Sub(r.waiting)
		}
		r.incomplete = true
		o.finish(r, now)
	}
	return requests
}

// reject 為處理中的請求累計一個被拒絕的指令。呼叫時須持有 session.mu。
func (o *observer) reject(reason matchingv1.RejectReason) {
	r := o.current
	if r == nil {
		return
	}
	r.rejected++
	if o.metrics == nil {
		return
	}
	if r.rejections == nil {
		r.rejections = make(map[matchingv1.RejectReason]int)
	}
	r.rejections[reason]++
}

// record 記錄一則已結束請求的全部指標。沒有發生的階段不記樣本。
func (o *observer) record(r *request) {
	m := o.metrics
	m.Request(r.total)
	if r.isValidated {
		m.Phase(phaseNames[phaseValidate], r.phases[phaseValidate])
	}
	if r.phases[phaseBackpressure] > 0 {
		m.Phase(phaseNames[phaseBackpressure], r.phases[phaseBackpressure])
	}
	if !r.handled.IsZero() {
		m.Phase(phaseNames[phaseSend], r.phases[phaseSend])
	}
	for _, s := range r.stats {
		m.SymbolPhase(phaseNames[phaseQueue], s.symbol, s.queue)
		m.SymbolPhase(phaseNames[phaseMatch], s.symbol, s.match)
		m.SymbolPhase(phaseNames[phaseDeliver], s.symbol, s.deliver)
		m.Commands("limit", s.symbol, s.limits)
		m.Commands("market", s.symbol, s.markets)
		m.Commands("cancel", s.symbol, s.cancels)
		m.Trades(s.symbol, s.trades)
	}
	for reason, n := range r.rejections {
		m.Rejections(rejectReasons[reason], n)
	}
}

// write 記錄 advance、interrupt 取出或 handled 完成的請求。
// 呼叫時不可持有 session.mu，寫記錄可能阻塞。
func (o *observer) write(requests []*request) {
	if len(requests) == 0 {
		return
	}
	defer o.writing.Done()
	ctx := context.Background()
	for _, r := range requests {
		if o.metrics != nil {
			o.record(r)
		}
		debug := o.logger.Enabled(ctx, slog.LevelDebug)
		if !debug && !r.slow {
			continue
		}
		attrs := r.attrs()
		if debug {
			o.logger.LogAttrs(ctx, slog.LevelDebug, "請求完成", attrs...)
		}
		if r.slow {
			o.logger.LogAttrs(ctx, slog.LevelWarn, "慢請求", append(attrs, slog.Int("suppressed", r.suppressed))...)
		}
	}
}

func (r *request) attrs() []slog.Attr {
	attrs := []slog.Attr{
		slog.Any("symbols", r.symbols),
		slog.Int("commands", r.commands),
		slog.Int("rejected", r.rejected),
		slog.Int("trades", r.trades),
		slog.Duration("total", r.total),
	}
	slowest := phaseValidate
	for p, d := range r.phases {
		attrs = append(attrs, slog.Duration(phaseNames[p], d))
		if d > r.phases[slowest] {
			slowest = phase(p)
		}
	}
	attrs = append(attrs, slog.String("slowest_phase", phaseNames[slowest]))
	if r.incomplete {
		attrs = append(attrs, slog.Bool("incomplete", true))
	}
	return attrs
}

// 以下方法只由接收端的 goroutine 呼叫。串流關閉後 current 為 nil 或不再是 r，更新一律忽略。

// begin 開始觀測一則有 commands 個指令的請求。未開啟觀測時回傳 nil。
func (s *session) begin(commands int) *request {
	if s.observe == nil {
		return nil
	}
	r := &request{started: observeNow(), commands: commands}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.done {
		s.observe.current = r
	}
	return r
}

// validated 記下格式檢查與分組的耗時。期間的額度等待另計。
func (s *session) validated(r *request, symbols []string) {
	now := observeNow()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.observe.current != r {
		return
	}
	r.symbols = symbols
	r.isValidated = true
	r.phases[phaseValidate] = now.Sub(r.started) - r.phases[phaseBackpressure]
}

// processed 累計核心處理一段訂單的結果，orders 是該段中已處理的訂單。
func (s *session) processed(r *request, symbol string, orders []matching.Order, result matching.Result) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.observe.current != r {
		return
	}
	queue := result.Started.Sub(result.Enqueued)
	match := result.Matched.Sub(result.Started)
	deliver := result.Delivered.Sub(result.Matched)
	r.trades += result.Trades
	r.phases[phaseQueue] += queue
	r.phases[phaseMatch] += match
	r.phases[phaseDeliver] += deliver
	if s.observe.metrics == nil {
		return
	}

	// 同一交易對的各段連續處理，只需比對最後一筆。
	if n := len(r.stats); n == 0 || r.stats[n-1].symbol != symbol {
		r.stats = append(r.stats, symbolStats{symbol: symbol})
	}
	stats := &r.stats[len(r.stats)-1]
	stats.trades += result.Trades
	stats.queue += queue
	stats.match += match
	stats.deliver += deliver
	for _, order := range orders {
		switch order.Type {
		case matching.TypeLimit:
			stats.limits++
		case matching.TypeMarket:
			stats.markets++
		case matching.TypeCancel:
			stats.cancels++
		}
	}
}

// handled 登記請求已全部處理完。回報都已送出時立即完成，否則等傳送端。
func (s *session) handled(r *request) {
	now := observeNow()
	o := s.observe
	s.mu.Lock()
	if o.current != r {
		s.mu.Unlock()
		return
	}
	o.current = nil
	r.handled, r.target = now, o.queued
	// 不含指令的請求沒有回報要寫。讓它排隊會不受待送回報上限限制而無限累積；
	// 有指令的請求各至少排入一筆回報，數量因此受上限約束。
	if r.commands > 0 && o.sent < r.target {
		o.unsent = append(o.unsent, r)
		s.mu.Unlock()
		return
	}
	o.finish(r, now)
	o.writing.Add(1)
	s.mu.Unlock()
	o.write([]*request{r})
}

// waitStarted 記下額度等待的起點。
func (s *session) waitStarted() {
	now := observeNow()
	s.mu.Lock()
	defer s.mu.Unlock()
	if r := s.observe.current; r != nil {
		r.waiting = now
	}
}

// waitEnded 累計剛結束的額度等待。
func (s *session) waitEnded() {
	now := observeNow()
	s.mu.Lock()
	defer s.mu.Unlock()
	if r := s.observe.current; r != nil && !r.waiting.IsZero() {
		r.phases[phaseBackpressure] += now.Sub(r.waiting)
		r.waiting = time.Time{}
	}
}
