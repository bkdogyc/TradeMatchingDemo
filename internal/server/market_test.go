package server_test

import (
	"testing"

	matchingv1 "tradematching/api/matching/v1"
)

const (
	limitType  = matchingv1.OrderType_ORDER_TYPE_LIMIT
	marketType = matchingv1.OrderType_ORDER_TYPE_MARKET
)

// typed 是指定訂單類型的下單指令。
func typed(ref uint64, symbol string, orderType matchingv1.OrderType, side matchingv1.Side, price, quantity string) *matchingv1.Command {
	c := command(ref, symbol, side, price, quantity)
	c.GetNewOrder().Type = orderType
	return c
}

// market 送出一張市價單並等到受理回報，回傳對照編號與訂單 ID。
func (tr *trader) market(symbol string, side matchingv1.Side, quantity string) (ref, orderID uint64) {
	tr.t.Helper()
	tr.ref++
	tr.send(typed(tr.ref, symbol, marketType, side, "", quantity))
	return tr.ref, accepted(tr.t, tr.next(), tr.ref, symbol)
}

func TestMarketOrder(t *testing.T) {
	for _, row := range []struct {
		name                 string
		makerSide, takerSide matchingv1.Side
		worse, best          string
	}{
		{"AC001 市價買單依最佳價格逐檔成交", sell, buy, "101", "100"},
		{"AC001 市價賣單依最佳價格逐檔成交", buy, sell, "99", "100"},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := start(t)
			maker, taker := s.trader(t), s.trader(t)

			worseID := maker.place(btc, row.makerSide, row.worse, "2")
			bestID := maker.place(btc, row.makerSide, row.best, "2")
			_, takerID := taker.market(btc, row.takerSide, "3")

			taker.expect(
				fill(btc, takerID, 1, row.best, "2", "1"),
				fill(btc, takerID, 2, row.worse, "1", "0"))
			maker.expect(
				fill(btc, bestID, 1, row.best, "2", "0"),
				fill(btc, worseID, 2, row.worse, "1", "1"))
			// 下一筆回報是受理，表示沒有取消回報。
			taker.noTrade(btc)
		})
	}

	t.Run("AC002 同一價位先到先成交", func(t *testing.T) {
		s := start(t)
		seller, buyer := s.trader(t), s.trader(t)

		a := seller.place(btc, sell, "100", "1")
		seller.place(btc, sell, "100", "1")
		_, buyID := buyer.market(btc, buy, "1")

		buyer.expect(fill(btc, buyID, 1, "100", "1", "0"))
		seller.expect(fill(btc, a, 1, "100", "1", "0"))
		seller.noTrade(btc)
	})

	t.Run("AC003 對手單不足時取消剩餘數量", func(t *testing.T) {
		s := start(t)
		seller, buyer, other := s.trader(t), s.trader(t), s.trader(t)

		sellID := seller.place(btc, sell, "100", "3")
		ref, buyID := buyer.market(btc, buy, "5")

		buyer.expect(
			fill(btc, buyID, 1, "100", "3", "2"),
			canceled(ref, btc, buyID, "2"))
		seller.expect(fill(btc, sellID, 1, "100", "3", "0"))

		other.place(btc, sell, "100", "2")
		other.noTrade(btc)
		buyer.noTrade(btc)
	})

	t.Run("AC004 沒有對手單時全部取消", func(t *testing.T) {
		s := start(t)
		seller := s.trader(t)

		ref, sellID := seller.market(btc, sell, "5")

		seller.expect(canceled(ref, btc, sellID, "5"))
		seller.noTrade(btc)
	})

	t.Run("AC005 拒絕無效的市價單", testRejectMarket)

	t.Run("AC006 成交與取消數量精確到小數第 20 位", func(t *testing.T) {
		s := start(t)
		seller, buyer := s.trader(t), s.trader(t)

		sellID := seller.place(btc, sell, "100", "0.00000000000000000001")
		ref, buyID := buyer.market(btc, buy, "1")

		buyer.expect(
			fill(btc, buyID, 1, "100", "0.00000000000000000001", "0.99999999999999999999"),
			canceled(ref, btc, buyID, "0.99999999999999999999"))
		seller.expect(fill(btc, sellID, 1, "100", "0.00000000000000000001", "0"))
	})

	for _, row := range []struct {
		name      string
		orderType matchingv1.OrderType
	}{
		{"指定限價類型", limitType},
		{"未指定類型視為限價單", matchingv1.OrderType_ORDER_TYPE_UNSPECIFIED},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := start(t)
			seller, buyer := s.trader(t), s.trader(t)

			seller.send(typed(1, btc, row.orderType, sell, "100", "1"))
			sellID := accepted(t, seller.next(), 1, btc)
			// 價格沒有交叉時不成交，也沒有取消回報，訂單留在委託簿。
			buyer.place(btc, buy, "99", "1")
			seller.noTrade(btc)

			buyID := buyer.place(btc, buy, "100", "1")
			buyer.expect(fill(btc, buyID, 1, "100", "1", "0"))
			seller.expect(fill(btc, sellID, 1, "100", "1", "0"))
		})
	}
}

func testRejectMarket(t *testing.T) {
	const (
		unknownSymbol    = matchingv1.RejectReason_REJECT_REASON_UNKNOWN_SYMBOL
		invalidSide      = matchingv1.RejectReason_REJECT_REASON_INVALID_SIDE
		invalidPrice     = matchingv1.RejectReason_REJECT_REASON_INVALID_PRICE
		invalidQuantity  = matchingv1.RejectReason_REJECT_REASON_INVALID_QUANTITY
		invalidOrderType = matchingv1.RejectReason_REJECT_REASON_INVALID_ORDER_TYPE

		unspecified = matchingv1.Side_SIDE_UNSPECIFIED
		unknownType = matchingv1.OrderType(99)
	)
	order := func(side matchingv1.Side, price, quantity string) *matchingv1.Command {
		return typed(6, btc, marketType, side, price, quantity)
	}
	for _, row := range []struct {
		name    string
		command *matchingv1.Command
		reason  matchingv1.RejectReason
	}{
		{"帶有價格 100", order(buy, "100", "1"), invalidPrice},
		{"帶有價格 0", order(buy, "0", "1"), invalidPrice},
		{"數量為 0", order(buy, "", "0"), invalidQuantity},
		{"數量為 0.000000000000000000001", order(buy, "", "0.000000000000000000001"), invalidQuantity},
		{"未指定買賣方向", order(unspecified, "", "1"), invalidSide},
		{"交易對為 DOGE-USDT", typed(6, "DOGE-USDT", marketType, buy, "", "1"), unknownSymbol},
		{"無法辨識的訂單類型", typed(6, btc, unknownType, buy, "100", "1"), invalidOrderType},
		{"多個問題只回報交易對", typed(6, "DOGE-USDT", unknownType, unspecified, "0", "0"), unknownSymbol},
		{"多個問題只回報訂單類型", typed(6, btc, unknownType, unspecified, "0", "0"), invalidOrderType},
		{"多個問題只回報方向", order(unspecified, "100", "0"), invalidSide},
		{"多個問題只回報價格", order(buy, "100", "0"), invalidPrice},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := start(t)
			maker, tr := s.trader(t), s.trader(t)

			// 兩側各掛兩張單，用來確認拒絕後數量與順位不變。
			sellA := maker.place(btc, sell, "101", "1")
			sellB := maker.place(btc, sell, "101", "1")
			buyA := maker.place(btc, buy, "99", "1")
			buyB := maker.place(btc, buy, "99", "1")

			tr.send(row.command)
			tr.expect(rejected(6, row.command.GetSymbol(), row.reason))

			buyID := tr.place(btc, buy, "101", "2")
			tr.expect(
				fill(btc, buyID, 1, "101", "1", "1"),
				fill(btc, buyID, 2, "101", "1", "0"))
			sellID := tr.place(btc, sell, "99", "2")
			tr.expect(
				fill(btc, sellID, 3, "99", "1", "1"),
				fill(btc, sellID, 4, "99", "1", "0"))
			maker.expect(
				fill(btc, sellA, 1, "101", "1", "0"),
				fill(btc, sellB, 2, "101", "1", "0"),
				fill(btc, buyA, 3, "99", "1", "0"),
				fill(btc, buyB, 4, "99", "1", "0"))
		})
	}
}
