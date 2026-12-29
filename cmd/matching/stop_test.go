package main

import (
	"context"
	"net"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	matchingv1 "tradematching/api/matching/v1"
)

const (
	// stopDeadline 是規格的停止期限。
	stopDeadline = 10 * time.Second
	// stopGrace 是期限之後容許的結束時間。
	stopGrace = 5 * time.Second
	// smallWindow 是固定的小接收視窗，讓沒被讀取的回報堆在服務端。
	smallWindow = 64 << 10
	// unreadOrders 產生的回報超過傳輸緩衝區，但低於暫停處理的門檻。
	unreadOrders = 20_000

	msgStopped = "服務停止"
	msgForced  = "強制中斷剩餘串流"
)

// TestShutdown 驗證 F261229300-AC004、F261229300-AC005、F261229300-AC007、
// F261229300-AC008。
func TestShutdown(t *testing.T) {
	t.Run("F261229300-AC004 停止開始後無法開啟新的串流", testNoNewStream)
	t.Run("F261229300-AC005 閒置的串流不拖延停止", func(t *testing.T) {
		testIdleStream(t, false)
	})
	t.Run("F261229300-AC005 已半關閉的串流不拖延停止", func(t *testing.T) {
		testIdleStream(t, true)
	})
	t.Run("F261229300-AC007 超過 10 秒時強制中斷剩餘串流", testForcedStop)
	t.Run("F261229300-AC008 停止期間客戶端離線不拖延停止", testCancelWhileStopping)
	t.Run("只建立 TCP 連線不送資料不會使停止超過期限", testSilentConnection)
}

// dialService 建立到服務的連線。小視窗的連線用於停止讀取的客戶端。
func dialService(t *testing.T, s *service, options ...grpc.DialOption) *grpc.ClientConn {
	t.Helper()
	options = append(options, grpc.WithTransportCredentials(insecure.NewCredentials()))
	conn, err := grpc.NewClient(s.address, options...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

func smallWindows() []grpc.DialOption {
	return []grpc.DialOption{grpc.WithInitialWindowSize(smallWindow), grpc.WithInitialConnWindowSize(smallWindow)}
}

// awaitRefused 等到服務不再接受新連線，代表停止已經開始。
func awaitRefused(t *testing.T, address string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		conn, err := net.DialTimeout("tcp", address, timeout)
		if err != nil {
			return
		}
		conn.Close()
		if time.Now().After(deadline) {
			t.Fatal("停止後服務仍接受新連線")
		}
		time.Sleep(time.Millisecond)
	}
}

// awaitRun 等 run 在 within 內返回 nil。
func (s *service) awaitRun(t *testing.T, within time.Duration) {
	t.Helper()
	select {
	case err := <-s.result:
		if err != nil {
			t.Fatalf("run 結束時回錯：%v", err)
		}
	case <-time.After(within):
		t.Fatalf("run 沒有在 %v 內返回", within)
	}
}

// expectStopped 斷言沒有其他回報，且串流以服務停止結束。
func (c *client) expectStopped() {
	c.t.Helper()
	response, err := c.stream.Recv()
	if err == nil {
		c.t.Fatalf("多出的回報：%d 筆", len(response.GetReports()))
	}
	if status.Code(err) != codes.Unavailable || status.Convert(err).Message() != msgStopped {
		c.t.Fatalf("串流結束狀態 %v，want Unavailable「服務停止」", err)
	}
}

// expectNoWarn 斷言沒有任何 Warn 記錄。
func expectNoWarn(t *testing.T, s *service) {
	t.Helper()
	for _, record := range s.stderr.records(t) {
		if record["level"] == "WARN" {
			t.Fatalf("不應有 Warn 記錄：%v", record)
		}
	}
}

// stopReading 送出大量掛單，只讀第一批回報確認訊息已受理，之後不再讀取。
func stopReading(t *testing.T, s *service) *client {
	t.Helper()
	c := s.open(t, smallWindows()...)
	if err := c.stream.Send(buys(unreadOrders)); err != nil {
		t.Fatalf("送出訂單：%v", err)
	}
	if _, err := c.stream.Recv(); err != nil {
		t.Fatalf("接收回報：%v", err)
	}
	return c
}

// crossingOrders 是 n 張同價、賣買交錯的限價單，每兩張成交一次。
func crossingOrders(n int) *matchingv1.TradeRequest {
	request := buys(n)
	for i := 0; i < n; i += 2 {
		request.Commands[i].GetNewOrder().Side = matchingv1.Side_SIDE_SELL
	}
	return request
}

func testNoNewStream(t *testing.T) {
	// 每張訂單有受理與成交兩筆回報，共 28 萬筆，超過暫停門檻。
	const orders = 140_000
	s := startService(t)
	conn := dialService(t, s, smallWindows()...)
	ctx, cancel := context.WithTimeout(context.Background(), 6*timeout)
	defer cancel()
	stream, err := matchingv1.NewMatchingServiceClient(conn).Trade(ctx)
	if err != nil {
		t.Fatal(err)
	}
	busy := &client{t: t, stream: stream, cancel: cancel}
	if err := stream.Send(crossingOrders(orders)); err != nil {
		t.Fatalf("送出訂單：%v", err)
	}
	s.stderr.await(t, "暫停處理指令")

	s.cancel()
	awaitRefused(t, s.address)

	for name, conn := range map[string]*grpc.ClientConn{"既有的連線": conn, "新的連線": dialService(t, s)} {
		late, err := matchingv1.NewMatchingServiceClient(conn).Trade(ctx)
		if err == nil {
			// 送出失敗時，串流狀態由 Recv 取得。
			_ = late.Send(buys(1))
			var response *matchingv1.TradeResponse
			response, err = late.Recv()
			if err == nil {
				t.Fatalf("%s：停止後仍收到回報 %v", name, response.GetReports())
			}
		}
		if status.Code(err) != codes.Unavailable {
			t.Fatalf("%s：新串流的狀態 %v，want Unavailable", name, err)
		}
	}

	accepted, trades := 0, 0
	filled := make(map[uint64]bool, orders)
	for accepted+trades < 2*orders {
		response, err := stream.Recv()
		if err != nil {
			t.Fatalf("收到受理 %d、成交 %d 後結束：%v", accepted, trades, err)
		}
		for _, report := range response.GetReports() {
			switch {
			case report.GetAccepted() != nil:
				accepted++
				if report.GetClientRef() != uint64(accepted) {
					t.Fatalf("受理回報順序錯誤：第 %d 筆是 client_ref %d", accepted, report.GetClientRef())
				}
			case report.GetTrade() != nil:
				trades++
				if report.GetTrade().GetRemaining() != 0 || filled[report.GetOrderId()] {
					t.Fatalf("成交回報不符：%v", report)
				}
				filled[report.GetOrderId()] = true
			default:
				t.Fatalf("非預期的回報：%v", report)
			}
		}
	}
	if accepted != orders || trades != orders {
		t.Fatalf("受理 %d、成交 %d，want 各 %d", accepted, trades, orders)
	}
	busy.expectStopped()
	s.awaitRun(t, stopDeadline)
}

func testIdleStream(t *testing.T, halfClose bool) {
	s := startService(t)
	c := s.open(t)
	c.exchange(1)
	if halfClose {
		if err := c.stream.CloseSend(); err != nil {
			t.Fatal(err)
		}
	}

	s.cancel()
	s.awaitRun(t, 2*time.Second)
	c.expectStopped()
	expectNoWarn(t, s)
}

func testForcedStop(t *testing.T) {
	s := startService(t)
	stopReading(t, s)
	idle := s.open(t)
	idle.exchange(1)

	started := time.Now()
	s.cancel()
	idle.expectStopped()
	if elapsed := time.Since(started); elapsed >= stopDeadline {
		t.Fatalf("閒置串流在停止後 %v 才結束，want 早於 %v", elapsed, stopDeadline)
	}
	s.awaitRun(t, stopDeadline+stopGrace)
	if elapsed := time.Since(started); elapsed < stopDeadline {
		t.Fatalf("run 在停止後 %v 返回，want 不早於 %v", elapsed, stopDeadline)
	}

	var warned, ended, stopped int
	for _, record := range s.stderr.records(t) {
		switch {
		case record["level"] == "WARN":
			if record["msg"] != msgForced || record["streams"] != "1" {
				t.Fatalf("Warn 記錄 %v，want「%s」且 streams=1", record, msgForced)
			}
			warned++
		case record["msg"] == "串流結束":
			if record["reason"] != msgStopped || stopped != 0 {
				t.Fatalf("串流結束記錄原因或順序錯誤：%s", s.stderr.String())
			}
			ended++
		case record["msg"] == msgStopped:
			stopped++
		}
	}
	if warned != 1 || ended != 2 || stopped != 1 {
		t.Fatalf("Warn %d、串流結束 %d、服務停止 %d，want 1、2、1：%s", warned, ended, stopped, s.stderr.String())
	}
}

func testCancelWhileStopping(t *testing.T) {
	s := startService(t)
	c := stopReading(t, s)

	s.cancel()
	awaitRefused(t, s.address)
	select {
	case err := <-s.result:
		t.Fatalf("還有回報無法送出，run 卻已返回：%v", err)
	case <-time.After(500 * time.Millisecond):
	}
	c.cancel()
	s.awaitRun(t, stopDeadline/2)
	expectNoWarn(t, s)
}

func testSilentConnection(t *testing.T) {
	s := startService(t)
	silent, err := net.Dial("tcp", s.address)
	if err != nil {
		t.Fatal(err)
	}
	defer silent.Close()
	// 連線依序受理，之後的連線能下單代表前一條已進入交握。
	s.open(t).exchange(1)

	s.cancel()
	s.awaitRun(t, stopDeadline+stopGrace)
}
