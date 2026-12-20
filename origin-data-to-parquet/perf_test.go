package main

import (
	"fmt"
	"github.com/klauspost/compress/zstd"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func BenchmarkEndToEnd(b *testing.B) {
	var moves strings.Builder
	for i := 0; i < 20; i++ {
		fmt.Fprintf(&moves, "%d. Nf3 { [%%clk 0:03:00] } Nf6 %d. Ng1 Ng8 ", 2*i+1, 2*i+2)
	}
	raw := "[Event \"Rated Blitz game\"]\n[WhiteElo \"2100\"]\n[BlackElo \"2000\"]\n[Result \"1/2-1/2\"]\n\n" + moves.String() + "1/2-1/2\n"
	dir := b.TempDir()
	input := filepath.Join(dir, "input.zst")
	enc, _ := zstd.NewWriter(nil)
	data := enc.EncodeAll([]byte(strings.Repeat(raw, 1024)), nil)
	enc.Close()
	if err := os.WriteFile(input, data, 0600); err != nil {
		b.Fatal(err)
	}
	for _, workers := range []int{1, 8} {
		b.Run(fmt.Sprintf("workers=%d", workers), func(b *testing.B) {
			for i := 0; i < b.N; i++ {
				output := filepath.Join(dir, fmt.Sprintf("out-%d-%d.parquet", workers, i))
				if err := convertWithWorkers(input, output, 1024, workers); err != nil {
					b.Fatal(err)
				}
				os.Remove(output)
			}
		})
	}
}
