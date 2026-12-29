package perf_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// withoutHistory 回傳讓 git 指向空 repo 的環境變數，重現缺少修改前版本的情況，
// 不改動目前的 repo。
func withoutHistory(t *testing.T) []string {
	t.Helper()
	dir := t.TempDir()
	if out, err := exec.Command("git", "init", "-q", dir).CombinedOutput(); err != nil {
		t.Fatalf("git init：%v\n%s", err, out)
	}
	return append(os.Environ(), "GIT_DIR="+filepath.Join(dir, ".git"))
}

// TestBaselineWithoutHistory 驗證 F261229529-AC001 與 F261229529-AC002：缺少修改前版本的歷史時的行為。
func TestBaselineWithoutHistory(t *testing.T) {
	env := withoutHistory(t)

	// F261229529-AC001
	t.Run("比較的測試略過", func(t *testing.T) {
		cmd := exec.Command(os.Args[0], "-test.run", "^TestBaseline$", "-test.v")
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("測試應通過：%v\n%s", err, out)
		}
		if !strings.Contains(string(out), "--- SKIP: TestBaseline ") {
			t.Errorf("應標示為略過：\n%s", out)
		}
		if !strings.Contains(string(out), "f46a9bb") {
			t.Errorf("應說明缺少的版本：\n%s", out)
		}
	})

	// F261229529-AC002
	t.Run("比較程式說明原因", func(t *testing.T) {
		binary := filepath.Join(t.TempDir(), "baseline")
		if out, err := exec.Command("go", "build", "-o", binary, "./baseline").CombinedOutput(); err != nil {
			t.Fatalf("編譯比較程式失敗：%v\n%s", err, out)
		}
		temp := t.TempDir()
		cmd := exec.Command(binary, "-rounds", "1", "-duration", "100ms")
		cmd.Env = append(env, "TMPDIR="+temp)
		out, err := cmd.CombinedOutput()
		if err == nil {
			t.Fatalf("預期失敗：\n%s", out)
		}
		for _, want := range []string{"f46a9bb", "完整的 Git 歷史"} {
			if !strings.Contains(string(out), want) {
				t.Errorf("訊息應包含「%s」：\n%s", want, out)
			}
		}
		if left := entries(t, temp); len(left) != 0 {
			t.Errorf("留下暫存檔：%v", left)
		}
	})
}
