package server_test

import (
	"encoding/json"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	matchingv1 "tradematching/api/matching/v1"
	"tradematching/internal/server"
)

const (
	logRequest = "請求完成"
	logSlow    = "慢請求"
)

// phaseNames 是一則請求的六個階段。
var phaseNames = []string{"validate", "backpressure", "queue", "match", "deliver", "send"}

func (r *logRecorder) debugLogger() *slog.Logger {
	return slog.New(slog.NewJSONHandler(r, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

func (r *logRecorder) text() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.buffer.String()
}

// messages 依寫入順序回傳各行記錄的訊息。
func (r *logRecorder) messages(t *testing.T) []string {
	t.Helper()
	var messages []string
	for line := range strings.Lines(r.text()) {
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("記錄格式錯誤 %q：%v", line, err)
		}
		message, _ := record["msg"].(string)
		messages = append(messages, message)
	}
	return messages
}

// observed 回傳開啟觀測、慢請求門檻為 slow 的設定。
func observed(recorder *logRecorder, slow time.Duration) server.Config {
	return server.Config{Logger: recorder.debugLogger(), Observe: &server.ObserveConfig{SlowRequest: slow}}
}

// duration 取出記錄中名為 key 的耗時。
func duration(t *testing.T, record map[string]any, key string) time.Duration {
	t.Helper()
	value, ok := record[key].(float64)
	if !ok {
		t.Fatalf("記錄缺少耗時 %s：%v", key, record)
	}
	return time.Duration(value)
}

// checkPhases 斷言各階段與總時間都存在、不是負數，且合計不超過總時間。
func checkPhases(t *testing.T, record map[string]any) {
	t.Helper()
	total, sum := duration(t, record, "total"), time.Duration(0)
	for _, name := range phaseNames {
		phase := duration(t, record, name)
		if phase < 0 || phase > total {
			t.Fatalf("%s 耗時 %v，want 介於 0 與總時間 %v 之間", name, phase, total)
		}
		sum += phase
	}
	if sum > total {
		t.Fatalf("各階段合計 %v 超過總時間 %v：%v", sum, total, record)
	}
}

func checkCounts(t *testing.T, record map[string]any, commands, rejected, trades int) {
	t.Helper()
	if record["commands"] != float64(commands) || record["rejected"] != float64(rejected) ||
		record["trades"] != float64(trades) {
		t.Fatalf("指令數 %v、拒絕數 %v、成交筆數 %v，want %d、%d、%d",
			record["commands"], record["rejected"], record["trades"], commands, rejected, trades)
	}
}

// TestObserve 驗證 F261229890-AC001、F261229890-AC002、F261229890-AC003、
// F261229890-AC004、F261229890-AC005、F261229890-AC006、F261229890-AC008。
func TestObserve(t *testing.T) {
	t.Run("F261229890-AC001 每則請求都列出各階段耗時", testObservePhases)
	t.Run("F261229890-AC001 不含指令的請求不等待傳送", testObserveEmptyRequests)

	for _, row := range []struct {
		name string
		slow time.Duration
		want int
	}{
		{"F261229890-AC002 門檻 1 奈秒", time.Nanosecond, 1},
		{"F261229890-AC002 門檻 1 小時", time.Hour, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			recorder := &logRecorder{}
			s, _ := startWith(t, observed(recorder, row.slow))
			s.trader(t).place(btc, buy, minPrice, 1)

			recorder.await(t, logRequest, 1)
			// 慢請求記錄緊接在請求記錄之後寫入。
			if row.want > 0 {
				recorder.await(t, logSlow, row.want)
				recorder.only(t, logSlow, "WARN")
				return
			}
			time.Sleep(50 * time.Millisecond)
			if records := recorder.records(t, logSlow); len(records) != 0 {
				t.Fatalf("不應有慢請求記錄：%v", records)
			}
		})
	}

	t.Run("F261229890-AC003 客戶端讀取太慢時指出最慢的階段", testObserveBackpressure)
	t.Run("F261229890-AC004 連續的慢請求不會洗版", testObserveThrottle)

	t.Run("F261229890-AC005 停止讀取滿期限而中斷", func(t *testing.T) {
		const orders = 50_000
		recorder := &logRecorder{}
		config := observed(recorder, 100*time.Millisecond)
		config.MaxPendingReports, config.StallTimeout = pendingLimit, 200*time.Millisecond
		c, _ := newFakeCase(t, config)

		c.send(orderBatch(1, orders, btc, buy, 2, 1)...)
		interrupted(t, c, recorder, "客戶端停止讀取回報")
		record := incomplete(t, recorder)
		if waited := duration(t, record, "backpressure"); waited < 150*time.Millisecond {
			t.Fatalf("backpressure %v，want 至少 150ms", waited)
		}
	})

	t.Run("F261229890-AC005 待送回報超過上限而中斷", func(t *testing.T) {
		// 受理與成交回報合計要超過上限，賣單須多於上限的一半。
		const sells = 6000
		recorder := &logRecorder{}
		config := observed(recorder, 100*time.Millisecond)
		config.MaxPendingReports = pendingLimit
		c, _ := newFakeCase(t, config)

		c.send(orderBatch(1, sells, btc, sell, 100, 1)...)
		c.awaitSend()
		c.running(150 * time.Millisecond)
		c.produce(pendingLimit - sells + 1)
		interrupted(t, c, recorder, "待送回報超過上限")
		record := incomplete(t, recorder)
		checkCounts(t, record, sells, 0, 0)
		if waited := duration(t, record, "send"); waited < 100*time.Millisecond {
			t.Fatalf("send %v，want 至少 100ms", waited)
		}
	})

	t.Run("F261229890-AC005 等待額度時客戶端取消", func(t *testing.T) {
		const orders = 50_000
		recorder := &logRecorder{}
		config := observed(recorder, 100*time.Millisecond)
		config.MaxPendingReports, config.StallTimeout = pendingLimit, time.Minute
		c, cancel := newFakeCase(t, config)

		c.send(orderBatch(1, orders, btc, buy, 2, 1)...)
		c.awaitSend()
		c.running(200 * time.Millisecond)
		cancel()
		select {
		case <-c.done:
		case <-time.After(timeout):
			t.Fatal("取消後 Trade 沒有返回")
		}
		record := incomplete(t, recorder)
		if waited := duration(t, record, "backpressure"); waited < 150*time.Millisecond {
			t.Fatalf("backpressure %v，want 至少 150ms", waited)
		}
	})

	t.Run("F261229890-AC006 開啟觀測不影響回報", testObserveSameReports)

	t.Run("F261229890-AC008 未知交易對的名稱不寫入記錄", func(t *testing.T) {
		const unknown = "DOGE-USDT"
		recorder := &logRecorder{}
		s, _ := startWith(t, observed(recorder, time.Nanosecond))
		tr := s.trader(t)

		tr.send(command(1, unknown, buy, 100, 1))
		tr.expect(rejected(1, unknown, matchingv1.RejectReason_REJECT_REASON_UNKNOWN_SYMBOL))
		recorder.await(t, logSlow, 1)

		checkCounts(t, recorder.only(t, logRequest, "DEBUG"), 1, 1, 0)
		if text := recorder.text(); strings.Contains(text, unknown) {
			t.Fatalf("記錄包含未知交易對的名稱：%s", text)
		}
	})
}

// incomplete 斷言被中斷的請求各有一行請求記錄與慢請求記錄，都標示未完成且早於串流結束，
// 回傳慢請求記錄。
func incomplete(t *testing.T, recorder *logRecorder) map[string]any {
	t.Helper()
	request := recorder.only(t, logRequest, "DEBUG")
	slow := recorder.only(t, logSlow, "WARN")
	for _, record := range []map[string]any{request, slow} {
		if record["incomplete"] != true {
			t.Fatalf("沒有標示未完成：%v", record)
		}
		checkPhases(t, record)
	}
	messages := recorder.messages(t)
	ended := slices.Index(messages, logEnded)
	if slices.Index(messages, logRequest) > ended || slices.Index(messages, logSlow) > ended {
		t.Fatalf("請求記錄晚於串流結束：%v", messages)
	}
	return slow
}

func testObservePhases(t *testing.T) {
	recorder := &logRecorder{}
	s, _ := startWith(t, observed(recorder, 0))
	tr := s.trader(t)

	tr.send(
		command(901, btc, sell, 7700, 33),
		command(902, btc, buy, 7700, 33),
		command(903, btc, buy, 7700, 0))
	tr.take(5)
	record := recorder.await(t, logRequest, 1)[0]
	if record["level"] != "DEBUG" || record["stream"] == nil {
		t.Fatalf("記錄層級或串流編號不符：%v", record)
	}
	checkCounts(t, record, 3, 1, 1)
	checkPhases(t, record)
	if duration(t, record, "backpressure") != 0 {
		t.Fatalf("backpressure %v，want 0", record["backpressure"])
	}
	if _, ok := record["incomplete"]; ok {
		t.Fatalf("已完成的請求不應標示未完成：%v", record)
	}
	for _, key := range []string{"price", "quantity", "client_ref"} {
		if _, ok := record[key]; ok {
			t.Fatalf("記錄不應包含 %s：%v", key, record)
		}
	}

	// 跨兩個交易對，另撤一張不存在的訂單。
	tr.send(
		command(1, btc, sell, 100, 1),
		command(2, eth, sell, 100, 1),
		command(3, btc, buy, 100, 1),
		command(4, eth, buy, 100, 1),
		cancelCommand(5, btc, 1<<40))
	tr.take(9)
	record = recorder.await(t, logRequest, 2)[1]
	checkCounts(t, record, 5, 1, 2)
	checkPhases(t, record)
	symbols, _ := record["symbols"].([]any)
	if !slices.Equal(symbols, []any{btc, eth}) {
		t.Fatalf("交易對 %v，want %s、%s", record["symbols"], btc, eth)
	}
}

// testObserveEmptyRequests 擋住 Send 後連續送出不含指令的請求。這些請求沒有回報要寫，
// 應立即完成，否則會在待送回報上限之外無限累積。
func testObserveEmptyRequests(t *testing.T) {
	const requests = 100
	recorder := &logRecorder{}
	c, _ := newFakeCase(t, observed(recorder, time.Hour))

	c.send(command(1, btc, buy, minPrice, 1))
	first := c.awaitSend()

	for range requests {
		c.send()
	}
	for _, record := range recorder.await(t, logRequest, requests) {
		checkCounts(t, record, 0, 0, 0)
		checkPhases(t, record)
		if duration(t, record, "send") != 0 {
			t.Fatalf("send %v，want 0", record["send"])
		}
	}

	// 仍有回報未寫入的請求要到 Send 放行後才完成。
	c.releaseSend()
	c.drain(1 - len(first))
	checkCounts(t, recorder.await(t, logRequest, requests+1)[requests], 1, 0, 0)
}

func testObserveBackpressure(t *testing.T) {
	const orders = 50_000
	recorder := &logRecorder{}
	config := observed(recorder, 100*time.Millisecond)
	config.MaxPendingReports = pendingLimit
	c, _ := newFakeCase(t, config)

	c.send(orderBatch(1, orders, btc, buy, 2, 1)...)
	first := c.awaitSend()
	c.running(600 * time.Millisecond)
	c.releaseSend()
	c.drain(orders - len(first))

	recorder.await(t, logSlow, 1)
	record := recorder.only(t, logSlow, "WARN")
	checkPhases(t, record)
	if waited := duration(t, record, "backpressure"); waited < 400*time.Millisecond {
		t.Fatalf("backpressure %v，want 至少 400ms", waited)
	}
	slowest, _ := record["slowest_phase"].(string)
	if !slices.Contains(phaseNames, slowest) {
		t.Fatalf("slowest_phase %q 不是任何階段", slowest)
	}
	for _, name := range phaseNames {
		if duration(t, record, name) > duration(t, record, slowest) {
			t.Fatalf("slowest_phase 為 %s，但 %s 耗時更長：%v", slowest, name, record)
		}
	}
}

func testObserveThrottle(t *testing.T) {
	const requests = 50
	recorder := &logRecorder{}
	c, _ := newFakeCase(t, observed(recorder, time.Nanosecond))

	place := func(ref int) {
		c.send(command(uint64(ref), btc, buy, minPrice, 1))
		c.drain(1)
		recorder.await(t, logRequest, ref)
	}
	started := time.Now()
	for i := range requests {
		place(i + 1)
	}
	if elapsed := time.Since(started); elapsed >= time.Second {
		t.Fatalf("%d 則請求花了 %v，無法驗證 1 秒內的節流", requests, elapsed)
	}
	recorder.only(t, logSlow, "WARN")

	c.running(1100 * time.Millisecond)
	place(requests + 1)
	records := recorder.await(t, logSlow, 2)
	if len(records) != 2 || records[0]["suppressed"] != float64(0) || records[1]["suppressed"] != float64(requests-1) {
		t.Fatalf("慢請求記錄不符：%v", records)
	}
}

func testObserveSameReports(t *testing.T) {
	// run 對服務送出固定的指令序列，回傳依序收到的回報。
	run := func(t *testing.T, config server.Config) []*matchingv1.Report {
		s, _ := startWith(t, config)
		tr := s.trader(t)
		tr.send(
			command(1, btc, sell, 100, 5),
			command(2, btc, buy, 100, 2),
			command(3, btc, buy, 100, 0),
			command(4, "DOGE-USDT", buy, 100, 1))
		// 兩筆拒絕、兩筆受理、兩筆成交。
		reports := tr.take(6)
		var resting uint64
		for _, report := range reports {
			if report.GetAccepted() != nil && report.GetClientRef() == 1 {
				resting = report.GetOrderId()
			}
		}
		tr.send(cancelCommand(5, btc, resting), cancelCommand(6, btc, 1<<40))
		return append(reports, tr.take(2)...)
	}

	off, on := &logRecorder{}, &logRecorder{}
	want := run(t, server.Config{Logger: off.debugLogger()})
	got := run(t, observed(on, time.Nanosecond))
	if !slices.EqualFunc(got, want, func(a, b *matchingv1.Report) bool { return proto.Equal(a, b) }) {
		t.Fatalf("回報不同\n開啟：%v\n關閉：%v", got, want)
	}
	on.await(t, logRequest, 2)
	on.await(t, logSlow, 1)
	if len(off.records(t, logRequest)) != 0 || len(off.records(t, logSlow)) != 0 {
		t.Fatalf("關閉時不應有逐請求與慢請求記錄：%s", off.text())
	}
}
