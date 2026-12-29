# F261229498 Implementation Plan

## 目標與範圍
- BDD version: B1
- References: requirements.md / acceptance.feature

## 技術方案
只改 `internal/server/server.go`。

1. `serve` 保留接收端 goroutine 的結束結果。串流的 context 已結束時，返回前等接收端結束；此時 `Recv`、`session.wait` 都會因 context 取消而返回。context 未結束的中斷（回報超限、傳送失敗）不等待，因為 `Recv` 要等 handler 返回才解除。
2. 接收端記下 `stream.Recv` 回傳的錯誤：`ResourceExhausted` 為「訊息超過大小上限」，`Internal` 為「訊息無法解碼」。這兩種判斷優先於 context，寫「串流中斷」Warn 與結束記錄。只看 `Recv` 的錯誤，不看 `submit` 的。
3. 開啟觀測時，`process` 先檢查 `ctx.Err()`，再以 `context.WithoutCancel(ctx)` 呼叫 `ProcessTimed`，使已排入的批次一定取得結果。`Engine.Close` 仍會解除等待。撮合核心與關閉觀測的路徑不變。

## 影響檔案或模組
| Path / module | 預期變更 | 理由 |
|---|---|---|
| `internal/server/server.go` | 等待接收端、分類結束原因、觀測時取得完整結果 | 兩個問題 |
| `internal/server/end_test.go` | 新測試 | 驗收 |

## 實作任務
### T01 — 結束原因
- Scenario IDs: F261229498-AC001
- RED：`TestStreamRejected` 以真實連線送出 5 MB 訊息與無法解碼的位元組；目前結束原因為「客戶端取消」且沒有中斷記錄。
- GREEN：方案 1、2。
- Dependencies: 無

### T02 — 停止時的指標
- Scenario IDs: F261229498-AC002
- RED：`TestStopMetrics` 讓另一個 Sink 掛賣單並在收到成交時停住撮合 goroutine，下單串流讀完回報後停止服務，再放行。目前指令數與成交筆數缺漏，即重現偶發失敗。
- GREEN：方案 3。
- Dependencies: T01（使用方案 1 的等待）

## 驗收追蹤
| Scenario ID | Task | 測試層級 | 預定測試目標 |
|---|---|---|---|
| F261229498-AC001 | T01 | gRPC | `TestStreamRejected` |
| F261229498-AC002 | T02 | gRPC | `TestStopMetrics` |

## Tasks manifest
見 tasks.json。

## 驗證命令
`go vet ./...`、`go test -count=1 -p 1 ./...`、`go test -race -count=1 ./internal/... ./cmd/...`。既有的 `TestExport` 由後兩者執行。

## 風險、遷移與回復
- 串流結束可能多等一批撮合的時間，佇列滿載時較久；服務停止時同樣。
- 開啟觀測時每段訂單多一次 context 配置。
- 無資料遷移；回復以 revert commit。

## Definition of Done
- 核准情境均有適當驗證證據。
- 必要測試、回歸及建置檢查通過。
- 無未核准的重大變更及已知必要驗收缺口。
- controller status（受控 JSON） 與 verification.md 更新。
