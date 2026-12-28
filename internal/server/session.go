package server

import (
	"context"
	"log/slog"
	"sync"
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

	// 以下三個欄位只由接收端的 goroutine 使用。
	logger *slog.Logger
	// pauseLogged 是上一行暫停記錄的時間，suppressed 是之後略過的暫停次數。
	pauseLogged time.Time
	suppressed  int

	mu     sync.Mutex
	pending []report
	// sending 是已取出、尚未送出的回報數，與 pending 一起計入上限。
	sending int
	// closed 之後的回報直接捨棄。
	closed bool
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
// 回報已被丟棄時回傳 ResourceExhausted。只由接收端的 goroutine 呼叫。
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
		if room > 0 {
			return room, nil
		}

		if stalled == nil {
			stalled = time.NewTimer(s.stall)
			defer stalled.Stop()
			s.paused()
		}
		select {
		case <-s.progress:
			stalled.Reset(s.stall)
		case <-stalled.C:
			return 0, status.Error(codes.ResourceExhausted, "客戶端停止讀取回報")
		case <-ctx.Done():
			return 0, ctx.Err()
		}
	}
}

// paused 記錄一次暫停。間隔內的暫停只累計次數，附在下一行記錄。
// 呼叫時不可持有 mu，寫記錄可能阻塞。
func (s *session) paused() {
	if time.Since(s.pauseLogged) < pauseLogInterval {
		s.suppressed++
		return
	}
	s.logger.Warn("暫停處理指令", "suppressed", s.suppressed)
	s.pauseLogged, s.suppressed = time.Now(), 0
}

// Deliver 複製事件到佇列，不阻塞撮合。
func (s *session) Deliver(symbol string, events []matching.Event) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	for _, event := range events {
		s.pending = append(s.pending, report{symbol: symbol, event: event})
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
func (s *session) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	s.pending = nil
}

// take 從佇列前端取出一批回報，佇列為空時回傳空的批次。呼叫即代表上一批
// 已成功送出。每次只取一批，讓送完的回報能被釋放。
func (s *session) take() []report {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sending > 0 {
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

// send 持續把佇列中的回報寫到串流，直到串流取消或傳送失敗。
func (s *session) send(stream tradeStream) error {
	for {
		select {
		case <-stream.Context().Done():
			return nil
		case <-s.ready:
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
