# F261229300 Verification Report

## 實作摘要
- `NotifyStop` 開始停止流程：不再受理新訊息與新串流；處理中的訊息全部完成後，各串流送完待送回報，以 `UNAVAILABLE`「服務停止」結束。
- `main` 以 `GracefulStop` 等連線送完資料，逾 10 秒寫 Warn 記錄並強制中斷。連線交握期限設為 5 秒，避免只連線不送資料的客戶端拖過期限。
- 關閉觀測時，已排入引擎的批次在客戶端取消後仍等到撮合完成，掛單方才不會漏掉被動成交。
- Commits：`0ddcc13`（T01）、`043c3e3`（T02）。

## 證據

<!-- bdd-tdd:evidence:start -->

由 Controller 依實際執行紀錄產生，`report` 與 `finalize` 會覆寫本區塊。

- Approved: BDD B1 / Plan P1

- Change requests: 無

- Tests changed after RED: 無

### Scenario Traceability

| Scenario | Task | Result |
|---|---|---|
| F261229300-AC001 | T01 | Passed |
| F261229300-AC002 | T01 | Passed |
| F261229300-AC003 | T01 | Passed |
| F261229300-AC004 | T02 | Passed |
| F261229300-AC005 | T02 | Passed |
| F261229300-AC006 | T01 | Passed |
| F261229300-AC007 | T02 | Passed |
| F261229300-AC008 | T02 | Passed |

### TDD Evidence

| Task | Status | Expected RED | RED (log sha) | GREEN (log sha) | Blocker |
|---|---|---|---|---|---|
| T01 | done | NotifyStop 只影響記錄：串流不會以服務停止結束、GracefulStop 不返回，停止後的新訊息仍被受理 | exit 1 (641a121444a5) | exit 0 (50bb114d1764) | - |
| T02 | done | 目前收到停止訊號立即 Stop：串流狀態訊息不是「服務停止」、沒有強制中斷的 Warn 記錄 | exit 1 (fb67085b1192) | exit 0 (0bc2b34d1029) | - |

### Final Checks

| Check | Command | Result | Last run (log sha) |
|---|---|---|---|
| V01 | go vet ./... | Passed | exit 0 (e3b0c44298fc) |
| V02 | go test -count=1 -p 1 ./... | Passed | exit 0 (2f92eb8fb0ca) |
| V03 | go test -race -count=1 ./internal/... ./cmd/... | Passed | exit 0 (1a0b780ab92d) |

### Tool Runs

| Task | Tool | Result (log sha) | Changed files |
|---|---|---|---|
| T02 | X01 | exit 0 (e3b0c44298fc) | api/matching/v1/matching_grpc.pb.go |

<!-- bdd-tdd:evidence:end -->

## Code Review
Coordinator 已檢視兩個任務的完整差異，沒有發現需要修正的問題；獨立審查在交付後進行，結果見 controller status。停止標記、訊息登記與 `drained` 的關閉都在同一把鎖內判斷，不會在訊息開始處理前誤判為完成。V01、V02、V03 通過。

## 變更與偏差
- Changed files: `internal/server/server.go`、`internal/server/session.go`、`internal/server/stop_test.go`、`cmd/matching/main.go`、`cmd/matching/stop_test.go`、`api/matching/v1/matching.proto`（只改註解）、`api/matching/v1/matching_grpc.pb.go`（重新產生）、`README.md`
- Deviations: 無
- Tests changed after RED: 無

## 未解決事項與限制
- 逾期記錄的 `streams` 是 handler 尚未返回的串流數。handler 已返回、只剩傳輸緩衝區資料（最多約 64 KB）等待不讀取的客戶端時，仍會等到期限並強制關閉，但不計入，數值可能為 0。沒有專屬測試。
- 結束碼 0 由 `run` 返回 nil 驗證，沒有啟動實際的執行檔並送出訊號。
- 開啟觀測時的停止流程只由既有的觀測測試涵蓋，沒有針對「停止期間處理的請求」新增測試。
- `CLAUDE.md` 中「`main` 用 `grpcServer.Stop` 而非 `GracefulStop`」的說明已過時，不在授權路徑內，待 Goal 完成後更新。
