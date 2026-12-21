package ids

import (
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestNewIDUniqueAndIncreasing: 8 goroutines × 1,250 IDs are all unique, and each goroutine sees them increase.
// 8 个 goroutine 各取 1,250 个 ID：全部不重复，且每个 goroutine 拿到的 ID 递增。
func TestNewIDUniqueAndIncreasing(t *testing.T) {
	const workers, per = 8, 1250
	results := make([][]int64, workers)
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < per; i++ {
				results[w] = append(results[w], NewID())
			}
		}(w)
	}
	wg.Wait()

	seen := make(map[int64]bool, workers*per)
	for _, list := range results {
		for i, id := range list {
			require.False(t, seen[id], "duplicate id %d", id)
			seen[id] = true
			if i > 0 {
				require.Greater(t, id, list[i-1])
			}
		}
	}
	require.Len(t, seen, workers*per)
}

func TestNewEventID(t *testing.T) {
	a, b := NewEventID(), NewEventID()
	require.Len(t, a, 26)
	require.NotEqual(t, a, b)
}

// TestEnsureAbove: after a restart the generator starts from the clock, which may be behind an id
// already stored (clock moved back, or the last run borrowed future milliseconds). EnsureAbove(max)
// makes every later NewID larger than max; a smaller value changes nothing.
// 重启后生成器从时钟开始，可能比库里已有的 id 还小（时钟回拨，或者上次运行借用了未来的毫秒）。
// EnsureAbove(max) 之后所有 NewID 都比 max 大；传更小的值不会有任何影响。
func TestEnsureAbove(t *testing.T) {
	stored := NewID() + 5_000<<12 // an id ~5 s in the future 大约 5 秒后的 id
	EnsureAbove(stored)
	prev := stored
	for range 10_000 { // crosses several 4,096-id milliseconds 跨过好几个毫秒的序号上限
		id := NewID()
		require.Greater(t, id, prev)
		prev = id
	}

	EnsureAbove(1) // far below: no effect 小得多：没有影响
	require.Greater(t, NewID(), prev)
}
