package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"strings"
	"sync"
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
	logStarted     = "串流開始"
	logEnded       = "串流結束"
	logInterrupted = "串流中斷"
	logPaused      = "暫停處理指令"
)

// logRecorder 以 JSON 格式收集記錄，可併發讀寫。
type logRecorder struct {
	mu     sync.Mutex
	buffer bytes.Buffer
}

func (r *logRecorder) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.buffer.Write(p)
}

func (r *logRecorder) logger() *slog.Logger {
	return slog.New(slog.NewJSONHandler(r, nil))
}

// records 依寫入順序回傳訊息為 message 的記錄。
func (r *logRecorder) records(t *testing.T, message string) []map[string]any {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	var found []map[string]any
	for line := range strings.Lines(r.buffer.String()) {
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("記錄格式錯誤 %q：%v", line, err)
		}
		if record["msg"] == message {
			found = append(found, record)
		}
	}
	return found
}

// only 斷言訊息為 message 的記錄剛好一行且層級為 level。
func (r *logRecorder) only(t *testing.T, message, level string) map[string]any {
	t.Helper()
	records := r.records(t, message)
	if len(records) != 1 {
		t.Fatalf("「%s」記錄 %d 行，want 1：%v", message, len(records), records)
	}
	if records[0]["level"] != level {
		t.Fatalf("「%s」記錄層級 %v，want %s", message, records[0]["level"], level)
	}
	return records[0]
}

// await 等到訊息為 message 的記錄達到 n 行。
func (r *logRecorder) await(t *testing.T, message string, n int) []map[string]any {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		records := r.records(t, message)
		if len(records) >= n {
			return records
		}
		if time.Now().After(deadline) {
			t.Fatalf("「%s」記錄 %d 行，want %d", message, len(records), n)
		}
		time.Sleep(time.Millisecond)
	}
}

// TestStreamLog 驗證 F261229420-AC002、F261229420-AC003、F261229420-AC004。
func TestStreamLog(t *testing.T) {
	t.Run("F261229420-AC002 客戶端取消", func(t *testing.T) {
		testStreamEnd(t, "客戶端取消", func(tr *trader, _ *server.Server, _ *grpc.Server) {
			tr.cancel()
		})
	})

	t.Run("F261229420-AC002 服務停止", func(t *testing.T) {
		testStreamEnd(t, "服務停止", func(_ *trader, s *server.Server, grpcServer *grpc.Server) {
			s.NotifyStop()
			grpcServer.Stop()
		})
	})

	t.Run("F261229420-AC003 暫停處理指令時留下記錄且不洗版", testPauseLog)

	t.Run("F261229420-AC004 客戶端停止讀取回報", func(t *testing.T) {
		const orders = 50_000
		recorder := &logRecorder{}
		c, _ := newFakeCase(t, server.Config{
			MaxPendingReports: pendingLimit,
			StallTimeout:      200 * time.Millisecond,
			Logger:            recorder.logger(),
		})

		c.send(orderBatch(1, orders, btc, buy, 2, 1)...)
		interrupted(t, c, recorder, "客戶端停止讀取回報")
	})

	t.Run("F261229420-AC004 待送回報超過上限", func(t *testing.T) {
		recorder := &logRecorder{}
		c, _ := newFakeCase(t, server.Config{MaxPendingReports: pendingLimit, Logger: recorder.logger()})

		for placed := 0; placed <= pendingLimit; placed += 1000 {
			n := min(1000, pendingLimit+1-placed)
			c.send(orderBatch(placed+1, n, btc, sell, 100, 1)...)
			c.drain(n)
		}
		c.produce(4000)
		c.awaitSend()
		c.produce(6001)
		interrupted(t, c, recorder, "待送回報超過上限")
	})
}

// interrupted 等假串流被中斷，斷言中斷記錄與結束記錄的編號、原因相同。
func interrupted(t *testing.T, c *pendingCase, recorder *logRecorder, reason string) {
	t.Helper()
	select {
	case err := <-c.done:
		if status.Code(err) != codes.ResourceExhausted || status.Convert(err).Message() != reason {
			t.Fatalf("串流結束狀態 %v，want ResourceExhausted「%s」", err, reason)
		}
	case <-time.After(timeout):
		t.Fatal("串流沒有中斷")
	}

	started := recorder.only(t, logStarted, "INFO")
	warning := recorder.only(t, logInterrupted, "WARN")
	ended := recorder.only(t, logEnded, "INFO")
	if started["stream"] == nil || warning["stream"] != started["stream"] || ended["stream"] != started["stream"] {
		t.Fatalf("串流編號不一致：開始 %v、中斷 %v、結束 %v", started["stream"], warning["stream"], ended["stream"])
	}
	if warning["reason"] != reason || ended["reason"] != reason {
		t.Fatalf("原因：中斷 %v、結束 %v，want %s", warning["reason"], ended["reason"], reason)
	}
}

// testStreamEnd 透過真實連線送出 3 則請求後以 finish 結束串流，檢查開始與結束記錄。
func testStreamEnd(t *testing.T, reason string, finish func(*trader, *server.Server, *grpc.Server)) {
	engine, err := matching.NewEngine([]string{btc})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(engine.Close)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	returned := make(chan struct{}, 1)
	grpcServer := grpc.NewServer(grpc.StreamInterceptor(
		func(srv any, stream grpc.ServerStream, _ *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
			defer func() { returned <- struct{}{} }()
			return handler(srv, stream)
		}))
	recorder := &logRecorder{}
	s := server.New(engine, server.Config{Logger: recorder.logger()})
	matchingv1.RegisterMatchingServiceServer(grpcServer, s)
	go grpcServer.Serve(listener)
	t.Cleanup(grpcServer.Stop)

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	t.Cleanup(cancel)
	stream, err := dial(t, listener.Addr().String()).Trade(ctx)
	if err != nil {
		t.Fatal(err)
	}
	tr := &trader{t: t, stream: stream, cancel: cancel}
	for range 3 {
		tr.place(btc, buy, minPrice, 1)
	}
	finish(tr, s, grpcServer)
	select {
	case <-returned:
	case <-time.After(timeout):
		t.Fatal("串流沒有結束")
	}

	started := recorder.only(t, logStarted, "INFO")
	ended := recorder.only(t, logEnded, "INFO")
	if started["stream"] == nil || ended["stream"] != started["stream"] {
		t.Fatalf("串流編號：開始 %v、結束 %v", started["stream"], ended["stream"])
	}
	for _, record := range []map[string]any{started, ended} {
		if address, _ := record["peer"].(string); !strings.HasPrefix(address, "127.0.0.1:") {
			t.Fatalf("來源位址 %v，want 127.0.0.1 的位址", record["peer"])
		}
	}
	if duration, _ := ended["duration"].(float64); duration <= 0 {
		t.Fatalf("持續時間 %v，want 大於 0", ended["duration"])
	}
	if ended["requests"] != float64(3) || ended["reason"] != reason {
		t.Fatalf("請求數 %v、原因 %v，want 3、%s", ended["requests"], ended["reason"], reason)
	}
	if records := recorder.records(t, logInterrupted); len(records) != 0 {
		t.Fatalf("不應有中斷記錄：%v", records)
	}
}

func testPauseLog(t *testing.T) {
	const (
		orders = 50_000
		// pauses 是第一次暫停後，1 秒內再觸發的暫停次數。
		pauses = 5
	)
	recorder := &logRecorder{}
	c, _ := newFakeCase(t, server.Config{MaxPendingReports: pendingLimit, Logger: recorder.logger()})

	c.send(orderBatch(1, orders, btc, buy, 2, 1)...)
	c.awaitSend()
	recorder.await(t, logPaused, 1)
	// 每放行一次 Send 就空出一批額度，接收端用完後再次暫停。
	again := func() {
		c.releaseSend()
		c.awaitSend()
		c.running(100 * time.Millisecond)
	}
	for range pauses {
		again()
	}
	first := recorder.only(t, logPaused, "WARN")
	if first["stream"] == nil || first["stream"] != recorder.only(t, logStarted, "INFO")["stream"] {
		t.Fatalf("暫停記錄的串流編號不符：%v", first)
	}
	if first["suppressed"] != float64(0) {
		t.Fatalf("第一行的略過筆數 %v，want 0", first["suppressed"])
	}

	c.running(time.Second)
	again()
	records := recorder.await(t, logPaused, 2)
	if len(records) != 2 || records[1]["level"] != "WARN" || records[1]["stream"] != first["stream"] {
		t.Fatalf("1 秒後的暫停記錄不符：%v", records)
	}
	if records[1]["suppressed"] != float64(pauses) {
		t.Fatalf("略過筆數 %v，want %d", records[1]["suppressed"], pauses)
	}
}
