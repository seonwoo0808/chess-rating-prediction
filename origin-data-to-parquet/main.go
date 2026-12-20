package main

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"runtime/pprof"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/klauspost/compress/zstd"
	"github.com/notnil/chess"
	"github.com/parquet-go/parquet-go"
	parquetzstd "github.com/parquet-go/parquet-go/compress/zstd"
)

// GameType order: Bullet, Blitz, Rapid, Classical.
// Result order: 0-1, 1-0, 1/2-1/2. Lists always contain 4 and 3 values.
type GameRow struct {
	GameType []bool `parquet:"game_type,list"`
	WhiteElo uint32 `parquet:"white_elo"`
	BlackElo uint32 `parquet:"black_elo"`
	Result   []bool `parquet:"result,list"`
	PlyList  []Ply  `parquet:"ply_list,list"`
}

type Ply struct {
	// Little-endian uint16: from bits 0..5, to 6..11, promotion 12..14.
	// Squares: a1=0, b1=1, ..., h8=63; promotion: none=0,N=1,B=2,R=3,Q=4.
	Movement [2]byte `parquet:"movement"`
	// Remaining clock AFTER the move, whole seconds (fraction truncated).
	// nil means no clock annotation; zero is a real zero-second clock.
	Time *uint32 `parquet:"time,optional"`
}

func main() {
	log.SetFlags(0)
	output := flag.String("o", "", "output path (default: input basename.parquet)")
	workers := flag.Int("workers", runtime.GOMAXPROCS(0), "parallel PGN parsers (default: available CPUs)")
	queue := flag.Int("queue-size", 0, "pending games (0: max of 256 and workers*16)")
	batch := flag.Int("batch-size", 8192, "games per Parquet write")
	decoderWorkers := flag.Int("decoder-workers", 2, "Zstandard decoder concurrency")
	prefetchMiB := flag.Int64("prefetch-mib", 1024, "decompressed PGN read-ahead memory in MiB (0 disables, otherwise >=4)")
	profile := flag.String("cpuprofile", "", "optional 30-second CPU profile output (must not exist)")
	group := flag.Int64("row-group-size", 8192, "games per Parquet row group")
	flag.Usage = func() {
		fmt.Fprintf(flag.CommandLine.Output(), "Usage: %s [-o output.parquet] [-workers N] [-row-group-size 8192] input.pgn.zst\n", os.Args[0])
		flag.PrintDefaults()
	}
	flag.Parse()
	if flag.NArg() != 1 || *group <= 0 || *workers <= 0 || *queue < 0 || *batch <= 0 || *decoderWorkers <= 0 {
		flag.Usage()
		os.Exit(2)
	}
	input := flag.Arg(0)
	if *output == "" {
		*output = strings.TrimSuffix(strings.TrimSuffix(input, ".zst"), ".pgn") + ".parquet"
	}
	if *prefetchMiB < 0 || (*prefetchMiB > 0 && *prefetchMiB < 4) || *prefetchMiB > math.MaxInt64/(1<<20) {
		log.Fatal("prefetch-mib must be 0 or >=4 and fit in int64 bytes")
	}
	if *queue == 0 {
		*queue = max(256, *workers*16)
	}
	stopProfile, err := startProfile(*profile)
	if err != nil {
		log.Fatal(err)
	}
	err = convertConfigured(input, *output, *group, convertOptions{workers: *workers, queue: *queue, batch: *batch, decoderWorkers: *decoderWorkers, prefetchBytes: *prefetchMiB << 20})
	stopProfile()
	if err != nil {
		log.Fatal(err)
	}
}

func convert(input, output string, group int64) error {
	return convertWithWorkers(input, output, group, runtime.GOMAXPROCS(0))
}

type convertOptions struct {
	workers, queue, batch, decoderWorkers int
	prefetchBytes                         int64
}

func convertWithWorkers(input, output string, group int64, workers int) error {
	return convertConfigured(input, output, group, convertOptions{workers: workers, queue: max(256, workers*16), batch: 256, decoderWorkers: 2, prefetchBytes: 64 << 20})
}

func convertConfigured(input, output string, group int64, options convertOptions) error {
	workers := options.workers
	if options.queue <= 0 || options.batch <= 0 || options.decoderWorkers <= 0 {
		return errors.New("queue-size, batch-size and decoder-workers must be positive")
	}
	if workers <= 0 {
		return errors.New("workers must be positive")
	}
	if group <= 0 {
		return errors.New("row-group-size must be positive")
	}
	if _, err := os.Lstat(output); err == nil {
		return fmt.Errorf("output already exists: %s", output)
	} else if !os.IsNotExist(err) {
		return err
	}
	f, err := os.Open(input)
	if err != nil {
		return err
	}
	defer f.Close()
	decoder, err := zstd.NewReader(f, zstd.WithDecoderConcurrency(options.decoderWorkers), zstd.WithDecoderMaxMemory(256<<20))
	if err != nil {
		return err
	}
	defer decoder.Close()
	// Publish only a complete file, without overwriting an existing output.
	tmp, err := os.CreateTemp(filepath.Dir(output), ".pgn-parquet-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	w := parquet.NewGenericWriter[GameRow](tmp, parquet.MaxRowsPerRowGroup(group), parquet.Compression(&parquetzstd.Codec{}))
	var seen, written, skipped int64
	stats := &pipelineStats{}
	var source io.Reader = decoder
	if options.prefetchBytes != 0 {
		prefetch, err := newPrefetchReader(decoder, options.prefetchBytes)
		if err != nil {
			return err
		}
		defer prefetch.Close()
		source = prefetch
		stats.buffered = &prefetch.buffered
	}
	log.Printf("workers=%d GOMAXPROCS=%d NumCPU=%d queue=%d batch=%d decoder-workers=%d prefetch-MiB=%d", workers, runtime.GOMAXPROCS(0), runtime.NumCPU(), options.queue, options.batch, options.decoderWorkers, options.prefetchBytes>>20)
	stopLog := stats.report(workers)
	defer stopLog()
	rows := make([]GameRow, 0, options.batch)
	flush := func() error {
		if len(rows) == 0 {
			return nil
		}
		start := time.Now()
		n, err := w.Write(rows)
		stats.writeNS.Add(time.Since(start).Nanoseconds())
		stats.written.Add(int64(n))
		clear(rows)
		rows = rows[:0]
		return err
	}
	err = parallelGamesConfigured(source, workers, options.queue, stats, parseGame, func(row GameRow, parseErr error) error {
		seen++
		err := parseErr
		if errors.Is(err, errSkip) {
			skipped++
			stats.skipped.Add(1)
			return nil
		}
		if err != nil {
			return fmt.Errorf("game %d: %w", seen, err)
		}
		rows = append(rows, row)
		written++
		if len(rows) == cap(rows) {
			return flush()
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("conversion failed: %w", err)
	}
	if err = flush(); err != nil {
		return err
	}
	closeStart := time.Now()
	if err = w.Close(); err != nil {
		return err
	}
	stats.writeNS.Add(time.Since(closeStart).Nanoseconds())
	if err = tmp.Close(); err != nil {
		return err
	}
	// Link is atomic and fails if output already exists (same filesystem).
	if err = os.Link(tmp.Name(), output); err != nil {
		return fmt.Errorf("publish output: %w", err)
	}
	log.Printf("Saved %s: read=%d written=%d skipped=%d", output, seen, written, skipped)
	return nil
}

// parallelGames overlaps streaming input, independent PGN parsing, and ordered
// output. Each job has a buffered result slot, so a slow early game cannot cause
// an unbounded reorder map. At most 2*workers+2 games are in flight.
func parallelGames(r io.Reader, workers int, parse func(string) (GameRow, error), visit func(GameRow, error) error) error {
	return parallelGamesConfigured(r, workers, workers*2, nil, parse, visit)
}

func parallelGamesConfigured(r io.Reader, workers, queue int, stats *pipelineStats, parse func(string) (GameRow, error), visit func(GameRow, error) error) error {
	if workers <= 0 || queue <= 0 {
		return errors.New("workers and queue-size must be positive")
	}
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	defer func() { cancel(); wg.Wait() }()
	type result struct {
		row GameRow
		err error
	}
	type job struct {
		raw  string
		done chan result
	}
	jobs := make(chan job, queue)
	ordered := make(chan chan result, queue)
	readErr := make(chan error, 1)
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer close(ordered)
		defer close(jobs)
		readErr <- readGames(r, func(raw string) error {
			if stats != nil {
				stats.read.Add(1)
			}
			done := make(chan result, 1)
			select {
			case ordered <- done:
			case <-ctx.Done():
				return ctx.Err()
			}
			select {
			case jobs <- job{raw, done}:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
	}()
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-ctx.Done():
					return
				case j, ok := <-jobs:
					if !ok {
						return
					}
					if ctx.Err() != nil {
						return
					}
					start := time.Now()
					row, err := parse(j.raw)
					if stats != nil {
						stats.parseNS.Add(time.Since(start).Nanoseconds())
						stats.parsed.Add(1)
					}
					j.done <- result{row, err}
				}
			}
		}()
	}
	for done := range ordered {
		res := <-done
		if err := visit(res.row, res.err); err != nil {
			return err
		}
	}
	return <-readErr
}

// Lichess exports have a header block followed by movetext per game.
// Buffer at most one game; never materialize the decompressed database.
func readGames(r io.Reader, visit func(string) error) error {
	const maxGame = 16 << 20
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64<<10), maxGame)
	var b strings.Builder
	moves := false
	flush := func() error {
		if b.Len() == 0 {
			return nil
		}
		err := visit(b.String())
		b.Reset()
		moves = false
		return err
	}
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		line = strings.TrimPrefix(line, "\ufeff")
		if line == "" {
			continue
		}
		tag := strings.HasPrefix(line, "[") && !strings.HasPrefix(line, "[%")
		if tag && moves {
			if err := flush(); err != nil {
				return err
			}
		}
		if !tag {
			moves = true
		}
		if b.Len()+len(line)+1 > maxGame {
			return errors.New("PGN game exceeds 16 MiB limit")
		}
		b.WriteString(line)
		b.WriteByte('\n')
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	return flush()
}

var errSkip = errors.New("outside supported dataset")
var tagRE = regexp.MustCompile(`(?m)^\[(\w+)\s+"((?:[^"\\]|\\.)*)"\]\s*$`)
var clockRE = regexp.MustCompile(`\[%clk\s+(\d+):(\d{2}):(\d{2})(?:\.\d+)?\]`)

func parseGame(raw string) (row GameRow, err error) {
	// The PGN dependency can panic on malformed comments. Report the record.
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("invalid PGN: %v", p)
		}
	}()
	tags := map[string]string{}
	for _, m := range tagRE.FindAllStringSubmatch(raw, -1) {
		tags[m[1]] = m[2]
	}
	row.GameType = make([]bool, 4)
	found := false
	for i, name := range []string{"Bullet", "Blitz", "Rapid", "Classical"} {
		if strings.HasPrefix(tags["Event"], "Rated "+name+" ") {
			row.GameType[i] = true
			found = true
			break
		}
	}
	if !found {
		return row, errSkip
	}
	if v := tags["Variant"]; v != "" && v != "Standard" {
		return row, errSkip
	}
	if tags["FEN"] != "" {
		return row, errSkip
	} // Schema assumes the standard initial board.
	row.Result = make([]bool, 3)
	found = false
	for i, result := range []string{"0-1", "1-0", "1/2-1/2"} {
		if tags["Result"] == result {
			row.Result[i] = true
			found = true
		}
	}
	if !found {
		return row, errSkip
	}
	elo := func(s string) (uint32, error) {
		if s == "" || s == "?" {
			return 0, errSkip
		}
		n, e := strconv.ParseUint(s, 10, 32)
		if e != nil {
			return 0, e
		}
		return uint32(n), nil
	}
	if row.WhiteElo, err = elo(tags["WhiteElo"]); err != nil {
		return row, err
	}
	if row.BlackElo, err = elo(tags["BlackElo"]); err != nil {
		return row, err
	}
	option, err := chess.PGN(strings.NewReader(raw))
	if err != nil {
		return row, err
	}
	game := chess.NewGame(option)
	if string(game.Outcome()) != tags["Result"] {
		return row, errors.New("header and movetext results differ")
	}
	comments := game.Comments()
	for i, m := range game.Moves() {
		ply := Ply{Movement: encodeMove(m)}
		if i < len(comments) {
			for _, comment := range comments[i] {
				if !strings.Contains(comment, "[%clk") {
					continue
				}
				match := clockRE.FindStringSubmatch(comment)
				if match == nil {
					return row, fmt.Errorf("invalid clock at ply %d", i+1)
				}
				h, e := strconv.ParseUint(match[1], 10, 32)
				if e != nil {
					return row, e
				}
				minute, _ := strconv.ParseUint(match[2], 10, 32)
				second, _ := strconv.ParseUint(match[3], 10, 32)
				seconds := h*3600 + minute*60 + second
				if minute >= 60 || second >= 60 || seconds > math.MaxUint32 {
					return row, fmt.Errorf("clock out of range at ply %d", i+1)
				}
				value := uint32(seconds)
				ply.Time = &value
			}
		}
		row.PlyList = append(row.PlyList, ply)
	}
	return row, nil
}

func encodeMove(m *chess.Move) [2]byte {
	var promotion uint16
	switch m.Promo() {
	case chess.Knight:
		promotion = 1
	case chess.Bishop:
		promotion = 2
	case chess.Rook:
		promotion = 3
	case chess.Queen:
		promotion = 4
	}
	code := uint16(m.S1()) | uint16(m.S2())<<6 | promotion<<12
	var result [2]byte
	binary.LittleEndian.PutUint16(result[:], code)
	return result
}

// Counters include wall time in each stage, not OS CPU utilization.
type pipelineStats struct {
	read, parsed, written, skipped, parseNS, writeNS atomic.Int64
	buffered                                         *atomic.Int64
}

func (s *pipelineStats) report(workers int) func() {
	done := make(chan struct{})
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		last := time.Now()
		var oldParsed, oldParseNS, oldWriteNS int64
		for {
			select {
			case <-done:
				return
			case now := <-ticker.C:
				parsed, pns, wns := s.parsed.Load(), s.parseNS.Load(), s.writeNS.Load()
				elapsed := now.Sub(last).Seconds()
				buffered := int64(0)
				if s.buffered != nil {
					buffered = s.buffered.Load()
				}
				log.Printf("prefetch-MiB=%d read=%d parsed=%d written=%d skipped=%d games/s=%.1f parser-busy=%.0f%% writer-busy=%.0f%%", buffered>>20, s.read.Load(), parsed, s.written.Load(), s.skipped.Load(), float64(parsed-oldParsed)/elapsed, 100*float64(pns-oldParseNS)/1e9/elapsed/float64(workers), 100*float64(wns-oldWriteNS)/1e9/elapsed)
				last = now
				oldParsed = parsed
				oldParseNS = pns
				oldWriteNS = wns
			}
		}
	}()
	return func() { close(done); <-stopped }
}

func startProfile(path string) (func(), error) {
	if path == "" {
		return func() {}, nil
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return nil, err
	}
	if err = pprof.StartCPUProfile(f); err != nil {
		f.Close()
		return nil, err
	}
	var once sync.Once
	stop := func() {
		once.Do(func() {
			pprof.StopCPUProfile()
			if err := f.Close(); err != nil {
				log.Printf("CPU profile close: %v", err)
			}
			log.Printf("CPU profile saved: %s", path)
		})
	}
	timer := time.AfterFunc(30*time.Second, stop)
	return func() { timer.Stop(); stop() }, nil
}
