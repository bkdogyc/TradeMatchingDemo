package server_test

import (
	"testing"
	"time"

	matchingv1 "tradematching/api/matching/v1"
)

const notFound = matchingv1.RejectReason_REJECT_REASON_ORDER_NOT_FOUND

func cancelCommand(ref uint64, symbol string, orderID uint64) *matchingv1.Command {
	return &matchingv1.Command{
		ClientRef: ref,
		Symbol:    symbol,
		Action:    &matchingv1.Command_CancelOrder{CancelOrder: &matchingv1.CancelOrder{OrderId: orderID}},
	}
}

func canceled(ref uint64, symbol string, orderID uint64, quantity string) *matchingv1.Report {
	return &matchingv1.Report{
		ClientRef: ref,
		Symbol:    symbol,
		OrderId:   orderID,
		Event:     &matchingv1.Report_Canceled{Canceled: &matchingv1.Canceled{Quantity: quantity}},
	}
}

func TestCancelOrder(t *testing.T) {
	t.Run("AC001 撤銷尚未成交的掛單", func(t *testing.T) {
		s := start(t)
		seller, buyer := s.trader(t), s.trader(t)

		sellID := seller.place(btc, sell, "100", "5")
		seller.send(cancelCommand(3, btc, sellID))
		seller.expect(canceled(3, btc, sellID, "5"))

		buyer.place(btc, buy, "100", "5")
		buyer.noTrade(btc)
		seller.noTrade(btc)
	})

	t.Run("AC002 撤銷部分成交的掛單", func(t *testing.T) {
		s := start(t)
		seller, buyer := s.trader(t), s.trader(t)

		sellID := seller.place(btc, sell, "100", "5")
		buyID := buyer.place(btc, buy, "100", "2")
		buyer.expect(fill(btc, buyID, 1, "100", "2", "0"))
		seller.expect(fill(btc, sellID, 1, "100", "2", "3"))

		seller.send(cancelCommand(3, btc, sellID))
		seller.expect(canceled(3, btc, sellID, "3"))
	})

	t.Run("AC003 撤銷中間順位的掛單後其餘掛單順位不變", func(t *testing.T) {
		s := start(t)
		seller, buyer := s.trader(t), s.trader(t)

		a := seller.place(btc, sell, "100", "1")
		b := seller.place(btc, sell, "100", "1")
		c := seller.place(btc, sell, "100", "1")
		seller.send(cancelCommand(3, btc, b))
		seller.expect(canceled(3, btc, b, "1"))

		buyID := buyer.place(btc, buy, "100", "2")
		buyer.expect(
			fill(btc, buyID, 1, "100", "1", "1"),
			fill(btc, buyID, 2, "100", "1", "0"))
		seller.expect(
			fill(btc, a, 1, "100", "1", "0"),
			fill(btc, c, 2, "100", "1", "0"))
	})

	// 每一列的 arrange 建立訂單狀況，回傳撤單指令要填的訂單 ID。
	for _, row := range []struct {
		name    string
		symbol  string
		reason  matchingv1.RejectReason
		arrange func(tr *trader) uint64
	}{
		{"AC004 從未存在的訂單 ID", btc, notFound, func(*trader) uint64 {
			return 999999
		}},
		{"AC004 已完全成交的訂單", btc, notFound, func(tr *trader) uint64 {
			sellID := tr.place(btc, sell, "100", "1")
			buyID := tr.place(btc, buy, "100", "1")
			tr.expect(
				fill(btc, buyID, 1, "100", "1", "0"),
				fill(btc, sellID, 1, "100", "1", "0"))
			return sellID
		}},
		{"AC004 已撤銷過的訂單", btc, notFound, func(tr *trader) uint64 {
			sellID := tr.place(btc, sell, "100", "1")
			tr.send(cancelCommand(3, btc, sellID))
			tr.expect(canceled(3, btc, sellID, "1"))
			return sellID
		}},
		{"AC004 掛單的交易對填錯", eth, notFound, func(tr *trader) uint64 {
			return tr.place(btc, sell, "100", "1")
		}},
		{"AC004 未知的交易對", "DOGE-USDT", matchingv1.RejectReason_REJECT_REASON_UNKNOWN_SYMBOL, func(tr *trader) uint64 {
			return tr.place(btc, sell, "100", "1")
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := start(t)
			tr := s.trader(t)

			orderID := row.arrange(tr)
			tr.send(cancelCommand(4, row.symbol, orderID))
			tr.expect(rejected(4, row.symbol, row.reason))

			// 串流保持可用。
			tr.noTrade(btc)
		})
	}

	t.Run("AC005 重新連線後撤銷先前的掛單", func(t *testing.T) {
		s := start(t)
		first := s.trader(t)

		sellID := first.place(btc, sell, "100", "5")
		first.cancel()
		select {
		case <-s.ended:
		case <-time.After(timeout):
			t.Fatal("server 沒有結束已中斷的串流")
		}

		second := s.trader(t)
		second.send(cancelCommand(3, btc, sellID))
		second.expect(canceled(3, btc, sellID, "5"))
	})

	t.Run("AC006 撤單與成交同時發生時結果一致", testCancelRace)

	t.Run("AC007 取消數量精確到小數第 20 位", func(t *testing.T) {
		s := start(t)
		seller, buyer := s.trader(t), s.trader(t)

		sellID := seller.place(btc, sell, "100", "1")
		buyID := buyer.place(btc, buy, "100", "0.00000000000000000001")
		buyer.expect(fill(btc, buyID, 1, "100", "0.00000000000000000001", "0"))
		seller.expect(fill(btc, sellID, 1, "100", "0.00000000000000000001", "0.99999999999999999999"))

		seller.send(cancelCommand(3, btc, sellID))
		seller.expect(canceled(3, btc, sellID, "0.99999999999999999999"))
	})

	t.Run("撤單結果只回報給送出撤單的串流", func(t *testing.T) {
		s := start(t)
		owner, other := s.trader(t), s.trader(t)

		sellID := owner.place(btc, sell, "100", "1")
		other.send(cancelCommand(3, btc, sellID))
		other.expect(canceled(3, btc, sellID, "1"))
		owner.noTrade(btc)
	})

	t.Run("同一則訊息中的下單與撤單依送出順序處理", func(t *testing.T) {
		s := start(t)
		tr := s.trader(t)

		sellID := tr.place(btc, sell, "100", "2")
		tr.send(
			command(1, btc, buy, "100", "1"),
			cancelCommand(2, btc, sellID),
			command(3, btc, buy, "100", "1"))

		buyID := accepted(t, tr.next(), 1, btc)
		tr.expect(
			fill(btc, buyID, 1, "100", "1", "0"),
			fill(btc, sellID, 1, "100", "1", "1"),
			canceled(2, btc, sellID, "1"))
		accepted(t, tr.next(), 3, btc)
		tr.noTrade(btc)
	})
}

// testCancelRace 把每個撤單與買單各自送成一則訊息，讓兩條串流的指令在引擎中交錯。
func testCancelRace(t *testing.T) {
	const count = 1000

	s := start(t)
	seller, canceller, buyer := s.trader(t), s.trader(t), s.trader(t)

	sells := make([]*matchingv1.Command, count)
	for i := range sells {
		sells[i] = command(uint64(i+1), btc, sell, "100", "1")
	}
	seller.send(sells...)
	sellIDs := make([]uint64, count)
	for i := range sellIDs {
		sellIDs[i] = accepted(t, seller.next(), uint64(i+1), btc)
	}

	begin := make(chan struct{})
	errs := make(chan error, 2)
	sendEach := func(tr *trader, command func(i int) *matchingv1.Command) {
		<-begin
		for i := range count {
			request := &matchingv1.TradeRequest{Commands: []*matchingv1.Command{command(i)}}
			if err := tr.stream.Send(request); err != nil {
				errs <- err
				return
			}
		}
		errs <- nil
	}
	go sendEach(canceller, func(i int) *matchingv1.Command {
		return cancelCommand(uint64(i+1), btc, sellIDs[i])
	})
	go sendEach(buyer, func(i int) *matchingv1.Command {
		return command(uint64(i+1), btc, buy, "100", "1")
	})
	close(begin)
	for range 2 {
		if err := <-errs; err != nil {
			t.Fatalf("送出指令：%v", err)
		}
	}

	canceledIDs := map[uint64]bool{}
	missed := 0
	for i := range count {
		report := canceller.next()
		ref := uint64(i + 1)
		if report.GetRejected() != nil {
			check(t, report, rejected(ref, btc, notFound))
			missed++
			continue
		}
		check(t, report, canceled(ref, btc, sellIDs[i], "1"))
		canceledIDs[sellIDs[i]] = true
	}

	// 撤單全部處理完後，撤單失敗的賣單都已成交。
	filledIDs := map[uint64]bool{}
	for range missed {
		report := seller.next()
		id := report.GetOrderId()
		if report.GetTrade().GetQuantity() != "1" || report.GetTrade().GetRemaining() != "0" {
			t.Fatalf("賣單回報不是完全成交：%v", report)
		}
		if canceledIDs[id] || filledIDs[id] {
			t.Fatalf("訂單 %d 有兩種結果或重複成交", id)
		}
		filledIDs[id] = true
	}
	if total := len(filledIDs) + len(canceledIDs); total != count {
		t.Fatalf("成交與取消合計 %d，want %d", total, count)
	}
	// 沒有多出的成交回報。
	seller.noTrade(btc)

	acceptedCount, trades := 0, 0
	for range count + missed {
		switch report := buyer.next(); {
		case report.GetAccepted() != nil:
			acceptedCount++
		case report.GetTrade() != nil:
			trades++
		default:
			t.Fatalf("非預期的回報：%v", report)
		}
	}
	if acceptedCount != count || trades != missed {
		t.Fatalf("買方受理 %d、成交 %d，want %d、%d", acceptedCount, trades, count, missed)
	}
}
