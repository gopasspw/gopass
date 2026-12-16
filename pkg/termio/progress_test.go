package termio

import (
	"bytes"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func ExampleProgressBar() { //nolint:testableexamples
	maxVal := 100
	pb := NewProgressBar(int64(maxVal))

	for range maxVal + 20 {
		pb.Inc()
		pb.Add(23)
		pb.Set(42)
		time.Sleep(150 * time.Millisecond)
	}

	time.Sleep(5 * time.Second)
	pb.Done()
}

func TestProgress(t *testing.T) {
	maxVal := 2
	pb := NewProgressBar(int64(maxVal))
	pb.Hidden = true
	pb.Inc()
	assert.Equal(t, int64(1), pb.current)
}

func TestProgressNil(t *testing.T) {
	t.Parallel()

	var pb *ProgressBar
	pb.Inc()
	pb.Add(4)
	pb.Done()
}

func TestProgressBytes(t *testing.T) {
	maxSize := 2 << 24
	pb := NewProgressBar(int64(maxSize))
	pb.Hidden = true
	pb.Bytes = true

	for i := range 24 {
		pb.Set(2 << (i + 1))
	}

	assert.Equal(t, int64(maxSize), pb.current)
	pb.Done()
}

func TestProgressNegativeTotalAndConcurrentRace(t *testing.T) {
	var buf bytes.Buffer
	origStderr := Stderr
	Stderr = &buf
	t.Cleanup(func() {
		Stderr = origStderr
	})

	pb := NewProgressBar(-1)
	pb.Bytes = true

	// Negative current and total must not wrap around uint64 to 18 EB.
	pb.Set(-10)
	pb.doPrint()
	assert.NotContains(t, buf.String(), "EB")
	assert.Contains(t, buf.String(), "0 B")

	buf.Reset()
	pb = NewProgressBar(-1)
	pb.Bytes = true

	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 50 {
				pb.Inc()
				pb.Add(16)
			}
		}()
	}
	wg.Wait()
	pb.Done()

	assert.NotContains(t, buf.String(), "EB")
	assert.Equal(t, int64(8*50*17), pb.current)
	assert.GreaterOrEqual(t, pb.total, pb.current)

	// Concurrent Set / Inc / Add / Done must also be race-free.
	buf.Reset()
	pb2 := NewProgressBar(100)
	pb2.Bytes = true
	for i := range 8 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			for j := range 25 {
				pb2.Set(int64(idx*25 + j))
				pb2.Inc()
				pb2.Add(4)
			}
		}(i)
	}
	wg.Wait()
	pb2.Done()
	assert.NotContains(t, buf.String(), "EB")
}
