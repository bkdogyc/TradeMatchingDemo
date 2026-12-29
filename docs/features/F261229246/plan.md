# [F261229246] Implementation Plan

## 目標與範圍
- BDD version: B1
- References: requirements.md / acceptance.feature
- Design / ADR: 無新增，設計寫在本文件。

## 技術方案
沿用 F261229300 的 `stopGracefully`，只改等待期限的來源與提早結束等待的條件。

- 新增 `-shutdown-timeout`（`flags.Duration`），預設值為現有的 `stopTimeout`（10 秒），傳入 `stopGracefully`。不大於 0 時在開始監聽前回錯，訊息含「停止期限」與收到的值；無法解析時由 `flag` 套件回錯，訊息含參數名稱。
- `stopGracefully` 一開始先以 `signal.Notify` 登記 SIGINT 與 SIGTERM（返回時 `signal.Stop`），再呼叫 `NotifyStop` 與 `GracefulStop`。等待條件增加「收到訊號」，與逾期走同一段程式：一行 Warn「強制中斷剩餘串流」後 `Stop`。
- `main` 的 `signal.NotifyContext` 維持不變：第一次訊號取消 context。它在 `run` 返回前仍登記著，所以後續訊號不會以預設行為終止行程，觀測資料照常送出（BR-004）。
- `run` 的簽名不變，不需調整既有測試。
- README：參數表新增 `-shutdown-timeout`；停止流程改為「超過停止期限（預設 10 秒）」，並說明第二次訊號立即強制中斷，以及開啟觀測時另有最多 5 秒送出觀測資料。

### 已知限制
- 第一次訊號與登記第二次訊號之間有極短的空檔，此時到達的訊號會被忽略，再送一次即可。
- grpc-go 停止時會先等進行中的連線交握（最長 5 秒，F261229300 設定）。有只連線不送資料的客戶端時，期限短於 5 秒或第二次訊號的強制中斷可能延後到交握逾時。
- `matching.proto` 的註解寫「超過 10 秒」，即預設期限。該檔不在本小功能的授權路徑內，不修改。

## 影響檔案或模組
| Path / module | 預期變更 | 理由 |
|---|---|---|
| `cmd/matching/main.go` | 參數、檢查、第二次訊號 | 本功能 |
| `cmd/matching/shutdown_test.go` | 新增 | T01 測試 |
| `README.md` | 參數與停止行為 | FR-003 |

## 實作任務
### T01 — 可設定的停止期限與第二次訊號
- Scenario IDs: AC001、AC002、AC003、AC004
- 測試：`TestShutdownControl`，共用 `cmd/matching` 既有的測試輔助函式。
  - AC001：經由 `run` 以 `-shutdown-timeout 1s` 啟動，客戶端停止讀取（沿用 `stopReading`）。核對停止後 1～5 秒返回 nil，且只有一行 Warn、`streams` 為 1。
  - AC002：`0s`、`-1s`、`abc` 都回錯且 stdout 沒有輸出。前兩者的訊息含「停止期限」，`abc` 的訊息含 `shutdown-timeout`。
  - AC003：在測試檔加入 `TestMain`，設定專用環境變數時改為執行 `main()`，讓測試把自己當成服務行程啟動並送出真正的訊號。先送 SIGTERM，等到不再接受新連線，確認行程仍在等待，再送 SIGINT 或 SIGTERM。核對 5 秒內以結束碼 0 結束、一行 Warn 且 `streams` 為 1、stderr 最後一行是「服務停止」的 Info 記錄。測試結束時一律清理子行程。
  - AC004：執行 `run -h` 取得實際預設值，與 README 參數表的 `-shutdown-timeout` 比對；另核對 README 說明處理完已收到的訊息、逾期強制中斷與第二次訊號。
- RED：`-shutdown-timeout` 尚未定義，服務無法以該參數啟動；README 沒有該參數。
- GREEN：上述 main 與 README 變更。
- Dependencies: 無

## 驗收追蹤
| Scenario ID | Task | 測試層級 | 預定測試目標 |
|---|---|---|---|
| F261229246-AC001 | T01 | 行程整合 | `cmd/matching` `TestShutdownControl` |
| F261229246-AC002 | T01 | 行程整合 | `cmd/matching` `TestShutdownControl` |
| F261229246-AC003 | T01 | 子行程與真實訊號 | `cmd/matching` `TestShutdownControl` |
| F261229246-AC004 | T01 | 文件檢查 | `cmd/matching` `TestShutdownControl` |

## Tasks manifest
見 tasks.json。timeout 540 秒，無 ADR，不使用工具，不調整其他功能的場景測試。

## 驗證命令
- V01 `go vet ./...`
- V02 `go test -count=1 -p 1 ./...`
- V03 `go test -race -count=1 ./internal/... ./cmd/...`

## 風險、遷移與回復
- 未指定參數時行為不變，由 F261229300 的 `TestShutdown` 把關。
- `TestMain` 影響整個套件的測試進入點，未設定環境變數時必須只執行 `m.Run()`。
- 沒有資料遷移；回復時還原 commit 即可。

## Definition of Done
- 核准情境均有適當驗證證據。
- 必要測試、回歸及建置檢查通過。
- 無未核准的重大變更及已知必要驗收缺口。
- controller status（受控 JSON） 與 verification.md 更新。

核准與進度記錄於 controller status（受控 JSON）；實際結果於 verification.md，不在本基線修改勾選。
