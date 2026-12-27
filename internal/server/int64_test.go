package server_test

import (
	"math"
	"testing"

	"google.golang.org/protobuf/encoding/protowire"

	matchingv1 "tradematching/api/matching/v1"
)

// F261228127：價格與數量是以 0.00000001 為單位的 int64。
func TestInt64Trade(t *testing.T) {
	const (
		invalidPrice    = matchingv1.RejectReason_REJECT_REASON_INVALID_PRICE
		invalidQuantity = matchingv1.RejectReason_REJECT_REASON_INVALID_QUANTITY
	)

	t.Run("AC001 以整數下單並收到整數的成交回報", func(t *testing.T) {
		const price = 6500050000000
		s := start(t)
		seller, buyer := s.trader(t), s.trader(t)

		sellID := seller.place(btc, sell, price, 150000000)
		buyID := buyer.place(btc, buy, price, 50000000)

		buyer.expect(fill(btc, buyID, 1, price, 50000000, 0))
		seller.expect(fill(btc, sellID, 1, price, 50000000, 100000000))
	})

	t.Run("AC002 價格只差 1 個單位時正確判斷是否成交", func(t *testing.T) {
		const low, high, quantity = 6500000000001, 6500000000002, 100000000
		s := start(t)
		seller, buyer := s.trader(t), s.trader(t)

		sellID := seller.place(btc, sell, high, quantity)
		buyer.place(btc, buy, low, quantity)
		buyer.noTrade(btc)

		buyID := buyer.place(btc, buy, high, quantity)
		buyer.expect(fill(btc, buyID, 1, high, quantity, 0))
		seller.expect(fill(btc, sellID, 1, high, quantity, 0))
	})

	for _, row := range []struct {
		name         string
		maker, taker matchingv1.Side
		worse, best  int64
	}{
		{"賣單", sell, buy, 6500000000002, 6500000000001},
		{"買單", buy, sell, 6500000000001, 6500000000002},
	} {
		t.Run("AC003 掛單為"+row.name+"時依價格優先成交", func(t *testing.T) {
			s := start(t)
			maker, taker := s.trader(t), s.trader(t)

			worseID := maker.place(btc, row.maker, row.worse, 1)
			bestID := maker.place(btc, row.maker, row.best, 1)
			takerID := taker.place(btc, row.taker, row.worse, 2)

			taker.expect(
				fill(btc, takerID, 1, row.best, 1, 1),
				fill(btc, takerID, 2, row.worse, 1, 0))
			maker.expect(
				fill(btc, bestID, 1, row.best, 1, 0),
				fill(btc, worseID, 2, row.worse, 1, 0))
		})
	}

	t.Run("AC004 數量相減精確到 1 個單位", func(t *testing.T) {
		s := start(t)
		seller, buyer := s.trader(t), s.trader(t)

		sellID := seller.place(btc, sell, 100, 100000000)
		buyID := buyer.place(btc, buy, 100, 1)
		buyer.expect(fill(btc, buyID, 1, 100, 1, 0))
		seller.expect(fill(btc, sellID, 1, 100, 1, 99999999))

		seller.send(cancelCommand(3, btc, sellID))
		seller.expect(canceled(3, btc, sellID, 99999999))
	})

	t.Run("AC005 價格與數量為上限時仍然精確", func(t *testing.T) {
		const limit = math.MaxInt64
		s := start(t)
		seller, buyer := s.trader(t), s.trader(t)

		sellID := seller.place(btc, sell, limit, limit)
		buyID := buyer.place(btc, buy, limit, 1)

		buyer.expect(fill(btc, buyID, 1, limit, 1, 0))
		seller.expect(fill(btc, sellID, 1, limit, 1, limit-1))
	})

	for _, row := range []struct {
		name            string
		orderType       matchingv1.OrderType
		price, quantity int64
		reason          matchingv1.RejectReason
	}{
		{"限價價格 0", limitType, 0, 1, invalidPrice},
		{"限價價格 -1", limitType, -1, 1, invalidPrice},
		{"限價價格為下限", limitType, math.MinInt64, 1, invalidPrice},
		{"限價數量 0", limitType, 100, 0, invalidQuantity},
		{"限價數量 -1", limitType, 100, -1, invalidQuantity},
		{"限價數量為下限", limitType, 100, math.MinInt64, invalidQuantity},
		{"限價價格與數量都是 0", limitType, 0, 0, invalidPrice},
		{"市價價格 100", marketType, 100, 1, invalidPrice},
		{"市價價格 -1", marketType, -1, 1, invalidPrice},
		{"市價數量 0", marketType, 0, 0, invalidQuantity},
		{"市價數量 -1", marketType, 0, -1, invalidQuantity},
	} {
		t.Run("AC006 "+row.name, func(t *testing.T) {
			command := typed(9, btc, row.orderType, buy, row.price, row.quantity)
			expectRejectedWithoutEffect(t, command, row.reason)
		})
	}

	t.Run("AC007 市價單的成交與取消數量精確到 1 個單位", func(t *testing.T) {
		s := start(t)
		seller, buyer := s.trader(t), s.trader(t)

		sellID := seller.place(btc, sell, 100, 1)
		ref, buyID := buyer.market(btc, buy, 100000000)

		buyer.expect(
			fill(btc, buyID, 1, 100, 1, 99999999),
			canceled(ref, btc, buyID, 99999999))
		seller.expect(fill(btc, sellID, 1, 100, 1, 0))
	})

	// 舊版的價格與數量是欄位編號 2、3 的字串。
	for _, row := range []struct {
		name      string
		orderType matchingv1.OrderType
		price     string // 空字串代表未填
		reason    matchingv1.RejectReason
	}{
		{"限價單", limitType, "100", invalidPrice},
		{"市價單", marketType, "", invalidQuantity},
	} {
		t.Run("AC008 舊格式的"+row.name+"被拒絕", func(t *testing.T) {
			var old []byte
			if row.price != "" {
				old = protowire.AppendString(protowire.AppendTag(old, 2, protowire.BytesType), row.price)
			}
			old = protowire.AppendString(protowire.AppendTag(old, 3, protowire.BytesType), "5")
			order := &matchingv1.NewOrder{Side: buy, Type: row.orderType}
			order.ProtoReflect().SetUnknown(old)

			expectRejectedWithoutEffect(t, &matchingv1.Command{
				ClientRef: 9,
				Symbol:    btc,
				Action:    &matchingv1.Command_NewOrder{NewOrder: order},
			}, row.reason)
		})
	}
}

// expectRejectedWithoutEffect 送出對照編號 9 的無效指令，斷言它被拒絕、兩側委託簿
// 沒有任何變動，且同一條串流之後仍可下單成交。
func expectRejectedWithoutEffect(t *testing.T, command *matchingv1.Command, reason matchingv1.RejectReason) {
	t.Helper()
	s := start(t)
	maker, tr := s.trader(t), s.trader(t)

	sellID := maker.place(btc, sell, 101, 1)
	buyID := maker.place(btc, buy, 99, 1)

	tr.send(command)
	tr.expect(rejected(9, btc, reason))

	// 兩側各用市價單掃光：只能成交到原有的掛單。
	ref, takerID := tr.market(btc, buy, 10)
	tr.expect(
		fill(btc, takerID, 1, 101, 1, 9),
		canceled(ref, btc, takerID, 9))
	ref, takerID = tr.market(btc, sell, 10)
	tr.expect(
		fill(btc, takerID, 2, 99, 1, 9),
		canceled(ref, btc, takerID, 9))
	maker.expect(
		fill(btc, sellID, 1, 101, 1, 0),
		fill(btc, buyID, 2, 99, 1, 0))

	lastSell := tr.place(btc, sell, 100, 1)
	lastBuy := tr.place(btc, buy, 100, 1)
	tr.expect(
		fill(btc, lastBuy, 3, 100, 1, 0),
		fill(btc, lastSell, 3, 100, 1, 0))
}
