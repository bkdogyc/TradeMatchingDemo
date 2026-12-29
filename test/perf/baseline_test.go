package perf_test

import (
	"bytes"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// gitState 回傳比較前後必須相同的 Git 狀態。其他 worktree 可能同時有人提交，
// 所以 worktree 清單只比較路徑。
func gitState(t *testing.T) string {
	t.Helper()
	git := func(args ...string) string {
		out, err := exec.Command("git", args...).Output()
		if err != nil {
			t.Fatalf("git %v：%v", args, err)
		}
		return string(out)
	}
	state := git("rev-parse", "HEAD") + git("status", "--porcelain")
	for line := range strings.Lines(git("worktree", "list", "--porcelain")) {
		if strings.HasPrefix(line, "worktree ") {
			state += line
		}
	}
	return state
}

func entries(t *testing.T, dir string) []string {
	t.Helper()
	found, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, len(found))
	for i, e := range found {
		names[i] = e.Name()
	}
	return names
}

type baselineCell struct {
	median, unit, diff float64
	hasDiff            bool
}

var baselineCellPattern = regexp.MustCompile(`^([0-9.]+)（([0-9.]+)～([0-9.]+)）(?: ([+-][0-9.]+)%)?$`)

// parseRow 解析一列五項數值，並檢查中位數落在範圍內。
func parseRow(t *testing.T, row string) []baselineCell {
	t.Helper()
	fields := strings.Split(strings.Trim(row, "|"), "|")
	if len(fields) != 7 {
		t.Fatalf("欄位數 %d，預期 7（版本、五項數值、次數）：%s", len(fields), row)
	}
	if got := strings.TrimSpace(fields[6]); got != "2" {
		t.Errorf("次數 %s，預期 2：%s", got, row)
	}
	cells := make([]baselineCell, 5)
	for i := range cells {
		text := strings.TrimSpace(fields[i+1])
		m := baselineCellPattern.FindStringSubmatch(text)
		if m == nil {
			t.Fatalf("無法解析 %q：%s", text, row)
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
	return cells
}

// TestBaseline 驗證 F261229847-AC002：可與修改前的版本比較，且不改變工作目錄與 Git 狀態。
func TestBaseline(t *testing.T) {
	// 只抓最新版本的 clone 沒有修改前的版本，無法比較。
	if err := exec.Command("git", "cat-file", "-e", "f46a9bb^{commit}").Run(); err != nil {
		t.Skipf("Git 歷史中沒有修改前版本 f46a9bb，略過比較（需要完整的 Git 歷史）：%v", err)
	}

	binary := filepath.Join(t.TempDir(), "baseline")
	if out, err := exec.Command("go", "build", "-o", binary, "./baseline").CombinedOutput(); err != nil {
		t.Fatalf("編譯比較程式失敗：%v\n%s", err, out)
	}

	t.Run("比較兩個版本", func(t *testing.T) {
		before := gitState(t)
		temp := t.TempDir()
		var stdout, stderr bytes.Buffer
		cmd := exec.Command(binary, "-rounds", "2", "-duration", "100ms")
		cmd.Env = append(os.Environ(), "TMPDIR="+temp)
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		if err := cmd.Run(); err != nil {
			t.Fatalf("比較失敗：%v\n%s", err, stderr.String())
		}
		if after := gitState(t); after != before {
			t.Errorf("Git 狀態改變：\n之前：\n%s之後：\n%s", before, after)
		}
		if left := entries(t, temp); len(left) != 0 {
			t.Errorf("暫存目錄沒有刪除：%v", left)
		}

		output := stdout.String()
		sections := strings.Split(output, "\n每則請求 ")
		if len(sections) != 3 {
			t.Fatalf("預期兩種負載的表格：\n%s", output)
		}
		for i, commands := range []string{"1", "512"} {
			section := sections[i+1]
			if !strings.HasPrefix(section, commands+" 個指令") {
				t.Errorf("第 %d 個表格的指令數應為 %s：\n%s", i+1, commands, section)
			}
			rows := map[string][]baselineCell{}
			for line := range strings.Lines(section) {
				for _, version := range []string{"修改前", "目前（關閉觀測）"} {
					if strings.HasPrefix(line, "| "+version+" |") {
						rows[version] = parseRow(t, strings.TrimSpace(line))
					}
				}
			}
			base, current := rows["修改前"], rows["目前（關閉觀測）"]
			if base == nil || current == nil {
				t.Fatalf("缺少版本：\n%s", section)
			}
			for j := range current {
				if base[j].hasDiff || !current[j].hasDiff {
					t.Errorf("差異百分比只應列在目前版本：第 %d 欄", j+1)
					continue
				}
				// 百分比以未捨入的中位數計算，容許顯示位數造成的誤差。
				ratio := current[j].median / base[j].median
				tolerance := 100*current[j].unit/2/base[j].median*(1+ratio) + 0.06
				if want := (ratio - 1) * 100; math.Abs(current[j].diff-want) > tolerance {
					t.Errorf("第 %d 欄差異 %+.1f%%，依中位數應約為 %+.1f%%", j+1, current[j].diff, want)
				}
			}
		}
		if !strings.Contains(output, "\n環境：") {
			t.Errorf("缺少執行環境：\n%s", output)
		}

		// 逐輪交換兩個版本的先後順序。
		var order []string
		for line := range strings.Lines(stderr.String()) {
			if strings.HasPrefix(line, "第 ") {
				order = append(order, strings.TrimSpace(line))
			}
		}
		want := []string{
			"第 1／2 輪 single 修改前", "第 1／2 輪 single 目前",
			"第 1／2 輪 batch 修改前", "第 1／2 輪 batch 目前",
			"第 2／2 輪 single 目前", "第 2／2 輪 single 修改前",
			"第 2／2 輪 batch 目前", "第 2／2 輪 batch 修改前",
		}
		if !slices.Equal(order, want) {
			t.Errorf("量測順序 %q，預期 %q", order, want)
		}
	})

	t.Run("失敗時刪除暫存目錄", func(t *testing.T) {
		temp := t.TempDir()
		cmd := exec.Command(binary, "-rounds", "1", "-duration", "100ms")
		// 沒有 vendor 目錄，編譯必定失敗。
		cmd.Env = append(os.Environ(), "TMPDIR="+temp, "GOFLAGS=-mod=vendor")
		if out, err := cmd.CombinedOutput(); err == nil {
			t.Fatalf("預期失敗：\n%s", out)
		}
		if left := entries(t, temp); len(left) != 0 {
			t.Errorf("暫存目錄沒有刪除：%v", left)
		}
	})

	t.Run("中斷時刪除暫存目錄", func(t *testing.T) {
		temp := t.TempDir()
		cmd := exec.Command(binary, "-rounds", "100", "-duration", "1s")
		cmd.Env = append(os.Environ(), "TMPDIR="+temp)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		defer cmd.Process.Kill()

		for deadline := time.Now().Add(10 * time.Second); len(entries(t, temp)) == 0; {
			if time.Now().After(deadline) {
				t.Fatal("沒有建立暫存目錄")
			}
			time.Sleep(10 * time.Millisecond)
		}
		if err := cmd.Process.Signal(os.Interrupt); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-done:
			if err == nil {
				t.Error("中斷後不應以成功結束")
			}
		case <-time.After(20 * time.Second):
			t.Fatal("中斷後沒有結束")
		}
		if left := entries(t, temp); len(left) != 0 {
			t.Errorf("暫存目錄沒有刪除：%v", left)
		}
	})
}
