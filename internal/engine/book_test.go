package engine

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// levelPrices lists the prices of a side, in book order (best first).
// levelPrices 按订单簿顺序（最优在前）列出一边的价格。
func levelPrices(levels []*Level) []int64 {
	out := make([]int64, 0, len(levels))
	for _, l := range levels {
		out = append(out, l.Price)
	}
	return out
}

// orderIDs lists the order IDs inside one level, in queue order.
// orderIDs 按队列顺序列出一个价格档里的订单号。
func orderIDs(l *Level) []int64 {
	out := make([]int64, 0, len(l.Orders))
	for _, o := range l.Orders {
		out = append(out, o.ID)
	}
	return out
}

// requireBookConsistent checks the invariants every Book must keep after any change:
// sides sorted the right way, IDs sorted inside each level, no empty level, and byID holds exactly
// the orders that sit in the levels (the same pointers, on the right side and price).
// requireBookConsistent 检查订单簿任何改动后都要满足的不变量：两边排序方向正确、档内订单号有序、没有空档，
// 而且 byID 里正好是各档里的那些订单（同一个指针，边和价格都对得上）。
func requireBookConsistent(t *testing.T, b *Book) {
	t.Helper()
	seen := 0
	check := func(levels []*Level, side Side, better func(a, b int64) bool) {
		for i, l := range levels {
			require.NotEmpty(t, l.Orders, "empty level at price %d", l.Price)
			if i > 0 {
				require.True(t, better(levels[i-1].Price, l.Price), "%s levels out of order at %d", side, i)
			}
			for j, o := range l.Orders {
				if j > 0 {
					require.Less(t, l.Orders[j-1].ID, o.ID, "IDs out of order in level %d", l.Price)
				}
				require.Equal(t, side, o.Side)
				require.Equal(t, l.Price, o.Price)
				require.Same(t, o, b.byID[o.ID], "byID must hold the same pointer")
				seen++
			}
		}
	}
	check(b.Bids, Buy, func(a, b int64) bool { return a > b })
	check(b.Asks, Sell, func(a, b int64) bool { return a < b })
	require.Len(t, b.byID, seen, "byID has orders that are not in any level")
}

// TestRestSortsLevels: bids end up high → low and asks low → high, whatever order they arrive in.
// Covers chapter 03 §10 cases 1–3 plus the plan's 100, 300, 200 case.
// TestRestSortsLevels：不管到达顺序如何，买档从高到低、卖档从低到高。覆盖第 03 章第 10 节用例 1–3 和计划里的 100、300、200。
func TestRestSortsLevels(t *testing.T) {
	// case 1: one buy into an empty book. 用例 1：空订单簿挂一张买单。
	b := NewBook()
	b.rest(&Order{ID: 1, Side: Buy, Price: 100, Remaining: 5})
	require.Equal(t, []int64{100}, levelPrices(b.Bids))
	require.Empty(t, b.Asks)
	require.NotNil(t, b.byID[1])
	requireBookConsistent(t, b)

	// case 2: bids 100, 102, 101 → 102, 101, 100. 用例 2。
	b.rest(&Order{ID: 2, Side: Buy, Price: 102, Remaining: 5})
	b.rest(&Order{ID: 3, Side: Buy, Price: 101, Remaining: 5})
	require.Equal(t, []int64{102, 101, 100}, levelPrices(b.Bids))

	// case 3: asks 105, 103, 104 → 103, 104, 105. 用例 3。
	b.rest(&Order{ID: 4, Side: Sell, Price: 105, Remaining: 5})
	b.rest(&Order{ID: 5, Side: Sell, Price: 103, Remaining: 5})
	b.rest(&Order{ID: 6, Side: Sell, Price: 104, Remaining: 5})
	require.Equal(t, []int64{103, 104, 105}, levelPrices(b.Asks))
	requireBookConsistent(t, b)

	// plan case: bids 100, 300, 200 → 300, 200, 100; asks the same prices → 100, 200, 300.
	// 计划里的用例：买 100、300、200 → 300、200、100；卖同样三个价 → 100、200、300。
	b = NewBook()
	for i, p := range []int64{100, 300, 200} {
		b.rest(&Order{ID: int64(10 + i), Side: Buy, Price: p, Remaining: 1})
		b.rest(&Order{ID: int64(20 + i), Side: Sell, Price: p, Remaining: 1})
	}
	require.Equal(t, []int64{300, 200, 100}, levelPrices(b.Bids))
	require.Equal(t, []int64{100, 200, 300}, levelPrices(b.Asks))
	requireBookConsistent(t, b)
}

// TestRestSamePriceOrdersByID: inside one price, orders are queued by ID, not by arrival.
// A smaller ID that arrives late is inserted in front (chapter 03 §10 cases 4–6).
// TestRestSamePriceOrdersByID：同一价格内按订单号排队，而不是按到达顺序。晚到的小号要插到前面（第 03 章第 10 节用例 4–6）。
func TestRestSamePriceOrdersByID(t *testing.T) {
	// plan case: IDs 5, 3, 9 at one price → 3, 5, 9. 计划用例。
	b := NewBook()
	for _, id := range []int64{5, 3, 9} {
		b.rest(&Order{ID: id, Side: Sell, Price: 100, Remaining: 1})
	}
	require.Len(t, b.Asks, 1)
	require.Equal(t, []int64{3, 5, 9}, orderIDs(b.Asks[0]))
	requireBookConsistent(t, b)

	// chapter cases 4 and 5 (case 6 = the invariant check and the Remaining check below).
	// 章节用例 4 和 5（用例 6 就是下面的不变量检查和 Remaining 检查）。
	b = NewBook()
	b.rest(&Order{ID: 3, Side: Buy, Price: 101, Remaining: 7})
	b.rest(&Order{ID: 9, Side: Buy, Price: 101, Remaining: 8})
	require.Len(t, b.Bids, 1)
	require.Equal(t, []int64{3, 9}, orderIDs(b.Bids[0]))
	b.rest(&Order{ID: 7, Side: Buy, Price: 101, Remaining: 9})
	require.Equal(t, []int64{3, 7, 9}, orderIDs(b.Bids[0]))
	require.Equal(t, int64(7), b.byID[3].Remaining, "rest must not change Remaining")
	require.Equal(t, int64(9), b.byID[7].Remaining)
	require.Equal(t, int64(8), b.byID[9].Remaining)
	requireBookConsistent(t, b)
}

// TestRemoveDropsEmptyLevel: removing the last order of a price removes the level too;
// removing one of several keeps the level; unknown IDs report false.
// TestRemoveDropsEmptyLevel：删掉某价格最后一张单时整档一起删；删多张中的一张时档还在；未知订单号返回 false。
func TestRemoveDropsEmptyLevel(t *testing.T) {
	b := NewBook()
	b.rest(&Order{ID: 1, Side: Buy, Price: 100, Remaining: 1})
	b.rest(&Order{ID: 2, Side: Buy, Price: 99, Remaining: 1})
	b.rest(&Order{ID: 3, Side: Buy, Price: 99, Remaining: 1})
	b.rest(&Order{ID: 4, Side: Sell, Price: 105, Remaining: 1})

	o, ok := b.remove(1)
	require.True(t, ok)
	require.Equal(t, int64(1), o.ID)
	require.Equal(t, []int64{99}, levelPrices(b.Bids), "empty level 100 must be gone")

	_, ok = b.remove(2)
	require.True(t, ok)
	require.Equal(t, []int64{3}, orderIDs(b.Bids[0]), "level 99 still has order 3")

	_, ok = b.remove(2)
	require.False(t, ok, "already removed")
	_, ok = b.remove(42)
	require.False(t, ok, "never existed")

	_, ok = b.remove(4)
	require.True(t, ok)
	require.Empty(t, b.Asks)
	require.Nil(t, b.best(Sell))
	require.Equal(t, int64(99), b.best(Buy).Price)
	requireBookConsistent(t, b)
}

// TestViewAggregatesAndCapsDepth: View sums Remaining per price, best first, and returns at most depth levels.
// TestViewAggregatesAndCapsDepth：View 按价格合计 Remaining，最优在前，最多返回 depth 档。
func TestViewAggregatesAndCapsDepth(t *testing.T) {
	b := NewBook()
	b.rest(&Order{ID: 1, Side: Buy, Price: 100, Remaining: 3})
	b.rest(&Order{ID: 2, Side: Buy, Price: 100, Remaining: 4})
	b.rest(&Order{ID: 3, Side: Buy, Price: 98, Remaining: 1})
	b.rest(&Order{ID: 4, Side: Buy, Price: 99, Remaining: 2})
	b.rest(&Order{ID: 5, Side: Sell, Price: 101, Remaining: 5})
	b.rest(&Order{ID: 6, Side: Sell, Price: 101, Remaining: 6})

	v := b.View(2)
	require.Equal(t, []LevelView{{Price: 100, Qty: 7}, {Price: 99, Qty: 2}}, v.Bids)
	require.Equal(t, []LevelView{{Price: 101, Qty: 11}}, v.Asks)

	// An empty side is an empty (not nil) slice, so JSON shows [] rather than null.
	// 空的一边是空切片而不是 nil，这样 JSON 里是 [] 而不是 null。
	empty := NewBook().View(5)
	require.NotNil(t, empty.Bids)
	require.NotNil(t, empty.Asks)
	require.Empty(t, empty.Bids)

	require.Empty(t, b.View(0).Bids, "depth 0 → no levels")
}
