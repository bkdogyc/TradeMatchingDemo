# F261229291 Verification Report

## 實作摘要

## 證據

<!-- bdd-tdd:evidence:start -->

由 Controller 依實際執行紀錄產生，`report` 與 `finalize` 會覆寫本區塊。

- Approved: BDD B1 / Plan P1

- Change requests: 無

- Tests changed after RED: 無

### Scenario Traceability

| Scenario | Task | Result |
|---|---|---|
| F261229291-AC001 | T01 | Passed |
| F261229291-AC002 | T01 | Passed |

### TDD Evidence

| Task | Status | Expected RED | RED (log sha) | GREEN (log sha) | Blocker |
|---|---|---|---|---|---|
| T01 | done | 超量中斷時處理中批次的指令數、成交筆數與 queue、match、deliver 樣本缺漏 | exit 1 (70af1a563da6) | exit 0 (2e72ce5bf9e8) | - |

### Final Checks

| Check | Command | Result | Last run (log sha) |
|---|---|---|---|
| V01 | go test -count=1 -p 1 ./... | Passed | exit 0 (e015b41ce273) |
| V02 | go test -race -count=1 ./internal/... | Passed | exit 0 (be640b28ed33) |
| V03 | go vet ./... | Passed | exit 0 (e3b0c44298fc) |
| V04 | go build ./... | Passed | exit 0 (e3b0c44298fc) |

### Scenario Conformance

| Scenario | Step | Code | Test | Result |
|---|---|---|---|---|
| F261229291-AC001 | Given 服務開啟觀測，每條串流待送回報上限為 1 筆 | internal/server/session.go:164 | internal/server/overflow_test.go:84 | pass |
| F261229291-AC001 | And 一張限價賣單已掛在委託簿 | internal/matching/engine.go:149 | internal/server/overflow_test.go:72 | pass |
| F261229291-AC001 | And 撮合在送出回報給下單方之後、回報處理結果之前暫停 | internal/matching/engine.go:253 | internal/server/overflow_test.go:27, internal/server/overflow_test.go:107 | pass |
| F261229291-AC001 | When 下單方送出可與該賣單成交的 1 張限價買單，受理與成交回報超過上限 | internal/server/session.go:164 | internal/server/overflow_test.go:106 | pass |
| F261229291-AC001 | And 撮合繼續 | internal/matching/engine.go:258 | internal/server/overflow_test.go:117 | pass |
| F261229291-AC001 | Then 下單方收到狀態 ResourceExhausted | internal/server/server.go:162 | internal/server/overflow_test.go:119 | pass |
| F261229291-AC001 | And 串流結束時指標含限價指令數 1 與成交筆數 1 | internal/server/session.go:190, internal/server/observe.go:456 | internal/server/overflow_test.go:130, internal/server/overflow_test.go:131 | pass |
| F261229291-AC001 | And validate、queue、match、deliver、send 各有一個耗時樣本 | internal/server/server.go:273, internal/server/session.go:192 | internal/server/overflow_test.go:36 | pass |
| F261229291-AC001 | And 該請求的記錄標示未完成，成交筆數為 1 | internal/server/observe.go:231, internal/server/observe.go:515 | internal/server/overflow_test.go:140 | pass |
| F261229291-AC002 | Given 服務開啟觀測，每條串流待送回報上限為 1 筆 | internal/server/session.go:164 | internal/server/overflow_test.go:84 | pass |
| F261229291-AC002 | And 一張限價賣單已掛在委託簿 | internal/matching/engine.go:149 | internal/server/overflow_test.go:72 | pass |
| F261229291-AC002 | And 撮合在送出回報給下單方之後、回報處理結果之前暫停 | internal/matching/engine.go:253 | internal/server/overflow_test.go:27, internal/server/overflow_test.go:107 | pass |
| F261229291-AC002 | When 下單方在一則訊息送出 2 張限價買單，第 1 張的受理與成交回報超過上限 | internal/server/session.go:164, internal/matching/engine.go:236 | internal/server/overflow_test.go:45, internal/server/overflow_test.go:106 | pass |
| F261229291-AC002 | And 撮合繼續 | internal/matching/engine.go:258 | internal/server/overflow_test.go:117 | pass |
| F261229291-AC002 | Then 下單方收到狀態 ResourceExhausted | internal/server/server.go:162 | internal/server/overflow_test.go:119 | pass |
| F261229291-AC002 | And 串流結束時指標含限價指令數 1 與成交筆數 1 | internal/server/session.go:190, internal/server/server.go:263 | internal/server/overflow_test.go:130, internal/server/overflow_test.go:131 | pass |
| F261229291-AC002 | And validate、queue、match、deliver 各有一個耗時樣本，沒有 send 樣本 | internal/server/server.go:273 | internal/server/overflow_test.go:46 | pass |
| F261229291-AC002 | And 該請求的記錄標示未完成，成交筆數為 1 | internal/server/observe.go:231 | internal/server/overflow_test.go:140 | pass |

### Tool Runs

| Task | Tool | Result (log sha) | Changed files |
|---|---|---|---|
| T01 | X01 | exit 0 (e3b0c44298fc) | - |

<!-- bdd-tdd:evidence:end -->

## Code Review
沒有獨立審查，僅實作者自查。`close` 等待時不持有 `session.mu`，不會與撮合 goroutine 的 `Deliver` 互鎖；`processing.Add` 只在串流未結束時於 `mu` 下呼叫，不會與 `Wait` 併行新增。關閉觀測的路徑沒有改變。V01、V02 通過。

## 變更與偏差
- Changed files: `internal/server/server.go`、`internal/server/session.go`、`internal/server/observe.go`、`internal/server/overflow_test.go`
- Deviations: 無
- Tests changed after RED: 無

## 未解決事項與限制
- `handled` 在串流結束中標示未完成的情況（傳送失敗且待送回報剛好已清空）沒有專屬測試。
- `TestOverflowMetrics` 只隨 GREEN、V01、V02 執行，沒有大量反覆執行。
- 開啟觀測時，超量中斷會延後到處理中的批次撮合完成；沒有量測延後時間。
