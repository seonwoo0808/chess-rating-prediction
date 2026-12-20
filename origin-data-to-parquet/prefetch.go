package main

import (
	"context"
	"errors"
	"io"
	"sync"
	"sync/atomic"
)

// prefetchReader decouples decompression from game splitting and parsing.
// It allocates fixed-size chunks lazily, up to the configured byte budget.
// A chunk is recycled only after the consumer has read all of its bytes.
// Close must run before closing the source, and is not concurrent with Read.
type prefetchReader struct {
	cancel   context.CancelFunc
	stopped  chan struct{}
	ready    chan prefetchChunk
	free     chan []byte
	current  prefetchChunk
	offset   int
	closed   bool
	once     sync.Once
	buffered atomic.Int64
}
type prefetchChunk struct {
	data []byte
	err  error
}

func newPrefetchReader(source io.Reader, budget int64) (*prefetchReader, error) {
	const chunkSize = 4 << 20
	if budget < chunkSize {
		return nil, errors.New("prefetch budget must be at least 4 MiB")
	}
	slots64 := budget / chunkSize
	if slots64 > int64(int(^uint(0)>>1)) {
		return nil, errors.New("prefetch budget too large")
	}
	slots := int(slots64)
	ctx, cancel := context.WithCancel(context.Background())
	p := &prefetchReader{cancel: cancel, stopped: make(chan struct{}), ready: make(chan prefetchChunk, slots), free: make(chan []byte, slots)}
	go func() {
		defer close(p.stopped)
		defer close(p.ready)
		allocated := 0
		for {
			if ctx.Err() != nil {
				return
			}
			var buf []byte
			select {
			case buf = <-p.free:
			default:
			}
			if buf == nil {
				if allocated < slots {
					buf = make([]byte, chunkSize)
					allocated++
				} else {
					select {
					case buf = <-p.free:
					case <-ctx.Done():
						return
					}
				}
			}
			n, err := readPrefetchChunk(source, buf)
			p.buffered.Add(int64(n))
			select {
			case p.ready <- prefetchChunk{buf[:n], err}:
			case <-ctx.Done():
				return
			}
			if err != nil {
				return
			}
		}
	}()
	return p, nil
}

func (p *prefetchReader) Read(dst []byte) (int, error) {
	if p.closed {
		return 0, io.ErrClosedPipe
	}
	if len(dst) == 0 {
		return 0, nil
	}
	if p.offset == len(p.current.data) {
		err := p.current.err
		if p.current.data != nil {
			p.free <- p.current.data[:cap(p.current.data)]
		}
		p.current = prefetchChunk{}
		p.offset = 0
		if err != nil {
			return 0, err
		}
		item, ok := <-p.ready
		if !ok {
			return 0, io.EOF
		}
		p.current = item
		if len(item.data) == 0 {
			return 0, item.err
		}
	}
	n := copy(dst, p.current.data[p.offset:])
	p.offset += n
	p.buffered.Add(-int64(n))
	return n, nil
}

func (p *prefetchReader) Close() {
	p.once.Do(func() {
		p.cancel()
		<-p.stopped
		p.closed = true
		p.current = prefetchChunk{}
		for range p.ready {
		} // release queued chunks on cancellation
		for {
			select {
			case <-p.free:
			default:
				return
			}
		}
	})
}

// Preserve source errors, especially io.ErrUnexpectedEOF from a damaged zstd
// frame. io.ReadFull would make that indistinguishable from a clean short tail.
func readPrefetchChunk(r io.Reader, buf []byte) (int, error) {
	n, empty := 0, 0
	for n < len(buf) {
		count, err := r.Read(buf[n:])
		n += count
		if err != nil {
			return n, err
		}
		if count == 0 {
			empty++
			if empty >= 100 {
				return n, io.ErrNoProgress
			}
		} else {
			empty = 0
		}
	}
	return n, nil
}
