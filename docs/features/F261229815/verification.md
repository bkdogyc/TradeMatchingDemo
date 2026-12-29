# F261229815 Verification Report

## 實作摘要
- `internal/telemetry`：新增七個指標與 OTLP（gRPC）匯出。匯出錯誤只寫到服務自己的 logger，不使用 OpenTelemetry 的全域物件。
- `internal/matching/engine.go`：新增 `QueueLength`，撮合路徑不變。
- `internal/server`：新增 `ObserveConfig.Metrics`；請求結束時一次記錄該請求的全部指標。串流結束前會等待進行中的記錄與指標寫完，一併修正 F261229890 審查遺留的 P2 `completed-request-log-lost-on-shutdown`。
- `cmd/matching/main.go`：`-observe` 開啟時才建立匯出；停止時依序停止 gRPC、以 5 秒為限送出剩餘指標、關閉引擎。
- `go.mod`：加入 OpenTelemetry v1.46.0，grpc 由 v1.81.1 升到 v1.83.1。

## 證據

<!-- bdd-tdd:evidence:start -->

由 Controller 依實際執行紀錄產生，`report` 與 `finalize` 會覆寫本區塊。

- Approved: BDD B1 / Plan P1

- Change requests: 無

- Tests changed after RED: 無

### Scenario Traceability

| Scenario | Task | Result |
|---|---|---|
| F261229815-AC001 | T02, T03 | Passed |
| F261229815-AC002 | T02 | Passed |
| F261229815-AC003 | T02 | Passed |
| F261229815-AC004 | T01 | Passed |
| F261229815-AC005 | T03 | Passed |
| F261229815-AC006 | T03 | Passed |
| F261229815-AC007 | T01, T03 | Passed |

### TDD Evidence

| Task | Status | Expected RED | RED (log sha) | GREEN (log sha) | Blocker |
|---|---|---|---|---|---|
| T01 | done | internal/telemetry 尚無 NewMetrics 與 Start（新增 API） | exit 1 (6f775cd2d7c2) | exit 0 (c83260345442) | - |
| T02 | done | server 尚未記錄任何指標、QueueLength 固定為 0、Trade 返回前不等待記錄寫入 | exit 1 (9a5268bf62e5) | exit 0 (776bd297bd34) | - |
| T03 | done | run 在 -observe 時沒有呼叫 telemetry.Start，收集端收不到任何指標，也沒有匯出失敗記錄 | exit 1 (ab21fec07c48) | exit 0 (6cbce6b663af) | - |

### Final Checks

| Check | Command | Result | Last run (log sha) |
|---|---|---|---|
| V01 | go vet ./... | Passed | exit 0 (e3b0c44298fc) |
| V02 | go test -count=1 -p 1 ./... | Passed | exit 0 (19f728fd6407) |
| V03 | go test -race -count=1 ./internal/... ./cmd/... | Passed | exit 0 (90a393b8918d) |

### Tool Runs

| Task | Tool | Result (log sha) | Changed files |
|---|---|---|---|
| T01 | X01 | exit 0 (524fe26af9ab) | go.mod, go.sum |
| T01 | X03 | exit 0 (6dbb52235780) | go.mod, go.sum |

<!-- bdd-tdd:evidence:end -->

## Code Review
Coordinator 已讀過全部程式與測試差異，沒有發現阻斷問題。已確認：
- `writing.Add` 都在持有 `session.mu` 取出請求時執行，`close()` 收尾後不會再有新的 `Add`，等待不會與登記競爭。
- 未知交易對只會進入拒絕原因的計數；`Metrics` 對不在清單內的交易對一律忽略。
- 監聽失敗等提前返回的路徑也會關閉匯出。

獨立審查在交付後另行執行。

## 變更與偏差
- Commits：T01 `20c7ebb`、T02 `524dde1`、T03 `5edeefd`。
- Changed files: `go.mod`、`go.sum`、`internal/telemetry/metrics.go`、`internal/telemetry/telemetry.go`、`internal/telemetry/telemetry_test.go`、`internal/matching/engine.go`、`internal/server/observe.go`、`internal/server/server.go`、`internal/server/session.go`、`internal/server/metrics_test.go`、`cmd/matching/main.go`、`cmd/matching/metrics_test.go`。
- Deviations: 無。
- Tests changed after RED: 無

## 未解決事項與限制
- 沒有失敗的核准測試。沒有執行 `gofmt -l .`，因為它不在核准的指令內。
- `TestStart` 的「未設定位址時送到本機」需要 4317 埠；該埠被占用時會略過，本報告的結果未確認當次是否略過。
- 串流中斷時，仍在核心處理的那一段不計入指令數、成交筆數與階段耗時，撮合結果不受影響。
- 收集端無法連線時，停止服務最多多花 5 秒。
- 開啟觀測對 gRPC 路徑的效能影響屬於 F261229847，尚未量測。
