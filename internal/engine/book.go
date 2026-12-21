package engine

import (
	"slices"
	"sort"
)

// Level is one price on one side of the book: every resting order at that price, queued by order ID
// (smallest = oldest = first to fill). TECH-SPEC §5.1.
// Level 是订单簿某一边的一个价格档：这个价格上所有挂单，按订单号排队（号最小 = 最早 = 最先成交）。见技术方案 §5.1。
type Level struct {
	Price  int64
	Orders []*Order // sorted by ID, never empty while the level is in the book 按订单号排序；档在簿里时永远非空
}

// Book is the order book for one pair. Only the engine goroutine may touch it (single writer, TECH-SPEC §8),
// so it has no mutex. Both sides keep their best level at index 0.
// Book 是一个交易对的订单簿。只有引擎 goroutine 能碰它（单一写者，技术方案 §8），所以没有锁。两边的最优档都在下标 0。
type Book struct {
	Bids []*Level // high → low: the highest bid is best 从高到低：最高买价最优
	Asks []*Level // low → high: the lowest ask is best 从低到高：最低卖价最优

	// byID finds a resting order in O(1) for cancel. It stores the SAME pointers as the levels, so a fill
	// that lowers maker.Remaining is visible through both.
	// byID 让撤单 O(1) 找到挂单。它存的是和价格档里同一个指针，撮合改了 maker.Remaining，两边看到的都是新值。
	byID map[int64]*Order
}

// NewBook returns an empty book. The map must be made here: writing to a nil map panics.
// NewBook 返回一个空订单簿。map 必须在这里 make：往 nil map 写会 panic。
func NewBook() *Book {
	return &Book{byID: make(map[int64]*Order)}
}

// levels returns a pointer to the slice for one side, so callers can both read it and assign a new slice
// back (slices.Insert / slices.Delete return a new slice header, like append).
// levels 返回某一边切片的指针，调用方既能读，也能把新切片写回去（slices.Insert / slices.Delete 和 append 一样返回新的切片头）。
func (b *Book) levels(side Side) *[]*Level {
	if side == Buy {
		return &b.Bids
	}
	return &b.Asks
}

// rest puts an order that did not fully match into the book. Priority is (price, order ID):
// find or create the price level with a binary search, then insert by ID inside the level.
// It does not match, emit events or change Remaining. Used after matching (§5.3) and by recovery (§5.4).
// rest 把没有完全成交的订单放进订单簿。优先级是（价格，订单号）：先二分查找（或新建）价格档，再在档内按订单号插入。
// 它不撮合、不发事件、不改 Remaining。撮合之后（§5.3）和启动恢复（§5.4）都调用它。
func (b *Book) rest(o *Order) {
	levels := b.levels(o.Side)
	// Find the first level that is "not better" than o.Price. Bids run high → low, so the predicate is
	// price <= mine; asks run low → high, so price >= mine. Both are false-then-true, as sort.Search needs.
	// 找第一个「不优于」o.Price 的档。买档从高到低，条件是 价格 <= 我的价；卖档从低到高，条件是 价格 >= 我的价。两者都是先假后真，符合 sort.Search 的要求。
	i := sort.Search(len(*levels), func(i int) bool {
		if o.Side == Buy {
			return (*levels)[i].Price <= o.Price
		}
		return (*levels)[i].Price >= o.Price
	})
	if i == len(*levels) || (*levels)[i].Price != o.Price {
		*levels = slices.Insert(*levels, i, &Level{Price: o.Price})
	}
	lvl := (*levels)[i]
	// Insert after every smaller ID. IDs usually arrive increasing, so j == len and this is an append;
	// a smaller ID that arrives late (two HTTP goroutines racing) goes in front of the bigger ones.
	// 插在所有更小订单号之后。订单号通常递增到达，此时 j == len，就是追加；晚到的小号（两个 HTTP goroutine 赛跑）插到大号前面。
	j := sort.Search(len(lvl.Orders), func(j int) bool { return lvl.Orders[j].ID > o.ID })
	lvl.Orders = slices.Insert(lvl.Orders, j, o)
	b.byID[o.ID] = o
}

// remove takes an order out of the book and drops its level if that was the last order.
// It returns false if the order is not resting. A linear scan is enough here: the best level is index 0
// when a maker fills, and cancels are much rarer than places.
// remove 把订单移出订单簿，如果它是该档最后一张单，整档一起删。订单不在簿里返回 false。
// 这里线性查找就够了：maker 成交完时它就在下标 0 的最优档，撤单也远比下单少。
func (b *Book) remove(orderID int64) (*Order, bool) {
	o, ok := b.byID[orderID]
	if !ok {
		return nil, false
	}
	delete(b.byID, orderID)

	levels := b.levels(o.Side)
	i := slices.IndexFunc(*levels, func(l *Level) bool { return l.Price == o.Price })
	if i < 0 {
		// byID and the levels disagree: a bug, and matching on a corrupt book would move money wrongly.
		// byID 和价格档对不上：这是 bug，在损坏的订单簿上继续撮合会算错钱，所以直接 panic。
		panic("engine: order in byID but its level is missing")
	}
	lvl := (*levels)[i]
	j := slices.Index(lvl.Orders, o) // compares pointers 比较的是指针
	if j < 0 {
		panic("engine: order in byID but not in its level")
	}
	lvl.Orders = slices.Delete(lvl.Orders, j, j+1)
	if len(lvl.Orders) == 0 {
		*levels = slices.Delete(*levels, i, i+1) // never keep an empty level 不留空档
	}
	return o, true
}

// best returns the best level of a side (highest bid or lowest ask), or nil if that side is empty.
// best 返回某一边的最优档（最高买价或最低卖价），这一边为空时返回 nil。
func (b *Book) best(side Side) *Level {
	levels := *b.levels(side)
	if len(levels) == 0 {
		return nil
	}
	return levels[0]
}

// View aggregates the top depth levels of each side (total Remaining per price), best first.
// Call it only from the engine goroutine; the API gets it through a SnapshotCmd.
// View 汇总两边各前 depth 档（每个价格的 Remaining 合计），最优在前。只能在引擎 goroutine 里调用，接口通过 SnapshotCmd 拿到它。
func (b *Book) View(depth int) BookView {
	return BookView{Bids: viewSide(b.Bids, depth), Asks: viewSide(b.Asks, depth)}
}

// viewSide sums one side. It returns an empty, non-nil slice so the JSON is [] rather than null.
// viewSide 汇总一边。返回非 nil 的空切片，JSON 里才是 [] 而不是 null。
func viewSide(levels []*Level, depth int) []LevelView {
	n := min(max(depth, 0), len(levels))
	out := make([]LevelView, 0, n)
	for _, l := range levels[:n] {
		var qty int64
		for _, o := range l.Orders {
			qty += o.Remaining
		}
		out = append(out, LevelView{Price: l.Price, Qty: qty})
	}
	return out
}
