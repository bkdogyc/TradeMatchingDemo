package main

import (
	"bufio"
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	matchingv1 "tradematching/api/matching/v1"
)

const timeout = 10 * time.Second

// AC001 以服務程式啟動後可下單與成交。
func TestRun(t *testing.T) {
	t.Run("啟動、成交、拒絕未設定的交易對並正常結束", testServe)

	t.Run("缺少 -symbols 時回錯", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		if err := run(ctx, []string{"-listen", "127.0.0.1:0"}, io.Discard, io.Discard); err == nil {
			t.Fatal("run 沒有回錯")
		}
	})
}

func testServe(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	stdout, writer := io.Pipe()
	result := make(chan error, 1)
	go func() {
		err := run(ctx, []string{"-listen", "127.0.0.1:0", "-symbols", "BTC-USDT,ETH-USDT"}, writer, io.Discard)
		writer.CloseWithError(err)
		result <- err
	}()

	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil {
		t.Fatalf("讀取啟動訊息：%v", err)
	}
	address, ok := strings.CutPrefix(strings.TrimSuffix(line, "\n"), "listening on ")
	if !ok {
		t.Fatalf("啟動訊息 %q", line)
	}

	conn, err := grpc.NewClient(address, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	stream, err := matchingv1.NewMatchingServiceClient(conn).Trade(ctx)
	if err != nil {
		t.Fatal(err)
	}

	var pending []*matchingv1.Report
	exchange := func(ref uint64, symbol string, side matchingv1.Side, reports int) []*matchingv1.Report {
		t.Helper()
		err := stream.Send(&matchingv1.TradeRequest{Commands: []*matchingv1.Command{{
			ClientRef: ref,
			Symbol:    symbol,
			Action: &matchingv1.Command_NewOrder{
				NewOrder: &matchingv1.NewOrder{Side: side, Price: 100, Quantity: 5},
			},
		}}})
		if err != nil {
			t.Fatalf("送出訂單：%v", err)
		}
		for len(pending) < reports {
			response, err := stream.Recv()
			if err != nil {
				t.Fatalf("接收回報：%v", err)
			}
			pending = append(pending, response.GetReports()...)
		}
		got := pending[:reports]
		pending = pending[reports:]
		return got
	}

	if got := exchange(1, "BTC-USDT", matchingv1.Side_SIDE_SELL, 1); got[0].GetAccepted() == nil {
		t.Fatalf("賣單回報 %v，want 受理", got[0])
	}
	got := exchange(2, "BTC-USDT", matchingv1.Side_SIDE_BUY, 3)
	if got[0].GetAccepted() == nil {
		t.Fatalf("買單回報 %v，want 受理", got[0])
	}
	for _, report := range got[1:] {
		fill := report.GetTrade()
		if fill.GetPrice() != 100 || fill.GetQuantity() != 5 || fill.GetRemaining() != 0 {
			t.Fatalf("成交回報不符：%v", report)
		}
	}
	got = exchange(3, "DOGE-USDT", matchingv1.Side_SIDE_BUY, 1)
	if got[0].GetRejected().GetReason() != matchingv1.RejectReason_REJECT_REASON_UNKNOWN_SYMBOL {
		t.Fatalf("回報 %v，want 未知的交易對", got[0])
	}

	// 串流仍開著時取消 context，服務也要結束。
	cancel()
	select {
	case err := <-result:
		if err != nil {
			t.Fatalf("run 結束時回錯：%v", err)
		}
	case <-time.After(timeout):
		t.Fatal("run 沒有在取消後結束")
	}
}
