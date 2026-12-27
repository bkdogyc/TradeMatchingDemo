# [F261228940] Implementation Plan

## 目標與範圍
- BDD version: B3
- References: requirements.md / acceptance.feature
- Design / ADR: 無新增 ADR，設計寫在本文件。
- 在既有的撮合核心與 gRPC 介面上加入市價單，既有行為與測試不變。

## 技術方案

### 撮合核心
- `OrderType` 在既有值之後新增 `TypeMarket`。市價單使用 `ClientRef`、`Type`、`Side`、`Quantity`，忽略 `Price`。
- `Book.Submit` 沿用同一段撮合迴圈：
  - 市價單不比較價格，只要有對手掛單就依最佳價格、同價 FIFO 成交。
  - 迴圈結束後若有剩餘，限價單照舊掛入委託簿；市價單改為產生一筆 `Canceled`，欄位為 `ClientRef`、`OrderID`（該市價單）、`Quantity`（未成交數量），送給下單的 sink。
  - 完全成交時沒有 `Canceled`。
- 事件順序固定為：受理、各筆成交、取消（FR-002）。
- `Engine` 照常指派訂單 ID，不需特別處理。

### gRPC 介面
- 新增 `enum OrderType { ORDER_TYPE_UNSPECIFIED = 0; ORDER_TYPE_LIMIT = 1; ORDER_TYPE_MARKET = 2; }`，`NewOrder` 新增 `OrderType type = 4;`。未指定視為限價單，既有客戶端不受影響。
- `RejectReason` 新增 `REJECT_REASON_INVALID_ORDER_TYPE = 6;`，用於無法辨識的 enum 值。若把未知類型當成限價單，可能以客戶端沒有預期的方式掛單，所以必須拒絕。
- 市價單剩餘取消沿用既有的 `Canceled` 回報，此時 `client_ref` 與 `order_id` 都是該市價單。
- 檢查順序：交易對、訂單類型、方向、價格、數量。市價單的 `price` 必須是空字串，任何其他內容（包含 `0`）都回 `REJECT_REASON_INVALID_PRICE`。
- 同步更新相關 proto 註解：`NewOrder` 可為限價或市價、市價單不得帶價格，以及 `Canceled` 的兩種用途。只新增內容，不更動既有編號。

## 影響檔案或模組
| Path / module | 預期變更 | 理由 |
|---|---|---|
| `internal/matching/book.go` | `TypeMarket` 與剩餘取消 | 市價單核心行為 |
| `api/matching/v1/` | 訂單類型與拒絕原因 | 對外介面 |
| `internal/server/server.go` | 解析與檢查市價單 | 對外介面 |

## 實作任務
### T01 — 核心市價單
- Scenario IDs: AC001、AC002、AC003、AC004、AC006
- RED：`internal/matching/market_test.go` 的 `TestMarket` 以 `-race` 執行，因 `TypeMarket` 尚未實作而失敗。每個案例斷言完整的事件序列，涵蓋：
  - 買賣兩側依最佳價格逐檔成交，同價 FIFO。
  - 對手單不足、完全沒有對手單、剛好完全成交。
  - 取消數量精確到小數第 20 位。
  - 市價單結束後不留在委託簿：索引與價位不含該訂單，後續對手單不會與它成交，以其訂單 ID 撤單得到 `CancelRejected`。
  - 經由 `Engine` 送出時，同一批中的市價單與限價單依序處理。
- GREEN：`Book.Submit` 支援市價單。
- Dependencies: 無

### T02 — gRPC 市價單
- Scenario IDs: AC001～AC006
- RED 準備（列在 `test_paths`）：先更新 `matching.proto`，再用 X01 產生程式碼。
- RED：`internal/server/market_test.go` 的 `TestMarketOrder` 以 `-race` 執行，沿用既有輔助函式，每個 Scenario 一個 subtest，Scenario Outline 的每一列各自驗證。因 server 尚未處理訂單類型（目前會因沒有價格而回價格無效）而失敗。另外驗證：
  - `price` 為 `0` 的市價單被拒絕；無法辨識的訂單類型被拒絕。
  - `ORDER_TYPE_LIMIT` 與未指定類型的行為相同。
- GREEN：`parse` 支援訂單類型。
- Dependencies: T01

## 測試注意事項
- 斷言「沒有任何成交回報」或「沒有取消回報」時不用 sleep，沿用送出一張不會成交的有效訂單作為同步點。
- 檢查「委託簿沒有任何變動」時，拒絕後以有效訂單確認原有掛單的數量與順位不變。
- 不修改既有測試檔；既有測試必須原樣通過。
- 所有等待都要有期限。

## 驗收追蹤
| Scenario ID | Task | 測試層級 | 預定測試目標 |
|---|---|---|---|
| AC001～AC004、AC006 | T01、T02 | 核心、gRPC | `TestMarket`、`TestMarketOrder` |
| AC005 | T02 | gRPC | `TestMarketOrder` |

## Tasks manifest
見 tasks.json。T02 依賴 T01。沒有 ADR，timeout 300 秒。不新增外部依賴，因此不需要 X02。

## 驗證命令
- V01 `go vet ./...`
- V02 `go test -count=1 -p 1 ./...`（含核心吞吐量）
- V03 `go test -race -count=1 ./internal/...`

## 風險、遷移與回復
- 市價單沒有滑價保護，會一路吃到對手方最差的價位，屬核准的範圍限制。
- proto 只新增內容，沒有相容性問題；沒有資料遷移。

## Definition of Done
- 核准情境均有適當驗證證據。
- 必要測試、回歸及建置檢查通過。
- 無未核准的重大變更及已知必要驗收缺口。
- controller status（受控 JSON） 與 verification.md 更新。

核准與進度記錄於 controller status（受控 JSON）；實際結果於 verification.md，不在本基線修改勾選。
