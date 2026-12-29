package main

import (
	"os"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestStopNotes 驗證 F261229473-AC004、F261229473-AC005。
func TestStopNotes(t *testing.T) {
	t.Run("F261229473-AC004 第二次停止訊號不略過觀測資料的送出", testSecondSignalExports)
	t.Run("F261229473-AC005 停止說明與實際行為一致", testStopNotesDocs)
}

func testSecondSignalExports(t *testing.T) {
	received := startCollector(t)
	s, process, exited := startProcess(t, "-observe", "-shutdown-timeout", "1m", "-symbols", "BTC-USDT,ETH-USDT")
	s.open(t).match()

	// 停止讀取的串流改用另一個交易對，BTC-USDT 的成交只有上面那一筆。
	slow := s.open(t, smallWindows()...)
	orders := crossingOrders(140_000)
	for _, command := range orders.Commands {
		command.Symbol = "ETH-USDT"
	}
	if err := slow.stream.Send(orders); err != nil {
		t.Fatalf("送出訂單：%v", err)
	}
	s.stderr.await(t, msgPaused)

	if err := process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	awaitRefused(t, s.address)
	select {
	case err := <-exited:
		t.Fatalf("還有訊息沒有處理完，服務行程卻已結束：%v %s", err, s.stderr.String())
	case <-time.After(500 * time.Millisecond):
	}

	if err := process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	// 收尾最多 1 秒，送出觀測資料最多 5 秒。
	select {
	case err := <-exited:
		if err != nil {
			t.Fatalf("服務行程結束狀態 %v，want 結束碼 0：%s", err, s.stderr.String())
		}
	case <-time.After(timeout):
		t.Fatalf("第二次訊號後服務行程仍未結束：%s", s.stderr.String())
	}
	if got := received.points(t)["matching.trades"]["symbol=BTC-USDT"]; got != 1 {
		t.Fatalf("收集端的 BTC-USDT 成交筆數 %d，want 1", got)
	}
}

func testStopNotesDocs(t *testing.T) {
	read := func(path string) string {
		content, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(content)
	}

	_, after, found := strings.Cut(read("../../README.md"), "停止服務時依序進行")
	section, _, ended := strings.Cut(after, "\n| 參數 |")
	if !found || !ended {
		t.Fatal("README 找不到停止流程的說明")
	}
	// 每組字詞須出現在同一段，避免與其他說明的相同字詞混淆。
	for _, wants := range [][]string{
		{"強制中斷", "收尾", "最多 1 秒"},
		{msgAbandoned},
		{"只連線", "不送資料", "強制中斷", "約 5 秒"},
	} {
		if !hasLine(section, wants) {
			t.Errorf("README 的停止流程沒有一段同時說明 %q", wants)
		}
	}

	for _, path := range []string{
		"../../api/matching/v1/matching.proto",
		"../../api/matching/v1/matching_grpc.pb.go",
	} {
		// 註解會換行，去掉註解符號與縮排後接成一串再比對。
		var comments strings.Builder
		for line := range strings.Lines(read(path)) {
			if text, ok := strings.CutPrefix(strings.TrimSpace(line), "//"); ok {
				comments.WriteString(strings.TrimSpace(text))
			}
		}
		text := comments.String()
		for _, want := range []string{"停止期限（預設 10 秒）", "第二次停止訊號", "提早", msgAbandoned} {
			if !strings.Contains(text, want) {
				t.Errorf("%s 的停止說明沒有「%s」", path, want)
			}
		}
		if strings.Contains(text, "超過 10 秒") {
			t.Errorf("%s 仍寫「超過 10 秒」", path)
		}
	}
}

// hasLine 回報 text 是否有一行同時包含 wants 的每個字詞。
func hasLine(text string, wants []string) bool {
	for line := range strings.Lines(text) {
		matched := true
		for _, want := range wants {
			matched = matched && strings.Contains(line, want)
		}
		if matched {
			return true
		}
	}
	return false
}
