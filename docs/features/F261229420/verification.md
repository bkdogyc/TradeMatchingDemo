# F261229420 Verification Report

## 實作摘要
- `internal/server/server.go`：新增 `Config.Logger` 與串流編號，記錄串流的開始、結束與中斷原因；新增 `NotifyStop`，用來區分服務停止與客戶端取消。
- `internal/server/session.go`：暫停處理指令時記錄，每條串流每秒最多一行並附略過次數。
- `cmd/matching/main.go`：新增 `-log-level`，記錄寫到 stderr；停止時等各串流的結束記錄寫完。

## 證據

<!-- bdd-tdd:evidence:start -->

由 Controller 依實際執行紀錄產生，`report` 與 `finalize` 會覆寫本區塊。

- Approved: BDD B1 / Plan P1

- Change requests: 無

- Tests changed after RED: 無

### Scenario Traceability

| Scenario | Task | Result |
|---|---|---|
| F261229420-AC001 | T02 | Passed |
| F261229420-AC002 | T01, T02 | Passed |
| F261229420-AC003 | T01 | Passed |
| F261229420-AC004 | T01 | Passed |
| F261229420-AC005 | T02 | Passed |
| F261229420-AC006 | T02 | Passed |
| F261229420-AC007 | T02 | Passed |

### TDD Evidence

| Task | Status | Expected RED | RED (log sha) | GREEN (log sha) | Blocker |
|---|---|---|---|---|---|
| T01 | done | Config.Logger 尚未被使用，串流的開始、結束、暫停與中斷都沒有任何記錄 | exit 1 (d86ca18f380a) | exit 0 (4d267d29ff9b) | - |
| T02 | done | run 尚未寫任何記錄到 stderr，也沒有 -log-level 參數 | exit 1 (4fa56a290fd9) | exit 0 (35d46bfb65a0) | - |

### Final Checks

| Check | Command | Result | Last run (log sha) |
|---|---|---|---|
| V01 | go vet ./... | Passed | exit 0 (e3b0c44298fc) |
| V02 | go test -count=1 -p 1 ./... | Passed | exit 0 (87a8a9664b4d) |
| V03 | go test -race -count=1 ./internal/... ./cmd/... | Passed | exit 0 (9e4585ccd2cb) |

<!-- bdd-tdd:evidence:end -->

## Code Review
Coordinator 已讀過全部程式與測試差異，沒有發現行為缺陷。已確認寫記錄時不持有 `session.mu`，且 `Deliver` 內不寫記錄。獨立審查在交付後另行執行。

格式問題：`internal/server/session.go:53` 的 `mu` 欄位少一個對齊空格，不符合 gofmt，不影響行為。最終檢查不含 gofmt，所以沒有失敗；將在 F261229890 修改同一檔時修正。

## 變更與偏差
- Commits：T01 `e36532f`、T02 `8796293`。
- Changed files: `internal/server/server.go`、`internal/server/session.go`、`internal/server/log_test.go`、`internal/server/limit_test.go`、`internal/server/pause_test.go`、`cmd/matching/main.go`、`cmd/matching/log_test.go`、`cmd/matching/main_test.go`。
- Deviations: 無。`limit_test.go`、`pause_test.go` 只把建立假串流的重複程式抽成共用 helper；`main_test.go` 只配合 `run` 新增的 `stderr` 參數，既有斷言都不變。
- Tests changed after RED: 無

## 未解決事項與限制
- 沒有未執行或失敗的核准測試。
- 沒有執行 `gofmt -l .`，因為它不在核准的指令內。
- 記錄層級的測試使用預設的 10 秒停止讀取期限，使 `cmd/matching` 的測試約需 19 秒。
- stderr 若沒有人讀取而阻塞，寫記錄的串流會停住，撮合不受影響；沒有針對此情況測試。
- `-log-level` 的使用說明在 F261229490 寫入 README。
