package perf_test

import (
	"math"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// readmeSection 回傳標題為 heading 的小節，到下一個同層或更上層標題為止。
// 程式碼區塊內的「#」不算標題。找不到時回傳空字串。
func readmeSection(text, heading string) string {
	level := func(line string) int { return len(line) - len(strings.TrimLeft(line, "#")) }
	var section strings.Builder
	found, fenced := false, false
	for line := range strings.Lines(text) {
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			fenced = !fenced
		} else if !fenced {
			if strings.TrimRight(line, "\n") == heading {
				found = true
				continue
			}
			if n := level(line); found && n > 0 && n <= level(heading) {
				break
			}
		}
		if found {
			section.WriteString(line)
		}
	}
	return section.String()
}

// readmeTable 解析小節中的結果表，回傳「第一欄 → 五項數值」，並檢查中位數落在範圍內。
func readmeTable(t *testing.T, section string, names []string) map[string][]baselineCell {
	t.Helper()
	rows := map[string][]baselineCell{}
	for line := range strings.Lines(section) {
		fields := strings.Split(strings.Trim(strings.TrimSpace(line), "|"), "|")
		name := strings.TrimSpace(fields[0])
		for _, want := range names {
			if name != want {
				continue
			}
			if len(fields) != 7 {
				t.Fatalf("欄位數 %d，預期 7（名稱、五項數值、次數）：%s", len(fields), line)
			}
			cells := make([]baselineCell, 5)
			for i := range cells {
				text := strings.TrimSpace(fields[i+1])
				m := baselineCellPattern.FindStringSubmatch(text)
				if m == nil {
					t.Fatalf("無法解析 %q：%s", text, line)
				}
				number := func(s string) float64 {
					v, err := strconv.ParseFloat(s, 64)
					if err != nil {
						t.Fatal(err)
					}
					return v
				}
				median, low, high := number(m[1]), number(m[2]), number(m[3])
				if median <= 0 || low > median || median > high {
					t.Errorf("中位數與範圍不合理：%s", text)
				}
				_, decimals, _ := strings.Cut(m[1], ".")
				cells[i] = baselineCell{median: median, unit: math.Pow10(-len(decimals)), hasDiff: m[4] != ""}
				if cells[i].hasDiff {
					cells[i].diff = number(m[4])
				}
			}
			rows[name] = cells
		}
	}
	for _, name := range names {
		if rows[name] == nil {
			t.Fatalf("結果表缺少「%s」：\n%s", name, section)
		}
	}
	return rows
}

// checkDiffs 檢查 base 之外各列的差異百分比與中位數換算一致。
func checkDiffs(t *testing.T, rows map[string][]baselineCell, base string) {
	t.Helper()
	for name, cells := range rows {
		for i, cell := range cells {
			if cell.hasDiff == (name == base) {
				t.Errorf("「%s」第 %d 欄：只有「%s」以外的列要列出差異百分比", name, i+1, base)
				continue
			}
			if name == base {
				continue
			}
			// 百分比以未捨入的中位數計算，容許兩個中位數的顯示位數造成的誤差。
			from := rows[base][i]
			ratio := cell.median / from.median
			tolerance := 100*(cell.unit/2+ratio*from.unit/2)/from.median + 0.06
			if want := (ratio - 1) * 100; math.Abs(cell.diff-want) > tolerance {
				t.Errorf("「%s」第 %d 欄差異 %+.1f%%，依中位數應約為 %+.1f%%", name, i+1, cell.diff, want)
			}
		}
	}
}

// verdict 回傳含 goal 的清單項目所寫的結論：「達到」或「未達到」。
func verdict(t *testing.T, section, goal string) string {
	t.Helper()
	pattern := regexp.MustCompile(`(?m)^- .*` + regexp.QuoteMeta(goal) + `.*\*\*(達到|未達到)\*\*`)
	m := pattern.FindStringSubmatch(section)
	if m == nil {
		t.Fatalf("沒有寫明「%s」是否達到：\n%s", goal, section)
	}
	return m[1]
}

// TestReadmeResults 驗證 F261229847-AC003：README 如實呈現實測結果。
func TestReadmeResults(t *testing.T) {
	data, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	section := readmeSection(string(data), "### 觀測對效能的影響")
	if section == "" {
		t.Fatal("README 沒有「觀測對效能的影響」一節")
	}
	if !strings.Contains(readmeSection(string(data), "## 觀測"), section) {
		t.Error("效能影響說明要放在「觀測」一節底下")
	}

	modes := make([]string, len(observeModes))
	for i, mode := range observeModes {
		modes[i] = mode.name
	}
	tables := map[string]map[string][]baselineCell{}
	for _, heading := range []string{"#### 單指令：每則請求 1 個指令", "#### 批次：每則請求 512 個指令"} {
		t.Run(heading, func(t *testing.T) {
			rows := readmeTable(t, readmeSection(section, heading), modes)
			checkDiffs(t, rows, "關閉觀測")
			tables[heading] = rows
		})
	}

	t.Run("與修改前的比較", func(t *testing.T) {
		comparison := readmeSection(section, "#### 與修改前的版本比較")
		parts := strings.Split(comparison, "每則請求 ")
		for _, commands := range []string{"1 個指令", "512 個指令"} {
			found := false
			for _, part := range parts {
				if strings.HasPrefix(part, commands) {
					found = true
					checkDiffs(t, readmeTable(t, part, []string{"修改前", "目前（關閉觀測）"}), "修改前")
				}
			}
			if !found {
				t.Errorf("缺少每則請求 %s的比較", commands)
			}
		}
		if !regexp.MustCompile(`差異[^\n]*包含[^\n]*gRPC[^\n]*v1\.81\.1[^\n]*v1\.83\.1`).MatchString(comparison) {
			t.Error("要註明差異包含 gRPC 由 v1.81.1 升到 v1.83.1")
		}
	})

	t.Run("效能目標", func(t *testing.T) {
		goals := readmeSection(section, "#### 效能目標")
		verdict(t, goals, "關閉觀測時與修改前的差異在波動範圍內")
		got := verdict(t, goals, "預設開啟時批次吞吐量下降不超過 5%")
		batch := tables["#### 批次：每則請求 512 個指令"]
		if batch == nil {
			t.Fatal("沒有批次結果表可核對結論")
		}
		// 第一欄是每秒指令數。
		want := "未達到"
		if batch["開啟、預設取樣"][0].diff >= -5 {
			want = "達到"
		}
		if got != want {
			t.Errorf("批次目標寫「%s」，依表中差異 %+.1f%% 應為「%s」", got, batch["開啟、預設取樣"][0].diff, want)
		}
	})

	t.Run("環境與重現指令", func(t *testing.T) {
		for name, pattern := range map[string]string{
			"測試機器":  `測試機器：[^\n]*\d+ CPU`,
			"Go 版本": `go1\.\d+`,
			"日期":    `\d{4}-\d{2}-\d{2}`,
			"單指令量測": `go test -run '\^\$' -bench '\^BenchmarkObserve\$/\^single\$' -benchmem -count=10 \./test/perf`,
			"批次量測":  `go test -run '\^\$' -bench '\^BenchmarkObserve\$/\^batch\$' -benchmem -count=10 \./test/perf`,
			"版本比較":  `go run \./test/perf/baseline`,
		} {
			if !regexp.MustCompile(pattern).MatchString(section) {
				t.Errorf("缺少%s（%s）", name, pattern)
			}
		}
	})
}
