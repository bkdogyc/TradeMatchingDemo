# [F261228972] Implementation Plan

## 目標與範圍
- BDD version: B3
- References: requirements.md / acceptance.feature
- Design / ADR: 無新增 ADR，設計寫在本文件。
- 在既有的撮合核心與 gRPC 介面上加入撤單，既有行為與測試不變。

## 技術方案

### 撮合核心
- `Order` 新增兩個欄位，讓下單與撤單能放在同一批並保持順序（FR-001、BR-003）：
  - `Type OrderType`：零值 `TypeLimit` 是限價單，`TypeCancel` 是撤單。既有以欄位名稱建立的 `Order` 不需修改。
  - `Target uint64`：撤單的目標訂單 ID。撤單只使用 `ClientRef`、`Type`、`Target`。
- `Book` 新增 `orders map[uint64]*resting`，只索引仍在委託簿中的掛單：掛入時加入，完全成交或撤銷時刪除，因此不會隨歷史訂單增長。零值 `Book` 仍須可直接使用，map 在第一次掛單時建立。
- `resting` 需能找到所屬價位與方向。移除任一位置的掛單都以雙向鏈結串列完成，其餘掛單順位不變；價位清空時，以二分搜尋找到並移除該價位。成交完畢的頭端掛單共用同一段移除邏輯。
- 新增 `(*Book).Cancel(target uint64, sink Sink, clientRef uint64, emit func(Sink, Event))`：
  - 找到時產生 `Canceled`：`ClientRef`、`OrderID`（目標訂單）、`Quantity`（取消的剩餘數量），其他欄位為零值。
  - 找不到時產生 `CancelRejected`：只有 `ClientRef`。
  - 事件只交給送出撤單的 sink（BR-005）。
- `Engine.run` 依 `Type` 呼叫 `Submit` 或 `Cancel`。撤單不使用新的訂單 ID。

### gRPC 介面
- `Command.action` 新增 `CancelOrder cancel_order = 4;`，`message CancelOrder { uint64 order_id = 1; }`。
- `Report.event` 新增 `Canceled canceled = 7;`，`message Canceled { string quantity = 1; }`。此時 `order_id` 是被撤銷的訂單，`client_ref` 是撤單指令的對照編號。
- `RejectReason` 新增 `REJECT_REASON_ORDER_NOT_FOUND = 5;`。撤單失敗使用既有的 `Rejected`，`order_id` 維持 0，以 `client_ref` 對應。
- 只新增欄位與列舉值，不更動既有編號，對既有客戶端相容。同步更新相關 proto 註解。
- `parse` 遇到 `CancelOrder` 時只檢查交易對，其餘由核心判斷。未知交易對沿用 `REJECT_REASON_UNKNOWN_SYMBOL`。

## 影響檔案或模組
| Path / module | 預期變更 | 理由 |
|---|---|---|
| `internal/matching/book.go` | 索引、任意位置移除、`Cancel` | 撤單核心行為 |
| `internal/matching/engine.go` | 依 `Type` 分派 | 保持同批順序 |
| `api/matching/v1/` | 新增撤單訊息與原因 | 對外介面 |
| `internal/server/` | 解析撤單、轉換回報 | 對外介面 |

## 實作任務
### T01 — 核心撤單
- Scenario IDs: AC001、AC002、AC003、AC004、AC006、AC007
- RED：`internal/matching/cancel_test.go` 的 `TestCancel` 以 `-race` 執行，因 `TypeCancel` 與撤單行為尚未實作而失敗。涵蓋：
  - 未成交、部分成交（含第 20 位）的取消數量；撤銷後不再成交。
  - 撤銷同價位的頭、中、尾掛單後，其餘順位不變；買賣兩側都驗證。
  - 撤銷某價位唯一的掛單後該價位消失，包含最佳價與中間價位；之後在同價位重新掛單仍正常。
  - 不存在、已成交、已撤銷、屬於另一交易對的訂單，都得到 `CancelRejected`。
  - 同一批中「掛單、撤單、對手單」依序處理；撤單結果只送給撤單的 sink，不送給原下單的 sink。
  - 1,000 張掛單同時被撤銷與成交：每張只有一種結果，合計 1,000。
  - 掛單全部成交或撤銷後，`Book` 的索引為空。
- GREEN：索引、`Cancel`、`Engine` 分派。
- Dependencies: 無

### T02 — gRPC 撤單
- Scenario IDs: AC001～AC007
- RED 準備（列在 `test_paths`）：先更新 `matching.proto`，再用 X01 產生程式碼。
- RED：`internal/server/cancel_test.go` 的 `TestCancelOrder` 以 `-race` 執行，沿用 `server_test.go` 的輔助函式，每個 Scenario 一個 subtest，AC004 的每一列各自驗證。因 server 尚未處理 `cancel_order`（目前會回方向無效）而失敗。另外驗證同一則訊息中下單與撤單混合時的順序。
- GREEN：`parse` 與回報轉換。
- Dependencies: T01

## 測試注意事項
- 斷言「沒有任何成交回報」時不用 sleep，沿用送出一張不會成交的有效訂單作為同步點。
- 併發情境中，買單可能因賣單先被撤銷而留在委託簿，屬正常結果。
- 不修改既有測試檔；既有測試必須原樣通過。
- 所有等待都要有期限。

## 驗收追蹤
| Scenario ID | Task | 測試層級 | 預定測試目標 |
|---|---|---|---|
| AC001～AC004、AC006、AC007 | T01、T02 | 核心、gRPC | `TestCancel`、`TestCancelOrder` |
| AC005 | T02 | gRPC | `TestCancelOrder` |

## Tasks manifest
見 tasks.json。T02 依賴 T01。沒有 ADR，timeout 300 秒。不新增外部依賴，因此不需要 X02。

## 驗證命令
- V01 `go vet ./...`
- V02 `go test -count=1 -p 1 ./...`（含核心吞吐量，加入索引後仍須達標）
- V03 `go test -race -count=1 ./internal/...`

## 風險、遷移與回復
- 每張掛單增加一次 map 寫入與刪除，會降低吞吐量，由 V02 的吞吐量測試把關。
- proto 只新增內容，沒有相容性問題；沒有資料遷移。

## Definition of Done
- 核准情境均有適當驗證證據。
- 必要測試、回歸及建置檢查通過。
- 無未核准的重大變更及已知必要驗收缺口。
- controller status（受控 JSON） 與 verification.md 更新。

核准與進度記錄於 controller status（受控 JSON）；實際結果於 verification.md，不在本基線修改勾選。
