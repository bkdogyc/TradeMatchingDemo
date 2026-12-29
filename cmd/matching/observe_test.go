package main

import (
	"context"
	"strings"
	"testing"
	"time"
)

const (
	logRequest = "請求完成"
	logSlow    = "慢請求"
)

// count 回傳訊息為 message 的記錄。
func (o *output) count(t *testing.T, message string) []map[string]string {
	t.Helper()
	var matched []map[string]string
	for _, record := range o.records(t) {
		if record["msg"] == message {
			matched = append(matched, record)
		}
	}
	return matched
}

// serveOne 以 args 啟動服務，送出一則請求並讀完回報後停止服務，回傳 stderr。
// 請求記錄在回報送出後才寫，服務停止不會等它，所以停止前先等 await 出現；
// await 為空代表預期沒有記錄，改為等一小段時間。
func serveOne(t *testing.T, await string, args ...string) *output {
	t.Helper()
	s := startService(t, args...)
	s.open(t).exchange(1)
	if await != "" {
		s.stderr.await(t, await)
	} else {
		time.Sleep(50 * time.Millisecond)
	}
	s.stop(t)
	return s.stderr
}

// TestObserveFlags 驗證 F261229890-AC001、F261229890-AC002、F261229890-AC006、
// F261229890-AC007。
func TestObserveFlags(t *testing.T) {
	t.Run("F261229890-AC001 -observe 搭配 debug 列出各階段耗時", func(t *testing.T) {
		stderr := serveOne(t, logRequest, "-observe", "-log-level", "debug")

		records := stderr.count(t, logRequest)
		if len(records) != 1 || records[0]["level"] != "DEBUG" {
			t.Fatalf("want 一行 Debug 請求記錄：%s", stderr.String())
		}
		for _, key := range []string{"stream", "total", "validate", "backpressure", "queue", "match", "deliver", "send"} {
			if records[0][key] == "" {
				t.Fatalf("記錄缺少 %s：%v", key, records[0])
			}
		}
		if records[0]["commands"] != "1" {
			t.Fatalf("指令數 %q，want 1", records[0]["commands"])
		}
	})

	for _, row := range []struct {
		name      string
		threshold []string
		await     string
		want      int
	}{
		{"F261229890-AC002 門檻 1 奈秒", []string{"-slow-request", "1ns"}, logSlow, 1},
		{"F261229890-AC002 門檻 1 小時", []string{"-slow-request", "1h"}, "", 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			stderr := serveOne(t, row.await, append([]string{"-observe"}, row.threshold...)...)

			records := stderr.count(t, logSlow)
			if len(records) != row.want {
				t.Fatalf("慢請求記錄 %d 行，want %d：%s", len(records), row.want, stderr.String())
			}
			if row.want > 0 && records[0]["level"] != "WARN" {
				t.Fatalf("記錄層級 %q，want WARN", records[0]["level"])
			}
		})
	}

	t.Run("F261229890-AC006 未加 -observe 時沒有逐請求與慢請求記錄", func(t *testing.T) {
		stderr := serveOne(t, "", "-log-level", "debug", "-slow-request", "1ns")

		if len(stderr.count(t, logRequest)) != 0 || len(stderr.count(t, logSlow)) != 0 {
			t.Fatalf("預設應關閉觀測：%s", stderr.String())
		}
	})

	for _, threshold := range []string{"0s", "-1s"} {
		for _, row := range []struct {
			name string
			args []string
		}{
			{"開啟觀測", []string{"-observe"}},
			{"未開啟觀測", nil},
		} {
			t.Run("F261229890-AC007 門檻 "+threshold+" "+row.name, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(context.Background(), timeout)
				defer cancel()
				stdout, stderr := &output{}, &output{}
				args := append([]string{"-listen", "127.0.0.1:0", "-symbols", "BTC-USDT", "-slow-request", threshold}, row.args...)

				err := run(ctx, args, stdout, stderr)
				if err == nil || !strings.Contains(err.Error(), "慢請求門檻必須大於 0") {
					t.Fatalf("run 回傳 %v，want 門檻必須大於 0", err)
				}
				if stdout.String() != "" {
					t.Fatalf("服務不應開始監聽：%q", stdout.String())
				}
			})
		}
	}
}
