package server_test

import (
	"context"
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	matchingv1 "tradematching/api/matching/v1"
)

const (
	// hugeName 是超長交易對名稱的長度。
	hugeName = 1 << 20

	// floodTimeout 是大量傳輸情境的串流期限，避免 race 模式下逾時。
	floodTimeout = 60 * time.Second
)

func TestLongSymbol(t *testing.T) {
	t.Run("AC001 大量超長名稱且不讀取回報時記憶體不隨名稱長度成長", testLongSymbolMemory)

	for _, row := range []struct {
		name   string
		cancel bool
		symbol string
		echoed bool
	}{
		{"買單 DOGE-USDT", false, "DOGE-USDT", true},
		{"買單 64 個英文字母", false, strings.Repeat("A", 64), true},
		{"買單 65 個英文字母", false, strings.Repeat("A", 65), false},
		{"買單 22 個中文字", false, strings.Repeat("幣", 22), false},
		{"撤單 64 個英文字母", true, strings.Repeat("A", 64), true},
		{"撤單 65 個英文字母", true, strings.Repeat("A", 65), false},
	} {
		t.Run("AC002 "+row.name, func(t *testing.T) {
			s := start(t)
			tr := s.trader(t)

			if row.cancel {
				tr.send(cancelCommand(9, row.symbol, 1))
			} else {
				tr.send(command(9, row.symbol, buy, "100", "1"))
			}
			want := ""
			if row.echoed {
				want = row.symbol
			}
			tr.expect(rejected(9, want, matchingv1.RejectReason_REJECT_REASON_UNKNOWN_SYMBOL))
		})
	}

	t.Run("AC003 超長名稱不影響同一則訊息的其他訂單", func(t *testing.T) {
		s := start(t)
		tr := s.trader(t)

		tr.send(
			command(1, btc, sell, "100", "1"),
			command(2, strings.Repeat("A", hugeName), buy, "100", "1"),
			command(3, btc, buy, "100", "1"))

		// 拒絕回報與其他回報之間不保證先後。
		want := rejected(2, "", matchingv1.RejectReason_REJECT_REASON_UNKNOWN_SYMBOL)
		var others []*matchingv1.Report
		rejections := 0
		for _, report := range tr.take(5) {
			if report.GetRejected() == nil {
				others = append(others, report)
				continue
			}
			rejections++
			// 不印出整筆回報，名稱可能長達 1 MB。
			if !proto.Equal(report, want) {
				t.Fatalf("拒絕回報不符：client_ref %d、原因 %v、交易對 %d 位元組",
					report.GetClientRef(), report.GetRejected().GetReason(), len(report.GetSymbol()))
			}
		}
		if rejections != 1 {
			t.Fatalf("拒絕回報 %d 筆，want 1", rejections)
		}
		sellID := accepted(t, others[0], 1, btc)
		buyID := accepted(t, others[1], 3, btc)
		check(t, others[2], fill(btc, buyID, 1, "100", "1", "0"))
		check(t, others[3], fill(btc, sellID, 1, "100", "1", "0"))

		tr.noTrade(btc)
	})

	t.Run("AC004 啟動時設定的長名稱交易對照常交易", func(t *testing.T) {
		long := strings.Repeat("L", 100)
		s := start(t, long)
		tr := s.trader(t)

		sellID := tr.place(long, sell, "100", "1")
		buyID := tr.place(long, buy, "100", "1")
		tr.expect(
			fill(long, buyID, 1, "100", "1", "0"),
			fill(long, sellID, 1, "100", "1", "0"))

		// 其他拒絕原因仍附上完整名稱。
		tr.send(command(9, long, buy, "100", "0"))
		tr.expect(rejected(9, long, matchingv1.RejectReason_REJECT_REASON_INVALID_QUANTITY))
	})
}

func testLongSymbolMemory(t *testing.T) {
	const (
		count = 512
		limit = 64 << 20
	)

	s := start(t)
	// open 建立期限為 floodTimeout 的下單串流。
	open := func() *trader {
		ctx, cancel := context.WithTimeout(context.Background(), floodTimeout)
		t.Cleanup(cancel)
		stream, err := s.client.Trade(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return &trader{t: t, stream: stream, cancel: cancel, ref: 1000}
	}

	observer := open()
	btcSell := observer.place(btc, sell, "100", "5")
	ethSell := observer.place(eth, sell, "10", "1")

	padding := strings.Repeat("A", hugeName)
	before := heapAlloc()

	flooder := open()
	for i := range count {
		prefix := fmt.Sprintf("%06d", i)
		flooder.send(command(uint64(i+1), prefix+padding[len(prefix):], buy, "100", "1"))
	}
	// 這張訂單成交代表前面的訂單都已處理完。
	flooder.send(command(count+1, eth, buy, "10", "1"))
	observer.expect(fill(eth, ethSell, 1, "10", "1", "0"))

	// flooder 仍開啟，待送回報還留在服務端。
	growth := int64(heapAlloc()) - int64(before)
	runtime.KeepAlive(padding)
	if growth > limit {
		t.Fatalf("保留的記憶體增加 %d MB，上限 %d MB", growth>>20, limit>>20)
	}

	buyer := open()
	buyID := buyer.place(btc, buy, "100", "5")
	buyer.expect(fill(btc, buyID, 1, "100", "5", "0"))
	observer.expect(fill(btc, btcSell, 1, "100", "5", "0"))
}

// heapAlloc 回傳回收垃圾後的堆積用量。多次回收是為了清掉 gRPC 的緩衝池。
func heapAlloc() uint64 {
	for range 3 {
		runtime.GC()
	}
	var stats runtime.MemStats
	runtime.ReadMemStats(&stats)
	return stats.HeapAlloc
}
