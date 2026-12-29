package perf_test

import (
	"fmt"
	"io"
	"os"
	"runtime"
	"runtime/debug"
	"strings"
	"testing"
	"time"

	"tradematching/test/perf/load"
)

// fixedMemoryLimit 是固定回收條件的記憶體上限。
const fixedMemoryLimit = 512 << 20

const (
	interleavedRounds = 10
	// interleavedCommands 是每次量測的指令數，各模式做相同的工作。
	interleavedCommands = 2_000_000
)

// gcCondition 是一種垃圾回收條件。fixed 時關閉依常駐記憶體比例觸發的回收，
// 只在用到記憶體上限時回收，各模式的回收門檻因此相同。
type gcCondition struct {
	name  string
	fixed bool
}

var gcConditions = []gcCondition{
	{name: "固定垃圾回收條件", fixed: true},
	{name: "預設垃圾回收條件"},
}

// interleavedRun 是一次量測，以及量測當時的回收設定。
type interleavedRun struct {
	mode        observeMode
	result      load.Result
	gcPercent   int
	memoryLimit int64
}

// runInterleaved 逐輪量測四種模式，每一輪的起點往後移一個，抵銷順序與機器狀態漂移。
// 返回前恢復回收設定。
func runInterleaved(tb testing.TB, l load.Load, condition gcCondition, rounds, commands int) []interleavedRun {
	tb.Helper()
	if condition.fixed {
		percent := debug.SetGCPercent(-1)
		limit := debug.SetMemoryLimit(fixedMemoryLimit)
		defer func() {
			debug.SetMemoryLimit(limit)
			debug.SetGCPercent(percent)
		}()
	}

	var runs []interleavedRun
	for round := range rounds {
		for i := range observeModes {
			mode := observeModes[(round+i)%len(observeModes)]
			runs = append(runs, measureMode(tb, l, mode, commands))
		}
	}
	return runs
}

// measureMode 以新的服務與客戶端量測一次。
func measureMode(tb testing.TB, l load.Load, mode observeMode, commands int) interleavedRun {
	tb.Helper()
	address, _, stop := startMode(tb, mode)
	defer stop()
	client, err := load.Dial(address, l)
	if err != nil {
		tb.Fatal(err)
	}
	defer client.Close()
	if _, err := client.Run(benchmarkWarmup); err != nil {
		tb.Fatal(err)
	}

	runtime.GC()
	percent := debug.SetGCPercent(-1)
	debug.SetGCPercent(percent)
	run := interleavedRun{mode: mode, gcPercent: percent, memoryLimit: debug.SetMemoryLimit(-1)}
	if run.result, err = client.Run(commands); err != nil {
		tb.Fatal(err)
	}
	return run
}

// printInterleaved 把一種條件的結果印成 Markdown 表格。
func printInterleaved(w io.Writer, condition gcCondition, runs []interleavedRun) {
	columns := []struct {
		title, format string
		value         func(load.Result) float64
	}{
		{"每秒指令數", "%.0f", func(r load.Result) float64 { return r.Rate }},
		{"p50（ms）", "%.3f", func(r load.Result) float64 { return r.P50.Seconds() * 1000 }},
		{"p99（ms）", "%.3f", func(r load.Result) float64 { return r.P99.Seconds() * 1000 }},
		{"配置次數／指令", "%.2f", func(r load.Result) float64 { return r.Allocs }},
		{"位元組／指令", "%.1f", func(r load.Result) float64 { return r.Bytes }},
		{"GC 次數／百萬指令", "%.2f", func(r load.Result) float64 { return float64(r.GCs) / float64(r.Commands) * 1e6 }},
	}
	summarize := func(key string, value func(load.Result) float64) (load.Summary, int) {
		var values []float64
		for _, run := range runs {
			if run.mode.key == key {
				values = append(values, value(run.result))
			}
		}
		return load.Summarize(values), len(values)
	}

	fmt.Fprintf(w, "\n%s：中位數（最小～最大），百分比為中位數相對於關閉觀測的差異\n\n| 模式 |", condition.name)
	for _, column := range columns {
		fmt.Fprintf(w, " %s |", column.title)
	}
	fmt.Fprintf(w, " 次數 |\n|%s\n", strings.Repeat("---|", len(columns)+2))
	for _, mode := range observeModes {
		fmt.Fprintf(w, "| %s |", mode.name)
		count := 0
		for _, column := range columns {
			s, n := summarize(mode.key, column.value)
			count = n
			fmt.Fprintf(w, " "+column.format+"（"+column.format+"～"+column.format+"）", s.Median, s.Min, s.Max)
			if mode.key != "off" {
				base, _ := summarize("off", column.value)
				fmt.Fprintf(w, " %+.1f%%", load.Diff(base.Median, s.Median))
			}
			fmt.Fprint(w, " |")
		}
		fmt.Fprintf(w, " %d |\n", count)
	}
}

// BenchmarkObserveInterleaved 以交錯順序重測批次負載。須以 -benchtime=1x 執行。
func BenchmarkObserveInterleaved(b *testing.B) {
	for _, condition := range gcConditions {
		runs := runInterleaved(b, load.Batch, condition, interleavedRounds, interleavedCommands)
		printInterleaved(os.Stdout, condition, runs)
	}
	fmt.Printf("\n環境：%s、%s/%s、%d CPU、%s\n",
		runtime.Version(), runtime.GOOS, runtime.GOARCH, runtime.NumCPU(), time.Now().Format(time.DateOnly))
}
