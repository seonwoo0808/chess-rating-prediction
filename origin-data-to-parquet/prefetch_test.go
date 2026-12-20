package main

import (
	"bytes"
	"errors"
	"io"
	"sync/atomic"
	"testing"
	"time"
)

type endlessReader struct{ bytes atomic.Int64 }

func (r *endlessReader) Read(p []byte) (int, error) {
	clear(p)
	r.bytes.Add(int64(len(p)))
	return len(p), nil
}

type partialErrorReader struct{ err error }

func (r partialErrorReader) Read(p []byte) (int, error) { return copy(p, "partial"), r.err }

func TestPrefetchContentsAndErrors(t *testing.T) {
	for _, size := range []int{0, 1, 4 << 20, (9 << 20) + 7} {
		data := bytes.Repeat([]byte{'a'}, size)
		p, err := newPrefetchReader(bytes.NewReader(data), 8<<20)
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(p)
		p.Close()
		if err != nil || !bytes.Equal(got, data) {
			t.Fatalf("size %d: %v", size, err)
		}
	}
	for _, expected := range []error{io.ErrUnexpectedEOF, errors.New("broken source")} {
		p, err := newPrefetchReader(partialErrorReader{expected}, 4<<20)
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(p)
		p.Close()
		if string(got) != "partial" || !errors.Is(err, expected) {
			t.Fatalf("lost source error: %q %v", got, err)
		}
	}
}

func TestPrefetchBoundAndCancellation(t *testing.T) {
	source := &endlessReader{}
	p, err := newPrefetchReader(source, 8<<20)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for p.buffered.Load() < 8<<20 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if source.bytes.Load() != 8<<20 {
		p.Close()
		t.Fatalf("prefetch did not stop at budget: %d", source.bytes.Load())
	}
	time.Sleep(10 * time.Millisecond)
	if source.bytes.Load() != 8<<20 {
		p.Close()
		t.Fatal("budget exceeded")
	}
	// The consumer releases memory for the producer to reuse.
	if _, err := io.CopyN(io.Discard, p, (4<<20)+1); err != nil {
		p.Close()
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { p.Close(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("full buffer cancellation deadlocked")
	}
	p.Close()
	if _, err := p.Read(make([]byte, 1)); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatal(err)
	}
}
