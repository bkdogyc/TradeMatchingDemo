// Package matching 是撮合核心，依價格優先、同價 FIFO 撮合限價單。
package matching

import (
	"cmp"
	"slices"
)

// Side 是買賣方向。零值代表未指定。
type Side uint8

const (
	SideBuy Side = iota + 1
	SideSell
)

// OrderType 是指令的種類。
type OrderType uint8

const (
	TypeLimit  OrderType = iota // 限價單
	TypeCancel                  // 撤單
	TypeMarket                  // 市價單
)

// Order 是一張限價單、市價單或撤單指令。撤單只使用 ClientRef、Type 與 Target；
// 市價單忽略 Price。價格與數量的單位是 0.00000001。
// Book.Submit 假設 Side 有效、Quantity 大於 0，限價單的 Price 大於 0。
type Order struct {
	ClientRef uint64
	Type      OrderType
	Side      Side
	Price     int64
	Quantity  int64
	Target    uint64 // 要撤銷的訂單 ID
}

// EventKind 是回報事件的種類。
type EventKind uint8

const (
	Accepted EventKind = iota + 1
	Trade
	Canceled
	CancelRejected
)

// Event 是不含指標的回報事件。價格與數量的單位是 0.00000001。
// Accepted 只填 ClientRef 與 OrderID；Trade 填 ClientRef 以外的欄位。
// Canceled 填 ClientRef、OrderID（被撤銷的訂單，或未完全成交的市價單）
// 與 Quantity（取消的剩餘數量）；
// CancelRejected 只填 ClientRef。
type Event struct {
	Kind      EventKind
	ClientRef uint64
	OrderID   uint64
	TradeID   uint64
	Price     int64
	Quantity  int64
	Remaining int64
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
	remaining  int64
	side       Side
	price      int64
	prev, next *resting
}

// level 是單一價位，head 最早受理。
type level struct {
	price      int64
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

func (l *level) remove(o *resting) {
	if o.prev == nil {
		l.head = o.next
	} else {
		o.prev.next = o.next
	}
	if o.next == nil {
		l.tail = o.prev
	} else {
		o.next.prev = o.prev
	}
}

// 每個 Book 留用供之後掛單使用的物件數上限，超過的交給 GC。
const (
	maxFreeOrders = 4096
	maxFreeLevels = 1024
)

// Book 是單一交易對的委託簿。零值可直接使用。
// 只能由單一 goroutine 使用。
type Book struct {
	// 兩側的最佳價都在尾端：bids 由低到高，asks 由高到低。
	bids, asks []*level
	trades     uint64
	// orders 只索引仍在委託簿中的掛單，第一次掛單時建立。
	orders map[uint64]*resting
	// 已離開委託簿、欄位清為零值的物件。
	freeOrders []*resting
	freeLevels []*level
}

// Submit 受理一張訂單並撮合。剩餘數量：限價單掛入委託簿，市價單取消。
// orderID 由呼叫端指派。事件依發生順序交給 emit，附上該訂單所屬的 sink：
// 先是受理，之後每筆成交依序是新單與掛單方，最後是市價單的取消。
func (b *Book) Submit(orderID uint64, sink Sink, order Order, emit func(Sink, Event)) {
	emit(sink, Event{Kind: Accepted, ClientRef: order.ClientRef, OrderID: orderID})

	opposite := &b.asks
	if order.Side == SideSell {
		opposite = &b.bids
	}

	remaining := order.Quantity
	for remaining > 0 && len(*opposite) > 0 {
		last := len(*opposite) - 1
		best := (*opposite)[last]
		if !crosses(order, best.price) {
			break
		}

		maker := best.head
		quantity := min(remaining, maker.remaining)
		remaining -= quantity
		maker.remaining -= quantity
		b.trades++

		fill := Event{Kind: Trade, TradeID: b.trades, Price: best.price, Quantity: quantity}
		fill.OrderID, fill.Remaining = orderID, remaining
		emit(sink, fill)
		fill.OrderID, fill.Remaining = maker.id, maker.remaining
		emit(maker.sink, fill)

		if maker.remaining == 0 {
			b.remove(maker)
		}
	}

	switch {
	case remaining == 0:
	case order.Type == TypeMarket:
		emit(sink, Event{Kind: Canceled, ClientRef: order.ClientRef, OrderID: orderID, Quantity: remaining})
	default:
		o := reuse(&b.freeOrders)
		*o = resting{id: orderID, sink: sink, remaining: remaining, side: order.Side, price: order.Price}
		b.rest(o)
	}
}

// Cancel 撤銷仍在委託簿中的訂單 target。結果只交給送出撤單的 sink。
func (b *Book) Cancel(target uint64, sink Sink, clientRef uint64, emit func(Sink, Event)) {
	o, ok := b.orders[target]
	if !ok {
		emit(sink, Event{Kind: CancelRejected, ClientRef: clientRef})
		return
	}
	quantity := o.remaining // remove 之後 o 已清空
	b.remove(o)
	emit(sink, Event{Kind: Canceled, ClientRef: clientRef, OrderID: target, Quantity: quantity})
}

// crosses 回報新單能否與價格為 price 的掛單成交。
func crosses(order Order, price int64) bool {
	if order.Type == TypeMarket {
		return true
	}
	if order.Side == SideBuy {
		return order.Price >= price
	}
	return order.Price <= price
}

// rest 把掛單接到所屬價位的尾端，沒有該價位時依序插入。
func (b *Book) rest(o *resting) {
	levels := b.levels(o.side)
	i, found := search(*levels, o.side, o.price)
	if !found {
		l := reuse(&b.freeLevels)
		l.price = o.price
		*levels = slices.Insert(*levels, i, l)
	}
	(*levels)[i].push(o)
	if b.orders == nil {
		b.orders = make(map[uint64]*resting)
	}
	b.orders[o.id] = o
}

// reuse 從空閒串列取出一個零值物件，串列為空時新建。
func reuse[T any](free *[]*T) *T {
	n := len(*free)
	if n == 0 {
		return new(T)
	}
	x := (*free)[n-1]
	(*free)[n-1] = nil
	*free = (*free)[:n-1]
	return x
}

// recycle 把物件清為零值後放回空閒串列，串列已滿時丟棄。
func recycle[T any](free *[]*T, x *T, limit int) {
	var zero T
	*x = zero
	if len(*free) < limit {
		*free = append(*free, x)
	}
}

// remove 把掛單移出委託簿與索引，價位清空時一併移除。返回後不得再使用 o。
func (b *Book) remove(o *resting) {
	levels := b.levels(o.side)
	i, _ := search(*levels, o.side, o.price)
	l := (*levels)[i]
	l.remove(o)
	if l.head == nil {
		*levels = slices.Delete(*levels, i, i+1)
		recycle(&b.freeLevels, l, maxFreeLevels)
	}
	delete(b.orders, o.id)
	recycle(&b.freeOrders, o, maxFreeOrders)
}

func (b *Book) levels(side Side) *[]*level {
	if side == SideSell {
		return &b.asks
	}
	return &b.bids
}

// search 二分搜尋 price 在 side 這一側的位置。
func search(levels []*level, side Side, price int64) (int, bool) {
	direction := 1
	if side == SideSell {
		direction = -1
	}
	return slices.BinarySearchFunc(levels, price, func(l *level, target int64) int {
		return direction * cmp.Compare(l.price, target)
	})
}
