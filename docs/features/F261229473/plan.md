# [F261229473] Implementation Plan

## 目標與範圍
- BDD version: B1
- References: requirements.md / acceptance.feature
- Design / ADR: 無新增，設計寫在本文件。

## 技術方案

### server 層
- 新增 `Abandon() bool`：若仍有處理中的訊息，通知各接收端放棄尚未處理的指令並回傳 true；沒有則不做事並回傳 false。可重複呼叫。以一個只關閉一次的 channel 通知。
- `session.wait` 是每段指令送進引擎前與每筆拒絕回報前的必經之處，在此檢查放棄通知：進入時先檢查，暫停等待時也一併等待。放棄時回傳專用錯誤。已排入引擎的批次照常等到撮合完成，因此不會漏掉被動成交。指令已全部送完的訊息不算被放棄。
- 接收端收到專用錯誤時，先把該 session 標記為「訊息被放棄」，再解除訊息登記並正常返回，不經 `failed` 結束串流。順序不可顛倒：`drained` 可能在解除登記時立即關閉，傳送端要看得到標記。
- 傳送端照舊在 `drained` 關閉後送完佇列。有標記的串流以 `UNAVAILABLE`「服務停止，指令未處理完」結束，其他串流不變。該狀態的結束記錄原因仍為「服務停止」（BR-006）。
- 新增 `Interrupted() int`：開啟中的串流數，加上訊息被放棄但已結束的串流數，同一條串流不重複計算。供 Warn 記錄使用。

### main 的 `stopGracefully`
期限到或收到第二次訊號後：
1. `Abandon` 回傳 true 時，再等 `GracefulStop` 完成，最多 1 秒（常數，例如 `wrapUpTimeout`）。回傳 false 時直接進入下一步。
2. 以 `Interrupted` 的數量寫一行 Warn「強制中斷剩餘串流」。例外：收尾期間已全部正常結束且數量為 0（訊息恰好在期限時處理完），不寫。
3. 仍未停止時呼叫 `NotifyStop` 與 `Stop`，等 `GracefulStop` 返回。

不修改撮合核心。`run` 與 `stopGracefully` 的簽名不變。

### 說明文件
- README 停止流程：期限到或第二次訊號時放棄尚未處理的指令、最多 1 秒收尾、「服務停止，指令未處理完」狀態的意義；寬限期建議加上 1 秒；有客戶端只連線、不送資料時，強制中斷最多可能延後約 5 秒。保留 `TestShutdownControl` 檢查的用語。
- `matching.proto` 的 `Trade` 註解：停止期限（預設 10 秒）或第二次停止訊號、新的狀態訊息。只改註解，以 X01 重新產生。

## 影響檔案或模組
| Path / module | 預期變更 | 理由 |
|---|---|---|
| `internal/server/server.go` | `Abandon`、`Interrupted`、接收端與結束原因 | 收尾 |
| `internal/server/session.go` | `wait` 可被放棄、`send` 的結束狀態 | 收尾 |
| `cmd/matching/main.go` | `stopGracefully` 的收尾 | 停止流程 |
| `cmd/matching/wrapup_test.go` | 新增 | T01 測試 |
| `cmd/matching/stop_docs_test.go` | 新增 | T02 測試 |
| `README.md`、`api/matching/v1/matching.proto` 與產生檔 | 停止說明 | FR-004、FR-005 |

## 實作任務
### T01 — 強制中斷前放棄未處理的指令並收尾
- Scenario IDs: AC001、AC002、AC003
- 測試：`TestWrapUp`，沿用套件既有的輔助函式。
  - AC001：慢速客戶端以小視窗送出 14 萬張互相成交的訂單（`crossingOrders`）後停止讀取，等到「暫停處理指令」記錄；另一條串流閒置。
    - 期限到：以 `-shutdown-timeout 1s` 經 `run` 執行。
    - 第二次訊號：以子行程執行服務（`shutdown_test.go` 的 `serviceProcessEnv`）並送出真正的訊號，核對結束碼 0。啟動子行程的輔助函式寫在新檔，不改 `shutdown_test.go`。
    - 核對閒置串流的狀態、5 秒內結束、一行 Warn 且 `streams` 為 1、兩條串流的原因。
  - AC002、AC003：預設的待送上限太大，1 秒內無法在 race 檢查下讀完，因此直接組出 gRPC 服務，以 `server.Config{MaxPendingReports: 10_000}` 呼叫 `stopGracefully`。
    - AC002：甲先掛出足夠的賣單並持續讀取，乙送出的買單只處理一部分就暫停。停止後以探測訂單直接對引擎成交一次，由其 `TradeID` 減 1 得到實際成交筆數，與甲收到的成交回報數比對；另核對筆數大於 0 且少於乙送出的張數。
    - AC003：甲收到「服務停止」後，乙立即恢復讀取。核對受理回報依序、筆數少於送出數、結束狀態與 Warn 記錄。
- RED：目前期限到時直接強制中斷，閒置串流收不到「服務停止」，乙也沒有新的狀態訊息。測試只使用既有的函式，不會是編譯錯誤。
- GREEN：上述 server 與 main 變更。
- Dependencies: 無

### T02 — 停止說明與第二次訊號的觀測資料
- Scenario IDs: AC004、AC005
- 測試：`TestStopNotes`。
  - AC004：以行程內的收集端（`startCollector`）與子行程執行 `-observe`，一條串流成交一筆，另一條停止讀取。送出兩次 SIGTERM 後，核對結束碼 0，且收集端的 `matching.trades` 含該筆成交。此行為已存在，只補測試。
  - AC005：核對 README 停止流程、`matching.proto` 與 `matching_grpc.pb.go` 的說明內容，且後兩者不再有「超過 10 秒」。
- RED：README、proto 與產生的程式碼尚未有 AC005 要求的說明。AC004 預期一開始就通過。
- GREEN：更新 README 與 proto 註解，以 X01 重新產生。
- Dependencies: T01

## 驗收追蹤
| Scenario ID | Task | 測試層級 | 預定測試目標 |
|---|---|---|---|
| F261229473-AC001 | T01 | 行程整合、子行程與真實訊號 | `cmd/matching` `TestWrapUp` |
| F261229473-AC002 | T01 | gRPC 整合 | `cmd/matching` `TestWrapUp` |
| F261229473-AC003 | T01 | gRPC 整合 | `cmd/matching` `TestWrapUp` |
| F261229473-AC004 | T02 | 子行程與真實訊號 | `cmd/matching` `TestStopNotes` |
| F261229473-AC005 | T02 | 文件檢查 | `cmd/matching` `TestStopNotes` |

## Tasks manifest
見 tasks.json。timeout 540 秒，無 ADR，不調整其他功能的場景測試。

## 驗證命令
- V01 `go vet ./...`
- V02 `go test -count=1 -p 1 ./...`
- V03 `go test -race -count=1 ./internal/... ./cmd/...`

## 風險、遷移與回復
- 併發：放棄標記、解除登記與 `drained` 的順序決定客戶端看到的狀態，由 race 測試與 AC003 把關。
- 1 秒收尾在負載很高的機器上可能不夠，此時其他串流仍會被強制中斷，與目前相同。
- 既有的 F261229300-AC007、F261229246-AC001、AC003 沒有處理中的訊息，不收尾，結果不變。
- 既有的 `TestServerMetrics/F261229815-AC001` 會偶發失敗（見 F261229095 的 verification.md），與本功能無關。
- 沒有資料遷移；回復時還原 commit 即可。

## Definition of Done
- 核准情境均有適當驗證證據。
- 必要測試、回歸及建置檢查通過。
- 無未核准的重大變更及已知必要驗收缺口。
- controller status（受控 JSON） 與 verification.md 更新。

核准與進度記錄於 controller status（受控 JSON）；實際結果於 verification.md，不在本基線修改勾選。
