package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
	"github.com/notnil/chess"
	"github.com/parquet-go/parquet-go"
)

const sample = `[Event "Rated Blitz game"]
[WhiteElo "2100"]
[BlackElo "2000"]
[Result "1-0"]

1. e4 { [%eval 0.2] [%clk 0:05:00.9] } e5 { [%clk 0:00:00] }
2. Nf3 Nc6 3. Bb5 a6 4. Ba4 Nf6 5. O-O Be7 1-0
`

func TestParse(t *testing.T) {
	row, err := parseGame(sample)
	if err != nil {
		t.Fatal(err)
	}
	if row.WhiteElo != 2100 || !row.GameType[1] || !row.Result[1] || len(row.PlyList) != 10 {
		t.Fatalf("wrong row: %+v", row)
	}
	if *row.PlyList[0].Time != 300 || *row.PlyList[1].Time != 0 || row.PlyList[2].Time != nil {
		t.Fatal("clock semantics lost")
	}
	code := binary.LittleEndian.Uint16(row.PlyList[0].Movement[:])
	if code&63 != 12 || (code>>6)&63 != 28 {
		t.Fatal("e2e4 encoding")
	}
	code = binary.LittleEndian.Uint16(row.PlyList[8].Movement[:])
	if code&63 != 4 || (code>>6)&63 != 6 {
		t.Fatal("castling encoding")
	}
}

func TestPromotion(t *testing.T) {
	fen, err := chess.FEN("7k/P7/8/8/8/8/8/7K w - - 0 1")
	if err != nil {
		t.Fatal(err)
	}
	for i, suffix := range []string{"N", "B", "R", "Q"} {
		g := chess.NewGame(fen)
		move, err := (chess.AlgebraicNotation{}).Decode(g.Position(), "a8="+suffix)
		if err != nil {
			t.Fatal(err)
		}
		encoded := encodeMove(move)
		code := binary.LittleEndian.Uint16(encoded[:])
		if code>>12 != uint16(i+1) {
			t.Fatal("promotion encoding")
		}
	}
}

func TestConversion(t *testing.T) {
	dir := t.TempDir()
	input := filepath.Join(dir, "test.pgn.zst")
	output := filepath.Join(dir, "test.parquet")
	enc, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer enc.Close()
	// Two independent Zstandard frames, multiple games, no trailing blank line.
	compressed := enc.EncodeAll([]byte(sample+"\n"), nil)
	compressed = append(compressed, enc.EncodeAll([]byte(strings.TrimSpace(sample)), nil)...)
	if err = os.WriteFile(input, compressed, 0600); err != nil {
		t.Fatal(err)
	}
	if err = convert(input, output, 1); err != nil {
		t.Fatal(err)
	}
	rows, err := parquet.ReadFile[GameRow](output)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || len(rows[1].PlyList) != 10 || rows[0].PlyList[2].Time != nil || *rows[0].PlyList[1].Time != 0 {
		t.Fatalf("round trip: %+v", rows)
	}
	if err = convert(input, output, 1); err == nil {
		t.Fatal("overwrote existing output")
	}
	after, err := parquet.ReadFile[GameRow](output)
	if err != nil || len(after) != 2 {
		t.Fatal("existing file changed")
	}
	// A truncated compressed frame must not publish a partial Parquet file.
	if err = os.WriteFile(input, compressed[:len(compressed)-5], 0600); err != nil {
		t.Fatal(err)
	}
	output = filepath.Join(dir, "broken.parquet")
	if err = convert(input, output, 1); err == nil {
		t.Fatal("accepted truncated stream")
	}
	if _, err = os.Stat(output); !os.IsNotExist(err) {
		t.Fatal("published broken output")
	}
}

func TestLongLineAndSkip(t *testing.T) {
	raw := strings.Replace(sample, "[%eval 0.2]", strings.Repeat(" ", 100000), 1)
	count := 0
	if err := readGames(strings.NewReader(raw+sample), func(s string) error { count++; _, err := parseGame(s); return err }); err != nil {
		t.Fatal(err)
	}
	if count != 2 {
		t.Fatal(count)
	}
	for _, raw := range []string{strings.Replace(sample, "Rated Blitz", "Rated UltraBullet", 1), strings.Replace(sample, "2100", "?", 1)} {
		if _, err := parseGame(raw); err != errSkip {
			t.Fatalf("expected skip: %v", err)
		}
	}
	if _, err := parseGame(strings.Replace(sample, "0:05:00.9", "0:99:00", 1)); err == nil {
		t.Fatal("accepted bad clock")
	}
}

func TestParallelOrderAndConcurrency(t *testing.T) {
	const workers = 4
	var input strings.Builder
	for i := 0; i < 40; i++ {
		input.WriteString(fmt.Sprintf("[Event \"%d\"]\n1. e4 1-0\n", i))
	}
	started := make(chan struct{}, workers)
	release := make(chan struct{})
	completed := make(chan error, 1)
	var active, peak atomic.Int32
	go func() {
		next := uint32(0)
		completed <- parallelGames(strings.NewReader(input.String()), workers, func(raw string) (GameRow, error) {
			n := active.Add(1)
			defer active.Add(-1)
			for old := peak.Load(); n > old; old = peak.Load() {
				if peak.CompareAndSwap(old, n) {
					break
				}
			}
			var id uint32
			fmt.Sscanf(raw, "[Event \"%d\"]", &id)
			if id < workers {
				started <- struct{}{}
				<-release
			}
			// Vary completion order independently of input order.
			if id%3 == 0 {
				time.Sleep(time.Millisecond)
			}
			return GameRow{WhiteElo: id}, nil
		}, func(row GameRow, err error) error {
			if row.WhiteElo != next {
				return fmt.Errorf("got %d want %d", row.WhiteElo, next)
			}
			next++
			return err
		})
	}()
	for i := 0; i < workers; i++ {
		select {
		case <-started:
		case <-time.After(5 * time.Second):
			close(release)
			t.Fatal("workers did not run concurrently")
		}
	}
	close(release)
	select {
	case err := <-completed:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("pipeline deadlocked")
	}
	if peak.Load() != workers {
		t.Fatalf("peak workers = %d", peak.Load())
	}
}

func TestParallelErrorsAndBounds(t *testing.T) {
	sentinel := errors.New("stop")
	for _, parseFailure := range []bool{false, true} {
		var parsed atomic.Int32
		done := make(chan error, 1)
		go func() {
			done <- parallelGames(strings.NewReader(strings.Repeat(sample, 1000)), 3, func(raw string) (GameRow, error) {
				parsed.Add(1)
				if parseFailure {
					return GameRow{}, sentinel
				}
				return GameRow{}, nil
			}, func(row GameRow, err error) error {
				if err != nil {
					return err
				}
				return sentinel
			})
		}()
		select {
		case err := <-done:
			if !errors.Is(err, sentinel) {
				t.Fatal(err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("cancellation deadlocked")
		}
		if parsed.Load() > 8 {
			t.Fatalf("unbounded pending games: %d", parsed.Load())
		}
	}
	if err := parallelGames(strings.NewReader(""), 0, parseGame, func(GameRow, error) error { return nil }); err == nil {
		t.Fatal("accepted zero workers")
	}
}

func TestSerialParallelEquivalent(t *testing.T) {
	dir := t.TempDir()
	input := filepath.Join(dir, "input.pgn.zst")
	enc, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer enc.Close()
	var raw strings.Builder
	for i := 0; i < 24; i++ {
		game := strings.Replace(sample, "2100", strconv.Itoa(2100+i), 1)
		if i%5 == 0 {
			game = strings.Replace(game, "Rated Blitz", "Rated UltraBullet", 1)
		}
		raw.WriteString(game)
	}
	if err = os.WriteFile(input, enc.EncodeAll([]byte(raw.String()), nil), 0600); err != nil {
		t.Fatal(err)
	}
	var baseline []GameRow
	for _, workers := range []int{1, 4} {
		output := filepath.Join(dir, fmt.Sprintf("%d.parquet", workers))
		if err = convertWithWorkers(input, output, 3, workers); err != nil {
			t.Fatal(err)
		}
		rows, err := parquet.ReadFile[GameRow](output)
		if err != nil {
			t.Fatal(err)
		}
		if workers == 1 {
			baseline = rows
		} else if !reflect.DeepEqual(baseline, rows) {
			t.Fatal("parallel output differs")
		}
	}
	// Parsing failure must remove temporary output, even with queued work.
	rawText := strings.Replace(sample, "0:05:00.9", "0:99:00", 1) + strings.Repeat(sample, 30)
	if err = os.WriteFile(input, enc.EncodeAll([]byte(rawText), nil), 0600); err != nil {
		t.Fatal(err)
	}
	if err = convertWithWorkers(input, filepath.Join(dir, "bad.parquet"), 3, 4); err == nil {
		t.Fatal("accepted malformed clock")
	}
	temps, _ := filepath.Glob(filepath.Join(dir, ".pgn-parquet-*"))
	if len(temps) != 0 {
		t.Fatal("temporary output leaked")
	}
}

func BenchmarkParallelPGN(b *testing.B) {
	input := strings.Repeat(sample, 128)
	for _, workers := range []int{1, 4} {
		b.Run(fmt.Sprintf("workers=%d", workers), func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				if err := parallelGames(strings.NewReader(input), workers, parseGame, func(_ GameRow, err error) error { return err }); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func TestLookaheadKeepsWorkersBusy(t *testing.T) {
	// A slow first game must not stop all the other workers after only 2*workers games.
	first := make(chan struct{})
	var count atomic.Int32
	done := make(chan error, 1)
	go func() {
		done <- parallelGamesConfigured(strings.NewReader(strings.Repeat(sample, 80)), 4, 64, nil, func(raw string) (GameRow, error) {
			n := count.Add(1)
			if n == 1 {
				select {
				case <-first:
				case <-time.After(5 * time.Second):
					return GameRow{}, errors.New("lookahead stalled")
				}
			}
			if n == 32 {
				close(first)
			}
			return GameRow{}, nil
		}, func(_ GameRow, err error) error { return err })
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(6 * time.Second):
		t.Fatal("pipeline did not complete")
	}
	if count.Load() != 80 {
		t.Fatal(count.Load())
	}
}

func TestBatchedOutputBoundaries(t *testing.T) {
	dir := t.TempDir()
	input := filepath.Join(dir, "in.zst")
	var raw strings.Builder
	for i := 0; i < 73; i++ {
		raw.WriteString(strings.Replace(sample, "2100", strconv.Itoa(2100+i), 1))
	}
	enc, _ := zstd.NewWriter(nil)
	compressed := enc.EncodeAll([]byte(raw.String()), nil)
	enc.Close()
	if err := os.WriteFile(input, compressed, 0600); err != nil {
		t.Fatal(err)
	}
	for _, batch := range []int{1, 16, 100} {
		out := filepath.Join(dir, fmt.Sprintf("out-%d.parquet", batch))
		if err := convertConfigured(input, out, 11, convertOptions{workers: 4, queue: 32, batch: batch, decoderWorkers: 2, prefetchBytes: 4 << 20}); err != nil {
			t.Fatal(err)
		}
		rows, err := parquet.ReadFile[GameRow](out)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != 73 {
			t.Fatal(len(rows))
		}
		for i, row := range rows {
			if row.WhiteElo != uint32(2100+i) || len(row.PlyList) != 10 {
				t.Fatalf("row %d changed", i)
			}
		}
	}
}
