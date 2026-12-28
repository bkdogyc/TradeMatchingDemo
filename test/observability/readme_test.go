package observability_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

const rootDir = "../.."

// TestReadme 驗證 F261229490-AC004。
func TestReadme(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(rootDir, "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	readme := string(data)
	lines := strings.Split(readme, "\n")

	t.Run("F261229490-AC004 參數的預設值與用途", func(t *testing.T) {
		defaults := flagDefaults(t)
		for _, name := range []string{"-observe", "-log-level", "-slow-request"} {
			row := tableRow(lines, "`"+name+"`")
			if len(row) != 3 {
				t.Errorf("參數表缺少 %s 的預設值與說明：%q", name, row)
				continue
			}
			if got := strings.Trim(row[1], "`"); got != defaults[name] {
				t.Errorf("%s 的預設值寫 %q，服務實際為 %q", name, got, defaults[name])
			}
			if row[2] == "" {
				t.Errorf("%s 沒有說明用途", name)
			}
		}
	})

	section := markdownSection(lines, "## 觀測")

	t.Run("F261229490-AC004 環境變數與預設取樣", func(t *testing.T) {
		for name, value := range map[string]string{
			"OTEL_EXPORTER_OTLP_ENDPOINT": "`http://127.0.0.1:4317`",
			"OTEL_SERVICE_NAME":           "`tradematching`",
			"OTEL_TRACES_SAMPLER":         "1%",
			"OTEL_TRACES_SAMPLER_ARG":     "1%",
		} {
			row := tableRow(section, "`"+name+"`")
			if !strings.Contains(strings.Join(row, "|"), value) {
				t.Errorf("觀測一節的表格要說明 %s（預設 %s）：%q", name, value, row)
			}
		}
	})

	t.Run("F261229490-AC004 六個階段", func(t *testing.T) {
		first := -1
		phases := []string{"validate", "backpressure", "queue", "match", "deliver", "send"}
		for i, line := range section {
			if cells := tableCells(line); len(cells) > 0 && cells[0] == "`validate`" {
				first = i
				break
			}
		}
		if first < 0 || first+len(phases) > len(section) {
			t.Fatal("觀測一節缺少階段表")
		}
		for i, phase := range phases {
			cells := tableCells(section[first+i])
			if len(cells) != 3 || cells[0] != "`"+phase+"`" || cells[1] == "" || cells[2] == "" {
				t.Errorf("階段表要在同一張表依序列出 %s 的定義與變慢時的意義：%q", phase, cells)
			}
		}
	})

	t.Run("F261229490-AC004 找出最慢階段的步驟", func(t *testing.T) {
		steps := strings.Join(markdownSection(section, "### 找出最慢的階段"), "\n")
		// 依操作順序出現。
		rest := steps
		for _, pattern := range []string{
			`docker compose -f deploy/observability/compose\.yaml up`,
			`go run \./cmd/matching [^\n]*-observe`,
			`grpcurl|下單`,
			`http://127\.0\.0\.1:3000`,
			`slowest_phase`,
			`trace_id`,
			`docker compose -f deploy/observability/compose\.yaml down`,
		} {
			found := regexp.MustCompile(pattern).FindStringIndex(rest)
			if found == nil {
				t.Errorf("步驟缺少或順序不符：%s", pattern)
				continue
			}
			rest = rest[found[1]:]
		}
	})

	t.Run("F261229490-AC004 send 結束不代表客戶端已收到", func(t *testing.T) {
		row := strings.Join(tableRow(section, "`send`"), "|")
		if !strings.Contains(row, "不代表客戶端已收到") {
			t.Errorf("send 的說明要寫明不代表客戶端已收到：%q", row)
		}
	})

	t.Run("F261229490-AC004 引用的路徑存在", func(t *testing.T) {
		paths := regexp.MustCompile(`(deploy|test|internal)/[\w./-]*\w`).FindAllString(readme, -1)
		for _, name := range paths {
			if _, err := os.Stat(filepath.Join(rootDir, name)); err != nil {
				t.Errorf("README 引用的 %s 不存在：%v", name, err)
			}
		}
	})
}

// flagDefaults 由服務的 -h 輸出取得各參數的預設值。沒有顯示預設值的布林參數為 false。
func flagDefaults(t *testing.T) map[string]string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	command := exec.CommandContext(ctx, "go", "run", "./cmd/matching", "-h")
	command.Dir = rootDir
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, output)
	}

	defaults := map[string]string{}
	header := regexp.MustCompile(`^  (-[\w-]+)( \w+)?`)
	value := regexp.MustCompile(`\(default "?([^")]*)"?\)$`)
	name := ""
	for _, line := range strings.Split(string(output), "\n") {
		if match := header.FindStringSubmatch(line); match != nil {
			name = match[1]
			// 只有布林參數的標頭不帶型別。
			if match[2] == "" {
				defaults[name] = "false"
			}
		}
		if match := value.FindStringSubmatch(line); match != nil && name != "" {
			defaults[name] = match[1]
		}
	}
	for _, name := range []string{"-observe", "-log-level", "-slow-request"} {
		if defaults[name] == "" {
			t.Fatalf("-h 沒有 %s 的預設值：\n%s", name, output)
		}
	}
	return defaults
}

// markdownSection 回傳 heading 之後、下一個同層或更上層標題之前的各行。程式碼區塊內的「#」不算標題。
func markdownSection(lines []string, heading string) []string {
	level := func(line string) int { return len(line) - len(strings.TrimLeft(line, "#")) }
	start, fenced := -1, false
	for i, line := range lines {
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			fenced = !fenced
			continue
		}
		if fenced {
			continue
		}
		if start < 0 {
			if line == heading {
				start = i + 1
			}
			continue
		}
		if n := level(line); n > 0 && n <= level(heading) {
			return lines[start:i]
		}
	}
	if start < 0 {
		return nil
	}
	return lines[start:]
}

// tableCells 回傳表格列的各欄，不是表格列時回傳 nil。
func tableCells(line string) []string {
	line = strings.TrimSpace(line)
	if !strings.HasPrefix(line, "|") {
		return nil
	}
	cells := strings.Split(strings.Trim(line, "|"), "|")
	for i := range cells {
		cells[i] = strings.TrimSpace(cells[i])
	}
	return cells
}

// tableRow 回傳第一欄為 key 的表格列。
func tableRow(lines []string, key string) []string {
	for _, line := range lines {
		if cells := tableCells(line); len(cells) > 0 && cells[0] == key {
			return cells
		}
	}
	return nil
}
