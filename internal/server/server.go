// Package server 提供撮合引擎的 gRPC 介面：格式檢查、轉換與回報傳送。
package server

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"

	matchingv1 "tradematching/api/matching/v1"
	"tradematching/internal/matching"
)

// maxEchoedSymbolBytes 是拒絕回報附上未知交易對名稱的長度上限。
const maxEchoedSymbolBytes = 64

// maxEventsPerTurn 限制一次占用撮合 goroutine 產生的回報數，讓其他串流的訂單有機會插入。
const maxEventsPerTurn = 4096

// stoppedMessage 是因服務停止而結束的串流所用的狀態訊息與結束原因。
const stoppedMessage = "服務停止"

// abandonedMessage 是訊息沒有處理完的串流所用的狀態訊息。結束記錄的原因仍是服務停止。
const abandonedMessage = "服務停止，指令未處理完"

// errStreamEnded 讓接收端停止處理已結束串流的剩餘訂單。串流的結束狀態此時已決定。
var errStreamEnded = errors.New("串流已結束")

// errAbandoned 讓接收端放棄訊息中尚未處理的指令。
var errAbandoned = errors.New("放棄尚未處理的指令")

// Config 是 Server 的設定。零值代表預設值。
type Config struct {
	// MaxPendingReports 是每條串流待送回報的上限，超過時中斷該串流。0 代表預設值。
	MaxPendingReports int
	// StallTimeout 是串流暫停處理指令後，沒有任何回報送出多久即中斷。0 代表預設值。
	StallTimeout time.Duration
	// Logger 記錄串流的開始、結束、暫停與中斷。nil 代表不記錄。
	Logger *slog.Logger
	// Observe 開啟每則請求的耗時量測與慢請求記錄。nil 代表關閉。
	Observe *ObserveConfig
}

// Server 實作 matchingv1.MatchingServiceServer。
type Server struct {
	matchingv1.UnimplementedMatchingServiceServer
	engine     *matching.Engine
	maxPending int
	stall      time.Duration
	logger     *slog.Logger
	// observe 為 nil 代表關閉觀測。
	observe *ObserveConfig
	// lastStream 是最後配置的串流編號。
	lastStream atomic.Uint64

	// mu 保護 stopping、aborting、active、open、lost 與 abandon 的關閉。
	mu       sync.Mutex
	stopping bool
	// aborting 表示呼叫端即將強制中斷剩餘串流。
	aborting bool
	// active 是處理中的訊息數，open 是開啟中的串流數。
	active, open int
	// drained 在服務停止且沒有處理中的訊息時關閉，之後不會再有新的回報。
	drained chan struct{}
	// lost 是訊息被放棄且已結束的串流數。
	lost int
	// abandon 關閉後，各接收端放棄尚未處理的指令。
	abandon chan struct{}
}

// New 建立使用 engine 撮合的 Server。engine 由呼叫端關閉。
func New(engine *matching.Engine, config Config) *Server {
	if config.MaxPendingReports == 0 {
		config.MaxPendingReports = defaultMaxPendingReports
	}
	if config.StallTimeout == 0 {
		config.StallTimeout = defaultStallTimeout
	}
	if config.Logger == nil {
		config.Logger = slog.New(slog.DiscardHandler)
	}
	s := &Server{engine: engine, maxPending: config.MaxPendingReports, stall: config.StallTimeout, logger: config.Logger,
		drained: make(chan struct{}), abandon: make(chan struct{})}
	if config.Observe != nil {
		observe := *config.Observe
		if observe.SlowRequest == 0 {
			observe.SlowRequest = defaultSlowRequest
		}
		s.observe = &observe
	}
	return s
}

// Drain 開始停止服務：不再受理新的訊息與串流。已收到的訊息都處理完後，
// 各串流送完待送回報即以 UNAVAILABLE「服務停止」結束。可重複呼叫。
func (s *Server) Drain() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.drain()
}

// NotifyStop 除了 Drain，也表示呼叫端即將強制中斷剩餘串流，之後因 context 結束的串流記為服務停止。
// 須在 grpc.Server.Stop 之前呼叫。可重複呼叫。
func (s *Server) NotifyStop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.aborting = true
	s.drain()
}

// Abandon 在仍有處理中的訊息時，通知各接收端放棄尚未處理的指令並回傳 true，否則回傳 false。
// 已交給撮合核心的批次照常完成。須在 Drain 之後呼叫，可重複呼叫。
func (s *Server) Abandon() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.active == 0 {
		return false
	}
	select {
	case <-s.abandon:
	default:
		close(s.abandon)
	}
	return true
}

// Interrupted 回傳開啟中的串流數，加上訊息被放棄且已結束的串流數。
func (s *Server) Interrupted() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.open + s.lost
}

// drain 須在持有 mu 時呼叫。
func (s *Server) drain() {
	if s.stopping {
		return
	}
	s.stopping = true
	if s.active == 0 {
		close(s.drained)
	}
}

// Streams 回傳開啟中的串流數。
func (s *Server) Streams() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.open
}

func (s *Server) isStopping() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stopping
}

// expired 回報 ctx 的期限是否已過。期限到時 grpc-go 另有計時器取消串流，
// 搶先時 ctx.Err() 是 context.Canceled，不能只靠它判斷逾時。
func expired(ctx context.Context) bool {
	deadline, ok := ctx.Deadline()
	return ok && !time.Now().Before(deadline)
}

func (s *Server) isAborting() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.aborting
}

// openStream 登記一條串流。服務已開始停止時回傳 false。
func (s *Server) openStream() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopping {
		return false
	}
	s.open++
	return true
}

// closeStream 解除一條串流的登記，abandoned 表示它有訊息被放棄。
func (s *Server) closeStream(abandoned bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.open--
	if abandoned {
		s.lost++
	}
}

// beginMessage 登記一則處理中的訊息。服務已開始停止時回傳 false，訊息不受理。
func (s *Server) beginMessage() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopping {
		return false
	}
	s.active++
	return true
}

func (s *Server) endMessage() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.active--
	// 停止後不再登記新訊息，只有最後一則會走到這裡。
	if s.stopping && s.active == 0 {
		close(s.drained)
	}
}

type tradeStream = grpc.BidiStreamingServer[matchingv1.TradeRequest, matchingv1.TradeResponse]

// Trade 處理一條下單串流。客戶端半關閉後仍繼續傳送回報，直到串流取消。
func (s *Server) Trade(stream tradeStream) error {
	if !s.openStream() {
		return status.Error(codes.Unavailable, stoppedMessage)
	}
	// 結束記錄寫完後才解除登記。
	var abandoned atomic.Bool
	defer func() { s.closeStream(abandoned.Load()) }()

	started := time.Now()
	ctx := stream.Context()
	id := s.lastStream.Add(1)
	logger := s.logger.With("stream", id)
	address := "unknown"
	if p, ok := peer.FromContext(ctx); ok && p.Addr != nil {
		address = p.Addr.String()
	}
	logger.Info("串流開始", "peer", address)

	var requests atomic.Uint64
	rejected, err := s.serve(stream, id, logger, &requests, &abandoned)

	// 串流的 context 已結束時，失敗的 goroutine 回報的錯誤只是結果，原因由 context 判斷。
	// 訊息遭拒例外：gRPC 回報接收錯誤前就會結束 context。
	var reason string
	switch {
	case rejected != "":
		reason = rejected
		logger.Warn("串流中斷", "reason", reason)
	case ctx.Err() == nil:
		reason = status.Convert(err).Message()
		if reason == abandonedMessage {
			reason = stoppedMessage
		}
		if status.Code(err) == codes.ResourceExhausted {
			logger.Warn("串流中斷", "reason", reason)
		}
	case s.isAborting():
		reason = stoppedMessage
	case errors.Is(ctx.Err(), context.DeadlineExceeded), s.isStopping() && expired(ctx):
		reason = "逾時"
	default:
		reason = "客戶端取消"
	}
	logger.Info("串流結束", "peer", address, "duration", time.Since(started), "requests", requests.Load(), "reason", reason)
	return err
}

// serve 接收指令並傳送回報，直到串流結束。id 是串流編號，requests 累計收到的訊息數。
// 串流因訊息遭拒而結束時，rejected 是拒絕原因。有訊息被放棄時設定 abandoned。
func (s *Server) serve(stream tradeStream, id uint64, logger *slog.Logger,
	requests *atomic.Uint64, abandoned *atomic.Bool) (rejected string, err error) {
	session := newSession(s.maxPending, s.stall, logger)
	session.abandon, session.abandoned = s.abandon, abandoned
	if s.observe != nil {
		session.observe = &observer{slow: s.observe.SlowRequest, logger: logger, metrics: s.observe.Metrics,
			tracer: s.observe.Tracer, stream: id}
		if s.observe.Tracer != nil {
			session.observe.links = clientLinks(stream.Context())
		}
		if metrics := s.observe.Metrics; metrics != nil {
			metrics.StreamStarted()
			defer metrics.StreamEnded()
		}
	}
	defer session.close()

	// 傳送可能卡在流量控制，要等本函式返回才會解除，所以不等待傳送端結束。
	failed := make(chan error, 2)
	// received 在接收端結束時收到拒絕原因。
	received := make(chan string, 1)
	go func() {
		reason, err := s.receive(stream, session, requests)
		received <- reason
		if err != nil {
			failed <- err
		}
	}()
	go func() {
		if err := session.send(stream, s.drained); err != nil {
			failed <- err
		}
	}()

	select {
	case <-stream.Context().Done():
		err = status.FromContextError(stream.Context().Err()).Err()
	case <-session.overflow:
		err = status.Error(codes.ResourceExhausted, "待送回報超過上限")
	case err = <-failed:
	}
	// context 結束後接收端很快就會返回，等它交出拒絕原因。context 未結束時，
	// 接收端可能停在 Recv，要等本函式返回才會解除，不可等待。
	if stream.Context().Err() != nil {
		rejected = <-received
	}
	return rejected, err
}

// receive 持續接收指令。客戶端半關閉或服務停止時回傳 nil。訊息遭 gRPC 拒絕時一併回傳原因。
func (s *Server) receive(stream tradeStream, session *session, requests *atomic.Uint64) (string, error) {
	for {
		request, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return "", nil
		}
		if err != nil {
			return rejectedReason(err), err
		}
		if !s.beginMessage() {
			return "", nil
		}
		requests.Add(1)
		err = s.submit(stream, session, request.GetCommands())
		if errors.Is(err, errAbandoned) {
			// 解除登記可能立即關閉 drained，傳送端此時要看得到標記。
			session.abandoned.Store(true)
			s.endMessage()
			return "", nil
		}
		s.endMessage()
		if err != nil {
			return "", err
		}
	}
}

// rejectedReason 回傳 Recv 的錯誤代表的拒絕原因。客戶端取消、逾時與斷線回傳空字串。
func rejectedReason(err error) string {
	switch status.Code(err) {
	case codes.ResourceExhausted:
		return "訊息超過大小上限"
	case codes.Internal:
		return "訊息無法解碼"
	}
	return ""
}

// submit 拒絕無效的指令，有效訂單依交易對分組後分段送入引擎，組內保持原順序。
// 待送回報接近上限時暫停，期間不接收後續訊息，由流量控制擋住客戶端。
func (s *Server) submit(stream tradeStream, session *session, commands []*matchingv1.Command) error {
	// observed 為 nil 代表關閉觀測。
	observed := session.begin(len(commands))
	var symbols []string
	orders := make(map[string][]matching.Order)
	for _, command := range commands {
		symbol := command.GetSymbol()
		order, reason := s.parse(command)
		if reason != matchingv1.RejectReason_REJECT_REASON_UNSPECIFIED {
			// 進佇列前就丟棄超長的未知名稱，避免待送回報持有它。
			if reason == matchingv1.RejectReason_REJECT_REASON_UNKNOWN_SYMBOL && len(symbol) > maxEchoedSymbolBytes {
				symbol = ""
			}
			if _, err := session.wait(stream.Context()); err != nil {
				return err
			}
			session.reject(command.GetClientRef(), symbol, reason)
			continue
		}
		if _, ok := orders[symbol]; !ok {
			symbols = append(symbols, symbol)
		}
		orders[symbol] = append(orders[symbol], order)
	}
	if observed != nil {
		session.validated(observed, symbols)
	}

	for i, symbol := range symbols {
		for rest := orders[symbol]; len(rest) > 0; {
			room, err := session.wait(stream.Context())
			if err != nil {
				return err
			}
			n, err := s.process(stream.Context(), symbol, session, observed, rest, min(room, maxEventsPerTurn),
				i == len(symbols)-1)
			if err != nil {
				return status.Error(codes.Unavailable, err.Error())
			}
			rest = rest[n:]
		}
	}
	if observed != nil {
		session.handled(observed)
	}
	return nil
}

// process 把一段訂單交給核心並回傳已處理的張數。observed 非 nil 時一併累計耗時與成交筆數，
// lastSymbol 表示 orders 是請求中最後一個交易對的剩餘訂單。
func (s *Server) process(ctx context.Context, symbol string, session *session, observed *request,
	orders []matching.Order, maxEvents int, lastSymbol bool) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	// 排入佇列的批次一定會撮合，串流取消後仍要等它完成：停止流程以處理中的訊息數
	// 判斷是否還會有回報，指標也不能漏記。引擎關閉時仍會返回。
	if observed == nil {
		return s.engine.Process(context.Background(), symbol, session, orders, maxEvents)
	}
	// 因超量等原因結束時 context 尚未結束，改由登記讓 close 等待。
	if !session.processStarted() {
		return 0, errStreamEnded
	}
	defer session.processEnded()
	result, err := s.engine.ProcessTimed(context.WithoutCancel(ctx), symbol, session, orders, maxEvents)
	if err != nil {
		return 0, err
	}
	session.processed(observed, symbol, orders[:result.Processed], result)
	// 全部處理完時在解除登記前結算，close 才一定看得到 send 階段。
	if lastSymbol && result.Processed == len(orders) {
		session.handled(observed)
	}
	return result.Processed, nil
}

// parse 依交易對、訂單類型、方向、價格、數量的順序檢查指令，只回報第一個問題。
// 撤單只檢查交易對，目標訂單是否存在由撮合核心判斷。
// reason 為 UNSPECIFIED 時代表指令有效。
func (s *Server) parse(command *matchingv1.Command) (order matching.Order, reason matchingv1.RejectReason) {
	if !s.engine.HasSymbol(command.GetSymbol()) {
		return order, matchingv1.RejectReason_REJECT_REASON_UNKNOWN_SYMBOL
	}

	if cancel := command.GetCancelOrder(); cancel != nil {
		order = matching.Order{ClientRef: command.GetClientRef(), Type: matching.TypeCancel, Target: cancel.GetOrderId()}
		return order, matchingv1.RejectReason_REJECT_REASON_UNSPECIFIED
	}

	// 沒有 action 時 newOrder 為 nil，類型與方向讀出來都是未指定。
	newOrder := command.GetNewOrder()
	switch newOrder.GetType() {
	case matchingv1.OrderType_ORDER_TYPE_UNSPECIFIED, matchingv1.OrderType_ORDER_TYPE_LIMIT:
		order.Type = matching.TypeLimit
	case matchingv1.OrderType_ORDER_TYPE_MARKET:
		order.Type = matching.TypeMarket
	default:
		return order, matchingv1.RejectReason_REJECT_REASON_INVALID_ORDER_TYPE
	}

	switch newOrder.GetSide() {
	case matchingv1.Side_SIDE_BUY:
		order.Side = matching.SideBuy
	case matchingv1.Side_SIDE_SELL:
		order.Side = matching.SideSell
	default:
		return order, matchingv1.RejectReason_REJECT_REASON_INVALID_SIDE
	}

	order.Price = newOrder.GetPrice()
	// 市價單的價格必須是 0，限價單的價格必須大於 0。
	if order.Type == matching.TypeMarket && order.Price != 0 ||
		order.Type == matching.TypeLimit && order.Price <= 0 {
		return order, matchingv1.RejectReason_REJECT_REASON_INVALID_PRICE
	}
	order.Quantity = newOrder.GetQuantity()
	if order.Quantity <= 0 {
		return order, matchingv1.RejectReason_REJECT_REASON_INVALID_QUANTITY
	}

	order.ClientRef = command.GetClientRef()
	return order, matchingv1.RejectReason_REJECT_REASON_UNSPECIFIED
}
