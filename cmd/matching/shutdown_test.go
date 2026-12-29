package main

import (
	"context"
	"errors"
	"flag"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"
)

// serviceProcessEnv 設定時，測試執行檔改為執行服務本身，讓測試能對服務行程送出真正的訊號。
const serviceProcessEnv = "TRADEMATCHING_TEST_SERVICE"

// 套件的 TestMain 已用於指定收集端，因此以 init 分流，未設定環境變數時不做任何事。
func init() {
	if os.Getenv(serviceProcessEnv) != "" {
		main()
		os.Exit(0)
	}
}

// TestShutdownControl 驗證 F261229246-AC001、F261229246-AC002、F261229246-AC003、
// F261229246-AC004。
func TestShutdownControl(t *testing.T) {
	t.Run("F261229246-AC001 依設定的期限強制中斷", testConfiguredTimeout)
	t.Run("F261229246-AC002 無效的停止期限使服務無法啟動", testInvalidTimeout)
	for name, second := range map[string]os.Signal{"SIGINT": syscall.SIGINT, "SIGTERM": syscall.SIGTERM} {
		t.Run("F261229246-AC003 第二次停止訊號立即強制中斷 "+name, func(t *testing.T) {
			testSecondSignal(t, second)
		})
	}
	t.Run("F261229246-AC004 使用說明與服務的停止行為一致", testShutdownDocs)
}

// expectForced 斷言恰有一行 Warn 記錄，內容是強制中斷 1 條串流。
func expectForced(t *testing.T, stderr *output) {
	t.Helper()
	warned := 0
	for _, record := range stderr.records(t) {
		if record["level"] != "WARN" {
			continue
		}
		if record["msg"] != msgForced || record["streams"] != "1" {
			t.Fatalf("Warn 記錄 %v，want「%s」且 streams=1", record, msgForced)
		}
		warned++
	}
	if warned != 1 {
		t.Fatalf("Warn 記錄 %d 行，want 1：%s", warned, stderr.String())
	}
}

func testConfiguredTimeout(t *testing.T) {
	s := startService(t, "-shutdown-timeout", "1s")
	stopReading(t, s)

	started := time.Now()
	s.cancel()
	s.awaitRun(t, 5*time.Second)
	if elapsed := time.Since(started); elapsed < time.Second {
		t.Fatalf("run 在停止後 %v 返回，want 不早於 1 秒", elapsed)
	}
	expectForced(t, s.stderr)
}

func testInvalidTimeout(t *testing.T) {
	for value, want := range map[string]string{
		"0s":  "停止期限",
		"-1s": "停止期限",
		"abc": `invalid value "abc" for flag -shutdown-timeout`,
	} {
		t.Run(value, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), timeout)
			defer cancel()
			stdout, stderr := &output{}, &output{}
			args := []string{"-listen", "127.0.0.1:0", "-symbols", "BTC-USDT", "-shutdown-timeout", value}
			err := run(ctx, args, stdout, stderr)
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("run 回傳 %v，want 停止期限無效", err)
			}
			if stdout.String() != "" {
				t.Fatalf("服務不應開始監聽：%q", stdout.String())
			}
		})
	}
}

func testSecondSignal(t *testing.T, second os.Signal) {
	stdout, stderr := &output{}, &output{}
	command := exec.Command(os.Args[0], "-listen", "127.0.0.1:0", "-symbols", "BTC-USDT", "-shutdown-timeout", "1m")
	command.Env = append(os.Environ(), serviceProcessEnv+"=1")
	command.Stdout, command.Stderr = stdout, stderr
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	var waitErr error
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		waitErr = command.Wait()
	}()
	t.Cleanup(func() {
		// 行程已結束時 Kill 只回錯，不需處理。
		_ = command.Process.Kill()
		<-exited
	})

	s := &service{}
	deadline := time.Now().Add(timeout)
	for {
		if line, _, ok := strings.Cut(stdout.String(), "\n"); ok {
			s.address = strings.TrimPrefix(line, "listening on ")
			break
		}
		select {
		case <-exited:
			t.Fatalf("服務行程提前結束：%v %s", waitErr, stderr.String())
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("服務沒有開始監聽")
		}
		time.Sleep(time.Millisecond)
	}
	stopReading(t, s)

	if err := command.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	awaitRefused(t, s.address)
	select {
	case <-exited:
		t.Fatalf("還有回報無法送出，服務行程卻已結束：%v %s", waitErr, stderr.String())
	case <-time.After(500 * time.Millisecond):
	}

	if err := command.Process.Signal(second); err != nil {
		t.Fatal(err)
	}
	select {
	case <-exited:
	case <-time.After(5 * time.Second):
		t.Fatalf("第二次訊號後 5 秒服務行程仍未結束：%s", stderr.String())
	}
	if waitErr != nil {
		t.Fatalf("服務行程結束狀態 %v，want 結束碼 0：%s", waitErr, stderr.String())
	}
	expectForced(t, stderr)
	records := stderr.records(t)
	if last := records[len(records)-1]; last["msg"] != msgStopped || last["level"] != "INFO" {
		t.Fatalf("最後一行記錄 %v，want Info「%s」", last, msgStopped)
	}
}

func testShutdownDocs(t *testing.T) {
	stderr := &output{}
	if err := run(context.Background(), []string{"-h"}, &output{}, stderr); !errors.Is(err, flag.ErrHelp) {
		t.Fatalf("run -h 回傳 %v", err)
	}
	usage := regexp.MustCompile(`-shutdown-timeout duration\n[^\n]*\(default ([^)]+)\)`).FindStringSubmatch(stderr.String())
	if usage == nil {
		t.Fatalf("使用說明沒有 -shutdown-timeout 的預設值：%s", stderr.String())
	}

	content, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	readme := string(content)
	row := regexp.MustCompile("(?m)^\\| `-shutdown-timeout` \\| `([^`]+)` \\|").FindStringSubmatch(readme)
	if row == nil || row[1] != usage[1] {
		t.Fatalf("README 參數表的 -shutdown-timeout %v，want 預設值 %s", row, usage[1])
	}
	_, after, found := strings.Cut(readme, "停止服務時依序進行")
	section, _, ended := strings.Cut(after, "\n| 參數 |")
	if !found || !ended {
		t.Fatal("README 找不到停止流程的說明")
	}
	for _, want := range []string{"已收到的訊息照常處理完", "停止期限", "強制中斷", "第二次", "立即"} {
		if !strings.Contains(section, want) {
			t.Errorf("README 的停止流程沒有說明「%s」", want)
		}
	}
}
