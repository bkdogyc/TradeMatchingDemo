// Package matching 是撮合核心，依價格優先、同價 FIFO 撮合限價單。
package matching

import (
	"slices"

	"tradematching/internal/decimal"
)

// Side 是買賣方向。零值代表未指定。
type Side uint8

const (
	SideBuy Side = iota + 1
	SideSell
)

// Order 是一張限價單。Book 假設 Side 有效，Price 與 Quantity 大於 0。
type Order struct {
	ClientRef uint64
	Side      Side
	Price     decimal.Decimal
	Quantity  decimal.Decimal
}

// EventKind 是回報事件的種類。
type EventKind uint8

const (
	Accepted EventKind = iota + 1
	Trade
)

// Event 是不含指標的回報事件。
// Accepted 只填 ClientRef 與 OrderID；Trade 填 ClientRef 以外的欄位。
type Event struct {
	Kind      EventKind
	ClientRef uint64
	OrderID   uint64
	TradeID   uint64
	Price     decimal.Decimal
	Quantity  decimal.Decimal
	Remaining decimal.Decimal
}

// Sink 接收一條下單串流的回報。
// Deliver 不得阻塞，也不得在返回後保留 events。
type Sink interface {
	Deliver(symbol string, events []Event)
}

// resting 是委託簿中的掛單，以雙向鏈結串列依受理順序排列。
type resting struct {
	id         uint64
	sink       Sink
	remaining  decimal.Decimal
	prev, next *resting
}

// level 是單一價位，head 最早受理。
type level struct {
	price      decimal.Decimal
	head, tail *resting
}

func (l *level) push(o *resting) {
	if l.tail == nil {
		l.head, l.tail = o, o
		return
	}
	o.prev = l.tail
	l.tail.next = o
	l.tail = o
}

func (l *level) popHead() {
	l.head = l.head.next
	if l.head == nil {
		l.tail = nil
		return
	}
	l.head.prev = nil
}

// Book 是單一交易對的委託簿。零值可直接使用。
// 只能由單一 goroutine 使用。
type Book struct {
	// 兩側的最佳價都在尾端：bids 由低到高，asks 由高到低。
	bids, asks []*level
	trades     uint64
}

// Submit 受理一張訂單並撮合，剩餘數量掛入委託簿。
// orderID 由呼叫端指派。事件依發生順序交給 emit，附上該訂單所屬的 sink：
// 先是受理，之後每筆成交依序是新單與掛單方。
func (b *Book) Submit(orderID uint64, sink Sink, order Order, emit func(Sink, Event)) {
	emit(sink, Event{Kind: Accepted, ClientRef: order.ClientRef, OrderID: orderID})

	opposite := &b.asks
	if order.Side == SideSell {
		opposite = &b.bids
	}

	remaining := order.Quantity
	for !remaining.IsZero() && len(*opposite) > 0 {
		last := len(*opposite) - 1
		best := (*opposite)[last]
		if !crosses(order, best.price) {
			break
		}

		maker := best.head
		quantity := remaining
		if maker.remaining.Cmp(quantity) < 0 {
			quantity = maker.remaining
		}
		remaining = remaining.Sub(quantity)
		maker.remaining = maker.remaining.Sub(quantity)
		b.trades++

		fill := Event{Kind: Trade, TradeID: b.trades, Price: best.price, Quantity: quantity}
		fill.OrderID, fill.Remaining = orderID, remaining
		emit(sink, fill)
		fill.OrderID, fill.Remaining = maker.id, maker.remaining
		emit(maker.sink, fill)

		if maker.remaining.IsZero() {
			best.popHead()
			if best.head == nil {
				*opposite = slices.Delete(*opposite, last, last+1)
			}
		}
	}

	if !remaining.IsZero() {
		b.rest(order.Side, order.Price, &resting{id: orderID, sink: sink, remaining: remaining})
	}
}

// crosses 回報新單能否與價格為 price 的掛單成交。
func crosses(order Order, price decimal.Decimal) bool {
	if order.Side == SideBuy {
		return order.Price.Cmp(price) >= 0
	}
	return order.Price.Cmp(price) <= 0
}

// rest 把掛單接到所屬價位的尾端，沒有該價位時依序插入。
func (b *Book) rest(side Side, price decimal.Decimal, o *resting) {
	levels, direction := &b.bids, 1
	if side == SideSell {
		levels, direction = &b.asks, -1
	}
	i, found := slices.BinarySearchFunc(*levels, price, func(l *level, target decimal.Decimal) int {
		return direction * l.price.Cmp(target)
	})
	if !found {
		*levels = slices.Insert(*levels, i, &level{price: price})
	}
	(*levels)[i].push(o)
}
