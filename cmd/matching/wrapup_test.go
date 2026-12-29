package main

import (
	"context"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	matchingv1 "tradematching/api/matching/v1"
	"tradematching/internal/matching"
	"tradematching/internal/server"
)

const (
	msgAbandoned = "服務停止，指令未處理完"
	msgPaused    = "暫停處理指令"

	// forcedWithin 是停止期限到或第二次訊號後，服務必須結束的時間。
	forcedWithin = 5 * time.Second
	// wrapUpPending 讓收尾期間待送回報少到能在 race 檢查下讀完。
	wrapUpPending = 10_000
	// wrapUpOrders 產生的回報遠超過 wrapUpPending 與傳輸緩衝區。
	wrapUpOrders = 40_000
)

// TestWrapUp 驗證 F261229473-AC001、F261229473-AC002、F261229473-AC003。
func TestWrapUp(t *testing.T) {
	t.Run("F261229473-AC001 停止期限到", testWrapUpAtDeadline)
	t.Run("F261229473-AC001 收到第二次停止訊號", testWrapUpOnSignal)
	t.Run("F261229473-AC002 放棄剩餘指令時不遺漏被動成交", testWrapUpPassiveFills)
	t.Run("F261229473-AC003 被放棄的客戶端得知訊息沒有處理完", testWrapUpAbandonedStatus)
}

// stallReader 送出大量互相成交的訂單後不讀取，等到服務暫停處理。
func stallReader(t *testing.T, s *service, stderr *output) {
	t.Helper()
	// 每張訂單有受理與成交兩筆回報，共 28 萬筆，超過預設的暫停門檻。
	c := s.open(t, smallWindows()...)
	if err := c.stream.Send(crossingOrders(140_000)); err != nil {
		t.Fatalf("送出訂單：%v", err)
	}
	stderr.await(t, msgPaused)
}

// openIdle 開啟閒置串流。掛單價格低於其他串流的賣價，不會被成交。
func openIdle(t *testing.T, s *service) *client {
	t.Helper()
	c := s.open(t)
	c.trade(1, order(1, matchingv1.Side_SIDE_BUY, 1, 1))
	return c
}

// expectOneForced 斷言強制中斷記錄恰有一行，為 Warn 且串流數為 1。慢速串流另有暫停的
// Warn 記錄，因此不能用 expectForced。
func expectOneForced(t *testing.T, stderr *output) {
	t.Helper()
	forced := stderr.count(t, msgForced)
	if len(forced) != 1 || forced[0]["level"] != "WARN" || forced[0]["streams"] != "1" {
		t.Fatalf("強制中斷記錄 %v，want 一行 Warn 且 streams=1：%s", forced, stderr.String())
	}
}

// expectWrappedUp 斷言一行強制中斷記錄的串流數為 1，且兩條串流的原因都是服務停止。
func expectWrappedUp(t *testing.T, s *service) {
	t.Helper()
	expectOneForced(t, s.stderr)
	reasons := endReasons(t, s)
	if len(reasons) != 2 || reasons["1"] != msgStopped || reasons["2"] != msgStopped {
		t.Fatalf("結束原因 %v，want 串流 1、2 都是「%s」", reasons, msgStopped)
	}
}

func testWrapUpAtDeadline(t *testing.T) {
	s := startService(t, "-shutdown-timeout", "1s")
	idle := openIdle(t, s)
	stallReader(t, s, s.stderr)

	started := time.Now()
	s.cancel()
	idle.expectStopped()
	s.awaitRun(t, time.Second+forcedWithin-time.Since(started))
	expectWrappedUp(t, s)
}

// startProcess 以子行程執行服務，回傳行程與取得結束結果的函式。
func startProcess(t *testing.T, args ...string) (s *service, process *os.Process, exited <-chan error) {
	t.Helper()
	s = &service{stdout: &output{}, stderr: &output{}}
	command := exec.Command(os.Args[0], append([]string{"-listen", "127.0.0.1:0", "-symbols", "BTC-USDT"}, args...)...)
	command.Env = append(os.Environ(), serviceProcessEnv+"=1")
	command.Stdout, command.Stderr = s.stdout, s.stderr
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	result, done := make(chan error, 1), make(chan struct{})
	go func() {
		defer close(done)
		result <- command.Wait()
	}()
	t.Cleanup(func() {
		// 行程已結束時 Kill 只回錯，不需處理。
		_ = command.Process.Kill()
		<-done
	})

	deadline := time.Now().Add(timeout)
	for {
		if line, _, ok := strings.Cut(s.stdout.String(), "\n"); ok {
			s.address = strings.TrimPrefix(line, "listening on ")
			return s, command.Process, result
		}
		if time.Now().After(deadline) {
			t.Fatalf("服務沒有開始監聽：%s", s.stderr.String())
		}
		time.Sleep(time.Millisecond)
	}
}

func testWrapUpOnSignal(t *testing.T) {
	s, process, exited := startProcess(t, "-shutdown-timeout", "1m")
	idle := openIdle(t, s)
	stallReader(t, s, s.stderr)

	if err := process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	awaitRefused(t, s.address)
	select {
	case err := <-exited:
		t.Fatalf("還有訊息沒有處理完，服務行程卻已結束：%v %s", err, s.stderr.String())
	case <-time.After(500 * time.Millisecond):
	}

	started := time.Now()
	if err := process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	idle.expectStopped()
	select {
	case err := <-exited:
		if err != nil {
			t.Fatalf("服務行程結束狀態 %v，want 結束碼 0：%s", err, s.stderr.String())
		}
	case <-time.After(forcedWithin - time.Since(started)):
		t.Fatalf("第二次訊號後 %v 服務行程仍未結束：%s", forcedWithin, s.stderr.String())
	}
	expectWrappedUp(t, s)
}

// wrapUpService 是以較小待送上限直接組出的服務。預設上限的回報在收尾期間讀不完。
type wrapUpService struct {
	*service
	engine  *matching.Engine
	grpc    *grpc.Server
	server  *server.Server
	logger  *slog.Logger
	stopped chan struct{}
}

func startWrapUpService(t *testing.T) *wrapUpService {
	t.Helper()
	engine, err := matching.NewEngine([]string{"BTC-USDT"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(engine.Close)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &wrapUpService{
		service: &service{address: listener.Addr().String(), stderr: &output{}},
		engine:  engine,
		grpc:    grpc.NewServer(grpc.WaitForHandlers(true)),
		stopped: make(chan struct{}),
	}
	s.logger = slog.New(slog.NewTextHandler(s.stderr, nil))
	s.server = server.New(engine, server.Config{MaxPendingReports: wrapUpPending, Logger: s.logger})
	matchingv1.RegisterMatchingServiceServer(s.grpc, s.server)
	go func() { _ = s.grpc.Serve(listener) }()
	t.Cleanup(s.grpc.Stop)
	return s
}

// stop 以 1 秒的停止期限執行停止流程。
func (s *wrapUpService) stop() {
	go func() {
		defer close(s.stopped)
		stopGracefully(s.grpc, s.server, s.logger, time.Second)
	}()
}

func (s *wrapUpService) awaitStopped(t *testing.T) {
	t.Helper()
	select {
	case <-s.stopped:
	case <-time.After(time.Second + forcedWithin):
		t.Fatalf("停止流程沒有結束：%s", s.stderr.String())
	}
}

// awaitPaused 等到編號 stream 的串流暫停處理指令。
func (s *wrapUpService) awaitPaused(t *testing.T, stream string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		for _, record := range s.stderr.records(t) {
			if record["msg"] == msgPaused && record["stream"] == stream {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("串流 %s 沒有暫停：%s", stream, s.stderr.String())
		}
		time.Sleep(time.Millisecond)
	}
}

// probeSink 記下探測訂單的成交編號。
type probeSink struct{ tradeID uint64 }

func (p *probeSink) Deliver(_ string, events []matching.Event) {
	for _, event := range events {
		if event.Kind == matching.Trade {
			p.tradeID = uint64(event.TradeID)
		}
	}
}

func testWrapUpPassiveFills(t *testing.T) {
	s := startWrapUpService(t)
	maker := s.open(t)
	// 分批掛出賣單並讀完受理回報，甲串流本身不會暫停。
	const chunk = 4_000
	for range wrapUpOrders / chunk {
		request := buys(chunk)
		for _, command := range request.Commands {
			command.GetNewOrder().Side = matchingv1.Side_SIDE_SELL
		}
		if err := maker.stream.Send(request); err != nil {
			t.Fatalf("送出賣單：%v", err)
		}
		for received := 0; received < chunk; {
			response, err := maker.stream.Recv()
			if err != nil {
				t.Fatalf("接收受理回報：%v", err)
			}
			received += len(response.GetReports())
		}
	}

	type result struct {
		trades int
		err    error
	}
	filled := make(chan result, 1)
	go func() {
		trades := 0
		for {
			response, err := maker.stream.Recv()
			if err != nil {
				filled <- result{trades, err}
				return
			}
			for _, report := range response.GetReports() {
				if report.GetTrade() != nil {
					trades++
				}
			}
		}
	}()

	taker := s.open(t, smallWindows()...)
	if err := taker.stream.Send(buys(wrapUpOrders)); err != nil {
		t.Fatalf("送出買單：%v", err)
	}
	s.awaitPaused(t, "2")
	s.stop()
	s.awaitStopped(t)

	got := <-filled
	if status.Code(got.err) != codes.Unavailable || status.Convert(got.err).Message() != msgStopped {
		t.Fatalf("甲串流結束狀態 %v，want Unavailable「%s」", got.err, msgStopped)
	}
	// 剩餘的賣單仍在委託簿中，以探測訂單的成交編號得知先前撮合的筆數。
	probe := &probeSink{}
	order := matching.Order{Type: matching.TypeLimit, Side: matching.SideBuy, Price: 100, Quantity: 1}
	if _, err := s.engine.Process(context.Background(), "BTC-USDT", probe, []matching.Order{order}, 10); err != nil {
		t.Fatal(err)
	}
	matched := int(probe.tradeID) - 1
	if matched <= 0 || matched >= wrapUpOrders {
		t.Fatalf("成交 %d 筆，want 只處理一部分", matched)
	}
	if got.trades != matched {
		t.Fatalf("甲串流收到 %d 筆成交回報，服務撮合了 %d 筆", got.trades, matched)
	}
}

func testWrapUpAbandonedStatus(t *testing.T) {
	s := startWrapUpService(t)
	idle := s.open(t)
	idle.exchange(1)
	slow := s.open(t, smallWindows()...)
	if err := slow.stream.Send(buys(wrapUpOrders)); err != nil {
		t.Fatalf("送出訂單：%v", err)
	}
	s.awaitPaused(t, "2")

	s.stop()
	idle.expectStopped()

	accepted := 0
	var err error
	for {
		var response *matchingv1.TradeResponse
		if response, err = slow.stream.Recv(); err != nil {
			break
		}
		for _, report := range response.GetReports() {
			accepted++
			if report.GetAccepted() == nil || report.GetClientRef() != uint64(accepted) {
				t.Fatalf("第 %d 筆回報不符：%v", accepted, report)
			}
		}
	}
	if accepted == 0 || accepted >= wrapUpOrders {
		t.Fatalf("受理 %d 筆，want 少於送出的 %d 筆", accepted, wrapUpOrders)
	}
	if status.Code(err) != codes.Unavailable || status.Convert(err).Message() != msgAbandoned {
		t.Fatalf("乙串流結束狀態 %v，want Unavailable「%s」", err, msgAbandoned)
	}
	s.awaitStopped(t)
	expectOneForced(t, s.stderr)
}
