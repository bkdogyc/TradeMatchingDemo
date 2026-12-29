# [F261229300] Implementation Plan

## 目標與範圍
- BDD version: B1
- References: requirements.md / acceptance.feature
- Design / ADR: 無新增，設計寫在本文件。

## 技術方案

### 停止順序
1. `NotifyStop` 標記停止：不再受理新訊息與新串流。
2. 等所有「處理中的訊息」處理完，此時各串流的回報都已進入佇列，不會再有新的回報。
3. 各串流的傳送端送完佇列後，以 `UNAVAILABLE`「服務停止」結束。
4. `main` 以 `GracefulStop` 等連線送完資料並關閉，超過 10 秒改用 `Stop`。

### server 層
- `Server` 以一把 `sync.Mutex` 保護：是否停止、處理中的訊息數、開啟的串流數；另有 `drained chan struct{}`，在「已停止且處理中的訊息數為 0」時關閉一次。`NotifyStop` 與訊息處理結束時都要檢查此條件；`NotifyStop` 可重複呼叫。
- `Trade` 一開始登記串流。已停止時直接回 `UNAVAILABLE`「服務停止」，不寫串流記錄；返回前（結束記錄寫完後）解除登記。新增 `Streams() int` 回傳開啟中的串流數。
- `receive` 在 `Recv` 成功後登記訊息。已停止時丟棄該訊息並返回 nil（不計入請求數），否則處理完（不論成敗）解除登記。登記以訊息為單位，不逐單進行。
- `session.send` 增加等待 `drained`：關閉後把佇列送到空，再回傳 `UNAVAILABLE`「服務停止」，沿用現有的 `failed` 路徑結束串流。`Trade` 會由該狀態得到結束原因「服務停止」，且不寫中斷記錄。
- 關閉觀測時，`process` 改為先檢查 `ctx.Err()`，再以 `context.Background()` 呼叫 `engine.Process`，與開啟觀測時相同：已排入的批次一定等到撮合完成。否則客戶端取消後批次仍在佇列中，處理中的訊息數卻已歸零，其他串流會漏掉被動成交。不用 `WithoutCancel`，以免增加配置。
- 不修改撮合核心。

### main
- 收到停止訊號：`service.NotifyStop()`，在背景執行 `grpcServer.GracefulStop()`，等它完成或 10 秒期限到。必須等 `GracefulStop` 而不是只等串流 handler 返回，否則傳輸緩衝區中的回報與結束狀態會隨連線關閉而遺失。
- 逾期：以 `service.Streams()` 寫一行 Warn「強制中斷剩餘串流」，屬性 `streams`，再呼叫 `grpcServer.Stop()` 並等背景的 `GracefulStop` 返回。之後照舊寫「服務停止」。
- `Serve` 自己失敗時維持現況，直接 `Stop`。
- 加上 `grpc.ConnectionTimeout(5 * time.Second)`：grpc-go 的 `Stop` 與 `GracefulStop` 都會先等進行中的連線交握，預設最長 120 秒，只連線不送資料的客戶端會使停止超過期限。
- `run` 的簽名不變。

### 已知限制
串流的 handler 可能已返回，但最後最多約 64 KB 的回報仍在傳輸緩衝區，等不讀取的客戶端。此時 `GracefulStop` 一樣等到期限才強制關閉，但 grpc-go 沒有提供這類串流的數量，Warn 記錄的 `streams` 不包含它們，可能為 0。

## 影響檔案或模組
| Path / module | 預期變更 | 理由 |
|---|---|---|
| `internal/server/server.go` | 停止狀態、訊息與串流登記、`Streams`、`process` | 停止順序 |
| `internal/server/session.go` | `send` 在停止時送完佇列後結束 | 送完回報 |
| `internal/server/stop_test.go` | 新增 | T01 測試 |
| `cmd/matching/main.go` | 期限、強制中斷、連線交握期限 | 停止流程 |
| `cmd/matching/stop_test.go` | 新增 | T02 測試 |
| `api/matching/v1/matching.proto` 與產生檔 | 只改 `Trade` 的註解 | 說明服務停止時的狀態 |
| `README.md` | 停止行為、半關閉與訊息處理的說明 | 使用說明 |

## 實作任務
### T01 — 服務層停止時處理完已收到的訊息
- Scenario IDs: AC001、AC002、AC003、AC006
- 測試：`TestStop`，以真實 TCP 連線啟動 gRPC 服務，呼叫 `NotifyStop` 後在背景執行 `GracefulStop`；所有等待都有期限，`Cleanup` 以 `Stop` 收尾。以既有的 `stallingSink` 掛單停住撮合。
  - AC001：訊息依序含 BTC（與 `stallingSink` 成交而停住）、ETH 有效指令與一個無效指令。客戶端先收到 BTC 回報再停止，放行後核對每個指令的回報、結束狀態，以及 `GracefulStop` 遠早於 10 秒返回。
  - AC002：撮合停住時送出乙的買單，以 `engine.QueueLength` 確認已排入，停止後放行，核對雙方的成交與結束狀態。
  - AC002 補充：同樣情況下乙在停止後取消串流，甲仍收到成交回報。
  - AC003：撮合停住時停止，兩條串流各再送一則訊息後放行。讀到串流結束，確認只有先前訊息的回報。
  - AC006：以 64 KB 固定視窗的客戶端與較小的 `MaxPendingReports` 觸發暫停記錄，停止後才開始讀取，核對全部回報的順序與結束狀態。
- RED：目前 `NotifyStop` 只影響記錄，串流不會結束，`GracefulStop` 不返回；新訊息仍被受理。測試以逾時或多出的回報失敗，不是編譯錯誤。
- GREEN：上述 server 層變更。
- Dependencies: 無

### T02 — 行程的停止期限與強制中斷
- Scenario IDs: AC004、AC005、AC007、AC008
- 測試：`TestShutdown`，經由 `run` 啟動服務。
  - AC004：以 64 KB 固定視窗的客戶端送出 14 萬張互相成交的訂單（一則訊息，約 28 萬筆回報）使服務暫停。停止後輪詢 TCP 連線直到被拒，再從既有的與新的連線開串流，兩者都得到 `UNAVAILABLE`；最後恢復讀取並核對全部回報。
  - AC005：閒置與半關閉的串流，核對狀態與訊息、2 秒內返回、沒有 Warn 記錄。
  - AC007：小視窗客戶端送出 2 萬張訂單後不讀取（超過傳輸緩衝區，低於暫停門檻），另一條閒置。核對 `run` 在停止後 10～15 秒返回 nil、閒置串流提早結束、Warn 一行且 `streams` 為 1、記錄順序與原因。
  - AC008：同上的停止讀取串流，停止後取消，核對遠早於 10 秒返回且沒有 Warn 記錄。
  - 補充：只建立 TCP 連線、不送資料時，`run` 仍在期限加緩衝內返回。
- RED：目前立即 `Stop`，訊息被中斷、狀態訊息不是「服務停止」、沒有 Warn 記錄。
- GREEN：上述 main 變更。同一任務更新 README 與 proto 註解，並以 X01 重新產生程式碼；proto 只能改註解。
- Dependencies: T01

## 驗收追蹤
| Scenario ID | Task | 測試層級 | 預定測試目標 |
|---|---|---|---|
| F261229300-AC001 | T01 | gRPC 整合 | `internal/server` `TestStop` |
| F261229300-AC002 | T01 | gRPC 整合 | `internal/server` `TestStop` |
| F261229300-AC003 | T01 | gRPC 整合 | `internal/server` `TestStop` |
| F261229300-AC004 | T02 | 行程整合 | `cmd/matching` `TestShutdown` |
| F261229300-AC005 | T02 | 行程整合 | `cmd/matching` `TestShutdown` |
| F261229300-AC006 | T01 | gRPC 整合 | `internal/server` `TestStop` |
| F261229300-AC007 | T02 | 行程整合 | `cmd/matching` `TestShutdown` |
| F261229300-AC008 | T02 | 行程整合 | `cmd/matching` `TestShutdown` |

行程以結束碼 0 結束，由 `run` 返回 nil 驗證（`main` 只在 `run` 回錯時以 1 結束）。

## Tasks manifest
見 tasks.json。timeout 540 秒，無 ADR，不調整其他功能的場景測試。

## 驗證命令
- V01 `go vet ./...`
- V02 `go test -count=1 -p 1 ./...`
- V03 `go test -race -count=1 ./internal/... ./cmd/...`

## 風險、遷移與回復
- 併發：停止標記與訊息登記必須在同一把鎖下判斷，否則 `drained` 可能在訊息開始處理前關閉。由 race 測試把關。
- 效能：每則訊息多兩次短暫的加鎖，不增加逐單成本；既有吞吐量與配置測試把關。
- 既有測試：`F261229420-AC002` 與 `F261229498-AC002` 在 `NotifyStop` 後直接 `Stop`，結束原因仍為「服務停止」，不需修改。
- 客戶端取消後，handler 會等已排入的批次撮合完才返回，與開啟觀測時相同。
- 沒有資料遷移；回復時還原 commit 即可。

## Definition of Done
- 核准情境均有適當驗證證據。
- 必要測試、回歸及建置檢查通過。
- 無未核准的重大變更及已知必要驗收缺口。
- controller status（受控 JSON） 與 verification.md 更新。

核准與進度記錄於 controller status（受控 JSON）；實際結果於 verification.md，不在本基線修改勾選。
