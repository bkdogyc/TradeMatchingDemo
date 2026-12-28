package matchingv1_test

import (
	"os"
	"strings"
	"testing"
)

// F261228935-AC001：介面說明寫明剩餘數量可以是 0。
func TestRangeComments(t *testing.T) {
	const (
		unitComment = `本服務所有的價格與數量（含回報中的剩餘數量與取消數量）都是整數，
1 代表 0.00000001。下單價格與數量、成交價格與數量、取消數量的範圍是
1 到 9223372036854775807；市價單的價格必須是 0。`
		remainingComment = "該訂單成交後的剩餘數量，範圍是 0 到 9223372036854775806，完全成交時為 0。"
		oldRange         = "有效範圍是 1 到"
	)

	for _, name := range []string{"matching.proto", "matching.pb.go"} {
		t.Run(name, func(t *testing.T) {
			source, err := os.ReadFile(name)
			if err != nil {
				t.Fatal(err)
			}
			// 去掉每行的縮排與註解符號，只比對說明文字。
			var lines []string
			for line := range strings.SplitSeq(string(source), "\n") {
				if text, ok := strings.CutPrefix(strings.TrimSpace(line), "// "); ok {
					lines = append(lines, text)
				}
			}
			comments := strings.Join(lines, "\n")

			for _, want := range []string{unitComment, remainingComment} {
				if !strings.Contains(comments, want) {
					t.Errorf("缺少說明：%s", want)
				}
			}
			if strings.Contains(comments, oldRange) {
				t.Errorf("仍有舊的範圍說明：%s", oldRange)
			}
		})
	}
}
