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
