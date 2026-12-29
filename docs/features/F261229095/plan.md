# [F261229095] Implementation Plan

## 目標與範圍
- BDD version: B1
- References: requirements.md / acceptance.feature
- Design / ADR: 無新增，設計寫在本文件。

## 技術方案
把「停止受理」與「即將強制中斷」分開：

- `Server` 新增 `Drain()`：停止受理新訊息與新串流，處理中的訊息完成後讓各串流結束，也就是目前 `NotifyStop` 的行為。可重複呼叫。
- `NotifyStop()` 改為「`Drain` 加上標記即將強制中斷」，由呼叫端在 `grpcServer.Stop` 之前呼叫。可在 `Drain` 之後呼叫，不可重複關閉 `drained`。
- `Trade` 判斷結束原因時，串流的 context 已結束且「即將強制中斷」才記為「服務停止」，否則沿用逾時與客戶端取消。送完回報後正常結束的串流由狀態訊息得到「服務停止」，不受影響。
- `main` 的 `stopGracefully` 開始時呼叫 `Drain`，逾期或收到第二次訊號時，先取串流數並寫 Warn，再呼叫 `NotifyStop` 與 `Stop`。`Serve` 自己失敗的路徑維持 `NotifyStop` 加 `Stop`。

`NotifyStop` 加 `Stop` 的既有用法語意不變，因此 `F261229420-AC002`、`F261229498-AC002` 與 `TestStop` 不需修改。

## 影響檔案或模組
| Path / module | 預期變更 | 理由 |
|---|---|---|
| `internal/server/server.go` | `Drain`、`NotifyStop`、結束原因 | 本功能 |
| `cmd/matching/main.go` | `stopGracefully` 改用 `Drain`，強制中斷前 `NotifyStop` | 停止流程 |
| `cmd/matching/reason_test.go` | 新增 | T01 測試 |

## 實作任務
### T01 — 停止期間記下實際的結束原因
- Scenario IDs: AC001、AC002
- 測試：`TestStopReason`，經由 `run` 啟動服務，沿用套件既有的 `startService`、`stopReading`、`awaitRefused` 等輔助函式；依串流編號或來源位址對應各串流的結束記錄。
  - AC001 客戶端取消：停止讀取的客戶端在停止開始後取消，原因為「客戶端取消」。
  - AC001 逾時：串流帶有數秒期限。一般客戶端到期時會送出 RST_STREAM，與服務端自己的期限互相競爭，結果不固定。因此以 `grpc.WithContextDialer` 包裝連線，在停止開始後擋住客戶端的寫入（關閉連線時解除），讓服務端只能由自己的期限得知逾時。期限要長於停止前的準備時間、短於 10 秒停止期限；要確認到期時服務仍在等待該串流。
  - AC002：兩條停止讀取、一條閒置的串流，以 `-shutdown-timeout 2s` 啟動；停止後取消其中一條，核對三條串流的原因，以及 Warn 一行且 `streams` 為 1。
- RED：目前停止開始後 context 結束的串流一律記為「服務停止」，AC001 兩個案例與 AC002 被取消的串流都會失敗。
- GREEN：上述變更。
- Dependencies: 無

## 驗收追蹤
| Scenario ID | Task | 測試層級 | 預定測試目標 |
|---|---|---|---|
| F261229095-AC001 | T01 | 行程整合 | `cmd/matching` `TestStopReason` |
| F261229095-AC002 | T01 | 行程整合 | `cmd/matching` `TestStopReason` |

## Tasks manifest
見 tasks.json。timeout 540 秒，無 ADR，不使用工具，不調整其他功能的場景測試。

## 驗證命令
- V01 `go vet ./...`
- V02 `go test -count=1 -p 1 ./...`
- V03 `go test -race -count=1 ./internal/... ./cmd/...`

## 風險、遷移與回復
- 強制中斷的標記必須在 `grpcServer.Stop` 之前設定，否則被中斷的串流會記為「客戶端取消」。由 AC002 與既有的 F261229300-AC007 把關。
- 強制中斷與客戶端取消幾乎同時發生時，記為任一原因（BR-002）。
- 沒有資料遷移；回復時還原 commit 即可。

## Definition of Done
- 核准情境均有適當驗證證據。
- 必要測試、回歸及建置檢查通過。
- 無未核准的重大變更及已知必要驗收缺口。
- controller status（受控 JSON） 與 verification.md 更新。

核准與進度記錄於 controller status（受控 JSON）；實際結果於 verification.md，不在本基線修改勾選。
