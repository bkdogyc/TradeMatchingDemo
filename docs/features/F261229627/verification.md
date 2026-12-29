# F261229627 Verification Report

## 實作摘要
- `internal/telemetry`：`Start` 一併匯出追蹤與記錄，預設取樣 1%；`Logger` 把記錄同時寫到 stderr 與收集端，被取樣時 stderr 附上 `trace_id`、`span_id`；三種訊號同時停止、共用期限。
- `internal/server`：每則請求建立 `trade.request` 根 span，結束時補建各階段 span；連結客戶端的 `traceparent`；處理與等待區段各保留前 32 個。
- `cmd/matching/main.go`：`-observe` 開啟時接上追蹤與記錄，匯出錯誤只寫 stderr。
- 一併修正 F261229815 審查的 P3 `cancel-rejection-dropped-after-overflow`。

## 證據

<!-- bdd-tdd:evidence:start -->

由 Controller 依實際執行紀錄產生，`report` 與 `finalize` 會覆寫本區塊。

- Approved: BDD B1 / Plan P1

- Change requests: 無

- Tests changed after RED: internal/server/trace_test.go, internal/telemetry/trace_test.go

### Scenario Traceability

| Scenario | Task | Result |
|---|---|---|
| F261229627-AC001 | T02 | Passed |
| F261229627-AC002 | T02 | Passed |
| F261229627-AC003 | T02 | Passed |
| F261229627-AC004 | T02 | Passed |
| F261229627-AC005 | T01, T03 | Passed |
| F261229627-AC006 | T01, T03 | Passed |
| F261229627-AC007 | T02 | Passed |
| F261229627-AC008 | T01, T03 | Passed |
| F261229627-AC009 | T03 | Passed |

### TDD Evidence

| Task | Status | Expected RED | RED (log sha) | GREEN (log sha) | Blocker |
|---|---|---|---|---|---|
| T01 | done | Telemetry 尚無 Tracer 與 Logger，追蹤與記錄的匯出行為不存在 | exit 1 (dc3ae6b7ad1d) | exit 0 (c065cef0451f) | - |
| T02 | done | 伺服器尚未建立任何追蹤 span，記錄也沒有帶上請求的 span | exit 1 (9cbcc663c92a) | exit 0 (e666a57fc46b) | - |
| T03 | done | -observe 目前只匯出指標，收集端收不到追蹤與記錄，stderr 沒有 trace_id | exit 1 (13bbcbb7c54d) | exit 0 (ba3fee635070) | - |

### Final Checks

| Check | Command | Result | Last run (log sha) |
|---|---|---|---|
| V01 | go vet ./... | Passed | exit 0 (e3b0c44298fc) |
| V02 | go test -count=1 -p 1 ./... | Passed | exit 0 (5746a59a806c) |
| V03 | go test -race -count=1 ./internal/... ./cmd/... | Passed | exit 0 (a053b1c7643c) |

### Tool Runs

| Task | Tool | Result (log sha) | Changed files |
|---|---|---|---|
| T01 | X02 | exit 0 (d82d9e094457) | go.mod, go.sum |
| T01 | X03 | exit 0 (c2ea36c79308) | go.mod, go.sum |

<!-- bdd-tdd:evidence:end -->

## Code Review
Coordinator 已讀過全部程式與測試差異，沒有發現阻斷問題。已確認：
- 根 span 只在串流尚未結束時建立，之後一律經由 `write` 結束，因此不會留下未結束的 span。
- 結束 span 與寫記錄都在釋放 `session.mu` 之後。
- span 屬性只有允許的項目；未知交易對不會進入 `symbols`。

獨立審查在交付後另行執行。

## 變更與偏差
- Commits：T01 `49a48fd`、T02 `429f026`、T03 `b3483bf`。
- Changed files: `go.mod`、`go.sum`、`internal/telemetry/telemetry.go`、`internal/telemetry/log.go`、`internal/telemetry/trace_test.go`、`internal/server/observe.go`、`internal/server/server.go`、`internal/server/session.go`、`internal/server/trace_test.go`、`cmd/matching/main.go`、`cmd/matching/trace_test.go`。
- Deviations: 溢出後撤單仍計入拒絕數的修正沒有回歸測試。重現它需要撤單回報剛好在佇列關閉後、串流收尾前送達，只能依賴排程的巧合，因此依計畫放棄。
- Tests changed after RED:
  - `internal/telemetry/trace_test.go`：「各訊號的專用位址」的端點由 `http://<位址>/v1/<訊號>` 改為 `http://<位址>`。gRPC 匯出端不接受路徑，屬於測試資料錯誤；斷言不變。
  - `internal/server/trace_test.go`：停止讀取期限到期時，原本要求最後一次 `backpressure` 與根 span 的結束時間完全相等。實際上等待先返回、串流才中斷，兩者略有差距。改為要求剛好 1 個且至少 150 毫秒；「必須落在根 span 之內」的檢查不變，規格也沒有要求兩者相等。

## 未解決事項與限制
- 沒有失敗的核准測試。沒有執行 `gofmt -l .`，因為它不在核准的指令內。
- `TestTraceAndLog` 的「未設定位址時送到本機」需要 4317 埠；該埠被占用時會略過，本報告的結果未確認當次是否略過。
- 匯出佇列滿時丟棄 span（SDK 預設 2,048 個），高取樣率加上大量請求時追蹤會不完整。
- 記錄器若使用 `WithGroup`，stderr 的 `trace_id`、`span_id` 會落在該群組底下；目前沒有任何記錄使用群組。
- 串流中斷時，仍在核心處理的那一段沒有 span，根 span 的時間仍正確。
- 開啟觀測對 gRPC 路徑的效能影響屬於 F261229847，尚未量測。
