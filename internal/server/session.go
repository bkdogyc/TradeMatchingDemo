package server

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	matchingv1 "tradematching/api/matching/v1"
	"tradematching/internal/matching"
)

// maxReportsPerResponse 限制單一訊息的回報數，避免超過 gRPC 預設的 4 MB 上限。
const maxReportsPerResponse = 1024

// defaultMaxPendingReports 是每條串流待送回報的預設上限。
const defaultMaxPendingReports = 262144

// defaultStallTimeout 是暫停期間沒有任何回報送出時，中斷串流前的預設等待時間。
const defaultStallTimeout = 10 * time.Second

// pauseLogInterval 是同一條串流兩行暫停記錄的最短間隔。
const pauseLogInterval = time.Second

// report 是一筆待送回報。reason 不為 UNSPECIFIED 時是拒絕回報，
// 只使用 event.ClientRef；否則內容來自撮合事件。
type report struct {
	symbol string
	event  matching.Event
	reason matchingv1.RejectReason
}

// session 是一條串流的待送回報佇列，實作 matching.Sink。
type session struct {
	// ready 在佇列有新回報時收到通知。
	ready chan struct{}
	// overflow 在待送回報超過 limit 時關閉。
	overflow chan struct{}
	// progress 在一批回報送出後收到通知。
	progress chan struct{}
	limit    int
	stall    time.Duration
	// abandon 關閉後放棄尚未處理的指令。abandoned 由接收端在放棄時設定。
	// 兩者都在串流開始前設定。
	abandon   <-chan struct{}
	abandoned *atomic.Bool

	// 以下三個欄位只由接收端的 goroutine 使用。
	logger *slog.Logger
	// pauseLogged 是上一行暫停記錄的時間，suppressed 是之後略過的暫停次數。
	pauseLogged time.Time
	suppressed  int

	// observe 在串流開始前設定，nil 代表關閉觀測。指標本身唯讀，內容由 mu 保護。
	observe *observer

	mu      sync.Mutex
	pending []report
	// sending 是已取出、尚未送出的回報數，與 pending 一起計入上限。
	sending int
	// closed 之後的回報直接捨棄。
	closed bool
	// done 在串流結束後為 true，不再開始觀測新的請求。
	done bool
}

func newSession(limit int, stall time.Duration, logger *slog.Logger) *session {
	return &session{
		logger:   logger,
		ready:    make(chan struct{}, 1),
		overflow: make(chan struct{}),
		progress: make(chan struct{}, 1),
		limit:    limit,
		stall:    stall,
	}
}

// wait 等到待送回報低於暫停門檻，回傳剩餘額度。門檻保留 1/8 的上限給其他串流
// 造成的成交，以及最後一張訂單的超出量。連續 stall 沒有任何回報送出、或串流的
// 回報已被丟棄時回傳 ResourceExhausted。收到放棄通知時回傳 errAbandoned。
// 只由接收端的 goroutine 呼叫。
func (s *session) wait(ctx context.Context) (int, error) {
	high := s.limit - s.limit/8
	var stalled *time.Timer
	for {
		s.mu.Lock()
		room, closed := high-len(s.pending)-s.sending, s.closed
		s.mu.Unlock()
		// 溢出會清空佇列，必須先檢查，否則會誤判為有額度。
		if closed {
			return 0, status.Error(codes.ResourceExhausted, "待送回報超過上限")
		}
		select {
		case <-s.abandon:
			return 0, errAbandoned
		default:
		}
		if room > 0 {
			return room, nil
		}

		if stalled == nil {
			stalled = time.NewTimer(s.stall)
			defer stalled.Stop()
			logContext := context.Background()
			if s.observe != nil {
				logContext = s.waitStarted()
				defer s.waitEnded()
			}
			s.paused(logContext)
		}
		select {
		case <-s.progress:
			stalled.Reset(s.stall)
		case <-stalled.C:
			return 0, status.Error(codes.ResourceExhausted, "客戶端停止讀取回報")
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-s.abandon:
		}
	}
}

// paused 記錄一次暫停。間隔內的暫停只累計次數，附在下一行記錄。
// 呼叫時不可持有 mu，寫記錄可能阻塞。ctx 帶有處理中請求的追蹤。
func (s *session) paused(ctx context.Context) {
	if time.Since(s.pauseLogged) < pauseLogInterval {
		s.suppressed++
		return
	}
	s.logger.WarnContext(ctx, "暫停處理指令", "suppressed", s.suppressed)
	s.pauseLogged, s.suppressed = time.Now(), 0
}

// Deliver 複製事件到佇列，不阻塞撮合。
func (s *session) Deliver(symbol string, events []matching.Event) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		// 回報捨棄，但處理中請求的拒絕數仍要累計。
		if o := s.observe; o != nil {
			o.rejectCancels(events)
		}
		return
	}
	for _, event := range events {
		s.pending = append(s.pending, report{symbol: symbol, event: event})
	}
	if o := s.observe; o != nil {
		o.queued += uint64(len(events))
		o.rejectCancels(events)
	}
	s.queued()
}

func (s *session) reject(clientRef uint64, symbol string, reason matchingv1.RejectReason) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	s.pending = append(s.pending, report{symbol: symbol, event: matching.Event{ClientRef: clientRef}, reason: reason})
	if o := s.observe; o != nil {
		o.queued++
		o.reject(reason)
	}
	s.queued()
}

// queued 在加入回報後呼叫，呼叫時須持有 mu。超過上限時丟棄佇列並標記溢出，
// 否則通知傳送端。
func (s *session) queued() {
	if len(s.pending)+s.sending > s.limit {
		s.closed = true
		s.pending = nil
		close(s.overflow)
		return
	}
	select {
	case s.ready <- struct{}{}:
	default:
	}
}

// close 丟棄待送回報。仍在委託簿中的掛單之後成交時，回報直接捨棄。
// 尚未完成的觀測請求在此以未完成記錄，即使佇列已因溢出而關閉。
// 返回前等待已交給撮合核心的批次累計完、進行中的記錄與指標寫完，但不等待可能卡在
// 流量控制的傳送。
func (s *session) close() {
	s.mu.Lock()
	s.closed, s.done = true, true
	s.pending = nil
	s.mu.Unlock()
	if s.observe == nil {
		return
	}
	// 撮合 goroutine 的 Deliver 需要 mu，等待時不可持有。
	s.observe.processing.Wait()
	s.mu.Lock()
	unfinished := s.observe.interrupt()
	s.mu.Unlock()
	s.observe.write(unfinished)
	// done 已設定、待送回報已清空且沒有未完成的請求，之後不會再有 Add。
	s.observe.writing.Wait()
}

// take 從佇列前端取出一批回報，佇列為空時回傳空的批次。呼叫即代表上一批
// 已成功送出。每次只取一批，讓送完的回報能被釋放。
func (s *session) take() []report {
	// 延後執行的順序是先解鎖再寫記錄。
	var completed []*request
	defer func() {
		if len(completed) > 0 {
			s.observe.write(completed)
		}
	}()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sending > 0 {
		if s.observe != nil {
			completed = s.observe.advance(s.sending)
		}
		select {
		case s.progress <- struct{}{}:
		default:
		}
	}
	n := min(len(s.pending), maxReportsPerResponse)
	batch := s.pending[:n]
	s.pending = s.pending[n:]
	if len(s.pending) == 0 {
		s.pending = nil
	}
	s.sending = n
	return batch
}

// discarded 回報佇列是否已丟棄。
func (s *session) discarded() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

// send 持續把佇列中的回報寫到串流，直到串流取消或傳送失敗。drained 關閉後不會再有
// 新的回報，送完佇列即回傳 UNAVAILABLE「服務停止」，有訊息被放棄時改用
// 「服務停止，指令未處理完」。
func (s *session) send(stream tradeStream, drained <-chan struct{}) error {
	for {
		stopped := false
		select {
		case <-stream.Context().Done():
			return nil
		case <-s.ready:
		case <-drained:
			stopped = true
		}

		for batch := s.take(); len(batch) > 0; batch = s.take() {
			response := &matchingv1.TradeResponse{Reports: make([]*matchingv1.Report, len(batch))}
			for i, r := range batch {
				response.Reports[i] = r.message()
			}
			if err := stream.Send(response); err != nil {
				return err
			}
		}
		if stopped {
			// 佇列因超量而丟棄時，結束狀態由超量決定。
			if s.discarded() {
				return nil
			}
			if s.abandoned.Load() {
				return status.Error(codes.Unavailable, abandonedMessage)
			}
			return status.Error(codes.Unavailable, stoppedMessage)
		}
	}
}

func (r report) message() *matchingv1.Report {
	message := &matchingv1.Report{Symbol: r.symbol, OrderId: r.event.OrderID}
	switch {
	case r.reason != matchingv1.RejectReason_REJECT_REASON_UNSPECIFIED:
		message.ClientRef = r.event.ClientRef
		message.Event = &matchingv1.Report_Rejected{Rejected: &matchingv1.Rejected{Reason: r.reason}}
	case r.event.Kind == matching.Accepted:
		message.ClientRef = r.event.ClientRef
		message.Event = &matchingv1.Report_Accepted{Accepted: &matchingv1.Accepted{}}
	case r.event.Kind == matching.Canceled:
		message.ClientRef = r.event.ClientRef
		message.Event = &matchingv1.Report_Canceled{Canceled: &matchingv1.Canceled{Quantity: r.event.Quantity}}
	case r.event.Kind == matching.CancelRejected:
		message.ClientRef = r.event.ClientRef
		message.Event = &matchingv1.Report_Rejected{Rejected: &matchingv1.Rejected{
			Reason: matchingv1.RejectReason_REJECT_REASON_ORDER_NOT_FOUND,
		}}
	default:
		message.Event = &matchingv1.Report_Trade{Trade: &matchingv1.TradeFill{
			TradeId:   r.event.TradeID,
			Price:     r.event.Price,
			Quantity:  r.event.Quantity,
			Remaining: r.event.Remaining,
		}}
	}
	return message
}
