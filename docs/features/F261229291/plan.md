# F261229291 Implementation Plan

## 目標與範圍
- BDD version: B1
- References: requirements.md / acceptance.feature

## 技術方案
只改 server 層，且只影響開啟觀測的路徑。

1. `session` 記錄「有一批正在撮合核心」。交給 `ProcessTimed` 之前在 `session.mu` 下登記；串流已結束時不登記、也不送進核心。
2. 結果累計完才解除登記。若這是請求的最後一段，先完成 `handled` 再解除，讓 send 樣本不受 goroutine 排程影響。`ProcessTimed` 回錯時同樣解除。
3. `session.close` 先標記關閉並丟棄待送回報，放開 `mu` 後等登記解除，再呼叫 `interrupt` 寫出指標。
4. 串流結束中才處理完的請求一律留給 `interrupt` 標示未完成，避免回報已丟棄卻被當成完成。

`serve` 不改成等接收端結束：接收端可能停在 `Recv`，要等 `serve` 返回才會解除。

## 影響檔案或模組
| Path / module | 預期變更 | 理由 |
|---|---|---|
| `internal/server/session.go` | 登記欄位；`close` 等待處理中的批次 | 中斷時機的收尾在此 |
| `internal/server/observe.go` | 登記與解除；`handled` 在串流結束中不直接完成 | 觀測狀態在此 |
| `internal/server/server.go` | `process` 的觀測路徑登記、解除 | 交給核心的入口 |
| `internal/server/overflow_test.go` | 新增 | 兩個驗收場景 |

## 實作任務
### T01 — 中斷時等處理中的批次記完指標
- Scenario IDs: F261229291-AC001、F261229291-AC002
- RED：`TestOverflowMetrics`，上限 1 筆，用停在掛單方 `Deliver` 的 sink 讓撮合停在回報下單方之後。預期失敗：指令數、成交筆數與 queue、match、deliver 樣本缺漏。
- GREEN：依技術方案 1–4。
- Dependencies: 無

## 驗收追蹤
| Scenario ID | Task | 測試層級 | 預定測試目標 |
|---|---|---|---|
| F261229291-AC001 | T01 | 整合（gRPC + 引擎） | `TestOverflowMetrics` |
| F261229291-AC002 | T01 | 整合（gRPC + 引擎） | `TestOverflowMetrics` |

## Tasks manifest
見 tasks.json：單一任務 T01（mode=new），工具 X01 為 `gofmt -w`，final 為完整測試、`-race`、vet、build，timeout 590 秒，無 ADR。

## 驗證命令
- `go test -count=1 -run ^TestOverflowMetrics$ ./internal/server`
- `go test -count=1 -p 1 ./...`、`go test -race -count=1 ./internal/...`、`go vet ./...`、`go build ./...`

## 風險、遷移與回復
- 開啟觀測時，串流結束要等處理中的批次；佇列很長時中斷會延後，客戶端取消的路徑目前已是如此。引擎關閉時 `ProcessTimed` 會返回，不會卡住。
- 等待時不可持有 `session.mu`，否則撮合 goroutine 的 `Deliver` 會與之互鎖。
- 第 4 點涵蓋的情況（傳送失敗且待送回報剛好已清空）沒有專屬測試。
- 無資料遷移；回復方式為 revert commit。

## Definition of Done
- 核准情境均有適當驗證證據。
- 必要測試、回歸及建置檢查通過。
- 無未核准的重大變更及已知必要驗收缺口。
- controller status（受控 JSON） 與 verification.md 更新。

核准與進度記錄於 controller status（受控 JSON）；實際結果於 verification.md，不在本基線修改勾選。
