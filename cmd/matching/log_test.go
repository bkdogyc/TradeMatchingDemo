package main

import (
	"bytes"
	"context"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	matchingv1 "tradematching/api/matching/v1"
)

// output 收集服務的輸出，可併發讀寫。
type output struct {
	mu     sync.Mutex
	buffer bytes.Buffer
}

func (o *output) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.buffer.Write(p)
}

func (o *output) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.buffer.String()
}

// records 依寫入順序解析 slog 文字格式的記錄。
func (o *output) records(t *testing.T) []map[string]string {
	t.Helper()
	var records []map[string]string
	for line := range strings.Lines(o.String()) {
		record := map[string]string{}
		for rest := strings.TrimSuffix(line, "\n"); rest != ""; rest = strings.TrimPrefix(rest, " ") {
			key, value, ok := strings.Cut(rest, "=")
			if !ok {
				t.Fatalf("記錄格式錯誤 %q", line)
			}
			if quoted, err := strconv.QuotedPrefix(value); err == nil {
				rest = value[len(quoted):]
				value, _ = strconv.Unquote(quoted)
			} else if end := strings.IndexByte(value, ' '); end >= 0 {
				value, rest = value[:end], value[end:]
			} else {
				rest = ""
			}
			record[key] = value
		}
		records = append(records, record)
	}
	return records
}

// await 等到出現訊息為 message 的記錄。
func (o *output) await(t *testing.T, message string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		for _, record := range o.records(t) {
			if record["msg"] == message {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("沒有「%s」記錄：%s", message, o.String())
		}
		time.Sleep(time.Millisecond)
	}
}

type service struct {
	address        string
	stdout, stderr *output
	cancel         context.CancelFunc
	result         chan error
}

// startService 經由 run 啟動服務，等到開始監聽後返回。
func startService(t *testing.T, args ...string) *service {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	s := &service{stdout: &output{}, stderr: &output{}, cancel: cancel, result: make(chan error, 1)}
	args = append([]string{"-listen", "127.0.0.1:0", "-symbols", "BTC-USDT"}, args...)
	go func() { s.result <- run(ctx, args, s.stdout, s.stderr) }()

	deadline := time.Now().Add(timeout)
	for {
		if line, _, ok := strings.Cut(s.stdout.String(), "\n"); ok {
			s.address = strings.TrimPrefix(line, "listening on ")
			return s
		}
		select {
		case err := <-s.result:
			t.Fatalf("run 提前結束：%v", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("服務沒有開始監聽")
		}
		time.Sleep(time.Millisecond)
	}
}

// stop 要求服務停止並等 run 返回。
func (s *service) stop(t *testing.T) {
	t.Helper()
	s.cancel()
	select {
	case err := <-s.result:
		if err != nil {
			t.Fatalf("run 結束時回錯：%v", err)
		}
	case <-time.After(timeout):
		t.Fatal("run 沒有在取消後結束")
	}
}

type client struct {
	t      *testing.T
	stream grpc.BidiStreamingClient[matchingv1.TradeRequest, matchingv1.TradeResponse]
	cancel context.CancelFunc
}

func (s *service) open(t *testing.T, options ...grpc.DialOption) *client {
	t.Helper()
	options = append(options, grpc.WithTransportCredentials(insecure.NewCredentials()))
	conn, err := grpc.NewClient(s.address, options...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 6*timeout)
	t.Cleanup(cancel)
	stream, err := matchingv1.NewMatchingServiceClient(conn).Trade(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return &client{t: t, stream: stream, cancel: cancel}
}

// buys 是 n 張不會成交的限價買單，每張產生一筆受理回報。
func buys(n int) *matchingv1.TradeRequest {
	request := &matchingv1.TradeRequest{Commands: make([]*matchingv1.Command, n)}
	for i := range request.Commands {
		request.Commands[i] = &matchingv1.Command{
			ClientRef: uint64(i + 1),
			Symbol:    "BTC-USDT",
			Action: &matchingv1.Command_NewOrder{
				NewOrder: &matchingv1.NewOrder{Side: matchingv1.Side_SIDE_BUY, Price: 100, Quantity: 1},
			},
		}
	}
	return request
}

// exchange 送出 n 則各含一張訂單的請求，並讀完所有回報。
func (c *client) exchange(n int) {
	c.t.Helper()
	for range n {
		if err := c.stream.Send(buys(1)); err != nil {
			c.t.Fatalf("送出訂單：%v", err)
		}
	}
	for received := 0; received < n; {
		response, err := c.stream.Recv()
		if err != nil {
			c.t.Fatalf("接收回報：%v", err)
		}
		received += len(response.GetReports())
	}
}

// TestLog 驗證 F261229420-AC001、F261229420-AC002、F261229420-AC005、
// F261229420-AC006、F261229420-AC007。
func TestLog(t *testing.T) {
	t.Run("F261229420-AC001 啟動與停止都有記錄", testServiceLog)
	t.Run("F261229420-AC002 客戶端取消", func(t *testing.T) {
		testStreamRecords(t, "客戶端取消", func(s *service, c *client) {
			c.cancel()
			s.stderr.await(t, "串流結束")
			s.stop(t)
		})
	})
	t.Run("F261229420-AC002 服務停止", func(t *testing.T) {
		testStreamRecords(t, "服務停止", func(s *service, _ *client) {
			s.stop(t)
		})
	})
	t.Run("F261229420-AC005 記錄層級", testLogLevel)
	t.Run("F261229420-AC006 無法辨識的記錄層級", testInvalidLogLevel)
	t.Run("F261229420-AC007 正常處理的請求不產生記錄", testQuietRequests)
}

func testServiceLog(t *testing.T) {
	s := startService(t)
	s.stop(t)

	records := s.stderr.records(t)
	if len(records) != 2 ||
		records[0]["msg"] != "服務啟動" || records[0]["level"] != "INFO" ||
		records[1]["msg"] != "服務停止" || records[1]["level"] != "INFO" {
		t.Fatalf("stderr %q，want 依序為服務啟動與服務停止", s.stderr.String())
	}
	if want := "listening on " + s.address + "\n"; s.stdout.String() != want {
		t.Fatalf("stdout %q，want %q", s.stdout.String(), want)
	}
}

// testStreamRecords 送出 3 則請求後以 finish 結束串流與服務，檢查記錄內容與順序。
func testStreamRecords(t *testing.T, reason string, finish func(*service, *client)) {
	s := startService(t)
	c := s.open(t)
	c.exchange(3)
	finish(s, c)

	records := s.stderr.records(t)
	var messages []string
	for _, record := range records {
		messages = append(messages, record["msg"])
		if record["level"] != "INFO" {
			t.Fatalf("記錄層級 %v，want INFO：%v", record["level"], record)
		}
	}
	// 串流結束的記錄必須早於服務停止的記錄。
	if got, want := strings.Join(messages, ","), "服務啟動,串流開始,串流結束,服務停止"; got != want {
		t.Fatalf("記錄順序 %s，want %s", got, want)
	}
	started, ended := records[1], records[2]
	if started["stream"] == "" || ended["stream"] != started["stream"] {
		t.Fatalf("串流編號：開始 %q、結束 %q", started["stream"], ended["stream"])
	}
	if !strings.HasPrefix(started["peer"], "127.0.0.1:") {
		t.Fatalf("來源位址 %q，want 127.0.0.1 的位址", started["peer"])
	}
	if duration, err := time.ParseDuration(ended["duration"]); err != nil || duration <= 0 {
		t.Fatalf("持續時間 %q，want 大於 0", ended["duration"])
	}
	if ended["requests"] != "3" || ended["reason"] != reason {
		t.Fatalf("請求數 %q、原因 %q，want 3、%s", ended["requests"], ended["reason"], reason)
	}
}

func testLogLevel(t *testing.T) {
	const (
		window = 65535
		// 待送回報的預設上限是 262144，送出超過它的訂單讓服務暫停處理指令。
		batches, perBatch = 30, 10_000
		// stalled 要長於預設的 10 秒停止讀取期限加上填滿佇列的時間。
		stalled = 18 * time.Second
	)
	for _, test := range []struct {
		name       string
		args       []string
		info, warn bool
	}{
		{"未指定", nil, true, true},
		{"info", []string{"-log-level", "info"}, true, true},
		{"warn", []string{"-log-level", "warn"}, false, true},
		{"error", []string{"-log-level", "error"}, false, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			s := startService(t, test.args...)

			normal := s.open(t)
			normal.exchange(1)
			normal.cancel()

			// 固定的小接收視窗，讓沒被讀取的回報堆在服務端。
			slow := s.open(t, grpc.WithInitialWindowSize(window), grpc.WithInitialConnWindowSize(window))
			sent := make(chan struct{})
			go func() {
				defer close(sent)
				for range batches {
					if slow.stream.Send(buys(perBatch)) != nil {
						return
					}
				}
			}()
			time.Sleep(stalled)
			var err error
			for err == nil {
				_, err = slow.stream.Recv()
			}
			if status.Code(err) != codes.ResourceExhausted || status.Convert(err).Message() != "客戶端停止讀取回報" {
				t.Fatalf("慢速串流結束狀態 %v，want ResourceExhausted「客戶端停止讀取回報」", err)
			}
			<-sent
			s.stop(t)

			levels := map[string]int{}
			for _, record := range s.stderr.records(t) {
				levels[record["level"]]++
			}
			if (levels["INFO"] > 0) != test.info || (levels["WARN"] > 0) != test.warn {
				t.Fatalf("各層級行數 %v，want Info %v、Warn %v：%s", levels, test.info, test.warn, s.stderr.String())
			}
		})
	}
}

func testInvalidLogLevel(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	stdout, stderr := &output{}, &output{}
	err := run(ctx, []string{"-listen", "127.0.0.1:0", "-symbols", "BTC-USDT", "-log-level", "verbose"}, stdout, stderr)
	if err == nil || !strings.Contains(err.Error(), "記錄層級") || !strings.Contains(err.Error(), "verbose") {
		t.Fatalf("run 回傳 %v，want 記錄層級無效", err)
	}
	if stdout.String() != "" {
		t.Fatalf("服務不應開始監聽：%q", stdout.String())
	}
}

func testQuietRequests(t *testing.T) {
	s := startService(t, "-log-level", "debug")
	c := s.open(t)
	s.stderr.await(t, "串流開始")
	before := s.stderr.String()

	c.exchange(100)

	if after := s.stderr.String(); after != before {
		t.Fatalf("處理請求期間新增了記錄：%q", strings.TrimPrefix(after, before))
	}
	s.stop(t)
}
