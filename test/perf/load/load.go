// Package load 經由真實的 gRPC 串流施加可預期的負載並量測結果。
//
// 與修改前版本的比較會把本套件複製過去編譯，所以只使用當時就有的 API，
// 觀測相關的設定由呼叫端放進 server.Config。
package load

import (
	"context"
	"fmt"
	"net"
	"runtime"
	"slices"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	matchingv1 "tradematching/api/matching/v1"
	"tradematching/internal/matching"
	"tradematching/internal/server"
)

// streams 是客戶端的串流數。每條串流使用自己的交易對，因此回報依序且可預期。
const streams = 4

// stallTimeout 是一條串流沒有收到任何回報多久即視為失敗。
const stallTimeout = 10 * time.Second

const (
	price    = 6500000000001
	quantity = 12345678
)

// Load 是一種負載。
type Load struct {
	Name     string
	Commands int // 每則請求的指令數
	inFlight int // 每條串流同時未完成的請求上限
}

var (
	// Single 每則請求一個指令，依序一賣一買。
	Single = Load{Name: "single", Commands: 1, inFlight: 64}
	// Batch 每則請求 256 張賣單接 256 張買單。
	Batch = Load{Name: "batch", Commands: 512, inFlight: 4}
)

// Result 是一次量測的結果。配置次數與位元組包含同一行程內的客戶端、服務與收集端。
type Result struct {
	Commands int // 實際送出的指令數
	Accepted int // 收到的受理回報數
	Trades   int // 收到的成交回報數
	Rate     float64
	P50, P99 time.Duration
	Allocs   float64 // 每個指令的配置次數
	Bytes    float64 // 每個指令的配置位元組
	GCs      uint32  // 量測期間完成的垃圾回收次數
}

// Service 是在本機 TCP 上提供撮合的 gRPC 服務。
type Service struct {
	engine   *matching.Engine
	server   *grpc.Server
	listener net.Listener
}

func symbols() []string {
	names := make([]string, streams)
	for i := range names {
		names[i] = fmt.Sprintf("SYM%d-USDT", i)
	}
	return names
}

// Start 啟動服務。configure 用引擎與交易對建立 server 設定，nil 代表零值設定。
func Start(configure func(*matching.Engine, []string) server.Config) (*Service, error) {
	names := symbols()
	engine, err := matching.NewEngine(names)
	if err != nil {
		return nil, err
	}
	var config server.Config
	if configure != nil {
		config = configure(engine, names)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		engine.Close()
		return nil, err
	}
	s := &Service{engine: engine, server: grpc.NewServer(grpc.WaitForHandlers(true)), listener: listener}
	matchingv1.RegisterMatchingServiceServer(s.server, server.New(engine, config))
	go s.server.Serve(listener)
	return s, nil
}

// Address 回傳服務的監聽位址。
func (s *Service) Address() string {
	return s.listener.Addr().String()
}

// Stop 停止服務與引擎。
func (s *Service) Stop() {
	s.server.Stop()
	s.engine.Close()
}

// Client 以固定數量的串流送出負載。Run 出錯後不可再使用。
type Client struct {
	load    Load
	conn    *grpc.ClientConn
	cancel  context.CancelFunc
	context context.Context
	streams []*stream
}

type stream struct {
	calls grpc.BidiStreamingClient[matchingv1.TradeRequest, matchingv1.TradeResponse]
	// requests 是一個單位的請求，重複送出且不修改。一個單位的買賣數量相同，
	// 全部成交後委託簿不累積。reports 是各請求預期的回報數。
	requests []*matchingv1.TradeRequest
	reports  []int
}

func command(symbol string, side matchingv1.Side) *matchingv1.Command {
	return &matchingv1.Command{
		Symbol: symbol,
		Action: &matchingv1.Command_NewOrder{NewOrder: &matchingv1.NewOrder{Side: side, Price: price, Quantity: quantity}},
	}
}

// unit 回傳一個單位的請求與各請求預期的回報數。受理各一筆；
// 買單成交時雙方各收到一筆成交，兩邊都在同一條串流。
func unit(l Load, symbol string) ([]*matchingv1.TradeRequest, []int) {
	sell, buy := command(symbol, matchingv1.Side_SIDE_SELL), command(symbol, matchingv1.Side_SIDE_BUY)
	if l.Commands == 1 {
		return []*matchingv1.TradeRequest{
			{Commands: []*matchingv1.Command{sell}},
			{Commands: []*matchingv1.Command{buy}},
		}, []int{1, 3}
	}
	commands := make([]*matchingv1.Command, l.Commands)
	for i := range commands {
		if i < l.Commands/2 {
			commands[i] = sell
		} else {
			commands[i] = buy
		}
	}
	return []*matchingv1.TradeRequest{{Commands: commands}}, []int{2 * l.Commands}
}

// Dial 連到 address 並開啟串流。
func Dial(address string, l Load) (*Client, error) {
	conn, err := grpc.NewClient(address, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	c := &Client{load: l, conn: conn, cancel: cancel, context: ctx}
	for _, symbol := range symbols() {
		calls, err := matchingv1.NewMatchingServiceClient(conn).Trade(ctx)
		if err != nil {
			c.Close()
			return nil, err
		}
		requests, reports := unit(l, symbol)
		c.streams = append(c.streams, &stream{calls: calls, requests: requests, reports: reports})
	}
	return c, nil
}

// Close 取消串流並關閉連線，可重複呼叫。
func (c *Client) Close() {
	c.cancel()
	c.conn.Close()
}

// outcome 是一條串流的結果。
type outcome struct {
	accepted, trades int
	latencies        []time.Duration
	err              error
}

// Run 送出至少 commands 個指令（補齊到每條串流整數個單位），等到全部回報收齊。
func (c *Client) Run(commands int) (Result, error) {
	// 單指令的一個單位是兩則請求。
	perUnit := c.load.Commands * len(c.streams[0].requests)
	units := max(1, (commands+perUnit*streams-1)/(perUnit*streams))
	outcomes := make([]outcome, streams)
	for i := range outcomes {
		outcomes[i].latencies = make([]time.Duration, 0, units*len(c.streams[i].requests))
	}

	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	started := time.Now()
	var wg sync.WaitGroup
	for i, s := range c.streams {
		wg.Go(func() { c.exchange(s, units, &outcomes[i]) })
	}
	wg.Wait()
	elapsed := time.Since(started)
	runtime.ReadMemStats(&after)

	result := Result{Commands: units * perUnit * streams}
	var latencies []time.Duration
	for _, o := range outcomes {
		if o.err != nil {
			return Result{}, o.err
		}
		result.Accepted += o.accepted
		result.Trades += o.trades
		latencies = append(latencies, o.latencies...)
	}
	if result.Accepted != result.Commands || result.Trades != result.Commands {
		return Result{}, fmt.Errorf("送出 %d 個指令，受理 %d、成交回報 %d", result.Commands, result.Accepted, result.Trades)
	}
	slices.Sort(latencies)
	result.Rate = float64(result.Commands) / elapsed.Seconds()
	result.P50 = latencies[(len(latencies)-1)*50/100]
	result.P99 = latencies[(len(latencies)-1)*99/100]
	result.Allocs = float64(after.Mallocs-before.Mallocs) / float64(result.Commands)
	result.Bytes = float64(after.TotalAlloc-before.TotalAlloc) / float64(result.Commands)
	result.GCs = after.NumGC - before.NumGC
	return result, nil
}

// exchange 在一條串流上送出 units 個單位，送出與接收在不同 goroutine。
// 任何失敗都取消全部串流。
func (c *Client) exchange(s *stream, units int, o *outcome) {
	total := units * len(s.requests)
	// sent 依序保存未完成請求的送出時間，window 限制未完成的請求數。
	window := make(chan struct{}, c.load.inFlight)
	sent := make(chan time.Time, c.load.inFlight)
	var sendErr error
	var sender sync.WaitGroup
	sender.Go(func() {
		for i := range total {
			select {
			case window <- struct{}{}:
			case <-c.context.Done():
				return
			}
			sent <- time.Now()
			if err := s.calls.Send(s.requests[i%len(s.requests)]); err != nil {
				// io.EOF 代表串流已結束，實際原因由 Recv 回傳。
				sendErr = err
				return
			}
		}
	})
	defer sender.Wait()

	watchdog := time.AfterFunc(stallTimeout, c.cancel)
	defer watchdog.Stop()
	received, expected := 0, 0
	for done := 0; done < total; {
		response, err := s.calls.Recv()
		if err != nil {
			c.cancel()
			sender.Wait()
			o.err = fmt.Errorf("完成 %d／%d 則請求後中斷（送出錯誤：%v）：%w", done, total, sendErr, err)
			return
		}
		watchdog.Reset(stallTimeout)
		now := time.Now()
		for _, report := range response.GetReports() {
			switch report.GetEvent().(type) {
			case *matchingv1.Report_Accepted:
				o.accepted++
			case *matchingv1.Report_Trade:
				o.trades++
			default:
				c.cancel()
				o.err = fmt.Errorf("非預期的回報：%v", report)
				return
			}
			received++
		}
		for done < total && received >= expected+s.reports[done%len(s.reports)] {
			expected += s.reports[done%len(s.reports)]
			o.latencies = append(o.latencies, now.Sub(<-sent))
			<-window
			done++
		}
	}
}

// Summary 是多次量測的中位數與範圍。
type Summary struct {
	Median, Min, Max float64
}

// Summarize 計算 values 的摘要。values 為空時回傳零值。
func Summarize(values []float64) Summary {
	if len(values) == 0 {
		return Summary{}
	}
	sorted := slices.Sorted(slices.Values(values))
	n := len(sorted)
	return Summary{Median: (sorted[(n-1)/2] + sorted[n/2]) / 2, Min: sorted[0], Max: sorted[n-1]}
}

// Diff 回傳 value 相對於 base 的差異百分比。base 為 0 時回傳 0。
func Diff(base, value float64) float64 {
	if base == 0 {
		return 0
	}
	return (value - base) / base * 100
}
