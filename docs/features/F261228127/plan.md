# [F261228127] Implementation Plan

## 目標與範圍
- BDD version: B2
- References: requirements.md / acceptance.feature
- Design / ADR: 無新增 ADR，設計寫在本文件。

## 技術方案

### `api/matching/v1/matching.proto`
- 價格、數量、剩餘數量與取消數量改為 `int64`，使用新的欄位編號，舊編號與名稱對應的編號以 `reserved` 保留：

  | 訊息 | 新欄位 | 保留的舊編號 |
  |---|---|---|
  | `NewOrder` | `int64 price = 5`、`int64 quantity = 6` | 2、3 |
  | `TradeFill` | `int64 price = 5`、`int64 quantity = 6`、`int64 remaining = 7` | 2、3、4 |
  | `Canceled` | `int64 quantity = 2` | 1 |

- 舊客戶端送來的字串會成為未知欄位，價格與數量讀出為 0，因此走一般的拒絕流程（BR-005），不需要額外的相容程式。
- 只保留編號，不保留名稱，因為新欄位沿用原名稱。
- 註解說明：
  - 單位是 0.00000001，有效範圍為 1 到 9223372036854775807。
  - 市價單的價格必須是 0。
  - 價格 × 數量很容易超出 int64，必須以 128 位元或大數計算；換算回小數 8 位後或加總時仍可能超出（FR-006、BR-006）。
- 用 X01 重新產生程式碼。

### `internal/matching/book.go`
- `Order`、`Event`、`resting`、`level` 的價格與數量改為 `int64`，註解寫明單位。
- 比較改用 `<`、`>=`、`cmp.Compare` 與 `min`，相減直接使用整數。成交量取兩邊剩餘的較小值，所以相減結果不會是負數。
- 核心不做乘法或加總，因此不會溢位。
- 欄位順序不變，`Order` 為 40 位元組、`Event` 為 56 位元組。

### `internal/server/`
- `server.go` 的 `parse`：限價單價格 `<= 0`、市價單價格 `!= 0`、數量 `<= 0` 時拒絕；檢查順序不變。
- `session.go` 的 `message`：直接填入整數，不再產生字串。

### `internal/decimal/`
不再有使用者，用 X02 刪除 `decimal.go` 與 `decimal_test.go`。

### 為什麼只有一個任務
型別同時出現在核心、gRPC 介面、服務與吞吐量測試，任何一處單獨修改都會讓其他套件無法編譯。拆開會產生無法建置的中間 commit，或需要寫一段馬上要刪除的轉換程式。大部分是機械式修改，因此合併為一個任務。

## 影響檔案或模組
| Path / module | 預期變更 | 理由 |
|---|---|---|
| `api/matching/v1/` | 欄位改為 int64、更新註解 | FR-001、FR-006 |
| `internal/matching/book.go` | 改用 int64 運算 | FR-002、FR-005 |
| `internal/server/server.go`、`session.go` | 檢查與轉換 | FR-003、FR-004 |
| `internal/decimal/` | 刪除 | 不再使用 |
| `internal/matching/int64_test.go`、`internal/server/int64_test.go` | 新增 | 本功能的驗收測試 |
| 既有測試 | 改用整數單位 | 介面改變 |

## 實作任務
### T01 — 價格與數量全面改用 int64
- Scenario IDs: AC001～AC009
- RED：先完成以下測試修改，因欄位仍是字串與 `decimal.Decimal` 而編譯失敗。
  - 新增 `internal/server/int64_test.go` 的 `TestInt64Trade`，用真實 gRPC 連線驗證 AC001～AC008，每個情境（與每列 Examples）一個 subtest：
    - 核對雙方完整回報，包含價格、數量、剩餘數量。
    - AC006 的每一列都要核對拒絕原因、委託簿不變，以及同一條串流之後仍可下單成交。
    - AC008 以 `protowire` 把字串寫入舊欄位編號 2、3，經 `ProtoReflect().SetUnknown` 放進 `NewOrder` 後送出，不能只是把新欄位留空。
  - 新增 `internal/matching/int64_test.go` 的 `TestInt64Book`，驗證 AC002～AC005、AC007 的核心行為（`math.MaxInt64` 的價格與數量也包含撤單），並以 `unsafe.Sizeof` 驗證 AC009：`Order` 不超過 40、`Event` 不超過 56 位元組。
  - 既有測試改用整數單位：
    - 輔助函式的價格與數量參數由 `string` 改為 `int64`，原本的小整數（例如 `"100"`、`"5"`）直接去掉引號。
    - 小數改為等比例的整數，例如 0.3 與 0.1 改為 30000000 與 10000000。
    - 「小數第 20 位」的案例改為相差 1 個單位，並更新名稱；上限案例改用 `math.MaxInt64`。
    - `minPrice` 改為 1。它代表不會成交的標記價格，所以同一測試中其他買賣單的價格必須大於 1。`pause_test.go`、`stream_test.go` 原本使用價格 `"1"` 的地方改為 2，避免賣單吃到標記買單，造成計數錯誤或無限迴圈。
    - 移除只適用於字串的案例：寫法不同但數值相同（`100.00`）、`1e5`、`abc`、位數過多。市價單「帶有價格 0」的拒絕案例依 BR-004 移除，由 AC007 驗證其有效。
    - 除了以上項目，不刪除案例，也不放寬任何斷言、門檻或期限。
  - `test/perf/throughput_test.go`：價格與數量改為使用到小數第 8 位的整數，例如賣價 `6500000000001` 起依序加 1，數量包含 `12345678`、`100000001`、`7`、`12345678901`。每秒 1,000,000 筆的門檻、量測時間、負載與正確性檢查不變，加總仍用 `big.Int`。
- GREEN：依技術方案修改 production code，執行 X01 與 X02。
- REFACTOR：確認沒有殘留的 `decimal` 引用，以及提到 20 位小數或字串格式的註解。
- Dependencies: 無

## 驗收追蹤
| Scenario ID | Task | 測試層級 | 預定測試目標 |
|---|---|---|---|
| AC001、AC006、AC008 | T01 | gRPC | `TestInt64Trade` |
| AC002～AC005、AC007 | T01 | 核心、gRPC | `TestInt64Book`、`TestInt64Trade` |
| AC009 | T01 | 核心 | `TestInt64Book` |

## Tasks manifest
見 tasks.json。任務測試涵蓋所有套件的測試，但排除 `TestThroughput`，它由 V02 執行。沒有 ADR，timeout 300 秒。

## 驗證命令
- V01 `go vet ./...`
- V02 `go test -count=1 -p 1 ./...`（含吞吐量驗證）
- V03 `go test -race -count=1 ./internal/...`

## 風險、遷移與回復
- gRPC 為不相容變更，服務與客戶端必須同時更新。舊客戶端的訂單會被拒絕，但讀取新回報時也看不到價格與數量。
- 既有測試大量修改，可能不小心削弱驗證。審查時應逐一核對移除的案例只限上列項目。
- FR-006 的註解沒有自動化測試，由程式碼審查確認。
- 委託簿只在記憶體中，沒有資料遷移；回復方式為還原 commit。

## Definition of Done
- 核准情境均有適當驗證證據。
- 必要測試、回歸及建置檢查通過。
- 無未核准的重大變更及已知必要驗收缺口。
- controller status（受控 JSON） 與 verification.md 更新。

核准與進度記錄於 controller status（受控 JSON）；實際結果於 verification.md，不在本基線修改勾選。
