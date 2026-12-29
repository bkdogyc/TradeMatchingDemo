package perf_test

import (
	"bytes"
	"runtime/debug"
	"slices"
	"strings"
	"testing"

	"tradematching/test/perf/load"
)

// TestInterleaved 驗證 F261229529-AC003：批次重測交錯量測、套用回收條件並恢復設定。
func TestInterleaved(t *testing.T) {
	gcSettings := func() (int, int64) {
		percent := debug.SetGCPercent(-1)
		debug.SetGCPercent(percent)
		return percent, debug.SetMemoryLimit(-1)
	}
	percent, limit := gcSettings()

	for _, condition := range gcConditions {
		t.Run(condition.name, func(t *testing.T) {
			const rounds, commands = 2, 4096
			runs := runInterleaved(t, load.Batch, condition, rounds, commands)

			var order []string
			for _, r := range runs {
				order = append(order, r.mode.key)
				if r.result.Commands < commands || r.result.Trades != r.result.Commands {
					t.Errorf("%s：送出 %d、成交回報 %d", r.mode.key, r.result.Commands, r.result.Trades)
				}
				wantPercent, wantLimit := percent, limit
				if condition.fixed {
					wantPercent, wantLimit = -1, fixedMemoryLimit
				}
				if r.gcPercent != wantPercent || r.memoryLimit != wantLimit {
					t.Errorf("%s：量測時 GOGC %d、記憶體上限 %d，預期 %d、%d",
						r.mode.key, r.gcPercent, r.memoryLimit, wantPercent, wantLimit)
				}
			}
			want := []string{
				"off", "sampled0", "sampled1", "sampled100",
				"sampled0", "sampled1", "sampled100", "off",
			}
			if !slices.Equal(order, want) {
				t.Errorf("量測順序 %q，預期 %q", order, want)
			}
			if p, l := gcSettings(); p != percent || l != limit {
				t.Errorf("回收設定沒有恢復：GOGC %d、記憶體上限 %d", p, l)
			}

			var out bytes.Buffer
			printInterleaved(&out, condition, runs)
			for _, text := range []string{condition.name, "中位數（最小～最大）", "GC 次數／百萬指令", "| 關閉觀測 |", "| 開啟、取樣 100% |", "%"} {
				if !strings.Contains(out.String(), text) {
					t.Errorf("輸出缺少「%s」：\n%s", text, out.String())
				}
			}
		})
	}
}
