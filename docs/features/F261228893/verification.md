# F261228893 Verification Report

## 實作摘要
- `internal/matching/engine.go`：新增 `Process`，依送單方已產生的回報數停在下一張訂單之前，並回傳已處理的張數。`Submit` 的行為不變。
- `internal/server/session.go`：待送回報達到上限的 7/8 時暫停，有回報送出就重新計時，停止讀取達期限則中斷。
- `internal/server/server.go`：訂單分段送入引擎，每段最多 4,096 筆回報；新增設定 `StallTimeout`，預設 10 秒。
- `api/matching/v1/matching.proto`：只在 `Trade` 補充註解，介面不變。

## 證據

<!-- bdd-tdd:evidence:start -->

由 Controller 依實際執行紀錄產生，`report` 與 `finalize` 會覆寫本區塊。

- Approved: BDD B2 / Plan P1

- Change requests: 無

- Tests changed after RED: 無

### Scenario Traceability

| Scenario | Task | Result |
|---|---|---|
| F261228893-AC001 | T01, T02 | Passed |
| F261228893-AC002 | T01, T02 | Passed |
| F261228893-AC003 | T02 | Passed |
| F261228893-AC004 | T01, T02 | Passed |
| F261228893-AC005 | T02 | Passed |
| F261228893-AC006 | T02 | Passed |
| F261228893-AC007 | T02 | Passed |

### TDD Evidence

| Task | Status | Expected RED | RED (log sha) | GREEN (log sha) | Blocker |
|---|---|---|---|---|---|
| T01 | done | Engine.Process 不存在（e.Process undefined） | exit 1 (d46de677bb0f) | exit 0 (1992f51c55b8) | - |
| T02 | done | server.Config 尚無 StallTimeout，服務沒有暫停與停止讀取期限的行為 | exit 1 (4991768403d1) | exit 0 (232368df3cbd) | - |

### Final Checks

| Check | Command | Result | Last run (log sha) |
|---|---|---|---|
| V01 | go vet ./... | Passed | exit 0 (e3b0c44298fc) |
| V02 | go test -count=1 -p 1 ./... | Passed | exit 0 (09e342f84558) |
| V03 | go test -race -count=1 ./internal/... | Passed | exit 0 (124bea6a01e7) |

### Tool Runs

| Task | Tool | Result (log sha) | Changed files |
|---|---|---|---|
| T02 | X01 | exit 0 (e3b0c44298fc) | api/matching/v1/matching_grpc.pb.go |

<!-- bdd-tdd:evidence:end -->

## Code Review
Coordinator 已讀過全部程式與測試差異，沒有發現需要修正的缺陷。已確認溢出清空佇列後不會誤判為有額度、呼叫端放棄等待時不會卡住撮合 goroutine，以及硬性上限的判斷沒有改變。獨立審查在交付後另行執行。

## 變更與偏差
- Commits：T01 `c583e20`、T02 `2389b8d`。
- Changed files: `internal/matching/engine.go`、`internal/matching/process_test.go`、`internal/server/server.go`、`internal/server/session.go`、`internal/server/pause_test.go`、`internal/server/stream_test.go`、`api/matching/v1/matching.proto`、`api/matching/v1/matching_grpc.pb.go`。
- Deviations: 無。`stream_test.go` 依計畫在 RED 階段把 `StallTimeout` 設為 1 秒，並更新註解與一則逾時訊息，斷言不變。
- Tests changed after RED: 無

## 未解決事項與限制
- 沒有未執行或失敗的核准測試。
- 測試以 1～5 秒的 `StallTimeout` 驗證停止讀取的判斷，沒有實際等待預設的 10 秒。
- 以下情況仍可能超過上限而中斷，即使客戶端有正常讀取，皆為核准的限制：單一訂單一次掃過大量掛單；其他串流在短時間內大量成交同一條串流的掛單。
- 先送完大量訂單才開始讀取的客戶端，待送回報達到上限的 7/8 後會暫停，10 秒後中斷。客戶端須邊送邊讀。
- 單一串流經 gRPC 的吞吐量可能因分段處理而下降，沒有量測，也沒有相關標準。撮合核心的吞吐量驗證已通過。
